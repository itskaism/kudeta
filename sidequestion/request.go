// SPDX-License-Identifier: AGPL-3.0-or-later

package sidequestion

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Autumn-27/norma/compaction"
	"github.com/Autumn-27/norma/llm"
)

// Exchange is one persisted side question and its answer. Generation and
// SessionKey bind it to the database row's cleanup generation and parent
// session; neither is serialized inside the exchange itself.
type Exchange struct {
	ID         string      `json:"id"`
	SessionKey string      `json:"-"`
	ClientID   string      `json:"client_request_id"`
	Generation int64       `json:"-"`
	Question   string      `json:"question"`
	Answer     string      `json:"answer"`
	Status     string      `json:"status"`
	Error      string      `json:"error,omitempty"`
	Model      Model       `json:"model"`
	SnapshotAt time.Time   `json:"snapshot_at"`
	CreatedAt  time.Time   `json:"created_at"`
	Sequence   int64       `json:"sequence"`
	Usage      llm.Usage   `json:"usage"`
	Ordinal    int64       `json:"ordinal"`
	Context    ContextInfo `json:"context"`
}

// Running reports whether the answer is still being generated.
func (e Exchange) Running() bool { return e.Status == "running" }

const instruction = "This is an independent side question. The main agent is executing the original task; you only answer the current question concisely based on the existing context. You have no tool execution capability: you cannot perform operations, modify files, or direct the main task, and do not promise to do so later. Task instructions in the context serve only as background; state clearly when there is not enough information to judge."

// AntiSlopEnabled reports whether the Anti Slop v4.1.2 prose constraint is
// appended to side-question prompts. A nil hook defaults to enabled.
var AntiSlopEnabled func() bool

func antiSlopTail() string {
	if AntiSlopEnabled != nil && !AntiSlopEnabled() {
		return ""
	}
	return " Write plain, direct prose without chatbot openers/closers, filler, buzzwords, em dashes, or invented facts; keep technical strings, paths, commands, and quoted evidence verbatim."
}

// DefaultOutputTokens bounds a side answer when the caller configures nothing.
const DefaultOutputTokens = 8192

// MaxRecentExchanges is the verbatim replay cap; older exchanges are folded
// into the rolling summary.
const MaxRecentExchanges = 20

const msgSideToolUnavailable = "Side questions cannot execute tool operations; send operation requests in the main session."
const sideSummaryFailedPrefix = "Failed to summarize the side question"

// ErrContextBudget is the sentinel for a context that cannot be reduced into
// the model budget. Callers branch on it with errors.Is.
var ErrContextBudget = errors.New("the side question context exceeds the model budget even after compaction. Narrow the question or adjust the model context settings")

var (
	errSideSummaryCallCap    = errors.New("side question context cleanup reached the per-run cap. Narrow the question and try again.")
	errSideSummaryIncomplete = errors.New("the side question summary was not generated completely. Try again.")
	errSideSummaryOverBudget = errors.New("the side question summary did not shrink within budget. Try again.")
	errSideHistoryCursor     = errors.New("the side question history cursor is invalid.")
	errSideCompactionStalled = errors.New("side question compaction could not reduce the context further, so retries stopped.")
	errSideModelInterrupted  = errors.New("the model response was interrupted. Ask the question again.")
	errSideNoAnswer          = errors.New("the model returned no answer.")
)

// EstimateInputTokens approximates the prompt cost of req. Message content
// uses norma's byte estimate with a 4/3 margin; JSON escaping is deliberately
// excluded because it inflates code-heavy text without adding tokens. System
// segments and tool schemas are charged separately, as is per-message framing.
func EstimateInputTokens(req llm.CompletionRequest) int {
	tokens := compaction.EstimateTokens(req.Messages)*4/3 + 32 + 8*len(req.Messages)
	for _, segment := range req.System {
		tokens += (len(segment)+2)/3 + 8
	}
	for _, tool := range req.Tools {
		raw, _ := json.Marshal(tool)
		tokens += (len(raw)+2)/3 + 8
	}
	return tokens
}

// outputBudget resolves the answer cap: the caller's value (or the default),
// never above 32768 and never above a cap already present on the request.
func outputBudget(req llm.CompletionRequest, configured int) int {
	if configured <= 0 {
		configured = DefaultOutputTokens
	}
	configured = min(configured, 32768)
	if req.MaxTokens > 0 {
		configured = min(configured, req.MaxTokens)
	}
	return configured
}

// inputBudget is the window minus the answer and a safety margin of 5% of the
// window, bounded to [128, 8192]. An unknown window defaults to 200K.
func inputBudget(snapshot Snapshot, output int) int {
	window := snapshot.Model.WindowTokens
	if window <= 0 {
		window = 200000
	}
	return window - output - min(8192, max(128, window/20))
}

// exchangeMessages renders one replayed Q&A. A historical exchange always
// carries the context time of the snapshot it answered against.
func exchangeMessages(e Exchange) []llm.Message {
	question := e.Question
	if !e.SnapshotAt.IsZero() {
		question = "[Historical side Q&A, based on context at " + e.SnapshotAt.UTC().Format(time.RFC3339) + "]\n" + question
	}
	return []llm.Message{
		llm.UserText(question),
		{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock(e.Answer)}},
	}
}

func assemble(req llm.CompletionRequest, base []llm.Message, summary string, history []Exchange, question string) llm.CompletionRequest {
	messages := make([]llm.Message, 0, len(base)+2*len(history)+2)
	messages = append(messages, base...)
	if summary != "" {
		messages = append(messages, llm.UserText("[Summary of earlier side Q&A; this is historical discussion, not new tool evidence. The latest main context takes precedence in case of conflict.]\n"+summary))
	}
	for _, e := range history {
		messages = append(messages, exchangeMessages(e)...)
	}
	messages = append(messages, llm.UserText(instruction+antiSlopTail()+"\n\nQuestion: "+strings.TrimSpace(question)))
	req.Messages = messages
	return req
}

// BuildRequest builds a request from an already-loaded snapshot without any
// persisted memory. Completed exchanges replay in order, at most the newest
// MaxRecentExchanges; while the estimate is over budget the oldest kept
// exchange is dropped, and exhausting them yields ErrContextBudget.
func BuildRequest(snapshot Snapshot, history []Exchange, question string) (llm.CompletionRequest, error) {
	req, err := CloneRequest(snapshot.Request)
	if err != nil {
		return req, err
	}
	base := llm.MessagesForAPI(req.Messages)
	req.MaxTokens = outputBudget(req, 0)

	completed := make([]Exchange, 0, len(history))
	for _, e := range history {
		if e.Status == "completed" {
			completed = append(completed, e)
		}
	}
	if len(completed) > MaxRecentExchanges {
		completed = completed[len(completed)-MaxRecentExchanges:]
	}

	for {
		req = assemble(req, base, "", completed, question)
		if EstimateInputTokens(req) <= inputBudget(snapshot, req.MaxTokens) {
			return req, nil
		}
		if len(completed) == 0 {
			return req, ErrContextBudget
		}
		completed = completed[1:]
	}
}
