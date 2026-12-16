package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/notify"
)

func notificationFixture(t *testing.T) (context.Context, *Store, core.Agent, notify.Configuration) {
	t.Helper()
	ctx, s := optionalTrafficTestStore(t)
	a, _ := enrollTaskTestAgent(t, ctx, s)
	if err := s.Heartbeat(ctx, a.ID, core.HeartbeatRequest{}); err != nil {
		t.Fatal(err)
	}
	c := notify.Configuration{Revision: 1, Channels: []notify.Channel{{ID: "hook", Name: "fixture", Type: "webhook", Enabled: true, Values: map[string]string{}, Secrets: map[string]string{"url": "https://example.com/notify", "secret": "private-signature"}}}, Rules: []notify.Rule{{ID: "offline", Name: "offline", Event: notify.TypeAgentOffline, Enabled: true, Channels: []string{"hook"}, Duration: 10, Cooldown: 60}}, Templates: map[string]notify.Template{}}
	saved, err := s.SaveNotificationConfiguration(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, s, a, saved
}
func forceNotificationScan(t *testing.T, ctx context.Context, s *Store) {
	t.Helper()
	if _, err := s.pool.Exec(ctx, `UPDATE notification_configs SET scanned_at='epoch'`); err != nil {
		t.Fatal(err)
	}
	if err := s.ScanNotifications(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationEveryTemplateTestUsesSavedSnapshotWithoutAlertState(t *testing.T) {
	for event := range notify.EventNames {
		t.Run(event, func(t *testing.T) {
			ctx, s, _, c := notificationFixture(t)
			var received []notify.Event
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var e notify.Event
				if err := json.NewDecoder(r.Body).Decode(&e); err != nil {
					t.Error(err)
				}
				received = append(received, e)
				w.WriteHeader(204)
			}))
			defer endpoint.Close()
			t.Setenv("QCH_NOTIFICATION_ALLOWED_CIDRS", "127.0.0.0/8")
			c.Channels[0].Secrets["url"] = endpoint.URL
			var err error
			c, err = s.SaveNotificationConfiguration(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			state := func() string {
				t.Helper()
				var value string
				if er := s.pool.QueryRow(ctx, `SELECT jsonb_build_object('states',(SELECT jsonb_agg(st ORDER BY rule_id,resource) FROM notification_rule_states st),'events',(SELECT jsonb_agg(e ORDER BY id) FROM notification_events e))::text`).Scan(&value); er != nil {
					t.Fatal(er)
				}
				return value
			}
			before := state()
			if _, err = s.QueueNotificationTemplateTest(ctx, "hook", c.Revision, "unknown"); !errors.Is(err, ErrInvalid) {
				t.Fatal("unknown test event accepted", err)
			}
			if _, err = s.QueueNotificationTemplateTest(ctx, "hook", c.Revision, event); err != nil {
				t.Fatal(err)
			}
			// Editing after enqueue must not silently change the template being tested.
			c.Templates[event] = notify.Template{Title: "自定义😀 {{type}}", Body: "中文 <>&\n{{message}}\n{{error}}\n{{agent}} / {{port}} / {{version}}"}
			c, err = s.SaveNotificationConfiguration(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.QueueNotificationTemplateTest(ctx, "hook", c.Revision, event); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if ok, er := s.DeliverNotification(ctx, notify.NewSender(), ""); er != nil || !ok {
					t.Fatalf("test delivery %t %v", ok, er)
				}
				if _, er := s.pool.Exec(ctx, `UPDATE notification_deliveries SET updated_at=now()-interval '1 minute' WHERE status='accepted'`); er != nil {
					t.Fatal(er)
				}
			}
			if len(received) != 2 {
				t.Fatalf("expected default and custom tests, got %d", len(received))
			}
			for _, e := range received {
				if !e.Test || e.Type != event || !strings.HasPrefix(e.Title, "【测试】") || e.Message == "" || strings.Contains(e.Message, "{{") || strings.Contains(e.Message, "undefined") || strings.Contains(e.Message, "null") {
					t.Fatalf("invalid rendered test: %+v", e)
				}
			}
			if !strings.Contains(received[0].Title, notify.EventNames[event]) || !strings.Contains(received[1].Title, "自定义😀") || !strings.Contains(received[1].Message, "中文 <>&\n") {
				t.Fatalf("saved snapshot or Unicode formatting lost: %+v", received)
			}
			if event == notify.TypeTrafficQuota && !strings.Contains(received[0].Message, "110.00%") {
				t.Fatal("over-quota sample is below quota")
			}
			if after := state(); before != after {
				t.Fatal("template tests modified real alert state")
			}
		})
	}
}
func TestNotificationPresenceOutboxRetryRestartAndCancellation(t *testing.T) {
	ctx, s, a, c := notificationFixture(t)
	var attempts atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			http.Error(w, "private remote diagnostic", 503)
			return
		}
		w.WriteHeader(204)
	}))
	defer endpoint.Close()
	t.Setenv("QCH_NOTIFICATION_ALLOWED_CIDRS", "127.0.0.0/8")
	c.Channels[0].Secrets["url"] = endpoint.URL
	overlapping := c.Rules[0]
	overlapping.ID = "overlapping-offline"
	c.Rules = append(c.Rules, overlapping)
	c, err := s.SaveNotificationConfiguration(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AgentPresenceTransitions(ctx, time.Now(), 45*time.Second); err != nil {
		t.Fatal(err)
	}
	forceNotificationScan(t, ctx, s)
	_, err = s.pool.Exec(ctx, `UPDATE agents SET last_seen=now()-interval '2 minutes' WHERE id=$1`, a.ID)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, e := s.AgentPresenceTransitions(ctx, time.Now(), 45*time.Second); e != nil {
				t.Error(e)
			}
		}()
	}
	wg.Wait()
	forceNotificationScan(t, ctx, s)
	forceNotificationScan(t, ctx, s)
	rows, err := s.NotificationDeliveries(ctx)
	if err != nil || len(rows) != 1 {
		var diagnostic string
		_ = s.pool.QueryRow(ctx, `SELECT jsonb_build_object('sources',(SELECT jsonb_agg(e) FROM notification_events e),'states',(SELECT jsonb_agg(st) FROM notification_rule_states st))::text`).Scan(&diagnostic)
		t.Fatalf("durable dedupe %+v %v %s agent=%+v", rows, err, diagnostic, a)
	}
	// Cosmetic edits must not revoke pending work or reset detection state.
	c.Channels[0].Name = "renamed channel"
	c.Rules[0].Name = "renamed subscription"
	c, err = s.SaveNotificationConfiguration(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	renamed, err := s.NotificationDeliveries(ctx)
	if err != nil || renamed[0].Status != "pending" {
		t.Fatalf("rename canceled work: %+v %v", renamed, err)
	}
	var states int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM notification_rule_states WHERE rule_id='offline'`).Scan(&states); err != nil || states == 0 {
		t.Fatalf("rename reset detection: %d %v", states, err)
	}
	// A shared source remains deliverable through the other unchanged rule.
	c.Rules[0].Enabled = false
	c, err = s.SaveNotificationConfiguration(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	renamed, err = s.NotificationDeliveries(ctx)
	if err != nil || renamed[0].Status != "pending" || renamed[0].RuleID != overlapping.ID {
		t.Fatalf("overlapping subscription lost work: %+v %v", renamed, err)
	}
	sender := notify.NewSender()
	if ok, err := s.DeliverNotification(ctx, sender, ""); err != nil || !ok {
		t.Fatalf("attempt %v %v", ok, err)
	}
	rows, _ = s.NotificationDeliveries(ctx)
	if rows[0].Status != "pending" || rows[0].Attempts != 1 || strings.Contains(rows[0].Error, "private") {
		t.Fatalf("retry %+v", rows)
	}
	// An expired lease models a process that died after claim; the same row survives.
	_, err = s.pool.Exec(ctx, `UPDATE notification_deliveries SET status='sending',lease_until=now()-interval '1 second',next_at=now()-interval '1 minute',updated_at=now()-interval '1 minute'`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DeliverNotification(ctx, sender, ""); err != nil {
		t.Fatal(err)
	}
	rows, _ = s.NotificationDeliveries(ctx)
	if rows[0].Status != "accepted" || rows[0].Attempts != 2 {
		t.Fatalf("restart %+v", rows)
	}
	id, err := s.QueueNotificationTest(ctx, "hook", c.Revision)
	if err != nil {
		t.Fatal(err)
	}
	c.Channels[0].Enabled = false
	if _, err = s.SaveNotificationConfiguration(ctx, c); err != nil {
		t.Fatal(err)
	}
	var status string
	_ = s.pool.QueryRow(ctx, `SELECT status FROM notification_deliveries WHERE id=$1`, id).Scan(&status)
	if status != "canceled" {
		t.Fatal("revoked target still queued", status)
	}
	if attempts.Load() != 2 {
		t.Fatal("unexpected sends", attempts.Load())
	}
}
func TestNotificationSpeedWindowMissingDataAndRecovery(t *testing.T) {
	ctx, s, a, c := notificationFixture(t)
	c.Rules = []notify.Rule{{ID: "speed", Name: "speed", Event: "speed.high", Enabled: true, AgentID: a.ID, Channels: []string{"hook"}, Direction: "upload", Threshold: 1000, Recovery: 500, Duration: 10, Cooldown: 60}}
	if _, err := s.SaveNotificationConfiguration(ctx, c); err != nil {
		t.Fatal(err)
	}
	sample := func(rate uint64, valid bool) {
		t.Helper()
		m := core.HostMetrics{NetworkSampledAt: time.Now().UTC(), CollectedAt: time.Now().UTC(), NetworkAvailable: valid, NetworkRateAvailable: &valid, NetworkTXBPS: rate}
		b, _ := json.Marshal(m)
		_, err := s.pool.Exec(ctx, `INSERT INTO agent_live_state(agent_id,metrics) VALUES($1,$2) ON CONFLICT(agent_id) DO UPDATE SET metrics=EXCLUDED.metrics`, a.ID, b)
		if err != nil {
			t.Fatal(err)
		}
		forceNotificationScan(t, ctx, s)
	}
	sample(2000, true)
	sample(2000, true)
	r, _ := s.NotificationDeliveries(ctx)
	if len(r) != 0 {
		t.Fatal("spike notified")
	}
	sample(0, false)
	sample(2000, true)
	r, _ = s.NotificationDeliveries(ctx)
	if len(r) != 0 {
		t.Fatal("missing sample caused alert")
	}
	sample(2000, true)
	_, err := s.pool.Exec(ctx, `UPDATE notification_rule_states SET state=jsonb_set(state,'{since}',to_jsonb(now()-interval '20 seconds')) WHERE rule_id='speed'`)
	if err != nil {
		t.Fatal(err)
	}
	sample(2000, true)
	r, _ = s.NotificationDeliveries(ctx)
	if len(r) != 1 || r[0].Event.Type != "speed.high" || r[0].Event.Current != "2000 B/s" {
		t.Fatalf("sustained %+v", r)
	}
	sample(0, false)
	sample(0, true)
	r, _ = s.NotificationDeliveries(ctx)
	if len(r) != 1 {
		t.Fatal("missing data emitted recovery")
	}
	// Restore active state across the first valid sample after a gap, then recover over a full window.
	_, err = s.pool.Exec(ctx, `UPDATE notification_rule_states SET state=jsonb_set(state,'{active}','true') WHERE rule_id='speed'`)
	if err != nil {
		t.Fatal(err)
	}
	sample(100, true)
	_, err = s.pool.Exec(ctx, `UPDATE notification_rule_states SET state=jsonb_set(state,'{since}',to_jsonb(now()-interval '20 seconds')) WHERE rule_id='speed'`)
	if err != nil {
		t.Fatal(err)
	}
	sample(100, true)
	r, _ = s.NotificationDeliveries(ctx)
	if len(r) != 2 || r[0].Event.Type != "speed.recovered" {
		t.Fatalf("recovery %+v", r)
	}
}
func TestNotificationSecretsOwnershipAndUpdateCache(t *testing.T) {
	ctx, s, _, c := notificationFixture(t)
	c = c.Redacted()
	c.Channels[0].Values["unused"] = "x"
	if _, err := s.SaveNotificationConfiguration(ctx, c); err == nil {
		t.Fatal("unknown field accepted")
	}
	delete(c.Channels[0].Values, "unused")
	saved, err := s.SaveNotificationConfiguration(ctx, c)
	if err != nil || saved.Channels[0].Get("secret") != "private-signature" {
		t.Fatalf("secret retention %+v %v", saved.Redacted(), err)
	}
	other := WithConfigScope(ctx, "token_other", false)
	theirs, err := s.NotificationConfiguration(other)
	if err != nil || len(theirs.Channels) != 0 {
		t.Fatal("cross account config")
	}
	calls := atomic.Int64{}
	fetch := func(context.Context) (string, time.Time, error) {
		calls.Add(1)
		return strings.Repeat("a", 40), time.Now().UTC(), nil
	}
	for i := 0; i < 5; i++ {
		if _, err = s.RefreshNotificationUpdate(ctx, true, fetch); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal("duplicate upstream checks", calls.Load())
	}
}

func TestNotificationMigrationLegacyCompatibilityAndRollback(t *testing.T) {
	for _, previous := range []int{90, 91, 92} {
		t.Run(fmt.Sprint(previous), func(t *testing.T) {
			ctx, s := optionalTrafficTestStore(t)
			settings := core.DefaultPanelSettings()
			settings.WebhookURL = "https://example.com/legacy?token=fixture"
			settings.NotifyTaskFailed = true
			if _, err := s.SavePanelSettings(ctx, settings); err != nil {
				t.Fatal(err)
			}
			if _, err := s.pool.Exec(ctx, `DROP TABLE notification_rule_states,notification_deliveries,notification_events,notification_update_cache,notification_configs;
		 DROP INDEX notification_failed_tasks; ALTER TABLE tasks DROP COLUMN notification_failure_attempt;
		 DELETE FROM qcontrolhub_schema_migrations; CREATE TABLE notification_events(id integer);`); err != nil {
				t.Fatal(err)
			}
			if _, err := s.pool.Exec(ctx, `INSERT INTO qcontrolhub_schema_migrations(version) VALUES($1)`, previous); err != nil {
				t.Fatal(err)
			}
			database := s.pool.Config().ConnString()
			if broken, err := Open(ctx, database, true); err == nil {
				broken.Close()
				t.Fatal("migration fault was ignored")
			}
			var version int
			var present bool
			if err := s.pool.QueryRow(ctx, `SELECT max(version),EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='tasks' AND column_name='notification_failure_attempt') FROM qcontrolhub_schema_migrations`).Scan(&version, &present); err != nil || version != previous || present {
				t.Fatalf("migration did not roll back %d %v %v", version, present, err)
			}
			if _, err := s.pool.Exec(ctx, `DROP TABLE notification_events`); err != nil {
				t.Fatal(err)
			}
			migrated, err := OpenWithConfigKey(ctx, database, true, strings.Repeat("n", 32))
			if err != nil {
				t.Fatal(err)
			}
			defer migrated.Close()
			if err := migrated.pool.QueryRow(ctx, `SELECT max(version) FROM qcontrolhub_schema_migrations`).Scan(&version); err != nil || version != currentSchemaVersion {
				t.Fatalf("migrated version=%d: %v", version, err)
			}
			if _, err := migrated.SiteBranding(ctx); err != nil {
				t.Fatalf("branding missing after notification migration: %v", err)
			}
			c, err := migrated.NotificationConfiguration(ctx)
			if err != nil || len(c.Channels) != 1 || c.Channels[0].ID != "legacy-webhook" || c.Channels[0].Get("url") != settings.WebhookURL {
				t.Fatalf("legacy migration %+v %v", c.Redacted(), err)
			}
			c, err = migrated.SaveNotificationConfiguration(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
			var raw string
			if err = migrated.pool.QueryRow(ctx, `SELECT content FROM notification_configs WHERE owner_id=''`).Scan(&raw); err != nil || strings.Contains(raw, "example.com") {
				t.Fatal("notification secrets not encrypted", err)
			}
			unchanged, err := migrated.PanelSettings(ctx)
			if err != nil || unchanged.WebhookURL != settings.WebhookURL || !unchanged.NotifyTaskFailed {
				t.Fatal("legacy settings lost", err)
			}
		})
	}
}

func TestNotificationSharedAllocationAndRevocation(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	_, owner := sharedTestUser(t, db, ctx, "notification-node-owner")
	aliceUser, alice := sharedTestUser(t, db, ctx, "notification-shared-alice")
	bobUser, bob := sharedTestUser(t, db, ctx, "notification-shared-bob")
	a := sharedTestAgent(t, db, owner)
	aliceAccess := sharedTestAllocation(t, db, ctx, aliceUser.ID, a.ID, 1000, 21001)
	sharedTestAllocation(t, db, ctx, bobUser.ID, a.ID, 9000, 21002)
	for _, account := range []struct {
		scope context.Context
		port  int
	}{{alice, 21001}, {bob, 21002}} {
		conf := sharedTestConfig(t, db, account.scope, a.ID, account.port)
		task, er := db.CreateTask(account.scope, core.TaskRequest{AgentID: a.ID, Engine: conf.Engine, ConfigID: conf.ID, Action: core.ActionDeploy})
		if er != nil {
			t.Fatal(er)
		}
		claimed, er := db.ClaimTask(ctx, a.ID)
		if er != nil || claimed == nil {
			t.Fatalf("claim %+v %v", claimed, er)
		}
		if er = completeSharedTestTask(db, ctx, a.ID, task.ID, core.TaskResultRequest{LeaseID: claimed.LeaseID, Success: true}); er != nil {
			t.Fatal(er)
		}
	}
	policies, err := db.ListPortTrafficPolicies(alice)
	if err != nil || len(policies) != 1 {
		t.Fatalf("shared policy %+v %v", policies, err)
	}
	policy := policies[0]
	config := notify.Configuration{Revision: 1, Channels: []notify.Channel{{ID: "hook", Name: "shared", Type: "webhook", Enabled: true, Secrets: map[string]string{"url": "https://example.com/shared"}}}, Rules: []notify.Rule{{ID: "warning", Name: "warning", Event: "traffic.warning", Enabled: true, PolicyID: policy.ID, Channels: []string{"hook"}, Threshold: 80, Duration: 10, Cooldown: 60}, {ID: "quota", Name: "quota", Event: notify.TypeTrafficQuota, Enabled: true, Channels: []string{"hook"}, Duration: 10, Cooldown: 60}}}
	if _, err = db.SaveNotificationConfiguration(alice, config); err != nil {
		t.Fatal(err)
	}
	// Borrowing a node never grants host metrics or another recipient's usage.
	bad := config
	bad.Rules = []notify.Rule{{ID: "speed", Name: "speed", Event: "speed.high", Enabled: true, AgentID: a.ID, Direction: "upload", Threshold: 100, Recovery: 50, Duration: 10, Cooldown: 60, Channels: []string{"hook"}}}
	bad.Revision = 2
	if _, err = db.SaveNotificationConfiguration(alice, bad); err == nil {
		t.Fatal("shared user gained host metrics")
	}
	bobPolicies, err := db.ListPortTrafficPolicies(bob)
	if err != nil || len(bobPolicies) != 1 {
		t.Fatal(err)
	}
	bad.Rules = config.Rules
	bad.Rules[0].PolicyID = bobPolicies[0].ID
	if _, err = db.SaveNotificationConfiguration(alice, bad); err == nil {
		t.Fatal("foreign shared policy accepted")
	}
	config.Rules[0].PolicyID = policy.ID
	if _, err = db.pool.Exec(ctx, `UPDATE port_traffic_policies SET last_collected_at=now() WHERE id=$1`, policy.ID); err != nil {
		t.Fatal(err)
	}
	forceNotificationScan(t, ctx, db)
	if _, err = db.pool.Exec(ctx, `UPDATE agent_shares SET used_bytes=850 WHERE id=$1`, aliceAccess.Shares[0].ID); err != nil {
		t.Fatal(err)
	}
	forceNotificationScan(t, ctx, db)
	rows, err := db.NotificationDeliveries(alice)
	if err != nil || len(rows) != 1 || rows[0].Event.UsedBytes != 850 || rows[0].Event.LimitBytes != 1000 || rows[0].Event.Port != 0 || rows[0].Event.Period != "分配累计（不按月重置）" {
		t.Fatalf("allocation data %+v %v", rows, err)
	}
	if _, err = db.pool.Exec(ctx, `UPDATE agent_shares SET used_bytes=1000 WHERE id=$1`, aliceAccess.Shares[0].ID); err != nil {
		t.Fatal(err)
	}
	forceNotificationScan(t, ctx, db)
	rows, err = db.NotificationDeliveries(alice)
	if err != nil || len(rows) != 2 || rows[0].Event.Type != notify.TypeTrafficQuota {
		t.Fatalf("allocation quota %+v %v", rows, err)
	}
	// Revoke through the business API and verify both reads and queued delivery recheck it.
	current, err := db.UserAgentAccess(ctx, aliceUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.SetUserAgentAccess(ctx, aliceUser.ID, core.AgentAccessRequest{Isolated: true, Revision: current.Revision}); err != nil {
		t.Fatal(err)
	}
	rows, err = db.NotificationDeliveries(alice)
	if err != nil || len(rows) != 0 {
		t.Fatal("revoked records exposed", err)
	}
	if _, err = db.DeliverNotification(ctx, notify.NewSender(), ""); err != nil {
		t.Fatal(err)
	}
	var status string
	if err = db.pool.QueryRow(ctx, `SELECT status FROM notification_deliveries ORDER BY id LIMIT 1`).Scan(&status); err != nil || status != "canceled" {
		t.Fatal("revoked message sent", status, err)
	}
}

func TestNotificationUpdatesDeduplicateFullVersionsAndKeepFailures(t *testing.T) {
	ctx, s, _, c := notificationFixture(t)
	c.Rules = []notify.Rule{{ID: "update", Name: "update", Event: "panel.update", Enabled: true, Channels: []string{"hook"}, Duration: 10, Cooldown: 60, Interval: 3600}}
	overlap := c.Rules[0]
	overlap.ID = "update-overlap"
	c.Rules = append(c.Rules, overlap)
	var err error
	c, err = s.SaveNotificationConfiguration(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	forceNotificationScan(t, ctx, s)
	for i, version := range []string{strings.Repeat("a", 39) + "1", strings.Repeat("a", 39) + "1", strings.Repeat("a", 39) + "2"} {
		if i == 1 {
			c.Rules[0].Interval = 7200
			c, err = s.SaveNotificationConfiguration(ctx, c)
			if err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.pool.Exec(ctx, `UPDATE notification_update_cache SET version=$1,error='',checked_at=now()+interval '1 second';`, version); err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, `UPDATE notification_rule_states SET state=jsonb_set(state,'{last}',to_jsonb(now()-interval '1 second')) WHERE rule_id IN ('update','update-overlap')`); err != nil {
			t.Fatal(err)
		}
		if err := s.SetNotificationUpdateComparison(ctx, version, true); err != nil {
			t.Fatal(err)
		}
		forceNotificationScan(t, ctx, s)
	}
	rows, err := s.NotificationDeliveries(ctx)
	if err != nil || len(rows) != 2 || rows[0].Event.Version == rows[1].Event.Version {
		t.Fatalf("full-version dedupe %+v %v", rows, err)
	}
	if _, err = s.pool.Exec(ctx, `UPDATE notification_update_cache SET checked_at=now()-interval '2 minutes',next_at='epoch'`); err != nil {
		t.Fatal(err)
	}
	result, err := s.RefreshNotificationUpdate(ctx, true, func(context.Context) (string, time.Time, error) { return "", time.Time{}, context.DeadlineExceeded })
	if err != nil || result.Error == "" || result.Version != strings.Repeat("a", 39)+"2" {
		t.Fatalf("upstream failure lost context %+v %v", result, err)
	}
	forceNotificationScan(t, ctx, s)
	rows, err = s.NotificationDeliveries(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("upstream failure notified %+v %v", rows, err)
	}
}

func TestNotificationRateSamplesRejectStaleInitializationAndForgedTime(t *testing.T) {
	now := time.Now().UTC()
	valid := true
	for _, age := range []time.Duration{0, 3 * time.Minute, -time.Minute} {
		in := &core.HostMetrics{CollectedAt: now.Add(-age), NetworkSampledAt: now.Add(time.Hour), NetworkAvailable: true, NetworkRateAvailable: &valid}
		raw, err := encodeHeartbeatMetrics(in, now)
		if err != nil {
			t.Fatal(err)
		}
		var got core.HostMetrics
		if err = json.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if age == 0 {
			if !got.NetworkSampledAt.Equal(now) || !*got.NetworkRateAvailable {
				t.Fatal("valid sample lost")
			}
		} else if !got.NetworkSampledAt.IsZero() || *got.NetworkRateAvailable {
			t.Fatal("stale/future sample trusted")
		}
	}
	raw, err := encodeHeartbeatMetrics(&core.HostMetrics{CollectedAt: now, NetworkAvailable: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	var legacy core.HostMetrics
	if err = json.Unmarshal(raw, &legacy); err != nil || legacy.NetworkRateAvailable != nil || !legacy.NetworkSampledAt.IsZero() {
		t.Fatal("legacy initialization became a valid zero", err)
	}
}

func TestNotificationTokenRevocationCancelsQueuedTest(t *testing.T) {
	ctx, s := optionalTrafficTestStore(t)
	owner := "token_notification_fixture"
	scoped := WithConfigScope(ctx, owner, false)
	permissions := []core.Permission{core.PermissionSettingsRead, core.PermissionSettingsManage}
	s.SetNotificationTokenPermissions(map[string][]core.Permission{owner: permissions})
	c, err := s.NotificationConfiguration(scoped)
	if err != nil {
		t.Fatal(err)
	}
	c.Channels = []notify.Channel{{ID: "hook", Name: "test", Type: "webhook", Enabled: true, Secrets: map[string]string{"url": "https://example.com"}}}
	c, err = s.SaveNotificationConfiguration(scoped, c)
	if err != nil {
		t.Fatal(err)
	}
	id, err := s.QueueNotificationTest(scoped, "hook", c.Revision)
	if err != nil {
		t.Fatal(err)
	}
	s.SetNotificationTokenPermissions(nil)
	if _, err = s.DeliverNotification(ctx, notify.NewSender(), ""); err != nil {
		t.Fatal(err)
	}
	var status string
	if err = s.pool.QueryRow(ctx, `SELECT status FROM notification_deliveries WHERE id=$1`, id).Scan(&status); err != nil || status != "canceled" {
		t.Fatal("revoked token delivery", status, err)
	}
}

func TestNotificationPublicationOrdersCommittedSourceIDs(t *testing.T) {
	ctx, s, a, _ := notificationFixture(t)
	if _, err := s.AgentPresenceTransitions(ctx, time.Now(), 45*time.Second); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE agents SET last_seen=now()-interval '2 minutes' WHERE id=$1`, a.ID); err != nil {
		t.Fatal(err)
	}
	first, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Rollback(ctx)
	if _, err = first.Exec(ctx, `SELECT pg_advisory_xact_lock(91823411)`); err != nil {
		t.Fatal(err)
	}
	e := notify.Event{Type: notify.TypeAgentOffline, Time: time.Now().UTC(), AgentID: a.ID, Agent: a.Name}
	raw, _ := json.Marshal(e)
	if _, err = first.Exec(ctx, `INSERT INTO notification_events(source_key,owner_id,event) VALUES('delayed-first','',$1)`, raw); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := s.AgentPresenceTransitions(ctx, time.Now(), 45*time.Second); done <- err }()
	select {
	case err := <-done:
		t.Fatalf("later publisher committed before first: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	// A subscriber scanning while the first publication is open must not skip it.
	forceNotificationScan(t, ctx, s)
	if err = first.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("publisher did not resume")
	}
	forceNotificationScan(t, ctx, s)
	rows, err := s.NotificationDeliveries(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatalf("source cursor lost a committed event: %+v %v", rows, err)
	}
}

