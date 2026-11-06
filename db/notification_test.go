// SPDX-License-Identifier: AGPL-3.0-or-later
package db

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/itskaism/kudeta/notify"
)

// All cases use a real PostgreSQL (skipped without a DSN): skip-locked claims,
// make_interval, JSONB and spliced IN lists only count as verified when run.

func notifyTestDB(t *testing.T) *DB {
	t.Helper()
	d, err := Open(testDSN(t))
	if err != nil {
		t.Skipf("postgres unavailable (%v)", err)
	}
	t.Cleanup(func() { d.Close() })
	// Leave no undispatched events behind from an aborted earlier run.
	if _, err := d.Exec(`DELETE FROM notification_deliveries`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`DELETE FROM notification_events`); err != nil {
		t.Fatal(err)
	}
	return d
}

func newNotifyChannel(t *testing.T, d *DB, kind, mode, filter string) *NotificationChannel {
	t.Helper()
	if filter == "" {
		filter = `{}`
	}
	ch := &NotificationChannel{
		Name:       "channel-" + t.Name(),
		Kind:       kind,
		Mode:       mode,
		Config:     json.RawMessage(`{"webhook":"https://example.com/hook"}`),
		Filter:     json.RawMessage(filter),
		RatePerMin: 100,
	}
	id, err := d.SaveNotificationChannel(context.Background(), ch)
	if err != nil {
		t.Fatalf("create channel: %v", err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM notification_channels WHERE id=$1`, id) })
	ch.ID = id
	return ch
}

func addNotifyEvent(t *testing.T, d *DB, kind string, findingID int64, snap notify.Snapshot) int64 {
	t.Helper()
	snap.Kind = kind
	snap.FindingID = findingID
	id, err := d.AddNotificationEvent(context.Background(), kind, findingID, snap)
	if err != nil {
		t.Fatalf("add event: %v", err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM notification_events WHERE id=$1`, id) })
	return id
}

func TestNotifyAssetNamesOrderAndTypes(t *testing.T) {
	d := notifyTestDB(t)

	insert := func(query, value string) int64 {
		t.Helper()
		var id int64
		if err := d.QueryRow(query, value).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	dom := insert(`INSERT INTO assets(type, domain) VALUES('subdomain',$1) RETURNING id`, "sub.example.com")
	ip := insert(`INSERT INTO assets(type, ip) VALUES('ip',$1) RETURNING id`, "10.9.8.7")
	app := insert(`INSERT INTO assets(type, app_name) VALUES('app',$1) RETURNING id`, "Example App")
	svc := insert(`INSERT INTO assets(type, url) VALUES('service',$1) RETURNING id`, "https://sub.example.com/admin")
	t.Cleanup(func() { d.Exec(`DELETE FROM assets WHERE id IN ($1,$2,$3,$4)`, dom, ip, app, svc) })

	got, err := d.NotificationAssetNames(context.Background(), []int64{svc, 999999, app, ip, dom, svc})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"https://sub.example.com/admin", "Example App", "10.9.8.7", "sub.example.com"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("want %v, got %v", want, got)
	}
	empty, err := d.NotificationAssetNames(context.Background(), nil)
	if err != nil || empty != nil {
		t.Fatalf("empty ids: %v %v", empty, err)
	}

	cases := map[string]string{
		"root_domain": "d.example",
		"endpoint":    "https://u",
		"unknown":     "d.example",
		"app":         "bundle.id",
	}
	args := map[string][5]string{
		"root_domain": {"d.example", "", "", "", ""},
		"endpoint":    {"d.example", "1.1.1.1", "https://u", "", ""},
		"unknown":     {"d.example", "", "", "", ""},
		"app":         {"", "", "", "", "bundle.id"},
	}
	for typ, wantLabel := range cases {
		a := args[typ]
		if label := assetDisplayName(typ, a[0], a[1], a[2], a[3], a[4]); label != wantLabel {
			t.Fatalf("%s: want %q got %q", typ, wantLabel, label)
		}
	}
	if assetDisplayName("ip", "", "", "", "", "") != "" {
		t.Fatal("missing ip must not invent a label")
	}
}

