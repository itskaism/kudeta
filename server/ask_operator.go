// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Autumn-27/norma/permission"
	actool "github.com/Autumn-27/norma/tool"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/intercept"
	"github.com/itskaism/kudeta/workspacepath"
)

const askOperatorMaxImage = 10 << 20
const askOperatorDescription = "Ask the operator for a missing answer or a consequential decision. The active run waits for the structured answer in its transcript, then receives the selected options and additional note directly as this tool's result. Provide 2 to 5 options when useful; otherwise request free text. Recommendations are not preselected. A reply never changes target scope or grants tool-execution approval. For an environmental block, do not retry or work around the boundary: explain the missing prerequisite and, when appropriate, include one copy-pastable command for the operator's own terminal. On decline or timeout, report the unresolved blocker; do not treat silence as consent."

type operatorWaiter struct {
	ctx   context.Context
	runID string
	wake  chan struct{}
}

func (s *Server) toolAskOperator() actool.CoreTool {
	return actool.Build(actool.Spec{
		Name: "ask_operator", Description: askOperatorDescription,
		Schema: objSchema(map[string]any{
			"question": strParam("The precise missing information or decision."),
			"options": map[string]any{"type": "array", "maxItems": 5, "items": objSchema(map[string]any{
				"id":          strParam("Unique short id using letters, digits, underscore or hyphen."),
				"label":       strParam("Short choice label."),
				"description": strParam("Consequences or tradeoffs."),
			}, "id", "label")},
			"multiple":        map[string]any{"type": "boolean", "description": "Allow multiple selected options; default false."},
			"recommended":     strParam("Optional recommended option id; never automatically selected."),
			"image_path":      strParam("Optional screenshot inside this run's working directory; PNG, JPEG, GIF or WebP, maximum 10 MiB."),
			"timeout_seconds": map[string]any{"type": "integer", "minimum": 30, "maximum": 3600, "description": "Maximum wait; default 900 seconds. Run cancellation still takes precedence."},
		}, "question"),
		Permissions: func(context.Context, json.RawMessage, permission.Context) permission.Decision {
			return permission.Allowed()
		},
		Run: s.runOperatorQuestion,
	})
}

func (s *Server) runOperatorQuestion(ctx context.Context, input json.RawMessage, tc *actool.ToolContext) (actool.Result, error) {
	var args struct {
		db.OperatorQuestionSpec
		ImagePath      string `json:"image_path"`
		TimeoutSeconds *int   `json:"timeout_seconds"`
	}
	if len(input) > 32768 {
		return actool.Errorf("operator request exceeds 32 KiB"), nil
	}
	if !json.Valid(input) {
		return actool.Errorf("operator request must be one JSON object"), nil
	}
	decoder := json.NewDecoder(bytes.NewReader(input))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return actool.Errorf("invalid operator request: " + err.Error()), nil
	}
	if err := args.OperatorQuestionSpec.Validate(); err != nil {
		return actool.Errorf(err.Error()), nil
	}
	seconds := 900
	if args.TimeoutSeconds != nil {
		seconds = *args.TimeoutSeconds
	}
	if seconds < 30 || seconds > 3600 {
		return actool.Errorf("timeout_seconds must be between 30 and 3600"), nil
	}
	ri := agent.RunInfoFrom(ctx)
	if s.m == nil || s.m.pg == nil || ri.RunID == "" || tc == nil || tc.ToolUseID == "" {
		return actool.Errorf("operator questions require an attributed live run and a tool-call id"), nil
	}
	q := &db.OperatorQuestion{ID: rand.Text(), RunID: ri.RunID, WorkspaceKey: ri.WorkspaceKey(), AgentKey: ri.AgentKey, IntentID: ri.IntentID, RuntimeAgentID: ri.AgentID, AgentGeneration: ri.AgentGeneration, ToolUseID: tc.ToolUseID, Request: args.OperatorQuestionSpec, State: "pending"}
	if convID := intercept.ConvIDFromContext(ctx); convID > 0 {
		conv, err := s.m.pg.GetConversation(convID)
		if err != nil || conv == nil || ri.SessionID != "conv-"+strconv.FormatInt(convID, 10) {
			return actool.Errorf("conversation run attribution is unavailable"), nil
		}
		q.ConversationID = convID
	} else if ri.TaskID > 0 {
		if _, ok := s.m.Task(strconv.FormatInt(ri.TaskID, 10)); !ok {
			return actool.Errorf("task no longer exists"), nil
		}
		q.TaskID = ri.TaskID
	} else {
		return actool.Errorf("operator questions require a task or conversation"), nil
	}
	waitCtx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	var err error
	q.Image, q.ImageType, err = readOperatorImage(tc.WorkingDir, args.ImagePath)
	if err != nil {
		return actool.Errorf(err.Error()), nil
	}
	q.ExpiresAt, _ = waitCtx.Deadline()
	waiter := &operatorWaiter{ctx: waitCtx, runID: q.RunID, wake: make(chan struct{}, 1)}
	s.operatorWaiters.Store(q.ID, waiter)
	defer s.operatorWaiters.Delete(q.ID)
	defer func() {
		state := "cancelled"
		if errors.Is(waitCtx.Err(), context.DeadlineExceeded) {
			state = "timed_out"
		}
		s.finishOperatorQuestion(q, state)
	}()
	if err := s.m.pg.CreateOperatorQuestion(waitCtx, q); err != nil {
		return actool.Errorf("cannot persist operator question: " + err.Error()), nil
	}
	select {
	case <-waitCtx.Done():
		return actool.Errorf("operator question ended without a delivered answer: " + waitCtx.Err().Error()), nil
	case <-waiter.wake:
	}
	if err := waitCtx.Err(); err != nil {
		return actool.Errorf("operator question cancelled before delivery: " + err.Error()), nil
	}
	answered, err := s.m.pg.GetOperatorQuestion(waitCtx, q.ID, q.TaskID, q.ConversationID)
	if err != nil || answered == nil {
		return actool.Errorf("operator answer could not be loaded; do not assume consent"), nil
	}
	if answered.State == "declined" {
		return actool.Errorf("The operator declined this request. Do not repeat it without new operator direction. " + answered.Answer.Note), nil
	}
	if answered.State != "answered" || answered.Answer == nil {
		return actool.Errorf("operator request is no longer answerable"), nil
	}
	ok, err := s.m.pg.FinishOperatorQuestion(waitCtx, q.ID, q.RunID, "delivered")
	if err != nil || !ok {
		return actool.Errorf("operator answer was not delivered; do not assume consent"), nil
	}
	return jsonResult(map[string]any{"question_id": q.ID, "run_id": q.RunID, "question": q.Request.Question, "options": q.Request.Options, "answer": answered.Answer, "answered_by": answered.AnsweredBy, "scope_changed": false, "tool_approval_granted": false})
}

