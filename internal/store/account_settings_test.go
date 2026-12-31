package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestAccountRuntimePoliciesAndRetentionAreIndependent(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	aliceUser, alice := sharedTestUser(t, db, ctx, "retention-alice")
	bobUser, bob := sharedTestUser(t, db, ctx, "retention-bob")
	first, second := sharedTestAgent(t, db, alice), sharedTestAgent(t, db, bob)
	short, long := core.DefaultPanelSettings(), core.DefaultPanelSettings()
	short.TaskRetentionDays, short.AuditRetentionDays, short.MetricRetentionDays, short.CoreLogRetentionDays = 30, 30, 7, 1
	short.AgentOfflineThresholdSeconds, short.TaskStaleTimeoutSeconds, short.TaskMaxAttempts = 45, 60, 1
	short.CoreLogMinimumLevel, short.WebhookURL = "error", "https://alice.example/hook"
	long.TaskRetentionDays, long.AuditRetentionDays, long.MetricRetentionDays, long.CoreLogRetentionDays = 0, 0, 30, 7
	long.AgentOfflineThresholdSeconds, long.TaskStaleTimeoutSeconds = 180, 600
	long.CoreLogMinimumLevel, long.WebhookURL = "info", "https://bob.example/hook"
	for _, item := range []struct {
		scope context.Context
		value core.PanelSettings
	}{{alice, short}, {bob, long}} {
		if _, err := db.SavePanelSettings(item.scope, item.value); err != nil {
			t.Fatal(err)
		}
	}
	sharedTestAllocation(t, db, ctx, bobUser.ID, first.ID, 1000, 22001)
	if _, err := db.AgentPanelSettings(bob, first.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("recipient read the host owner's runtime secrets: %v", err)
	}
	for _, item := range []struct {
		agent core.Agent
		scope context.Context
		owner string
	}{{first, alice, aliceUser.ID}, {second, bob, bobUser.ID}} {
		settings, err := db.AgentPanelSettings(ctx, item.agent.ID)
		if err != nil || settings.WebhookURL != map[string]string{aliceUser.ID: short.WebhookURL, bobUser.ID: long.WebhookURL}[item.owner] {
			t.Fatalf("agent background settings lost ownership: %+v %v", settings, err)
		}
		batchID, _ := core.NewID("log")
		if err := db.StoreCoreLogs(ctx, item.agent.ID, core.CoreLogBatch{ID: batchID, Entries: []core.CoreLogEntry{
			{Engine: core.EngineMihomo, Level: "info", Message: "information"},
			{Engine: core.EngineMihomo, Level: "error", Message: "error"},
		}}); err != nil {
			t.Fatal(err)
		}
		logs, err := db.ListCoreLogs(item.scope, CoreLogQuery{})
		want := 1
		if item.owner == bobUser.ID {
			want = 2
		}
		if err != nil || len(logs) != want {
			t.Fatalf("log ingestion ignored the owner's policy: %+v %v", logs, err)
		}
		if err := db.RecordAudit(item.scope, core.AuditLogEntry{Action: "old-entry", ActedAt: time.Now().Add(-40 * 24 * time.Hour)}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO metric_samples(agent_id,sampled_at,cpu_percent,memory_percent,rx_rate_bps,tx_rate_bps)
			VALUES($1,now()-interval '10 days',1,1,1,1)`, item.agent.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO tasks(id,agent_id,engine,action,status,owner_id,created_at,finished_at)
			VALUES($1,$2,'mihomo','status','succeeded',$3,now()-interval '40 days',now()-interval '40 days')`,
			"old-"+item.owner, item.agent.ID, item.owner); err != nil {
			t.Fatal(err)
		}
		task, err := db.CreateTask(item.scope, core.TaskRequest{AgentID: item.agent.ID, Engine: core.EngineMihomo, Action: core.ActionStatus})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ClaimTask(ctx, item.agent.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `UPDATE tasks SET started_at=now()-interval '2 minutes' WHERE id=$1`, task.ID); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC()
	if err := db.EnsureCoreLogPartitions(ctx, now.Add(-4*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `WITH moved AS (
		UPDATE core_log_batches SET received_at=$1 RETURNING id,received_at
	) UPDATE core_logs l SET received_at=m.received_at,logged_at=m.received_at FROM moved m WHERE l.batch_id=m.id`, now.Add(-4*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	fullyExpired := now.Add(-9 * 24 * time.Hour)
	if err := db.ensureCoreLogPartitionsFrom(ctx, fullyExpired.Truncate(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `WITH expired AS (
		INSERT INTO core_log_batches(id,agent_id,received_at) SELECT 'expired',agent_id,$1 FROM core_logs LIMIT 1 RETURNING *
	) INSERT INTO core_logs(batch_id,entry_index,agent_id,engine,level,message,logged_at,received_at)
		SELECT id,0,agent_id,'mihomo','info','expired',received_at,received_at FROM expired`, fullyExpired); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `
		CREATE FUNCTION reject_expired_log_row_delete() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN RAISE EXCEPTION 'expected a partition drop, not a row delete'; END
		$$;
		CREATE TRIGGER reject_expired_log_row_delete BEFORE DELETE ON `+coreLogPartitionName(fullyExpired)+`
			FOR EACH ROW EXECUTE FUNCTION reject_expired_log_row_delete()`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE agents SET last_seen=$1,presence_notification_state='online'`, now.Add(-70*time.Second)); err != nil {
		t.Fatal(err)
	}
	transitions, err := db.AgentPresenceTransitions(ctx, now, 90*time.Second)
	if err != nil || len(transitions) != 1 || transitions[0].Agent.ID != first.ID || transitions[0].Online {
		t.Fatalf("presence ignored the owner's threshold: %+v %v", transitions, err)
	}
	if err := db.MaintainAccountData(ctx, now, true); err != nil {
		t.Fatal(err)
	}
	var partitionDropped bool
	if err := db.pool.QueryRow(ctx, `SELECT to_regclass($1) IS NULL`, coreLogPartitionName(fullyExpired)).
		Scan(&partitionDropped); err != nil || !partitionDropped {
		t.Fatalf("fully expired partition was not dropped: %t, %v", partitionDropped, err)
	}
	for _, item := range []struct {
		scope context.Context
		agent core.Agent
		want  int
	}{{alice, first, 0}, {bob, second, 1}} {
		logs, err := db.ListCoreLogs(item.scope, CoreLogQuery{})
		if err != nil || (len(logs) > 0) != (item.want > 0) {
			t.Fatalf("log pruning crossed account policy: %+v %v", logs, err)
		}
		audit, err := db.ListAuditLogs(item.scope, 100)
		if err != nil || len(audit) != item.want {
			t.Fatalf("audit pruning crossed account policy: %+v %v", audit, err)
		}
		metrics, err := db.MetricSamples(item.scope, item.agent.ID, now.Add(-20*24*time.Hour), 10)
		if err != nil || len(metrics) != item.want {
			t.Fatalf("metric pruning crossed account policy: %+v %v", metrics, err)
		}
		var oldCount int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE id=$1`, "old-"+item.agent.OwnerID).Scan(&oldCount); err != nil || oldCount != item.want {
			t.Fatalf("task pruning crossed account policy: %d %v", oldCount, err)
		}
		var status string
		if err := db.pool.QueryRow(ctx, `SELECT status FROM tasks WHERE agent_id=$1 AND id<>$2`, item.agent.ID, "old-"+item.agent.OwnerID).Scan(&status); err != nil {
			t.Fatal(err)
		}
		if (item.want == 0 && status != "failed") || (item.want == 1 && status != "running") {
			t.Fatalf("stale task policy crossed accounts: %s", status)
		}
	}
}

func TestSubStoreCanonicalBackendsAndIndependentLocks(t *testing.T) {
	for _, aliases := range [][]string{
		{"https://substore.example/secret", "https://SUBSTORE.example:443/secret/", "https://substore.example.:0443/secret"},
		{"http://[::1]/secret", "http://[0:0:0:0:0:0:0:1]:80/secret/"},
		{"https://xn--bcher-kva.example/secret", "https://bücher.example/secret"},
	} {
		for _, alias := range aliases {
			if subStoreBackendKey(alias) != subStoreBackendKey(aliases[0]) {
				t.Fatalf("same backend has two lock identities: %s", alias)
			}
		}
	}
	db, ctx, _ := isolatedConfigScopeStore(t)
	_, alice := sharedTestUser(t, db, ctx, "backend-alice")
	_, bob := sharedTestUser(t, db, ctx, "backend-bob")
	if _, err := db.SaveSubStoreSyncSettings(alice, "https://substore.example/alice"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveSubStoreSyncSettings(bob, "https://substore.example/bob"); err != nil {
		t.Fatal(err)
	}
	_, release, err := db.TryLockSubStoreOperation(alice)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	_, otherRelease, err := db.TryLockSubStoreOperation(bob)
	if err != nil {
		t.Fatalf("independent backends blocked each other: %v", err)
	}
	otherRelease()
	if _, err := db.SaveSubStoreSyncSettings(bob, "https://SUBSTORE.example:443/alice/"); err != nil {
		t.Fatal(err)
	}
	if _, unlock, err := db.TryLockSubStoreOperation(bob); !errors.Is(err, ErrConflict) {
		if unlock != nil {
			unlock()
		}
		t.Fatalf("default-port alias bypassed shared backend lock: %v", err)
	}
	var ciphertext string
	if err := db.pool.QueryRow(ctx, `SELECT endpoint_ciphertext FROM user_substore_settings WHERE owner_id=$1`, scopeForConfig(alice).OwnerID).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ciphertext, "substore.example") {
		t.Fatal("personal Sub-Store credentials were stored in plaintext")
	}
}

func TestRetentionBatchesRecheckPolicyAndResume(t *testing.T) {
	db, ctx, url := isolatedConfigScopeStore(t)
	user, alice := sharedTestUser(t, db, ctx, "prune-resume")
	settings := core.DefaultPanelSettings()
	settings.TaskRetentionDays = 7
	saved, err := db.SavePanelSettings(alice, settings)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	agent := sharedTestAgent(t, db, alice)
	if _, err := db.pool.Exec(ctx, `INSERT INTO tasks(id,agent_id,engine,action,status,owner_id,created_at,finished_at)
		SELECT 'old-'||i,$1,'mihomo','status','succeeded',$2,$3::timestamptz,$3::timestamptz FROM generate_series(1,$4::int) i
		UNION ALL SELECT 'deploy-'||i,$1,'mihomo','deploy','succeeded',$2,$3::timestamptz,$3::timestamptz FROM generate_series(1,2) i`, agent.ID, user.ID, now.AddDate(0, 0, -30), 2*retentionBatchSize); err != nil {
		t.Fatal(err)
	}
	count := func(want int) {
		t.Helper()
		var n int
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE owner_id=$1`, user.ID).Scan(&n); err != nil || n != want {
			t.Fatalf("remaining tasks=%d want=%d: %v", n, want, err)
		}
	}
	plan, err := db.accountRetentionPlan(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := db.pruneAccountBatch(ctx, plan, pruneTasksBatch); err != nil || n != retentionBatchSize {
		t.Fatalf("first batch=%d %v", n, err)
	}
	remaining := retentionBatchSize + 2
	count(remaining)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := db.pruneAccountBatch(canceled, plan, pruneTasksBatch); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled batch: %v", err)
	}
	// A revision committed after selection but before the final fence must
	// roll back only this uncommitted batch.
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if n, err := pruneRetentionBatch(ctx, tx, pruneTasksSQL, plan.policies, plan.maxTasksCutoff); err != nil || n != retentionBatchSize {
		t.Fatalf("second batch=%d %v", n, err)
	}
	saved.TaskRetentionDays = 0
	saved, err = db.SavePanelSettingsRevision(alice, saved, saved.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.commit(ctx, tx); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale policy commit: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	count(remaining)
	reopened, err := OpenWithConfigKey(ctx, url, true, testEncryptionKey("config-scope"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.PruneAccountData(ctx, now); err != nil {
		t.Fatal(err)
	}
	count(remaining)
	saved.TaskRetentionDays = 7
	if _, err := db.SavePanelSettingsRevision(alice, saved, saved.Revision); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := reopened.PruneAccountData(ctx, now); err != nil {
			t.Fatal(err)
		}
		count(1)
		var id string
		if err := db.pool.QueryRow(ctx, `SELECT id FROM tasks WHERE owner_id=$1`, user.ID).Scan(&id); err != nil || id != "deploy-2" {
			t.Fatalf("latest deployment=%s %v", id, err)
		}
	}
}

func TestPruneToolsCleansAPIKeyWorkAndRetriesSettingConflict(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	user, owner := sharedTestUser(t, db, ctx, "retention-api-key")
	agent1 := sharedTestAgent(t, db, owner)
	agent2 := sharedTestAgent(t, db, owner)
	settings := core.DefaultPanelSettings()
	settings.ToolRecordRetentionDays = 7
	settings.TaskRetentionDays = 7
	if _, err := db.SavePanelSettings(owner, settings); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	oldTime := now.Add(-15 * 24 * time.Hour)

	// Create an API key row so api_key_work FK is satisfied.
	keyID := "key_retention_test"
	if _, err := db.pool.Exec(ctx, `INSERT INTO admin_api_keys(id,name,prefix,digest,creator_type,creator_id,owner_id,permissions)
		VALUES($1,'retention-key','qch_ret_',decode(repeat('ab',32),'hex'),'user',$2,$2,'["tasks.execute"]'::jsonb)`,
		keyID, user.ID); err != nil {
		t.Fatal(err)
	}
	// Linked manual diagnostic whose task still exists: must become receipt and keep api_key_work.
	if _, err := db.pool.Exec(ctx, `INSERT INTO tasks(id,agent_id,engine,action,status,attempt,owner_id,created_at,finished_at)
		VALUES('ndg_linked',NULL,'','network-diagnostic','succeeded',1,$1,$2,$2)`, user.ID, now); err != nil {
		t.Fatal(err)
	}
	doc := `{"topology_probe":false,"request":{"target_mode":"","node1":{"instance_id":""},"node2":{"instance_id":""},"nodes":[]}}`
	if _, err := db.pool.Exec(ctx, `INSERT INTO network_diagnostic_sessions(id,owner_id,owner_admin,request_id,node1,node2,document,state,deadline,created_at)
		VALUES('ndg_linked',$1,false,'req-linked',$2,$3,$4::jsonb,'succeeded',$5,$5),
		      ('ndg_orphan',$1,false,'req-orphan',$2,$3,$4::jsonb,'succeeded',$5,$5)`,
		user.ID, agent1.ID, agent2.ID, doc, oldTime); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO api_key_work(kind,work_id,api_key_id,permissions)
		VALUES('network-diagnostic','ndg_linked',$1,'["tasks.execute"]'::jsonb),
		      ('network-diagnostic','ndg_orphan',$1,'["tasks.execute"]'::jsonb)`, keyID); err != nil {
		t.Fatal(err)
	}
	// Also insert an expired standalone dashboard probe sample (global cleanup).
	if _, err := db.pool.Exec(ctx, `INSERT INTO dashboard_probe_pairs(id,owner_id,name,group_name,node1_agent_id,node1_address,node2_agent_id,node2_address,parameters)
		VALUES('pair_ret',$1,'p','g-ret',$2,'1.1.1.1',$3,'8.8.8.8','{}'::jsonb)`, user.ID, agent1.ID, agent2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO dashboard_probe_samples(id,pair_id,session_id,state,sampled_at)
		VALUES('dps_old','pair_ret','ndg_probe_old','succeeded',$1)`, oldTime); err != nil {
		t.Fatal(err)
	}
	// Insert >1 batch of expired tasks so a concurrent settings update can conflict between batches.
	if _, err := db.pool.Exec(ctx, `INSERT INTO tasks(id,agent_id,engine,action,status,owner_id,created_at,finished_at)
		SELECT 'ret-task-'||i,$1,'mihomo','status','succeeded',$2,$3,$3 FROM generate_series(1,$4) i`,
		agent1.ID, user.ID, oldTime, retentionBatchSize+10); err != nil {
		t.Fatal(err)
	}
	// Deterministically bump user_panel_settings.revision once via a non-transactional
	// sequence on the first delete attempt, verifying PruneAccountData retries on
	// ErrConflict, rebuilds its plan, and succeeds cleanly on attempt 2.
	if _, err := db.pool.Exec(ctx, `
		CREATE SEQUENCE retry_once_seq;
		CREATE FUNCTION bump_settings_rev_once() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			IF nextval('retry_once_seq') = 1 THEN
				UPDATE user_panel_settings SET revision = revision + 1 WHERE owner_id = OLD.owner_id;
			END IF;
			RETURN OLD;
		END $$;
		CREATE TRIGGER bump_settings_rev_once AFTER DELETE ON tasks
		FOR EACH ROW WHEN (OLD.id = 'ret-task-1') EXECUTE FUNCTION bump_settings_rev_once()`); err != nil {
		t.Fatal(err)
	}
	if err := db.PruneAccountData(ctx, now); err != nil {
		t.Fatalf("expected PruneAccountData to recover from single ErrConflict, got %v", err)
	}
	var seqVal int64
	if err := db.pool.QueryRow(ctx, `SELECT last_value FROM retry_once_seq`).Scan(&seqVal); err != nil || seqVal < 2 {
		t.Fatalf("expected retry trigger to fire at least twice, last_value=%d err=%v", seqVal, err)
	}
	var orphanSess, orphanKey, linkedKey, oldSample, oldTasks int
	if err := db.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM network_diagnostic_sessions WHERE id='ndg_orphan'),
		(SELECT count(*) FROM api_key_work WHERE kind='network-diagnostic' AND work_id='ndg_orphan'),
		(SELECT count(*) FROM api_key_work WHERE kind='network-diagnostic' AND work_id='ndg_linked'),
		(SELECT count(*) FROM dashboard_probe_samples WHERE id='dps_old'),
		(SELECT count(*) FROM tasks WHERE id LIKE 'ret-task-%')`).Scan(&orphanSess, &orphanKey, &linkedKey, &oldSample, &oldTasks); err != nil {
		t.Fatal(err)
	}
	if orphanSess != 0 || orphanKey != 0 || linkedKey != 1 || oldSample != 0 || oldTasks != 0 {
		t.Fatalf("unexpected post-prune counts: orphanSess=%d orphanKey=%d linkedKey=%d oldSample=%d oldTasks=%d",
			orphanSess, orphanKey, linkedKey, oldSample, oldTasks)
	}
	// Verify exhausted ErrConflict in plan.commit still runs independent global cleanups.
	if _, err := db.pool.Exec(ctx, `INSERT INTO dashboard_probe_samples(id,pair_id,session_id,state,sampled_at)
		VALUES('dps_old_2','pair_ret','ndg_probe_old_2','succeeded',$1)`, oldTime); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO tasks(id,agent_id,engine,action,status,owner_id,created_at,finished_at)
		VALUES('ret-conflict-task',$1,'mihomo','status','succeeded',$2,$3,$3)`, agent1.ID, user.ID, oldTime); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `
		CREATE FUNCTION bump_settings_rev_on_task_del() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			UPDATE user_panel_settings SET revision = revision + 1 WHERE owner_id = OLD.owner_id;
			RETURN OLD;
		END $$;
		CREATE TRIGGER bump_settings_rev_on_task_del AFTER DELETE ON tasks
		FOR EACH ROW WHEN (OLD.id = 'ret-conflict-task') EXECUTE FUNCTION bump_settings_rev_on_task_del()`); err != nil {
		t.Fatal(err)
	}
	pruneErr := db.PruneAccountData(ctx, now)
	if !errors.Is(pruneErr, ErrConflict) {
		t.Fatalf("expected ErrConflict after exhausted retries, got %v", pruneErr)
	}
	var sample2, conflictTask int
	if err := db.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM dashboard_probe_samples WHERE id='dps_old_2'),
		(SELECT count(*) FROM tasks WHERE id='ret-conflict-task')`).Scan(&sample2, &conflictTask); err != nil {
		t.Fatal(err)
	}
	if sample2 != 0 || conflictTask != 1 {
		t.Fatalf("expected global cleanup to run despite exhausted ErrConflict: sample2=%d conflictTask=%d", sample2, conflictTask)
	}
}