func TestNotificationTestSendHonorsQueueCapacity(t *testing.T) {
	ctx, s, _, c := notificationFixture(t)
	if _, err := s.pool.Exec(ctx, `INSERT INTO notification_deliveries(owner_id,rule_id,channel_id,dedupe,event) SELECT '','offline','hook',n::text,'{}'::jsonb FROM generate_series(1,1000) n`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.QueueNotificationTest(ctx, "hook", c.Revision); !errors.Is(err, ErrConflict) {
		t.Fatalf("unbounded test queue: %v", err)
	}
	if err := s.CleanNotificationRecords(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestNotificationChannelBackoffIsolatedAndResumable(t *testing.T) {
	ctx, s, _, c := notificationFixture(t)
	var limited, other atomic.Int64
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/limited" && limited.Add(1) == 1 {
			w.Header().Set("Retry-After", "120")
			w.WriteHeader(429)
			return
		}
		if r.URL.Path == "/other" {
			other.Add(1)
		}
		w.WriteHeader(204)
	}))
	defer endpoint.Close()
	t.Setenv("QCH_NOTIFICATION_ALLOWED_CIDRS", "127.0.0.0/8")
	c.Channels[0].Secrets["url"] = endpoint.URL + "/limited"
	c.Channels = append(c.Channels, notify.Channel{ID: "other", Name: "other", Type: "webhook", Enabled: true, Secrets: map[string]string{"url": endpoint.URL + "/other"}})
	var err error
	c, err = s.SaveNotificationConfiguration(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	for _, channel := range []string{"hook", "hook", "other"} {
		if _, err = s.QueueNotificationTest(ctx, channel, c.Revision); err != nil {
			t.Fatal(err)
		}
	}
	sender := notify.NewSender()
	if ok, err := s.DeliverNotification(ctx, sender, ""); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err = s.pool.Exec(ctx, `UPDATE notification_deliveries SET updated_at=now()-interval '1 minute' WHERE attempts>0`); err != nil {
		t.Fatal(err)
	}
	// The subsequent message on this channel waits for Retry-After; another channel proceeds.
	if ok, err := s.DeliverNotification(ctx, sender, ""); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if ok, err := s.DeliverNotification(ctx, sender, ""); err != nil || ok {
		t.Fatal("backoff bypassed", ok, err)
	}
	if limited.Load() != 1 || other.Load() != 1 {
		t.Fatal("channels not isolated", limited.Load(), other.Load())
	}
	rows, err := s.NotificationDeliveries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.ChannelID == "hook" && r.Attempts == 1 && time.Until(r.NextAt) < 100*time.Second {
			t.Fatal("lost retry timing", r.NextAt)
		}
	}
	if _, err = s.pool.Exec(ctx, `UPDATE notification_deliveries SET next_at=now()-interval '1 second',updated_at=now()-interval '1 minute' WHERE status='pending' AND attempts>0`); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.DeliverNotification(ctx, sender, ""); err != nil || !ok {
		t.Fatal("retry did not resume", ok, err)
	}
	if limited.Load() != 2 {
		t.Fatal("retry not sent", limited.Load())
	}
}

