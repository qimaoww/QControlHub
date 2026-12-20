package store

import (
	"errors"
	"strings"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/certificates"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestTaskBatchReceiptRestartAndRetention(t *testing.T) {
	db, ctx, url := isolatedConfigScopeStore(t)
	first, _ := enrollTaskTestAgent(t, ctx, db)
	second, _ := enrollTaskTestAgent(t, ctx, db)
	owner := WithConfigScope(ctx, "token_batch_owner", true)
	id := strings.Repeat("a", 32)
	input := core.TaskRequest{AgentID: first.ID, Action: core.ActionUpgradeAgent}
	type outcome struct {
		task core.Task
		err  error
	}
	results := make(chan outcome, 8)
	for range cap(results) {
		go func() {
			task, err := db.CreateBatchTask(owner, input, BatchTaskOptions{ID: id, CanReadTasks: true})
			results <- outcome{task, err}
		}()
	}
	var taskID string
	created := 0
	for range cap(results) {
		result := <-results
		if result.err != nil || result.task.ID == "" || (taskID != "" && result.task.ID != taskID) {
			t.Fatalf("concurrent submission: id=%q previous=%q err=%v", result.task.ID, taskID, result.err)
		}
		taskID = result.task.ID
		if !result.task.Reused {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("created %d tasks", created)
	}
	if _, err := db.CreateBatchTask(owner, input, BatchTaskOptions{ID: id}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("execution-only replay: %v", err)
	}
	changed := input
	changed.Action = core.ActionRestart
	changed.Engine = core.EngineMihomo
	main := ""
	changed.ExpectedInstanceID = &main
	if _, err := db.CreateBatchTask(owner, changed, BatchTaskOptions{ID: id, CanReadTasks: true}); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflict: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE agents SET version='fixture' WHERE id=$1`, second.ID); err != nil {
		t.Fatal(err)
	}
	skip := core.TaskRequest{AgentID: second.ID, Action: core.ActionUpgradeAgent, SkipUpgradeVersion: "fixture"}
	if _, err := db.CreateBatchTask(owner, skip, BatchTaskOptions{ID: id, SkipIfCurrent: true, CanReadTasks: true}); !errors.Is(err, ErrAgentAlreadyCurrent) {
		t.Fatalf("initial skip: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE tasks SET status='failed',finished_at=now() WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenWithConfigKey(ctx, url, true, testEncryptionKey("config-scope"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	skip.SkipUpgradeVersion = "newer"
	if _, err = reopened.CreateBatchTask(owner, skip, BatchTaskOptions{ID: id, SkipIfCurrent: true, CanReadTasks: true}); !errors.Is(err, ErrAgentAlreadyCurrent) {
		t.Fatalf("replayed skip: %v", err)
	}
	if prior, err := reopened.CreateBatchTask(owner, input, BatchTaskOptions{ID: id, CanReadTasks: true}); err != nil || prior.Status != core.TaskFailed || prior.ID != taskID || !prior.Reused {
		t.Fatalf("terminal replay: %v %s", err, prior.ID)
	}
	if items, err := reopened.TaskBatch(owner, "latest-node", "", false); err != nil || len(items) != 2 {
		t.Fatalf("restored %v: %v", items, err)
	}
	if items, err := reopened.TaskBatch(WithConfigScope(ctx, "token_other_admin", true), id, "", true); err != nil || len(items) != 0 {
		t.Fatalf("another workspace read %v: %v", items, err)
	}
	// Even if an ID is reused for another task, the old result stays unknown.
	if _, err := db.pool.Exec(ctx, `UPDATE tasks SET created_at=created_at+interval '1 second' WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	if items, err := reopened.TaskBatch(owner, id, first.ID, false); err != nil || len(items) != 1 || items[0].Status != "unknown" {
		t.Fatalf("later task inherited a receipt: %v %v", items, err)
	}
	if _, err := reopened.CreateBatchTask(owner, input, BatchTaskOptions{ID: id, CanReadTasks: true}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reused task identity: %v", err)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM tasks WHERE id=$1`, taskID); err != nil {
		t.Fatal(err)
	}
	if items, err := reopened.TaskBatch(owner, id, first.ID, false); err != nil || len(items) != 1 || items[0].Status != "unknown" || items[0].TaskID != taskID {
		t.Fatalf("lost receipt after retention: %v %v", items, err)
	}
	if _, err := reopened.CreateBatchTask(owner, input, BatchTaskOptions{ID: id, CanReadTasks: true}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired task replay: %v", err)
	}
}

func TestCertificateOperationOriginalOrderAcrossRenewal(t *testing.T) {
	db, ctx, url := isolatedConfigScopeStore(t)
	owner := WithConfigScope(ctx, "token_order_owner", false)
	account, err := db.CreateCertificateAccount(owner, core.CertificateAccount{Name: "unused CA", Kind: "acme", CA: "letsencrypt-staging"}, certificates.ACMEAccount{})
	if err != nil {
		t.Fatal(err)
	}
	input := CertificateSubmission{Certificate: core.Certificate{Name: "fixture", Source: "acme", Domains: []string{"orders.example.test"}, KeyType: "ecdsa256", Method: "dns-manual", AccountID: account.ID}}
	createID, renewID := strings.Repeat("a", 32), strings.Repeat("b", 32)
	type outcome struct {
		receipt CertificateOperation
		err     error
	}
	results := make(chan outcome, 4)
	for range cap(results) {
		go func() {
			_, receipt, err := db.SubmitCertificate(owner, createID, input)
			results <- outcome{receipt, err}
		}()
	}
	var first CertificateOperation
	created := 0
	for range cap(results) {
		result := <-results
		if result.err != nil || result.receipt.OrderID == "" || (first.OrderID != "" && result.receipt.OrderID != first.OrderID) {
			t.Fatalf("concurrent create: %v %v", result.receipt, result.err)
		}
		first = result.receipt
		if !first.Reused {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("created %d orders", created)
	}
	complete := func(order string) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `UPDATE certificate_orders SET status='failed',stage='failed' WHERE id=$1`, order); err != nil {
			t.Fatal(err)
		}
	}
	complete(first.OrderID)
	renew := CertificateSubmission{RenewID: first.CertificateID}
	_, second, err := db.SubmitCertificate(owner, renewID, renew)
	if err != nil || second.OrderID == first.OrderID || second.Status != "queued" {
		t.Fatalf("renewal: %v %v", second, err)
	}
	reopened, err := OpenWithConfigKey(ctx, url, true, testEncryptionKey("config-scope"))
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if prior, err := reopened.CertificateOperation(owner, createID); err != nil || prior.Status != "failed" || prior.OrderID != first.OrderID {
		t.Fatalf("original order: %v %v", prior, err)
	}
	complete(second.OrderID)
	if _, prior, err := reopened.SubmitCertificate(owner, renewID, renew); err != nil || !prior.Reused || prior.OrderID != second.OrderID || prior.Status != "failed" {
		t.Fatalf("terminal replay: %v %v", prior, err)
	}
	if orders, err := db.CertificateOrders(owner, first.CertificateID); err != nil || len(orders) != 2 {
		t.Fatalf("order count=%d: %v", len(orders), err)
	}
	if _, _, err := db.SubmitCertificate(owner, createID, renew); !errors.Is(err, ErrConflict) {
		t.Fatalf("create vs renewal conflict: %v", err)
	}
	if err := db.DeleteCertificate(owner, first.CertificateID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := db.SubmitCertificate(owner, createID, input); !errors.Is(err, ErrNotFound) {
		t.Fatalf("deleted certificate replay: %v", err)
	}
}

func TestSubmissionReceiptsUpgradeFrom118(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	checkLatestNodeIndex := func() {
		t.Helper()
		var definition string
		if err := db.pool.QueryRow(ctx, `SELECT pg_get_indexdef(indexrelid) FROM pg_index
			WHERE indexrelid='task_batch_receipts_latest_node_idx'::regclass
			AND indrelid='task_batch_receipts'::regclass AND indisvalid AND indpred IS NOT NULL`).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		for _, part := range []string{"(owner_id, api_key_id, created_at DESC, batch_id DESC)", "action", "upgrade-agent", "install", "start", "stop", "restart"} {
			if !strings.Contains(definition, part) {
				t.Fatalf("latest-node index missing %q: %s", part, definition)
			}
		}
	}
	checkLatestNodeIndex()
	agent, _ := enrollTaskTestAgent(t, ctx, db)
	request := core.TaskRequest{AgentID: agent.ID, Action: core.ActionUpgradeAgent}
	legacy, err := db.CreateTask(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `DROP TABLE task_batch_receipts,certificate_operation_receipts;
	 DELETE FROM qcontrolhub_schema_migrations WHERE version>118;
	 INSERT INTO qcontrolhub_schema_migrations(version) VALUES (118) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	checkLatestNodeIndex()
	if task, err := db.GetTask(ctx, legacy.ID); err != nil || task.ID != legacy.ID {
		t.Fatalf("legacy task: %v", err)
	}
	if items, err := db.TaskBatch(ctx, "latest-node", "", true); err != nil || len(items) != 0 {
		t.Fatalf("unexpected inferred batch: %v %v", items, err)
	}
	id := strings.Repeat("9", 32)
	if task, err := db.CreateBatchTask(ctx, request, BatchTaskOptions{ID: id, CanReadTasks: true}); err != nil || task.ID != legacy.ID || !task.Reused {
		t.Fatalf("pending task not reused: %v %v", task.ID, err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, lookup := range []string{id, "latest-node"} {
		items, err := db.TaskBatch(ctx, lookup, "", true)
		if err != nil || len(items) != 1 || items[0].BatchID != id || items[0].TaskID != legacy.ID {
			t.Fatalf("lost receipt after reopen (%s): %v %v", lookup, items, err)
		}
	}
}

func TestSubmissionReceiptsPurgedWithOwner(t *testing.T) {
	db, ctx, _ := isolatedConfigScopeStore(t)
	owner, session := sharedTestUser(t, db, ctx, "receipt-owner")
	agent, _ := enrollTaskTestAgent(t, ctx, db)
	if _, err := db.pool.Exec(ctx, `UPDATE agents SET owner_id=$2 WHERE id=$1`, agent.ID, owner.ID); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("8", 32)
	request := core.TaskRequest{AgentID: agent.ID, Action: core.ActionUpgradeAgent}
	if _, err := db.CreateBatchTask(session, request, BatchTaskOptions{ID: id}); err != nil {
		t.Fatal(err)
	}
	input := CertificateSubmission{Certificate: core.Certificate{Name: "fixture", Source: "self-signed", Domains: []string{"purge.example.test"}, KeyType: "ecdsa256"}, Days: 30}
	if _, _, err := db.SubmitCertificate(session, id, input); err != nil {
		t.Fatal(err)
	}
	admin := WithUserManagementAuth(WithConfigScope(ctx, "", true), "", 0, true)
	if _, err := db.PurgeUser(admin, owner.ID); err != nil {
		t.Fatal(err)
	}
	var retained bool
	err := db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM task_batch_receipts WHERE owner_id=$1)
		OR EXISTS (SELECT 1 FROM certificate_operation_receipts WHERE owner_id=$1)`, owner.ID).Scan(&retained)
	if err != nil || retained {
		t.Fatalf("purged account retained submission identities: %v %v", retained, err)
	}
}