func TestNotifyEventTxSurvivesInsertFailure(t *testing.T) {
	d := notifyTestDB(t)
	ctx := context.Background()
	if _, err := d.Exec(`ALTER TABLE notification_events DROP CONSTRAINT IF EXISTS notify_case_never`); err != nil {
		t.Fatal(err)
	}
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// NOT VALID constrains only new rows, not existing history.
	if _, err := tx.ExecContext(ctx, `ALTER TABLE notification_events ADD CONSTRAINT notify_case_never CHECK (false) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	if RecordNotificationEventTx(ctx, tx, notify.EventFindingCreated, 1, notify.Snapshot{Severity: "high"}) {
		t.Fatal("reported success although the insert must fail")
	}
	var one int
	if err := tx.QueryRowContext(ctx, `SELECT 1`).Scan(&one); err != nil {
		t.Fatalf("transaction polluted, savepoint failed: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var left bool
	if err := d.QueryRow(`SELECT EXISTS(SELECT 1 FROM pg_constraint WHERE conname='notify_case_never')`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left {
		t.Fatal("rollback must undo the temporary constraint")
	}
}

func TestNotifyFanOutRoutesByFilterAndIsIdempotent(t *testing.T) {
	d := notifyTestDB(t)
	ctx := context.Background()
	all := newNotifyChannel(t, d, notify.KindDingTalk, NotifyModeRealtime, `{}`)
	critical := newNotifyChannel(t, d, notify.KindDingTalk, NotifyModeRealtime, `{"min_severity":"critical"}`)
	sqlOnly := newNotifyChannel(t, d, notify.KindDingTalk, NotifyModeRealtime, `{"vulnclass_include":["SQL"]}`)

	highSQL := addNotifyEvent(t, d, notify.EventFindingCreated, 1001, notify.Snapshot{Severity: "high", VulnClass: "SQL injection"})
	lowXSS := addNotifyEvent(t, d, notify.EventFindingCreated, 1002, notify.Snapshot{Severity: "low", VulnClass: "XSS"})
	critXSS := addNotifyEvent(t, d, notify.EventFindingCreated, 1003, notify.Snapshot{Severity: "critical", VulnClass: "XSS", AssetIDs: []int64{5}})

	if _, _, err := d.FanOutPendingEvents(ctx, 100); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		event, channel int64
		want           bool
	}{
		{highSQL, all.ID, true}, {lowXSS, all.ID, true},
		{highSQL, critical.ID, false}, {critXSS, critical.ID, true},
		{highSQL, sqlOnly.ID, true}, {lowXSS, sqlOnly.ID, false},
	}
	for _, c := range cases {
		var exists bool
		if err := d.QueryRow(`SELECT EXISTS(SELECT 1 FROM notification_deliveries WHERE event_id=$1 AND channel_id=$2)`, c.event, c.channel).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists != c.want {
			t.Fatalf("event %d channel %d: want %v got %v", c.event, c.channel, c.want, exists)
		}
	}
	events, deliveries, err := d.FanOutPendingEvents(ctx, 100)
	if err != nil || events != 0 || deliveries != 0 {
		t.Fatalf("second round must be empty: %d %d %v", events, deliveries, err)
	}
}

func TestNotifyFanOutMarksUnmatched(t *testing.T) {
	d := notifyTestDB(t)
	ctx := context.Background()
	newNotifyChannel(t, d, notify.KindDingTalk, NotifyModeRealtime, `{"vulnclass_include":["nomatch"]}`)
	ev := addNotifyEvent(t, d, notify.EventFindingCreated, 2001, notify.Snapshot{Severity: "high", VulnClass: "XSS"})
	if _, n, err := d.FanOutPendingEvents(ctx, 100); err != nil || n != 0 {
		t.Fatalf("no deliveries expected: %d %v", n, err)
	}
	var fanned bool
	if err := d.QueryRow(`SELECT fanned_out FROM notification_events WHERE id=$1`, ev).Scan(&fanned); err != nil {
		t.Fatal(err)
	}
	if !fanned {
		t.Fatal("unmatched events must still be marked dispatched")
	}
}

func TestNotifyClaimsRespectModeLeaseAndDisable(t *testing.T) {
	d := notifyTestDB(t)
	ctx := context.Background()
	realtime := newNotifyChannel(t, d, notify.KindDingTalk, NotifyModeRealtime, `{}`)
	digest := newNotifyChannel(t, d, notify.KindDingTalk, NotifyModeDigest, `{}`)
	addNotifyEvent(t, d, notify.EventFindingCreated, 3001, notify.Snapshot{Severity: "high", Name: "render me"})
	if _, _, err := d.FanOutPendingEvents(ctx, 100); err != nil {
		t.Fatal(err)
	}

	got, err := d.ClaimRealtimeDeliveries(ctx, realtime.ID, 10, time.Minute)
	if err != nil || len(got) != 1 {
		t.Fatalf("claim: %d %v", len(got), err)
	}
	dl := got[0]
	if dl.State != NotifyStateSending || dl.Attempts != 1 || dl.FindingID != 3001 {
		t.Fatalf("bad claimed row: %+v", dl)
	}
	if dl.Channel == nil || len(dl.Channel.Config) == 0 || dl.EventKind != notify.EventFindingCreated {
		t.Fatal("joined render context incomplete")
	}
	if again, _ := d.ClaimRealtimeDeliveries(ctx, realtime.ID, 10, time.Minute); len(again) != 0 {
		t.Fatalf("lease re-claimed: %d", len(again))
	}
	if other, _ := d.ClaimRealtimeDeliveries(ctx, digest.ID, 10, time.Minute); len(other) != 0 {
		t.Fatalf("realtime claim took digest rows: %d", len(other))
	}

	// Expire the lease: the sending row must come back and count another attempt.
	if _, err := d.Exec(`UPDATE notification_deliveries SET next_attempt_at=now()-interval '1 minute' WHERE id=$1`, dl.ID); err != nil {
		t.Fatal(err)
	}
	back, err := d.ClaimRealtimeDeliveries(ctx, realtime.ID, 10, time.Minute)
	if err != nil || len(back) != 1 || back[0].Attempts != 2 {
		t.Fatalf("expired lease not recovered: %d %v", len(back), err)
	}

	// Disabling skips active rows and blocks further claims.
	if err := d.SetNotificationChannelEnabled(ctx, realtime.ID, false); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := d.QueryRow(`SELECT state FROM notification_deliveries WHERE id=$1`, dl.ID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != NotifyStateSkipped {
		t.Fatalf("want skipped, got %s", state)
	}
	if _, err := d.Exec(`UPDATE notification_deliveries SET next_attempt_at=now()-interval '1 minute' WHERE id=$1`, dl.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := d.ClaimRealtimeDeliveries(ctx, realtime.ID, 10, time.Minute); len(got) != 0 {
		t.Fatalf("disabled channel claimed: %d", len(got))
	}
}

func TestNotifyDigestDueBatchAndRetry(t *testing.T) {
	d := notifyTestDB(t)
	ctx := context.Background()
	ch := newNotifyChannel(t, d, notify.KindDingTalk, NotifyModeDigest, `{}`)
	for i := range 3 {
		addNotifyEvent(t, d, notify.EventFindingCreated, int64(6000+i), notify.Snapshot{Severity: "high"})
	}
	if _, _, err := d.FanOutPendingEvents(ctx, 100); err != nil {
		t.Fatal(err)
	}
	if due, err := d.DigestBatchDue(ctx, ch.ID, 30*time.Minute); err != nil || due {
		t.Fatalf("fresh batch must not be due: %v %v", due, err)
	}
	if _, err := d.Exec(`UPDATE notification_deliveries SET created_at=now()-interval '40 minutes' WHERE channel_id=$1`, ch.ID); err != nil {
		t.Fatal(err)
	}
	if due, err := d.DigestBatchDue(ctx, ch.ID, 30*time.Minute); err != nil || !due {
		t.Fatalf("old batch must be due: %v %v", due, err)
	}
	batch, err := d.ClaimDigestBatch(ctx, ch.ID, MaxDigestBatchSize, time.Minute)
	if err != nil || len(batch) != 3 {
		t.Fatalf("claim all: %d %v", len(batch), err)
	}
	if batch[0].BatchID == nil {
		t.Fatal("batch id missing")
	}
	batchID := *batch[0].BatchID
	ids := make([]int64, 0, len(batch))
	for _, dl := range batch {
		if dl.BatchID == nil || *dl.BatchID != batchID {
			t.Fatalf("mixed batch ids: %v vs %d", dl.BatchID, batchID)
		}
		ids = append(ids, dl.ID)
	}
	if err := d.RescheduleDeliveries(ctx, ids, time.Second, "boom"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Exec(`UPDATE notification_deliveries SET next_attempt_at=now()-interval '1 minute' WHERE channel_id=$1`, ch.ID); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := d.ClaimDigestBatch(ctx, ch.ID, MaxDigestBatchSize, time.Minute)
	if err != nil || len(reclaimed) != 3 {
		t.Fatalf("reclaim: %d %v", len(reclaimed), err)
	}
	if reclaimed[0].BatchID == nil || *reclaimed[0].BatchID != batchID {
		t.Fatalf("batch id not preserved: %v", reclaimed[0].BatchID)
	}

	// Caller limit is a hard memory bound and 0 is a no-op.
	fresh := newNotifyChannel(t, d, notify.KindDingTalk, NotifyModeDigest, `{}`)
	for i := range 5 {
		addNotifyEvent(t, d, notify.EventFindingCreated, int64(6100+i), notify.Snapshot{Severity: "high"})
	}
	if _, _, err := d.FanOutPendingEvents(ctx, 100); err != nil {
		t.Fatal(err)
	}
	if got, err := d.ClaimDigestBatch(ctx, fresh.ID, 2, time.Minute); err != nil || len(got) != 2 {
		t.Fatalf("limit not honored: %d %v", len(got), err)
	}
	if got, err := d.ClaimDigestBatch(ctx, fresh.ID, 0, time.Minute); err != nil || len(got) != 0 {
		t.Fatalf("zero limit: %d %v", len(got), err)
	}
	if got, err := d.ClaimDigestBatch(ctx, fresh.ID, 10000, time.Minute); err != nil || len(got) != 3 {
		t.Fatalf("clamped claim: %d %v", len(got), err)
	}
}

func TestNotifyDeliveryStateMachineAndTruncation(t *testing.T) {
	d := notifyTestDB(t)
	ctx := context.Background()
	ch := newNotifyChannel(t, d, notify.KindDingTalk, NotifyModeRealtime, `{}`)
	addNotifyEvent(t, d, notify.EventFindingCreated, 7001, notify.Snapshot{Severity: "high"})
	if _, _, err := d.FanOutPendingEvents(ctx, 100); err != nil {
		t.Fatal(err)
	}
	got, err := d.ClaimRealtimeDeliveries(ctx, ch.ID, 10, time.Minute)
	if err != nil || len(got) != 1 {
		t.Fatalf("claim: %d %v", len(got), err)
	}
	id := got[0].ID

	if err := d.DeferDeliveries(ctx, []int64{id}, "segment"); err != nil {
		t.Fatal(err)
	}
	var (
		state    string
		attempts int
		lastErr  string
	)
	if err := d.QueryRow(`SELECT state,attempts,last_error FROM notification_deliveries WHERE id=$1`, id).Scan(&state, &attempts, &lastErr); err != nil {
		t.Fatal(err)
	}
	if state != NotifyStatePending || attempts != 0 || lastErr != "segment" {
		t.Fatalf("defer: %s %d %q", state, attempts, lastErr)
	}

	if err := d.RescheduleDeliveries(ctx, []int64{id}, time.Second, "jitter"); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT state,last_error FROM notification_deliveries WHERE id=$1`, id).Scan(&state, &lastErr); err != nil {
		t.Fatal(err)
	}
	if state != NotifyStatePending || lastErr != "jitter" {
		t.Fatalf("reschedule: %s %q", state, lastErr)
	}

	if err := d.FailDeliveries(ctx, []int64{id}, "exhausted"); err != nil {
		t.Fatal(err)
	}
	if err := d.RetryNotificationDelivery(ctx, id); err != nil {
		t.Fatal(err)
	}
	var next time.Time
	if err := d.QueryRow(`SELECT state,attempts,next_attempt_at FROM notification_deliveries WHERE id=$1`, id).Scan(&state, &attempts, &next); err != nil {
		t.Fatal(err)
	}
	if state != NotifyStatePending || attempts != 0 || next.After(time.Now().Add(time.Second)) {
		t.Fatalf("retry: %s %d %v", state, attempts, next)
	}
	if err := d.MarkDeliveriesSent(ctx, []int64{id}); err != nil {
		t.Fatal(err)
	}
	if err := d.RetryNotificationDelivery(ctx, id); err == nil {
		t.Fatal("sent delivery must not be resendable")
	}
	if err := d.RetryNotificationDelivery(ctx, 999999999); err == nil {
		t.Fatal("missing delivery must not be resendable")
	}
	// Empty batches are no-ops.
	for _, step := range []func() error{
		func() error { return d.MarkDeliveriesSent(ctx, nil) },
		func() error { return d.RescheduleDeliveries(ctx, nil, time.Second, "x") },
		func() error { return d.DeferDeliveries(ctx, nil, "x") },
		func() error { return d.FailDeliveries(ctx, nil, "x") },
	} {
		if err := step(); err != nil {
			t.Fatal(err)
		}
	}

	long := strings.Repeat("é", 400) // 800 bytes, many multi-byte boundaries
	cut := truncateNotifyError(long)
	if len(cut) != 503 || !utf8.ValidString(cut) || !strings.HasSuffix(cut, "…") {
		t.Fatalf("bad truncation: %d bytes, valid=%v", len(cut), utf8.ValidString(cut))
	}
	if truncateNotifyError("short") != "short" {
		t.Fatal("short error must pass through")
	}
	ph, args := placeholders(3, []int64{7, 8})
	if ph != "$3,$4" || len(args) != 2 {
		t.Fatalf("placeholders: %q %v", ph, args)
	}
}