func TestNotificationQueueCapacityCountsOnlyNewEnabledTargets(t *testing.T) {
	ctx, s, a, c := notificationFixture(t)
	c.Channels = append(c.Channels, notify.Channel{ID: "disabled", Name: "disabled", Type: "webhook", Enabled: false, Secrets: map[string]string{"url": "https://example.com"}})
	c.Rules[0].Channels = append(c.Rules[0].Channels, "disabled")
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `INSERT INTO notification_deliveries(owner_id,rule_id,channel_id,dedupe,event) SELECT '','offline','hook',n::text,'{}'::jsonb FROM generate_series(1,999) n`); err != nil {
		t.Fatal(err)
	}
	event := notify.Event{Type: notify.TypeAgentOffline, Time: time.Now().UTC(), AgentID: a.ID}
	if err = s.queueNotification(ctx, tx, "", c, c.Rules[0], event, "source:fixture", ""); err != nil {
		t.Fatal("disabled target consumed capacity", err)
	}
	overlap := c.Rules[0]
	overlap.ID = "overlap"
	if err = s.queueNotification(ctx, tx, "", c, overlap, event, "source:fixture", ""); err != nil {
		t.Fatal("dedupe consumed capacity", err)
	}
	if err = s.queueNotification(ctx, tx, "", c, overlap, event, "source:new", ""); err == nil {
		t.Fatal("new delivery exceeded capacity")
	}
}