func (s *Server) finishOperatorQuestion(q *db.OperatorQuestion, state string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := s.m.pg.FinishOperatorQuestion(ctx, q.ID, q.RunID, state); err != nil {
		log.Printf("[operator-question] finish id=%s: %v", q.ID, err)
	}
}

func readOperatorImage(workdir, src string) ([]byte, string, error) {
	if strings.TrimSpace(src) == "" {
		return nil, "", nil
	}
	work, path, err := workspacepath.ResolveWorkspacePath(workdir, src)
	if err != nil {
		return nil, "", fmt.Errorf("screenshot workspace: %w", err)
	}
	rel, err := filepath.Rel(work, path)
	if err != nil {
		return nil, "", err
	}
	root, err := os.OpenRoot(work)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	file, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, "", err
	}
	defer file.Close()
	st, err := file.Stat()
	if err != nil {
		return nil, "", err
	}
	if !st.Mode().IsRegular() || st.Size() > askOperatorMaxImage {
		return nil, "", errors.New("screenshot must be a regular image no larger than 10 MiB")
	}
	image, err := io.ReadAll(io.LimitReader(file, askOperatorMaxImage+1))
	if err != nil {
		return nil, "", err
	}
	if len(image) > askOperatorMaxImage {
		return nil, "", errors.New("screenshot exceeds 10 MiB")
	}
	mime := http.DetectContentType(image)
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
		return image, mime, nil
	}
	return nil, "", errors.New("screenshot must contain PNG, JPEG, GIF or WebP image bytes")
}

func (s *Server) operatorQuestionOwner(w http.ResponseWriter, r *http.Request) (int64, int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeErr(w, http.StatusBadRequest, "invalid question owner")
		return 0, 0, false
	}
	if strings.HasPrefix(r.URL.Path, "/api/conversations/") {
		conv, err := s.m.pg.GetConversation(id)
		if err != nil {
			writeErr(w, 500, "cannot load conversation")
			return 0, 0, false
		}
		if conv == nil {
			writeErr(w, 404, "conversation not found")
			return 0, 0, false
		}
		return 0, id, true
	}
	if _, ok := s.m.Task(strconv.FormatInt(id, 10)); !ok {
		writeErr(w, 404, "task not found")
		return 0, 0, false
	}
	return id, 0, true
}

