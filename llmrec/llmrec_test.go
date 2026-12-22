// SPDX-License-Identifier: AGPL-3.0-or-later

package llmrec

import (
	"context"
	"io"
	"iter"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Autumn-27/norma/llm"
	"github.com/Autumn-27/norma/transcript"
	"github.com/google/uuid"
	"github.com/itskaism/kudeta/db"
)

type echoProvider struct{}

func (echoProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(func(llm.StreamEvent, error) bool) {}
}

func (echoProvider) Complete(context.Context, llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
	return llm.Message{
		Role: llm.RoleAssistant,
		Content: []llm.ContentBlock{
			{Type: llm.BlockThinking, Thinking: "reasoning"},
			llm.TextBlock("answer"),
		},
	}, "stop", llm.Usage{InputTokens: 7, OutputTokens: 3}, nil
}

func TestTaskIDContext(t *testing.T) {
	ctx := WithTaskID(context.Background(), " 42 ")
	if got := TaskIDFrom(ctx); got != "42" {
		t.Fatalf("TaskIDFrom()=%q", got)
	}
	if got := TaskIDFrom(WithTaskID(ctx, "  ")); got != "42" {
		t.Fatalf("blank id replaced parent: %q", got)
	}
	if got := TaskIDFrom(nil); got != "" {
		t.Fatalf("nil context=%q", got)
	}
}

func TestWorkerContext(t *testing.T) {
	ctx := WithWorker(context.Background(), " judge ")
	if got := workerFrom(ctx); got != "judge" {
		t.Fatalf("workerFrom()=%q", got)
	}
	if got := workerFrom(WithWorker(ctx, "")); got != "judge" {
		t.Fatalf("blank worker replaced parent: %q", got)
	}
	if got := workerFrom(nil); got != "" {
		t.Fatalf("nil context=%q", got)
	}
}

func TestParseSession(t *testing.T) {
	for _, tc := range []struct {
		in     string
		taskID string
		worker string
	}{
		{"exp12-worker-i99", "12", "worker"},
		{"exp2-planner", "2", "planner"},
		{"exp7", "7", ""},
		{"not-a-task", "", ""},
		{"", "", ""},
	} {
		taskID, worker := parseSession(tc.in)
		if taskID != tc.taskID || worker != tc.worker {
			t.Fatalf("parseSession(%q)=(%q,%q)", tc.in, taskID, worker)
		}
	}
}

func TestCompleteForwardsInnerResult(t *testing.T) {
	rec := Wrap(echoProvider{}, nil, "model", "profile", "", "", func() bool { return false })
	msg, stop, usage, err := rec.Complete(context.Background(), llm.CompletionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if msg.Text() != "answer" || stop != "stop" || usage.InputTokens != 7 || usage.OutputTokens != 3 {
		t.Fatalf("forwarded msg=%q stop=%q usage=%+v", msg.Text(), stop, usage)
	}
}

func TestRecorderUnwrap(t *testing.T) {
	inner := &echoProvider{}
	rec := Wrap(inner, nil, "model", "profile", "", "", nil)
	if got := rec.Unwrap(); got != inner {
		t.Fatalf("Unwrap()=%T, want inner %T", got, inner)
	}
	if got := (*Recorder)(nil).Unwrap(); got != nil {
		t.Fatalf("nil Recorder.Unwrap()=%v, want nil", got)
	}
}

type streamProvider struct{ echoProvider }

func (streamProvider) Stream(context.Context, llm.CompletionRequest) iter.Seq2[llm.StreamEvent, error] {
	return func(yield func(llm.StreamEvent, error) bool) {
		if !yield(llm.StreamEvent{Type: llm.SEMessageStart, Usage: llm.Usage{InputTokens: 23}}, nil) {
			return
		}
		if !yield(llm.StreamEvent{Type: llm.SEMessageDelta, Usage: llm.Usage{OutputTokens: 5}}, nil) {
			return
		}
		yield(llm.StreamEvent{Type: llm.SEMessageStop}, nil)
	}
}

func openPG(t *testing.T) *db.DB {
	t.Helper()
	dsn := os.Getenv("KUDETA_PG_DSN")
	if dsn == "" {
		t.Skip("KUDETA_PG_DSN required")
	}
	pg, err := db.Open(dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Close() })
	if err := pg.EnsureLLMUsageTable(); err != nil {
		t.Fatal(err)
	}
	if err := pg.EnsureLLMRecordsTable(); err != nil {
		t.Fatal(err)
	}
	return pg
}