func TestNotificationRemovingOneTargetRetainsOtherQueuedTargets(t *testing.T) {
	ctx, s, a, c := notificationFixture(t)
	c.Channels = append(c.Channels, notify.Channel{ID: "second", Name: "second", Type: "webhook", Enabled: true, Secrets: map[string]string{"url": "https://example.com/second"}})
	c.Rules[0].Channels = append(c.Rules[0].Channels, "second")
	var err error
	c, err = s.SaveNotificationConfiguration(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err = s.queueNotification(ctx, tx, "", c, c.Rules[0], notify.Event{Type: notify.TypeAgentOffline, Time: time.Now().UTC(), AgentID: a.ID}, "source:two-targets", ""); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	c.Channels = c.Channels[1:]
	c.Rules[0].Channels = []string{"second"}
	if _, err = s.SaveNotificationConfiguration(ctx, c); err != nil {
		t.Fatal(err)
	}
	rows, err := s.NotificationDeliveries(ctx)
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	for _, row := range rows {
		if row.ChannelID == "second" && row.Status != "pending" {
			t.Fatal("unaffected target lost queued message", row)
		}
		if row.ChannelID == "hook" && row.Status != "canceled" {
			t.Fatal("revoked target retained queued message", row)
		}
	}
}

func TestFailureWithoutConfigVersionAdvancesNotificationScan(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	agent, _ := enrollTaskTestAgent(t, ctx, db)
	task, err := db.CreateTask(ctx, core.TaskRequest{AgentID: agent.ID, Engine: core.EngineMihomo, Action: core.ActionStatus})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := db.ClaimTask(ctx, agent.ID)
	if err != nil || lease == nil {
		t.Fatalf("claim: %v %v", lease, err)
	}
	if err := db.CompleteTask(ctx, agent.ID, task.ID, core.TaskResultRequest{LeaseID: lease.LeaseID, Error: "service unavailable"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := db.ScanNotifications(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var events int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM notification_events WHERE event->>'task_id'=$1`, task.ID).Scan(&events); err != nil || events != 1 {
		t.Fatalf("published events = %d, %v", events, err)
	}
}

func TestNotificationUpdateKeepsNewLeaseResult(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	got, err := db.RefreshNotificationUpdate(ctx, true, func(ctx context.Context) (string, time.Time, error) {
		if _, err := db.pool.Exec(ctx, "UPDATE notification_update_cache SET lease_until=now()-interval '1 second' WHERE id=1"); err != nil {
			t.Fatal(err)
		}
		newer, err := db.RefreshNotificationUpdate(ctx, true, func(context.Context) (string, time.Time, error) { return "new", time.Now(), nil })
		if err != nil || newer.Version != "new" {
			t.Fatalf("new lease: %+v %v", newer, err)
		}
		return "old", time.Now(), nil
	})
	if err != nil || got.Version != "new" {
		t.Fatalf("late response changed cache: %+v %v", got, err)
	}
}

func TestFailedNotificationPreparationDoesNotStarveQueue(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	if _, err := db.pool.Exec(ctx, `INSERT INTO notification_deliveries(owner_id,rule_id,channel_id,dedupe,event)
		VALUES ('','bad','first','1','[]'),('','removed','second','2','{}')`); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 5; attempt++ {
		if sent, err := db.DeliverNotification(ctx, nil, ""); err != nil || !sent {
			t.Fatalf("prepare %d: %t %v", attempt, sent, err)
		}
		var status string
		var deferred bool
		var failures, attempts int
		if err := db.pool.QueryRow(ctx, `SELECT status, next_at>now(), preparation_failures,attempts FROM notification_deliveries WHERE rule_id='bad'`).Scan(&status, &deferred, &failures, &attempts); err != nil || !deferred || failures != attempt || attempts != 0 || (attempt == 5) != (status == "failed") {
			t.Fatalf("%d: %s %t %d %d %v", attempt, status, deferred, failures, attempts, err)
		}
		if attempt == 1 {
			if handled, err := db.DeliverNotification(ctx, nil, ""); err != nil || !handled {
				t.Fatalf("other channel blocked: %v", err)
			}
		}
		if _, err := db.pool.Exec(ctx, `UPDATE notification_deliveries SET next_at=now() WHERE rule_id='bad'`); err != nil {
			t.Fatal(err)
		}
	}
	if handled, err := db.DeliverNotification(ctx, nil, ""); err != nil || handled {
		t.Fatalf("exhausted preparation retried: %v", err)
	}
}
