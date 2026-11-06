// SPDX-License-Identifier: AGPL-3.0-or-later
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/itskaism/kudeta/db"
	"github.com/itskaism/kudeta/notify"
)

// End-to-end notification behavior: finding persisted → event → fan-out →
// real HTTP send. Only the fixture channel is stepped, never the global loop,
// so a developer's real bots are not spammed.

type notifyFixture struct {
	s       *Server
	pg      *db.DB
	request func(method, path, body string) *httptest.ResponseRecorder
	n       *Notifier
	taskID  int64
	expID   int64
	mark    int64
}

func newNotifyFixture(t *testing.T) *notifyFixture {
	t.Helper()
	t.Setenv(notify.AllowLocalTargetsEnv, "1")
	s, _, request := trafficEvidenceServer(t)
	pg := s.m.pg

	task, err := s.m.CreateTask("notification delivery test", "delivery behavior verification", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	taskID, err := strconv.ParseInt(task.ID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pg.Exec(`DELETE FROM tasks WHERE id=$1`, taskID) })

	var mark int64
	if err := pg.QueryRow(`SELECT COALESCE(max(id),0) FROM notification_events`).Scan(&mark); err != nil {
		t.Fatal(err)
	}
	// Everything that already exists counts as fanned out; fan-out is global.
	if _, err := pg.Exec(`UPDATE notification_events SET fanned_out = true WHERE id <= $1 AND NOT fanned_out`, mark); err != nil {
		t.Fatal(err)
	}

	f := &notifyFixture{s: s, pg: pg, request: request, n: newNotifier(s), taskID: taskID, expID: task.ExpID, mark: mark}
	t.Cleanup(func() {
		if _, err := pg.Exec(`DELETE FROM notification_events WHERE id > $1`, f.mark); err != nil {
			t.Logf("event cleanup: %v", err)
		}
	})
	if err := pg.SetBool(settingNotifyEnabled, true); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *notifyFixture) record(t *testing.T, vulnclass, severity string) int64 {
	t.Helper()
	out, err := f.s.evidenceStore().Record(context.Background(), db.RecordFindingInput{
		TaskID:        f.taskID,
		ExplorationID: f.expID,
		Worker:        "test",
		VulnClass:     vulnclass,
		Name:          vulnclass,
		Severity:      severity,
		Summary:       vulnclass + " summary",
		Evidence:      "poc",
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return out.FindingID
}

func (f *notifyFixture) channel(t *testing.T, id int64) *db.NotificationChannel {
	t.Helper()
	ch, err := f.pg.NotificationChannelByID(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func (f *notifyFixture) channelConfig(t *testing.T, id int64) map[string]any {
	t.Helper()
	var cfg map[string]any
	if err := json.Unmarshal(f.channel(t, id).Config, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func (f *notifyFixture) deliver(t *testing.T, chID int64, baseURL string) {
	t.Helper()
	ctx := context.Background()
	if _, _, err := f.pg.FanOutPendingEvents(ctx, 500); err != nil {
		t.Fatal(err)
	}
	f.n.stepRealtime(ctx, f.channel(t, chID), 50, baseURL)
}

func (f *notifyFixture) createChannel(t *testing.T, payload map[string]any) int64 {
	t.Helper()
	raw, _ := json.Marshal(payload)
	rec := f.request("POST", "/api/notify/channels", string(raw))
	if rec.Code != 200 {
		t.Fatalf("create channel: %d %s", rec.Code, rec.Body)
	}
	var res struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || res.ID == 0 {
		t.Fatalf("bad create response: %s (%v)", rec.Body, err)
	}
	t.Cleanup(func() { f.pg.Exec(`DELETE FROM notification_channels WHERE id=$1`, res.ID) })
	return res.ID
}

func (f *notifyFixture) agePending(t *testing.T, chID int64) {
	t.Helper()
	if _, err := f.pg.Exec(`UPDATE notification_deliveries SET created_at = now() - interval '2 hours'
WHERE channel_id=$1 AND state=$2`, chID, db.NotifyStatePending); err != nil {
		t.Fatal(err)
	}
}

type fakeHook struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []map[string]any
}

func newFakeHook(t *testing.T) *fakeHook {
	t.Helper()
	h := &fakeHook{}
	h.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		h.mu.Lock()
		h.bodies = append(h.bodies, body)
		h.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"errcode":0,"errmsg":"ok"}`)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *fakeHook) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.bodies)
}

func (h *fakeHook) body(t *testing.T, i int) map[string]any {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	if i >= len(h.bodies) {
		t.Fatalf("only %d requests, cannot take %d", len(h.bodies), i)
	}
	return h.bodies[i]
}

func (h *fakeHook) last(t *testing.T) map[string]any {
	t.Helper()
	if h.count() == 0 {
		t.Fatal("no request received")
	}
	return h.body(t, h.count()-1)
}

func hookText(t *testing.T, body map[string]any) string {
	t.Helper()
	for _, key := range []string{"markdown", "actionCard"} {
		section, ok := body[key].(map[string]any)
		if !ok {
			continue
		}
		for _, field := range []string{"text", "content"} {
			if s, ok := section[field].(string); ok && s != "" {
				return s
			}
		}
	}
	t.Fatalf("no body text in %v", body)
	return ""
}

func TestNotifyRealtimeDeliveryEndToEnd(t *testing.T) {
	f := newNotifyFixture(t)
	hook := newFakeHook(t)
	chID := f.createChannel(t, map[string]any{
		"name": "realtime", "kind": notify.KindDingTalk,
		"config": map[string]any{"webhook": hook.URL},
	})
	f.record(t, "SQL injection", "high")
	f.deliver(t, chID, "")

	if hook.count() != 1 {
		t.Fatalf("messages = %d, want 1", hook.count())
	}
	text := hookText(t, hook.last(t))
	for _, want := range []string{"SQL injection", "High", "Summary"} {
		if !strings.Contains(text, want) {
			t.Fatalf("body missing %q:\n%s", want, text)
		}
	}
	var pending int
	if err := f.pg.QueryRow(`SELECT count(*) FROM notification_deliveries WHERE channel_id=$1 AND state <> $2`, chID, db.NotifyStateSent).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("%d deliveries not sent", pending)
	}
}

func TestNotifyChannelMaskingAndUpdateMerge(t *testing.T) {
	f := newNotifyFixture(t)
	chID := f.createChannel(t, map[string]any{
		"name": "masking", "kind": notify.KindDingTalk,
		"config": map[string]any{"webhook": "https://oapi.dingtalk.com/robot/send?access_token=abc123456", "secret": "SECabcdef123456"},
	})

	rec := f.request("GET", "/api/notify/channels", "")
	if rec.Code != 200 {
		t.Fatalf("list: %d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "abc123456") || strings.Contains(rec.Body.String(), "SECabcdef123456") {
		t.Fatalf("credentials leaked: %s", rec.Body)
	}
	var listed struct {
		Channels []struct {
			ID         int64          `json:"id"`
			Config     map[string]any `json:"config"`
			SecretKeys []string       `json:"secret_keys"`
		} `json:"channels"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	var mine *struct {
		ID         int64          `json:"id"`
		Config     map[string]any `json:"config"`
		SecretKeys []string       `json:"secret_keys"`
	}
	for i := range listed.Channels {
		if listed.Channels[i].ID == chID {
			mine = &listed.Channels[i]
		}
	}
	if mine == nil {
		t.Fatal("created channel missing from list")
	}
	if !notify.IsMasked(fmt.Sprint(mine.Config["webhook"])) || !notify.IsMasked(fmt.Sprint(mine.Config["secret"])) {
		t.Fatalf("fields not masked: %v", mine.Config)
	}
	if len(mine.SecretKeys) == 0 {
		t.Fatal("secret_keys not reported")
	}

	body, _ := json.Marshal(map[string]any{
		"name":   "renamed",
		"config": map[string]any{"webhook": fmt.Sprint(mine.Config["webhook"]), "secret": fmt.Sprint(mine.Config["secret"])},
	})
	if rec := f.request("PATCH", fmt.Sprintf("/api/notify/channels/%d", chID), string(body)); rec.Code != 200 {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	cfg := f.channelConfig(t, chID)
	if cfg["webhook"] != "https://oapi.dingtalk.com/robot/send?access_token=abc123456" || cfg["secret"] != "SECabcdef123456" {
		t.Fatalf("mask echo overwrote credentials: %v", cfg)
	}
	if f.channel(t, chID).Name != "renamed" {
		t.Fatal("name not updated")
	}

	body, _ = json.Marshal(map[string]any{"config": map[string]any{"secret": ""}})
	if rec := f.request("PATCH", fmt.Sprintf("/api/notify/channels/%d", chID), string(body)); rec.Code != 200 {
		t.Fatalf("clear secret: %d %s", rec.Code, rec.Body)
	}
	if _, still := f.channelConfig(t, chID)["secret"]; still {
		t.Fatal("empty string should clear the secret")
	}
}

func TestNotifyCreateValidation(t *testing.T) {
	f := newNotifyFixture(t)
	cases := []struct {
		name    string
		payload map[string]any
		want    string
	}{
		{"invalid kind", map[string]any{"name": "x", "kind": "nope"}, "Channel kind is invalid"},
		{"missing name", map[string]any{"kind": notify.KindDingTalk, "config": map[string]any{"webhook": "https://e.com/h"}}, notifyErrNameMissing},
		{"missing webhook", map[string]any{"name": "x", "kind": notify.KindDingTalk, "config": map[string]any{}}, "Webhook"},
		{"bad webhook scheme", map[string]any{"name": "x", "kind": notify.KindDingTalk, "config": map[string]any{"webhook": "file:///etc/passwd"}}, "Webhook address"},
		{"invalid mode", map[string]any{"name": "x", "kind": notify.KindDingTalk, "mode": "sometimes", "config": map[string]any{"webhook": "https://e.com/h"}}, notifyErrModeInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.payload)
			rec := f.request("POST", "/api/notify/channels", string(raw))
			if rec.Code != 400 {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
			}
			if !strings.Contains(rec.Body.String(), tc.want) {
				t.Fatalf("body %s missing %q", rec.Body, tc.want)
			}
		})
	}
	if rec := f.request("DELETE", "/api/notify/channels/99999999", ""); rec.Code != 404 {
		t.Fatalf("delete missing = %d, want 404", rec.Code)
	}
}

func TestNotifyChannelRateDefaultAndZero(t *testing.T) {
	f := newNotifyFixture(t)
	defaultID := f.createChannel(t, map[string]any{
		"name": "default rate", "kind": notify.KindDingTalk,
		"config": map[string]any{"webhook": "https://e.com/h"},
	})
	def, _ := notify.Get(notify.KindDingTalk)
	if got := f.channel(t, defaultID).RatePerMin; got != def.DefaultRatePerMin() {
		t.Fatalf("default rate = %d, want %d", got, def.DefaultRatePerMin())
	}
	zeroID := f.createChannel(t, map[string]any{
		"name": "no limit", "kind": notify.KindDingTalk, "rate_per_min": 0,
		"config": map[string]any{"webhook": "https://e.com/h"},
	})
	if got := f.channel(t, zeroID).RatePerMin; got != 0 {
		t.Fatalf("explicit zero rate = %d, want 0", got)
	}

	raw, _ := json.Marshal(map[string]any{"rate_per_min": -1})
	if rec := f.request("PATCH", fmt.Sprintf("/api/notify/channels/%d", zeroID), string(raw)); rec.Code != 400 || !strings.Contains(rec.Body.String(), notifyErrRateNegative) {
		t.Fatalf("negative rate: %d %s", rec.Code, rec.Body)
	}
	raw, _ = json.Marshal(map[string]any{"filter": map[string]any{"min_severity": "urgent"}})
	if rec := f.request("PATCH", fmt.Sprintf("/api/notify/channels/%d", zeroID), string(raw)); rec.Code != 400 || !strings.Contains(rec.Body.String(), "minimum severity") {
		t.Fatalf("invalid filter: %d %s", rec.Code, rec.Body)
	}

	if rec := f.request("DELETE", fmt.Sprintf("/api/notify/channels/%d", zeroID), ""); rec.Code != 200 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if _, err := f.pg.NotificationChannelByID(context.Background(), zeroID); err == nil {
		t.Fatal("channel still exists after delete")
	}
}

func TestNotifyFilterBlocksBelowThreshold(t *testing.T) {
	f := newNotifyFixture(t)
	hook := newFakeHook(t)
	chID := f.createChannel(t, map[string]any{
		"name": "critical only", "kind": notify.KindDingTalk,
		"config": map[string]any{"webhook": hook.URL},
		"filter": map[string]any{"min_severity": "critical"},
	})
	f.record(t, "low issue", "low")
	if _, _, err := f.pg.FanOutPendingEvents(context.Background(), 500); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.pg.QueryRow(`SELECT count(*) FROM notification_deliveries WHERE channel_id=$1`, chID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("filtered findings produced %d deliveries", n)
	}
	f.n.stepRealtime(context.Background(), f.channel(t, chID), 50, "")
	if hook.count() != 0 {
		t.Fatal("filtered finding was sent")
	}
}

func TestNotifyDigestAggregates(t *testing.T) {
	f := newNotifyFixture(t)
	hook := newFakeHook(t)
	chID := f.createChannel(t, map[string]any{
		"name": "digest", "kind": notify.KindDingTalk, "mode": db.NotifyModeDigest,
		"config": map[string]any{"webhook": hook.URL},
	})
	for i := 1; i <= 3; i++ {
		f.record(t, fmt.Sprintf("digest vuln %d", i), "high")
	}
	ctx := context.Background()
	if _, _, err := f.pg.FanOutPendingEvents(ctx, 500); err != nil {
		t.Fatal(err)
	}
	ch := f.channel(t, chID)
	f.n.stepDigest(ctx, ch, 50, "")
	if hook.count() != 0 {
		t.Fatal("digest sent before due")
	}
	f.agePending(t, chID)
	f.n.stepDigest(ctx, ch, 50, "")
	if hook.count() != 1 {
		t.Fatalf("messages = %d, want 1", hook.count())
	}
	text := hookText(t, hook.last(t))
	if !strings.Contains(text, "Last 30 minutes") || !strings.Contains(text, "3 new findings") {
		t.Fatalf("digest wording missing:\n%s", text)
	}
	for i := 1; i <= 3; i++ {
		if !strings.Contains(text, fmt.Sprintf("digest vuln %d", i)) {
			t.Fatalf("digest missing entry %d:\n%s", i, text)
		}
	}
	var distinct, total int
	if err := f.pg.QueryRow(`SELECT count(DISTINCT batch_id), count(*) FROM notification_deliveries WHERE channel_id=$1`, chID).Scan(&distinct, &total); err != nil {
		t.Fatal(err)
	}
	if total != 3 || distinct != 1 {
		t.Fatalf("batch ids distinct=%d total=%d", distinct, total)
	}
}

func TestNotifyDisabledChannelProducesNoRows(t *testing.T) {
	f := newNotifyFixture(t)
	chID := f.createChannel(t, map[string]any{
		"name": "disabled", "kind": notify.KindDingTalk, "enabled": false,
		"config": map[string]any{"webhook": "https://e.com/h"},
	})
	f.record(t, "while disabled", "critical")
	if _, _, err := f.pg.FanOutPendingEvents(context.Background(), 500); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.pg.QueryRow(`SELECT count(*) FROM notification_deliveries WHERE channel_id=$1`, chID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("disabled channel produced %d rows", n)
	}
}

func TestNotifyStatusChangeRequiresOptIn(t *testing.T) {
	f := newNotifyFixture(t)
	hook := newFakeHook(t)
	chID := f.createChannel(t, map[string]any{
		"name": "status subscribed", "kind": notify.KindDingTalk,
		"config": map[string]any{"webhook": hook.URL},
		"filter": map[string]any{"on_status_change": true},
	})
	finding := f.record(t, "status case", "high")
	if rec := f.request("PATCH", fmt.Sprintf("/api/exploration/findings/%d", finding), `{"status":"fixed"}`); rec.Code != 200 {
		t.Fatalf("status change: %d %s", rec.Code, rec.Body)
	}
	f.deliver(t, chID, "")
	found := false
	for i := range hook.count() {
		text := hookText(t, hook.body(t, i))
		if strings.Contains(text, "Status change") && strings.Contains(text, "Fixed") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no status-change message among %d", hook.count())
	}

	other := f.createChannel(t, map[string]any{
		"name": "status unsubscribed", "kind": notify.KindDingTalk,
		"config": map[string]any{"webhook": hook.URL},
	})
	if rec := f.request("PATCH", fmt.Sprintf("/api/exploration/findings/%d", finding), `{"status":"false_positive"}`); rec.Code != 200 {
		t.Fatalf("second status change: %d", rec.Code)
	}
	if _, _, err := f.pg.FanOutPendingEvents(context.Background(), 500); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.pg.QueryRow(`SELECT count(*) FROM notification_deliveries d
JOIN notification_events e ON e.id = d.event_id
WHERE d.channel_id=$1 AND e.kind=$2`, other, notify.EventFindingStatusChanged).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("unsubscribed channel got %d status rows", n)
	}
}

func TestNotifyTestEndpoint(t *testing.T) {
	f := newNotifyFixture(t)
	hook := newFakeHook(t)
	chID := f.createChannel(t, map[string]any{
		"name": "test send", "kind": notify.KindDingTalk,
		"config": map[string]any{"webhook": hook.URL},
	})
	if rec := f.request("POST", fmt.Sprintf("/api/notify/channels/%d/test", chID), ""); rec.Code != 200 {
		t.Fatalf("test send: %d %s", rec.Code, rec.Body)
	}
	if hook.count() != 1 {
		t.Fatalf("messages = %d, want 1", hook.count())
	}
	if text := hookText(t, hook.last(t)); !strings.Contains(text, "notification channel test") {
		t.Fatalf("test message not recognizable: %s", text)
	}
	bad := f.createChannel(t, map[string]any{
		"name": "bad address", "kind": notify.KindDingTalk,
		"config": map[string]any{"webhook": "http://127.0.0.1:1/hook"},
	})
	if rec := f.request("POST", fmt.Sprintf("/api/notify/channels/%d/test", bad), ""); rec.Code != 502 {
		t.Fatalf("failing send = %d, want 502", rec.Code)
	}
}

func TestNotifyHistoryAndManualRetry(t *testing.T) {
	f := newNotifyFixture(t)
	chID := f.createChannel(t, map[string]any{
		"name": "failing", "kind": notify.KindDingTalk,
		"config": map[string]any{"webhook": "http://127.0.0.1:1/hook"},
	})
	f.record(t, "delivery that fails", "high")
	ctx := context.Background()
	if _, _, err := f.pg.FanOutPendingEvents(ctx, 500); err != nil {
		t.Fatal(err)
	}
	ch := f.channel(t, chID)
	for range db.MaxNotifyAttempts {
		f.n.stepRealtime(ctx, ch, 50, "")
		if _, err := f.pg.Exec(`UPDATE notification_deliveries SET next_attempt_at = now() - interval '1 minute' WHERE channel_id=$1`, chID); err != nil {
			t.Fatal(err)
		}
	}
	var state string
	if err := f.pg.QueryRow(`SELECT state FROM notification_deliveries WHERE channel_id=$1`, chID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != db.NotifyStateFailed {
		t.Fatalf("state = %s, want failed", state)
	}

	rec := f.request("GET", fmt.Sprintf("/api/notify/deliveries?channel_id=%d&state=failed", chID), "")
	if rec.Code != 200 {
		t.Fatalf("history: %d", rec.Code)
	}
	var hist struct {
		Deliveries []struct {
			ID        int64  `json:"id"`
			LastError string `json:"last_error"`
			Attempts  int    `json:"attempts"`
			Title     string `json:"title"`
		} `json:"deliveries"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &hist); err != nil {
		t.Fatal(err)
	}
	if hist.Total != 1 || len(hist.Deliveries) != 1 {
		t.Fatalf("history total=%d len=%d", hist.Total, len(hist.Deliveries))
	}
	if hist.Deliveries[0].LastError == "" || hist.Deliveries[0].Attempts < db.MaxNotifyAttempts || hist.Deliveries[0].Title != "delivery that fails" {
		t.Fatalf("history row = %+v", hist.Deliveries[0])
	}

	if rec := f.request("POST", fmt.Sprintf("/api/notify/deliveries/%d/retry", hist.Deliveries[0].ID), ""); rec.Code != 200 {
		t.Fatalf("retry: %d %s", rec.Code, rec.Body)
	}
	var attempts int
	if err := f.pg.QueryRow(`SELECT state, attempts FROM notification_deliveries WHERE id=$1`, hist.Deliveries[0].ID).Scan(&state, &attempts); err != nil {
		t.Fatal(err)
	}
	if state != db.NotifyStatePending || attempts != 0 {
		t.Fatalf("after retry state=%s attempts=%d", state, attempts)
	}
}

func TestNotifyMetaAndSettings(t *testing.T) {
	f := newNotifyFixture(t)
	rec := f.request("GET", "/api/notify/meta", "")
	if rec.Code != 200 {
		t.Fatalf("meta: %s", rec.Body)
	}
	var meta struct {
		Kinds []struct {
			Kind       string   `json:"kind"`
			SecretKeys []string `json:"secret_keys"`
		} `json:"kinds"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &meta); err != nil {
		t.Fatal(err)
	}
	if len(meta.Kinds) != len(notify.Kinds()) {
		t.Fatalf("kinds = %d, want %d", len(meta.Kinds), len(notify.Kinds()))
	}
	for _, k := range meta.Kinds {
		if len(k.SecretKeys) == 0 {
			t.Errorf("kind %s reports no credential fields", k.Kind)
		}
	}

	if rec := f.request("PUT", "/api/settings", `{"notify_public_base_url":"https://kudeta.example.com/","notify_digest_interval_min":15,"notify_enabled":true}`); rec.Code != 200 {
		t.Fatalf("settings: %d %s", rec.Code, rec.Body)
	}
	t.Cleanup(func() {
		f.pg.Exec(`DELETE FROM settings WHERE key IN ($1,$2)`, settingNotifyPublicBaseURL, settingNotifyDigestMinutes)
	})
	payload := f.s.settingsPayload()
	if payload["notify_public_base_url"] != "https://kudeta.example.com" {
		t.Fatalf("base URL not normalized: %v", payload["notify_public_base_url"])
	}
	if payload["notify_digest_interval_min"] != 15 {
		t.Fatalf("digest interval not applied: %v", payload["notify_digest_interval_min"])
	}
	for _, body := range []string{
		`{"notify_public_base_url":"ftp://x"}`,
		`{"notify_digest_interval_min":0}`,
		`{"notify_digest_interval_min":99999}`,
	} {
		if rec := f.request("PUT", "/api/settings", body); rec.Code != 400 {
			t.Errorf("%s = %d, want 400", body, rec.Code)
		}
	}
}

func TestNotifyDeepLinkOnlyWithBaseURL(t *testing.T) {
	f := newNotifyFixture(t)
	hook := newFakeHook(t)
	chID := f.createChannel(t, map[string]any{
		"name": "deep link", "kind": notify.KindDingTalk,
		"config": map[string]any{"webhook": hook.URL},
	})
	finding := f.record(t, "vulnerability with deep link", "high")
	f.deliver(t, chID, "https://kudeta.example.com")
	card, _ := hook.last(t)["actionCard"].(map[string]any)
	if card == nil {
		t.Fatal("actionCard expected with a back-link")
	}
	if want := fmt.Sprintf("https://kudeta.example.com/function/findings/detail?id=%d", finding); card["singleURL"] != want {
		t.Fatalf("singleURL = %v, want %s", card["singleURL"], want)
	}

	other := newNotifyFixture(t)
	plainHook := newFakeHook(t)
	otherID := other.createChannel(t, map[string]any{
		"name": "no link", "kind": notify.KindDingTalk,
		"config": map[string]any{"webhook": plainHook.URL},
	})
	other.record(t, "vulnerability without link", "high")
	other.deliver(t, otherID, "")
	body := plainHook.last(t)
	if body["msgtype"] != "markdown" {
		t.Fatalf("msgtype = %v, want markdown", body["msgtype"])
	}
	if text := hookText(t, body); strings.Contains(text, "View details") {
		t.Fatalf("unexpected detail link:\n%s", text)
	}
}

func TestNotifyDigestSegmentsAndDefers(t *testing.T) {
	f := newNotifyFixture(t)
	hook := newFakeHook(t)
	// WeCom has the tightest markdown limit (4096 bytes).
	chID := f.createChannel(t, map[string]any{
		"name": "segmented", "kind": notify.KindWeCom, "mode": db.NotifyModeDigest,
		"config": map[string]any{"webhook": hook.URL},
	})
	const total = 60
	longName := strings.Repeat("very long vulnerability name", 6)
	for i := range total {
		f.record(t, longName+strconv.Itoa(i+1), "high")
	}
	ctx := context.Background()
	if _, _, err := f.pg.FanOutPendingEvents(ctx, 500); err != nil {
		t.Fatal(err)
	}
	f.agePending(t, chID)
	ch := f.channel(t, chID)
	f.n.stepDigest(ctx, ch, 50, "")
	if hook.count() != 1 {
		t.Fatalf("messages = %d, want 1", hook.count())
	}
	var sent, pending int
	if err := f.pg.QueryRow(`SELECT count(*) FILTER (WHERE state=$2), count(*) FILTER (WHERE state=$3)
FROM notification_deliveries WHERE channel_id=$1`, chID, db.NotifyStateSent, db.NotifyStatePending).Scan(&sent, &pending); err != nil {
		t.Fatal(err)
	}
	if sent == 0 || pending == 0 || sent+pending != total {
		t.Fatalf("sent=%d pending=%d total=%d", sent, pending, total)
	}
	if text := hookText(t, hook.last(t)); !strings.Contains(text, "remaining") {
		t.Fatalf("body does not mention the remainder:\n%.400s", text)
	}
	var maxAttempts int
	if err := f.pg.QueryRow(`SELECT COALESCE(max(attempts),0) FROM notification_deliveries WHERE channel_id=$1 AND state=$2`, chID, db.NotifyStatePending).Scan(&maxAttempts); err != nil {
		t.Fatal(err)
	}
	if maxAttempts > 0 {
		t.Fatalf("deferred attempts = %d, want 0", maxAttempts)
	}
	for round := 1; ; round++ {
		var left int
		if err := f.pg.QueryRow(`SELECT count(*) FROM notification_deliveries WHERE channel_id=$1 AND state <> $2 AND state <> $3`,
			chID, db.NotifyStateSent, db.NotifyStateFailed).Scan(&left); err != nil {
			t.Fatal(err)
		}
		if left == 0 {
			if round < 3 {
				t.Fatalf("converged in %d rounds; expected several", round)
			}
			break
		}
		if round > total+5 {
			t.Fatalf("no convergence: %d outstanding", left)
		}
		before := hook.count()
		f.n.stepDigest(ctx, ch, 50, "")
		if hook.count() == before {
			t.Fatalf("round %d made no progress (%d outstanding)", round, left)
		}
	}
	var failed int
	if err := f.pg.QueryRow(`SELECT count(*) FROM notification_deliveries WHERE channel_id=$1 AND state=$2`, chID, db.NotifyStateFailed).Scan(&failed); err != nil {
		t.Fatal(err)
	}
	if failed != 0 {
		t.Fatalf("failed rows = %d, want 0", failed)
	}
}

func TestNotifierConstantsStayConsistent(t *testing.T) {
	if len(notifyBackoff) != db.MaxNotifyAttempts {
		t.Fatalf("backoff tiers %d != max attempts %d", len(notifyBackoff), db.MaxNotifyAttempts)
	}
	for i := 1; i < len(notifyBackoff); i++ {
		if notifyBackoff[i] < notifyBackoff[i-1] {
			t.Fatalf("backoff not monotonic at %d", i)
		}
	}
	if worst := time.Duration(notifyMaxSendsPerChannelPerTick) * notifySendTimeout; worst >= notifyLease {
		t.Fatalf("tick worst case %v >= lease %v", worst, notifyLease)
	}
	tokens, claimLimit := digestTickPlan()
	if tokens != 1 || claimLimit != db.MaxDigestBatchSize {
		t.Fatalf("digestTickPlan = %d,%d", tokens, claimLimit)
	}
	if claimLimit <= notifyMaxSendsPerChannelPerTick {
		t.Fatalf("claim limit %d bound by request budget %d", claimLimit, notifyMaxSendsPerChannelPerTick)
	}
}

func TestNotifierTokenBucket(t *testing.T) {
	n := &Notifier{buckets: map[int64]*notifyBucket{}}
	now := time.Now()
	if got := n.takeTokens(1, 1, notifyMaxSendsPerChannelPerTick, now); got != 1 {
		t.Fatalf("full bucket take = %d, want 1", got)
	}
	if got := n.takeTokens(1, 1, notifyMaxSendsPerChannelPerTick, now.Add(time.Millisecond)); got != 0 {
		t.Fatalf("exhausted take = %d, want 0", got)
	}
	if got := n.takeTokens(1, 1, notifyMaxSendsPerChannelPerTick, now.Add(30*time.Second)); got != 0 {
		t.Fatalf("half refill take = %d, want 0", got)
	}
	if got := n.takeTokens(1, 1, notifyMaxSendsPerChannelPerTick, now.Add(time.Minute)); got != 1 {
		t.Fatalf("full refill take = %d, want 1", got)
	}
	if got := n.takeTokens(2, 0, notifyUnlimitedBurstPerTick+10, now); got != notifyUnlimitedBurstPerTick {
		t.Fatalf("unlimited take = %d", got)
	}
	if got := n.takeTokens(1, 1, notifyMaxSendsPerChannelPerTick, now.Add(time.Millisecond)); got != 0 {
		t.Fatalf("channel independence broken: %d", got)
	}

	m := &Notifier{buckets: map[int64]*notifyBucket{}}
	if got := m.takeTokens(1, 100, 5, now); got != 5 {
		t.Fatalf("want cap = %d, want 5", got)
	}
	if got := m.takeTokens(1, 100, 95, now); got != 95 {
		t.Fatalf("unused tokens drained: got %d, want 95", got)
	}
	if got := m.takeTokens(1, 100, 1, now); got != 0 {
		t.Fatalf("drained bucket = %d", got)
	}
	m2 := &Notifier{buckets: map[int64]*notifyBucket{}}
	if got := m2.takeTokens(1, 20, 0, now); got != 0 {
		t.Fatalf("want=0 take = %d", got)
	}
	if got := m2.takeTokens(1, 20, 20, now); got != 20 {
		t.Fatalf("want=0 consumed tokens, take = %d", got)
	}
}
