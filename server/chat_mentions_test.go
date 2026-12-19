// SPDX-License-Identifier: AGPL-3.0-or-later

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Autumn-27/norma/llm"
	"github.com/itskaism/kudeta/agent"
	"github.com/itskaism/kudeta/db"
)

func TestChatMentionParsing(t *testing.T) {
	refs, err := parseChatMentions("Analyze @[finding#12 same name] and @[endpoint#34 GET /api] @[finding#12 duplicate] user@example.com @finding")
	if err != nil || len(refs) != 2 {
		t.Fatalf("refs=%+v err=%v", refs, err)
	}
	if refs[0].Kind != "finding" || refs[1].Kind != "endpoint" || refs[1].ID != 34 {
		t.Fatalf("wrong refs: %+v", refs)
	}

	for _, message := range []string{
		"@[finding#0]",
		"@[finding#999999999999999999999999]",
	} {
		if _, err := parseChatMentions(message); err == nil {
			t.Fatalf("accepted %q", message)
		}
	}

	var many strings.Builder
	for i := 1; i <= maxChatMentions+1; i++ {
		fmt.Fprintf(&many, "@[asset#%d] ", i)
	}
	if _, err := parseChatMentions(many.String()); err == nil {
		t.Fatal("accepted more than the mention cap")
	}

	const plain = "plain message user@example.com @finding"
	if got, err := composeChatMentionMessage(nil, plain); err != nil || got != plain {
		t.Fatalf("plain message mutated: %q %v", got, err)
	}
}

func TestChatMentionPagination(t *testing.T) {
	s, findingID := newRetestServer(t)
	pg := s.m.pg
	query := fmt.Sprintf("mention-pages-%d", findingID)
	for range 43 {
		id, err := pg.AddFinding(0, 0, "xss", query, "low", query, "proof", "test", nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pg.DeleteFinding(id) })
	}
	var companyID, assetID int64
	if err := pg.QueryRow(`INSERT INTO companies(name,nkey) VALUES($1,$1) RETURNING id`, query).Scan(&companyID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM companies WHERE id=$1`, companyID) })
	if err := pg.QueryRow(`INSERT INTO assets(type,app_name,bundle_id) VALUES('app',$1,$1) RETURNING id`, query).Scan(&assetID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM assets WHERE id=$1`, assetID) })

	cursor := ""
	seen := map[string]bool{}
	for pageNumber := range 4 {
		page, err := pg.SearchChatMentionsPage(t.Context(), "", query, cursor)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) > 20 {
			t.Fatalf("page size %d exceeds 20", len(page.Items))
		}
		for _, item := range page.Items {
			key := fmt.Sprintf("%s:%d", item.Kind, item.ID)
			if seen[key] {
				t.Fatalf("duplicate %s", key)
			}
			seen[key] = true
		}
		if pageNumber == 0 {
			if page.NextCursor == "" {
				t.Fatal("first page has no cursor")
			}
			if _, err := pg.SearchChatMentionsPage(t.Context(), "", "changed", page.NextCursor); !errors.Is(err, db.ErrInvalidChatMentionCursor) {
				t.Fatalf("stale cursor accepted: %v", err)
			}
		}
		cursor = page.NextCursor
		if cursor == "" {
			break
		}
		if pageNumber == 3 {
			t.Fatal("pagination did not terminate")
		}
	}
	if len(seen) != 45 {
		t.Fatalf("saw %d records, want 45", len(seen))
	}

	page, err := pg.SearchChatMentionsPage(t.Context(), "finding", fmt.Sprint(findingID), "")
	if err != nil || len(page.Items) == 0 || page.Items[0].ID != findingID {
		t.Fatalf("exact id not first: %+v %v", page, err)
	}
	next, err := pg.SearchChatMentionsPage(t.Context(), "finding", fmt.Sprint(findingID), page.NextCursor)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range next.Items {
		if item.ID == findingID {
			t.Fatal("exact id repeated on the next page")
		}
	}

	rec := httptest.NewRecorder()
	s.searchChatMentions(rec, httptest.NewRequest("GET", "/api/chat/mentions?cursor=invalid", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad cursor status=%d", rec.Code)
	}
}