func TestRecordUsageWritesLedgerColumns(t *testing.T) {
	pg := openPG(t)
	profile := "ledger-" + uuid.NewString()
	rec := Wrap(echoProvider{}, pg, "model-x", profile, "", "", nil)
	t.Cleanup(func() { pg.Exec(`DELETE FROM llm_usage WHERE profile_name=$1`, profile) })
	rec.recordUsage("77", 12, "judge", llm.Usage{InputTokens: 11, OutputTokens: 4, CacheReadTokens: 2, CacheWriteTokens: 1}, 99, "ok")

	var taskID, worker, model, status string
	var expID int64
	var latency, input, output, cacheRead, cacheWrite int
	err := pg.QueryRow(`SELECT task_id,exploration_id,worker,model,status,latency_ms,input_tokens,output_tokens,cache_read,cache_write
FROM llm_usage WHERE profile_name=$1`, profile).Scan(&taskID, &expID, &worker, &model, &status, &latency, &input, &output, &cacheRead, &cacheWrite)
	if err != nil {
		t.Fatal(err)
	}
	if taskID != "77" || expID != 12 || worker != "judge" || model != "model-x" || status != "ok" ||
		latency != 99 || input != 11 || output != 4 || cacheRead != 2 || cacheWrite != 1 {
		t.Fatalf("ledger row: task=%q exp=%d worker=%q model=%q status=%q latency=%d tokens=%d/%d/%d/%d",
			taskID, expID, worker, model, status, latency, input, output, cacheRead, cacheWrite)
	}
}

func TestRecordStoresBodiesAndWire(t *testing.T) {
	pg := openPG(t)
	profile := "record-" + uuid.NewString()
	rec := Wrap(echoProvider{}, pg, "model-y", profile, "enabled", "high", nil)
	t.Cleanup(func() { pg.Exec(`DELETE FROM llm_records WHERE profile_name=$1`, profile) })
	_, capt := NewCapture(context.Background())
	capt.SetRequest(`{"model":"model-y"}`)
	body := capt.TeeResponse(200, io.NopCloser(strings.NewReader("data: wire\n")))
	if _, err := io.ReadAll(body); err != nil {
		t.Fatal(err)
	}
	temp := 0.2
	req := llm.CompletionRequest{
		System:      []string{"sys"},
		MaxTokens:   64,
		Thinking:    "adaptive",
		Tools:       []llm.ToolSchema{{Name: "bash"}, {Name: "read"}},
		Temperature: &temp,
		Stop:        []string{"END"},
	}
	rec.record(req, "exp9-worker", "9", "worker", rec.serializeRequest(req), capt, time.Now(),
		"answer", "reason", llm.Usage{InputTokens: 3, OutputTokens: 2}, "stop", nil)

	var gotSession, gotTask, gotWorker, gotModel, status, reqBody, respBody, rawReq, rawResp string
	err := pg.QueryRow(`SELECT session_id,task_id,worker,model,status,request_body,response_body,raw_request,raw_response
FROM llm_records WHERE profile_name=$1`, profile).Scan(&gotSession, &gotTask, &gotWorker, &gotModel, &status, &reqBody, &respBody, &rawReq, &rawResp)
	if err != nil {
		t.Fatal(err)
	}
	if gotSession != "exp9-worker" || gotTask != "9" || gotWorker != "worker" || gotModel != "model-y" || status != "ok" {
		t.Fatalf("attribution: %q %q %q %q %q", gotSession, gotTask, gotWorker, gotModel, status)
	}
	for _, want := range []string{`"bash"`, `"read"`, `"tools_count":2`, `"adaptive"`, `"high"`, `"END"`, `"temperature":0.2`, `"max_tokens":64`, `"system":["sys"]`} {
		if !strings.Contains(reqBody, want) {
			t.Fatalf("request body lacks %s: %s", want, reqBody)
		}
	}
	for _, want := range []string{`"text":"answer"`, `"thinking":"reason"`, `"input_tokens":3`, `"output_tokens":2`} {
		if !strings.Contains(respBody, want) {
			t.Fatalf("response body lacks %s: %s", want, respBody)
		}
	}
	if rawReq != `{"model":"model-y"}` || rawResp != "data: wire\n" {
		t.Fatalf("wire: req=%q resp=%q", rawReq, rawResp)
	}
}

func TestStreamMetersOnceOnCancellation(t *testing.T) {
	pg := openPG(t)
	for _, early := range []bool{false, true} {
		profile := "metering-" + uuid.NewString()
		ctx, cancel := context.WithCancel(transcript.WithSessionID(t.Context(), "exp0-btw-test"))
		rec := Wrap(streamProvider{}, pg, "fixture", profile, "", "", func() bool { return false })
		for event, err := range rec.Stream(ctx, llm.CompletionRequest{}) {
			if err != nil {
				t.Fatal(err)
			}
			if early && event.Type == llm.SEMessageDelta {
				cancel()
				break
			}
		}
		cancel()
		var count, input, output int
		var worker, status string
		err := pg.QueryRow(`SELECT count(*),max(input_tokens),max(output_tokens),max(worker),max(status)
FROM llm_usage WHERE profile_name=$1`, profile).Scan(&count, &input, &output, &worker, &status)
		_, _ = pg.Exec(`DELETE FROM llm_usage WHERE profile_name=$1`, profile)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus := "ok"
		if early {
			wantStatus = "error"
		}
		if count != 1 || input != 23 || output != 5 || worker != "btw" || status != wantStatus {
			t.Fatalf("early=%v count=%d usage=%d/%d worker=%q status=%q", early, count, input, output, worker, status)
		}
	}
}