func (s *Server) reconcileOperatorQuestion(ctx context.Context, q *db.OperatorQuestion) error {
	if q.State != "pending" && q.State != "answered" {
		return nil
	}
	state := ""
	if !time.Now().Before(q.ExpiresAt) {
		state = "timed_out"
	} else if value, ok := s.operatorWaiters.Load(q.ID); !ok {
		state = "interrupted"
	} else if waiter := value.(*operatorWaiter); waiter.runID != q.RunID || waiter.ctx.Err() != nil {
		state = "cancelled"
	}
	if state == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	won, err := s.m.pg.FinishOperatorQuestion(ctx, q.ID, q.RunID, state)
	if err != nil {
		return err
	}
	if won {
		q.State = state
		return nil
	}
	current, err := s.m.pg.GetOperatorQuestion(ctx, q.ID, q.TaskID, q.ConversationID)
	if err != nil {
		return err
	}
	if current == nil {
		return errors.New("operator question disappeared during reconciliation")
	}
	*q = *current
	return nil
}

func (s *Server) listOperatorQuestions(w http.ResponseWriter, r *http.Request) {
	if s.pg(w) == nil {
		return
	}
	taskID, convID, ok := s.operatorQuestionOwner(w, r)
	if !ok {
		return
	}
	questions, err := s.m.pg.ListOperatorQuestions(r.Context(), taskID, convID)
	if err != nil {
		writeErr(w, 500, "cannot load operator questions")
		return
	}
	for _, q := range questions {
		if err := s.reconcileOperatorQuestion(r.Context(), q); err != nil {
			writeErr(w, 500, "cannot reconcile operator questions")
			return
		}
	}
	writeJSON(w, 200, map[string]any{"questions": questions})
}

func (s *Server) answerOperatorQuestion(w http.ResponseWriter, r *http.Request) {
	if s.pg(w) == nil {
		return
	}
	identity := operatorFrom(r)
	if identity == nil {
		writeErr(w, 401, "authentication required")
		return
	}
	taskID, convID, ok := s.operatorQuestionOwner(w, r)
	if !ok {
		return
	}
	q, err := s.m.pg.GetOperatorQuestion(r.Context(), r.PathValue("questionID"), taskID, convID)
	if err != nil {
		writeErr(w, 500, "cannot load operator question")
		return
	}
	if q == nil {
		writeErr(w, 404, "operator question not found")
		return
	}
	if err := s.reconcileOperatorQuestion(r.Context(), q); err != nil {
		writeErr(w, 500, "cannot reconcile operator question")
		return
	}
	value, live := s.operatorWaiters.Load(q.ID)
	if q.State != "pending" || !live {
		writeErr(w, 409, "this request is no longer waiting; an ended run cannot receive an answer")
		return
	}
	waiter := value.(*operatorWaiter)
	var input struct {
		RunID   string   `json:"run_id"`
		Choices []string `json:"choices"`
		Note    string   `json:"note"`
		Decline bool     `json:"decline"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16384)
	if err := decode(r, &input); err != nil {
		writeErr(w, 400, "invalid operator answer")
		return
	}
	if input.RunID != q.RunID || waiter.runID != q.RunID || waiter.ctx.Err() != nil {
		writeErr(w, 409, "answer belongs to a different or ended run")
		return
	}
	answer := db.OperatorAnswer{Choices: input.Choices, Note: input.Note}
	if err := answer.Validate(q.Request, input.Decline); err != nil {
		writeErr(w, 400, err.Error())
		return
	}
	ok, err = s.m.pg.ResolveOperatorQuestion(r.Context(), q, answer, identity.Operator.Username, input.Decline)
	if err != nil {
		writeErr(w, 500, "cannot save operator answer")
		return
	}
	if !ok {
		writeErr(w, 409, "request expired, was answered, or its agent generation changed")
		return
	}
	select {
	case waiter.wake <- struct{}{}:
	default:
	}
	writeJSON(w, 200, map[string]any{"status": "accepted", "question_id": q.ID})
}

func (s *Server) operatorQuestionImage(w http.ResponseWriter, r *http.Request) {
	if s.pg(w) == nil {
		return
	}
	taskID, convID, ok := s.operatorQuestionOwner(w, r)
	if !ok {
		return
	}
	image, mime, err := s.m.pg.OperatorQuestionImage(r.Context(), r.PathValue("questionID"), taskID, convID)
	if err != nil || len(image) == 0 {
		writeErr(w, 404, "screenshot not found")
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(image)
}