func TestChatMentionWorkerReceivesServerDetails(t *testing.T) {
	m, err := NewManager(t.TempDir(), "")
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	defer m.Close()
	oldRunStore := agent.OpenRunStore
	agent.OpenRunStore = func(context.Context, agent.RunInfo) (*db.DB, error) { return m.pg, nil }
	t.Cleanup(func() { agent.OpenRunStore = oldRunStore })
	ctx, cancel := context.WithCancel(context.Background())
	s := &Server{ctx: ctx, m: m, engine: NewEngine(m)}
	task, err := m.CreateTask("Worker mention test", "Read referenced records", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		drainCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = s.waitTaskQuiescent(drainCtx, task.ID)
		_, _ = m.DeleteTask(task.ID, DeleteTaskOptions{})
	}()
	if _, err := task.Store.EnsureRuntimeCoordinator(); err != nil {
		t.Fatal(err)
	}
	ag, _, err := task.Store.SpawnRuntimeAgent(db.RuntimeActor{Operator: "operator"}, db.SpawnRuntimeAgentInput{
		ClientID: "worker-mention-spawn", Name: "mention-reader", Brief: "Read referenced records only", MaxTurns: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	iid := ag.IntentID
	taskID, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	fid, err := m.pg.AddFinding(taskID, 0, "xss", "Worker mention", "low", "summary", "worker-hidden-proof", "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer m.pg.DeleteFinding(fid)

	requests := make(chan llm.CompletionRequest, 10)
	worker := agent.NewWorker(retestProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		requests <- req
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("References read")}}, "end_turn", llm.Usage{}, nil
	}}, "test", m.dir, nil, 10000, 1)
	worker.SetNonStreaming(func() bool { return true })
	s.engine.SetAuthoritativeAgentResolver(func(*Task) (*agent.Planner, *agent.Worker) { return nil, worker })
	send := func(message string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"body": message, "client_id": "worker-mention-test"})
		req := httptest.NewRequest("POST", "/", strings.NewReader(string(body)))
		req.SetPathValue("id", task.ID)
		req.SetPathValue("agentID", fmt.Sprint(ag.ID))
		rec := httptest.NewRecorder()
		s.sendRuntimeAgentMessage(rec, req)
		return rec
	}

	if rec := send("@[finding#9223372036854775807]"); rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid reference accepted: %d %s", rec.Code, rec.Body)
	}
	items, _, _ := task.Store.ActivityList(&iid, 0, 100)
	if len(items) != 0 {
		t.Fatal("invalid reference changed worker state")
	}

	message := fmt.Sprintf("Please verify @[finding#%d test]", fid)
	if rec := send(message); rec.Code != http.StatusCreated {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	s.engine.Run(ctx, task)
	select {
	case req := <-requests:
		blob, _ := json.Marshal(req.Messages)
		if !strings.Contains(string(blob), "worker-hidden-proof") || !strings.Contains(string(blob), "Snapshot of user-referenced records") {
			t.Fatalf("model missing reference data: %s", blob)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("model never called")
	}
	drainCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := s.waitTaskQuiescent(drainCtx, task.ID); err != nil {
		t.Fatal(err)
	}
	// Mailbox delivery is not duplicated into Activity rows; the mailbox panel
	// is the authoritative surface.
}

func TestChatMentionBoundedJSON(t *testing.T) {
	long := strings.Repeat("text", 10000)
	items := make([]any, maxMentionListItems+2)
	for i := range items {
		items[i] = long
	}
	bounded := boundChatMentionValue(map[string]any{"report": long, "scope": items}).(map[string]any)
	if !strings.Contains(bounded["report"].(string), "truncated") {
		t.Fatal("long string not truncated")
	}
	if len(bounded["scope"].([]any)) != maxMentionListItems+1 {
		t.Fatalf("list length=%d", len(bounded["scope"].([]any)))
	}
	encoded, err := json.Marshal(bounded)
	if err != nil || !utf8.Valid(encoded) || !json.Valid(encoded) {
		t.Fatalf("invalid bounded JSON: %v", err)
	}
}

func TestChatMentionCatalogAndContext(t *testing.T) {
	s, findingID := newRetestServer(t)
	pg := s.m.pg
	var companyID int64
	if err := pg.QueryRow(`INSERT INTO companies(name,nkey) VALUES('mention test company','mention-test-company') RETURNING id`).Scan(&companyID); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM companies WHERE id=$1`, companyID) })
	if _, err := pg.Exec(`INSERT INTO company_scope(company_id,kind,domain,raw) VALUES($1,'domain','mention.example','mention.example')`, companyID); err != nil {
		t.Fatal(err)
	}

	var refs strings.Builder
	fmt.Fprintf(&refs, "Analyze @[finding#%d client-forged title] @[company#%d company] ", findingID, companyID)
	labels := map[string]string{}
	for label, kind := range chatMentionKinds {
		if _, exists := labels[kind]; !exists && label != "domain" && label != "IP" {
			labels[kind] = label
		}
	}
	for _, kind := range []string{"root_domain", "subdomain", "ip", "app", "service", "endpoint"} {
		var id int64
		if err := pg.QueryRow(`INSERT INTO assets(type,company_id,domain,ip,app_name,url,method,extra)
VALUES($1,$2,$3,'192.0.2.81','mention test app',$4,'GET','{"note":"parameters and extra info"}') RETURNING id`,
			kind, companyID, kind+".mention.example", "https://"+kind+".mention.example/path").Scan(&id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = pg.Exec(`DELETE FROM assets WHERE id=$1`, id) })
		fmt.Fprintf(&refs, "@[%s#%d item] ", labels[kind], id)
		items, err := pg.SearchChatMentions(t.Context(), kind, fmt.Sprint(id))
		if err != nil || len(items) == 0 || items[0].ID != id || items[0].Kind != kind {
			t.Fatalf("search %s: %+v %v", kind, items, err)
		}
		if kind == "ip" {
			if _, err := composeChatMentionMessage(pg, fmt.Sprintf("@[app#%d]", id)); err == nil {
				t.Fatal("mismatched type accepted")
			}
			if data, err := loadChatMention(pg, chatMentionRef{Kind: "asset", ID: id, Name: "asset"}); err != nil || data == nil {
				t.Fatalf("generic asset lookup: %v", err)
			}
		}
	}
	if _, err := pg.Exec(`UPDATE findings SET report='full report content',summary='latest summary' WHERE id=$1`, findingID); err != nil {
		t.Fatal(err)
	}
	message, err := composeChatMentionMessage(pg, refs.String())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"full report content", "latest summary", "original proof", "mention.example", "mention test company", "parameters and extra info"} {
		if !strings.Contains(message, want) {
			t.Errorf("context missing %q", want)
		}
	}
	if _, err := composeChatMentionMessage(pg, "@[finding#9223372036854775807]"); err == nil {
		t.Fatal("missing record accepted")
	}

	for _, kind := range []string{"finding", "company", "asset", ""} {
		rec := httptest.NewRecorder()
		s.searchChatMentions(rec, httptest.NewRequest("GET", "/api/chat/mentions?kind="+kind+"&q="+url.QueryEscape("mention"), nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("search %s: %d %s", kind, rec.Code, rec.Body)
		}
	}
	for _, query := range []string{"kind=unsupported", "q=" + url.QueryEscape(strings.Repeat("x", mentionSearchRunes+1))} {
		rec := httptest.NewRecorder()
		s.searchChatMentions(rec, httptest.NewRequest("GET", "/api/chat/mentions?"+query, nil))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid search %s: %d", query, rec.Code)
		}
	}
	if items, err := pg.SearchChatMentions(t.Context(), "company", "%"); err != nil || len(items) != 0 {
		t.Fatalf("literal wildcard matched rows: %+v %v", items, err)
	}
}

func TestChatMentionConversationReceivesServerDetails(t *testing.T) {
	s, findingID := newRetestServer(t)
	setRetestProvider(s, retestProvider{complete: func(_ context.Context, req llm.CompletionRequest) (llm.Message, string, llm.Usage, error) {
		blob, _ := json.Marshal(req.Messages)
		if !strings.Contains(string(blob), "original proof") || !strings.Contains(string(blob), "Snapshot of user-referenced records") {
			t.Errorf("model missing resolved evidence: %s", blob)
		}
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.ContentBlock{llm.TextBlock("References read")}}, "end_turn", llm.Usage{}, nil
	}})
	thread, err := s.m.pg.CreateConversation("auto", "mention test", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		waitRetestIdle(t, s)
		_, _ = s.m.pg.Exec(`DELETE FROM conversations WHERE id=$1`, thread.ID)
	})
	message := fmt.Sprintf("Please review @[finding#%d example]", findingID)
	body, _ := json.Marshal(map[string]any{"message": message})
	if rec := retestRequest(s.pgSendConversationMessage, http.MethodPost, thread.ID, string(body)); rec.Code != http.StatusAccepted {
		t.Fatalf("send: %d %s", rec.Code, rec.Body)
	}
	waitRetestIdle(t, s)
	items, _, err := s.m.pg.ConvActivityList(thread.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var sawUser, sawResult bool
	for _, item := range items {
		if item.Kind == "user" {
			sawUser = true
			if item.Summary != message {
				t.Fatalf("history leaked context: %s", item.Summary)
			}
		}
		if item.Kind == "result" {
			sawResult = true
		}
	}
	if !sawUser || !sawResult {
		t.Fatalf("incomplete turn: user=%v result=%v", sawUser, sawResult)
	}
	if rec := retestRequest(s.pgSendConversationMessage, http.MethodPost, thread.ID, `{"message":"@[finding#9223372036854775807]"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing reference send: %d %s", rec.Code, rec.Body)
	}
	after, _, _ := s.m.pg.ConvActivityList(thread.ID, 0, 100)
	if len(after) != len(items) {
		t.Fatalf("invalid reference persisted a turn: %d→%d", len(items), len(after))
	}
}