func TestNotifyDeliveryListPagingFilterAndDefaults(t *testing.T) {
	d := notifyTestDB(t)
	ctx := context.Background()
	ch := newNotifyChannel(t, d, notify.KindDingTalk, NotifyModeRealtime, `{}`)
	for i := range 5 {
		addNotifyEvent(t, d, notify.EventFindingCreated, int64(8000+i), notify.Snapshot{Severity: "high", Name: "paged"})
	}
	if _, _, err := d.FanOutPendingEvents(ctx, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := d.ClaimRealtimeDeliveries(ctx, ch.ID, 10, time.Minute); err != nil {
		t.Fatal(err)
	}
	p1, total, err := d.ListNotificationDeliveries(ctx, NotificationDeliveryFilter{ChannelID: ch.ID, State: NotifyStateSending}, 0, 2)
	if err != nil {
		t.Fatal(err)
	}
	if total != 5 || len(p1) != 2 {
		t.Fatalf("total=%d len=%d", total, len(p1))
	}
	if p1[0].ChannelName == "" || p1[0].FindingID == 0 {
		t.Fatalf("display fields missing: %+v", p1[0])
	}
	p2, _, err := d.ListNotificationDeliveries(ctx, NotificationDeliveryFilter{ChannelID: ch.ID, State: NotifyStateSending}, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(p2) != 2 || p2[0].ID >= p1[0].ID {
		t.Fatalf("not newest-first: %d then %d", p1[0].ID, p2[0].ID)
	}
	// Unfiltered + oversized page size falls back to 50.
	all, allTotal, err := d.ListNotificationDeliveries(ctx, NotificationDeliveryFilter{}, 1, 1000)
	if err != nil || allTotal != 5 || len(all) != 5 {
		t.Fatalf("defaults: %d/%d %v", len(all), allTotal, err)
	}
	byKind, kindTotal, err := d.ListNotificationDeliveries(ctx, NotificationDeliveryFilter{EventKind: notify.EventFindingCreated}, 1, 50)
	if err != nil || kindTotal != 5 || len(byKind) != 5 {
		t.Fatalf("kind filter: %d/%d %v", len(byKind), kindTotal, err)
	}
	none, noneTotal, err := d.ListNotificationDeliveries(ctx, NotificationDeliveryFilter{State: NotifyStatePending}, 1, 50)
	if err != nil || noneTotal != 0 || len(none) != 0 {
		t.Fatalf("pending should be empty: %d/%d %v", len(none), noneTotal, err)
	}
}

func TestNotifyStatusChangeEvents(t *testing.T) {
	d := notifyTestDB(t)
	ctx := context.Background()
	tk, err := d.CreateTask("notify status change", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(tk.ID)
	f, err := d.Exploration(tk.ExplorationID).RecordFinding(ctx, RecordFindingInput{
		TaskID: tk.ID, Worker: "test", VulnClass: "SQL injection", Name: "status target",
		Severity: "high", Summary: "summary",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM notification_events WHERE finding_id=$1`, f.FindingID) })

	var base int
	if err := d.QueryRow(`SELECT count(*) FROM notification_events WHERE finding_id=$1`, f.FindingID).Scan(&base); err != nil {
		t.Fatal(err)
	}
	if base < 1 {
		t.Fatal("writing a finding must queue one event in its transaction")
	}

	from, found, notified, err := d.SetFindingStatusWithNotify(ctx, f.FindingID, "pending")
	if err != nil || !found || notified || from != "pending" {
		t.Fatalf("unchanged: from=%q found=%v notified=%v err=%v", from, found, notified, err)
	}
	from, found, notified, err = d.SetFindingStatusWithNotify(ctx, f.FindingID, "fixed")
	if err != nil || !found || !notified || from != "pending" {
		t.Fatalf("change: from=%q found=%v notified=%v err=%v", from, found, notified, err)
	}
	var raw []byte
	if err := d.QueryRow(`SELECT snapshot FROM notification_events WHERE finding_id=$1 AND kind=$2`, f.FindingID, notify.EventFindingStatusChanged).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var snap notify.Snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.FromStatus != "pending" || snap.ToStatus != "fixed" || snap.Name != "status target" || snap.Severity != "high" || snap.VulnClass != "SQL injection" {
		t.Fatalf("bad snapshot: %+v", snap)
	}
	var status string
	if err := d.QueryRow(`SELECT status FROM findings WHERE id=$1`, f.FindingID).Scan(&status); err != nil || status != "fixed" {
		t.Fatalf("status %q %v", status, err)
	}
	if _, found, _, err := d.SetFindingStatusWithNotify(ctx, 999999999, "fixed"); err != nil || found {
		t.Fatalf("missing finding: found=%v err=%v", found, err)
	}
}

func TestNotifyStatsAndChannelCRUD(t *testing.T) {
	d := notifyTestDB(t)
	ctx := context.Background()

	off := false
	disabled := &NotificationChannel{Name: "off", Kind: notify.KindEmail, Enabled: &off,
		Config: json.RawMessage(`{"host":"smtp.example.com"}`), Filter: json.RawMessage(`{"min_severity":"medium"}`), RatePerMin: 42}
	on := &NotificationChannel{Name: "on", Kind: notify.KindDingTalk, Mode: NotifyModeDigest,
		Config: json.RawMessage(`{"webhook":"https://example.com/h"}`)}
	idOff, err := d.SaveNotificationChannel(ctx, disabled)
	if err != nil {
		t.Fatal(err)
	}
	idOn, err := d.SaveNotificationChannel(ctx, on)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM notification_channels WHERE id IN ($1,$2)`, idOff, idOn) })

	list, err := d.ListNotificationChannels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if list[0].ID != idOn || list[len(list)-1].ID != idOff {
		t.Fatalf("enabled channels must sort first: %d ... %d", list[0].ID, list[len(list)-1].ID)
	}
	got, err := d.NotificationChannelByID(ctx, idOff)
	if err != nil {
		t.Fatal(err)
	}
	if got.IsEnabled() || got.RatePerMin != 42 || got.Mode != NotifyModeRealtime || got.Filter == nil {
		t.Fatalf("round trip: %+v", got)
	}
	got.Name = "renamed"
	yes := true
	got.Enabled = &yes
	if _, err := d.SaveNotificationChannel(ctx, got); err != nil {
		t.Fatal(err)
	}
	after, err := d.NotificationChannelByID(ctx, idOff)
	if err != nil || after.Name != "renamed" || !after.IsEnabled() {
		t.Fatalf("update: %+v %v", after, err)
	}

	// Explicit zero survives; negative is rejected.
	zero := &NotificationChannel{Name: "zero", Kind: notify.KindDingTalk}
	idZero, err := d.SaveNotificationChannel(ctx, zero)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM notification_channels WHERE id=$1`, idZero) })
	if stored, _ := d.NotificationChannelByID(ctx, idZero); stored.RatePerMin != 0 || stored.Mode != NotifyModeRealtime {
		t.Fatalf("zero rate: %+v", stored)
	}
	if _, err := d.SaveNotificationChannel(ctx, &NotificationChannel{Name: "negative", Kind: notify.KindDingTalk, RatePerMin: -1}); err == nil {
		t.Fatal("negative rate accepted")
	}
	if _, err := d.SaveNotificationChannel(ctx, &NotificationChannel{ID: 999999999, Name: "ghost", Kind: notify.KindDingTalk}); err != ErrNotificationChannelNotFound {
		t.Fatalf("missing update: %v", err)
	}

	stats, err := d.NotificationStatsSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if stats.Channels != 3 || stats.ChannelsOn != 3 {
		t.Fatalf("stats: %+v", stats)
	}
	addNotifyEvent(t, d, notify.EventFindingCreated, 9001, notify.Snapshot{Severity: "high"})
	if _, _, err := d.FanOutPendingEvents(ctx, 100); err != nil {
		t.Fatal(err)
	}
	stats, err = d.NotificationStatsSnapshot(ctx)
	if err != nil || stats.Pending < 1 || stats.BacklogAgeMS < 0 || stats.BacklogAgeMS > int64(time.Hour/time.Millisecond) {
		t.Fatalf("stats after event: %+v %v", stats, err)
	}

	// Deleting cascades deliveries but keeps the event.
	if _, err := d.Exec(`UPDATE notification_deliveries SET state=$1 WHERE channel_id=$2`, NotifyStateSent, idOn); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteNotificationChannel(ctx, idOn); err != nil {
		t.Fatal(err)
	}
	var rows int
	var eventStill bool
	if err := d.QueryRow(`SELECT count(*) FROM notification_deliveries WHERE channel_id=$1`, idOn).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT EXISTS(SELECT 1 FROM notification_events WHERE finding_id=9001)`).Scan(&eventStill); err != nil {
		t.Fatal(err)
	}
	if rows != 0 || !eventStill {
		t.Fatalf("cascade rows=%d event=%v", rows, eventStill)
	}
	if err := d.DeleteNotificationChannel(ctx, idOn); err != ErrNotificationChannelNotFound {
		t.Fatalf("second delete: %v", err)
	}
}

// TestNotifyRetestEmitsStatus pins every status-changing path, including the
// retest verdict, to the notifying update.
func TestNotifyRetestEmitsStatus(t *testing.T) {
	d := notifyTestDB(t)
	ctx := context.Background()
	tk, err := d.CreateTask("retest notify", "goal", nil, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer d.DeleteTask(tk.ID)
	f, err := d.Exploration(tk.ExplorationID).RecordFinding(ctx, RecordFindingInput{
		TaskID: tk.ID, Worker: "test", VulnClass: "SQL injection", Name: "retest target", Severity: "high", Summary: "summary",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Exec(`DELETE FROM notification_events WHERE finding_id=$1`, f.FindingID) })
	rt, _, _, err := d.CreateFindingRetest(ctx, f.FindingID, "review")
	if err != nil || rt.ConversationID == nil {
		t.Fatalf("create retest: %+v %v", rt, err)
	}
	if ok, err := d.StartFindingRetest(ctx, rt.ID); err != nil || !ok {
		t.Fatalf("start retest: %v %v", ok, err)
	}
	if err := recordRetest(t, d, ctx, *rt.ConversationID, "fixed", "Fixed", "evidence"); err != nil {
		t.Fatal(err)
	}
	if err := d.FinishFindingRetest(rt.ID, "completed", ""); err != nil {
		t.Fatal(err)
	}
	var events int
	if err := d.QueryRow(`SELECT count(*) FROM notification_events WHERE finding_id=$1 AND kind=$2`,
		f.FindingID, notify.EventFindingStatusChanged).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 0 {
		t.Fatalf("machine verification must not overwrite triage, events=%d", events)
	}
	if _, found, notified, err := d.SetFindingStatusWithNotify(ctx, f.FindingID, FindingFixed); err != nil || !found || !notified {
		t.Fatalf("manual triage event: found=%v notified=%v err=%v", found, notified, err)
	}
	var raw []byte
	if err := d.QueryRow(`SELECT snapshot FROM notification_events WHERE finding_id=$1 AND kind=$2 ORDER BY id DESC LIMIT 1`,
		f.FindingID, notify.EventFindingStatusChanged).Scan(&raw); err != nil {
		t.Fatalf("manual fixed queued no status event: %v", err)
	}
	var snap notify.Snapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.FromStatus != "pending" || snap.ToStatus != FindingFixed || snap.Name != "retest target" {
		t.Fatalf("bad retest snapshot: %+v", snap)
	}
}
