package store

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestTaskListScopedStatement(t *testing.T) {
	ctx := WithConfigScope(context.Background(), "tenant", false)
	for _, view := range []string{"", "summary", "status"} {
		statement, args := taskListStatement(ctx, TaskFilter{View: view, Status: core.TaskFailed, AgentID: "target", Limit: 600})
		if !strings.Contains(statement, "ORDER BY created_at DESC, id DESC LIMIT $") || !strings.Contains(statement, "owner_id=$3") ||
			args[0] != "target" || args[1] != "failed" || args[2] != "tenant" || args[len(args)-1] != 500 {
			t.Fatalf("unstable or unscoped task list for %q", view)
		}
	}
}

// Simulate cancellation after the savepoint exists, before a query can run.
type canceledTaskListTx struct {
	pgx.Tx
	cancel     context.CancelFunc
	rolledBack bool
}

func (tx *canceledTaskListTx) Begin(context.Context) (pgx.Tx, error) { return tx, nil }

func (tx *canceledTaskListTx) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	tx.cancel()
	return pgconn.CommandTag{}, ctx.Err()
}

func (tx *canceledTaskListTx) Rollback(ctx context.Context) error {
	tx.rolledBack = ctx.Err() == nil
	return pgx.ErrTxClosed // Cleanup failure must not mask the original error.
}

func TestTaskListCanceledSetup(t *testing.T) {
	ctx, cancel := context.WithCancel(WithConfigScope(context.Background(), "tenant", false))
	defer cancel()
	tx := &canceledTaskListTx{cancel: cancel}
	request := context.WithValue(ctx, requestTransactionKey{}, tx)
	s := &Store{pool: &requestPool{}}
	rows, err := s.QueryTasks(request, TaskFilter{})
	if !errors.Is(err, context.Canceled) || rows != nil || !tx.rolledBack {
		t.Fatalf("canceled setup: rows=%v err=%v rollback with live context=%t", rows, err, tx.rolledBack)
	}
}

func TestTaskListStableSharedWindow(t *testing.T) {
	s := openPerformanceStore(t)
	ctx := context.Background()
	user, scope := sharedTestUser(t, s, ctx, "list-recipient")
	agent := sharedTestAgent(t, s, ctx)
	access := sharedTestAllocation(t, s, ctx, user.ID, agent.ID, 0, 21001)
	_, err := s.pool.Exec(ctx, `INSERT INTO tasks (id,agent_id,owner_id,engine,action,status,created_at,output)
		SELECT 'list-'||n,$1,CASE WHEN n=4 THEN '' ELSE $2 END,'mihomo','status','succeeded',now(),'detail'
		FROM generate_series(1,4) n`, agent.ID, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	filter := TaskFilter{AgentID: agent.ID, Status: core.TaskSucceeded, Limit: 2}
	for _, view := range []string{"", "summary", "status"} {
		filter.View = view
		rows, err := s.QueryTasks(scope, filter)
		if err != nil || len(rows) != 2 || rows[0].ID != "list-3" || rows[1].ID != "list-2" || (rows[0].Output == "detail") != (view == "") {
			t.Fatalf("unstable or unscoped %s list: %v, %v", view, rows, err)
		}
	}
	expired, cancel := context.WithDeadline(scope, time.Now().Add(-time.Second))
	defer cancel()
	if _, err := s.QueryTasks(expired, filter); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline: %v", err)
	}
	if acquired := s.pool.Stat().AcquiredConns(); acquired != 0 {
		t.Fatalf("task list retained %d connections", acquired)
	}
	t.Run("request transaction", func(t *testing.T) {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `SET LOCAL jit = on; UPDATE tasks SET output='uncommitted' WHERE id='list-3'`); err != nil {
			t.Fatal(err)
		}
		request := context.WithValue(scope, requestTransactionKey{}, tx)
		checkJIT := func(reader storeExecutor, want string) {
			t.Helper()
			var got string
			if err := reader.QueryRow(request, "SHOW jit").Scan(&got); err != nil || got != want {
				t.Fatalf("jit=%q, want %q: %v", got, want, err)
			}
		}
		rows, err := s.ListTasks(request, agent.ID, 2)
		if err != nil || len(rows) != 2 || rows[0].ID != "list-3" || rows[0].Output != "uncommitted" {
			t.Fatalf("did not read caller's scoped changes: %v, %v", rows, err)
		}
		checkJIT(tx, "on")
		if err := s.withTaskListReader(WithSystemScope(request), func(reader requestExecutor) error {
			checkJIT(reader, "on")
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		canceled, cancel := context.WithCancel(request)
		defer cancel()
		err = s.withTaskListReader(canceled, func(reader requestExecutor) error {
			checkJIT(reader, "off")
			cancel()
			return canceled.Err()
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation: %v", err)
		}
		checkJIT(tx, "on")
		err = s.withTaskListReader(request, func(reader requestExecutor) error {
			_, err := reader.Exec(request, "SELECT 1/0")
			return err
		})
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "22012" {
			t.Fatalf("query error: %v", err)
		}
		checkJIT(tx, "on")
	})
	if _, err := s.SetUserAgentAccess(ctx, user.ID, core.AgentAccessRequest{Revision: access.Revision, Isolated: true}); err != nil {
		t.Fatal(err)
	}
	if rows, err := s.QueryTasks(scope, filter); err != nil || len(rows) != 0 {
		t.Fatalf("revoked tasks returned: %v, %v", rows, err)
	}
}

type taskListPlan struct {
	Plan struct {
		planNode
		WALBytes int64 `json:"WAL Bytes"`
	}
	Execution float64 `json:"Execution Time"`
	JIT       struct {
		Functions int
		Timing    struct{ Total float64 }
	}
}

func explainTaskStatement(t *testing.T, ctx context.Context, reader storeExecutor, label, statement string, args ...any) taskListPlan {
	t.Helper()
	var raw []byte
	if err := reader.QueryRow(ctx, "EXPLAIN (ANALYZE,BUFFERS,WAL,FORMAT JSON) "+statement, args...).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var result []taskListPlan
	if err := json.Unmarshal(raw, &result); err != nil || len(result) != 1 {
		t.Fatalf("explain: %v", err)
	}
	p := result[0]
	var indexes []string
	walkPlan(p.Plan.planNode, func(node planNode) bool {
		if node.IndexName != "" && (node.RelationName == "tasks" || node.IndexName == "task_list_candidate") {
			indexes = append(indexes, node.IndexName)
		}
		return false
	})
	t.Logf("%s execution=%.3f ms JIT=%.3f ms functions=%d blocks=%.0f WAL=%d bytes indexes=%s", label,
		p.Execution, p.JIT.Timing.Total, p.JIT.Functions, p.Plan.SharedHitBlocks+p.Plan.SharedReadBlocks, p.Plan.WALBytes, strings.Join(indexes, ","))
	return p
}

func measureTaskListRead(t *testing.T, s *Store, ctx context.Context, filter TaskFilter, production bool) []core.Task {
	t.Helper()
	mode := "production"
	list := s.QueryTasks
	if !production {
		// Bypass only the transaction wrapper, never the authorization predicates.
		mode = "default"
		list = func(ctx context.Context, filter TaskFilter) ([]core.Task, error) {
			return readTaskList(ctx, s.pool, filter)
		}
	}
	label := mode + "/" + string(filter.Status) + filter.AgentID
	statement, args := taskListStatement(ctx, filter)
	var plan taskListPlan
	explain := func(reader requestExecutor) error {
		plan = explainTaskStatement(t, ctx, reader, label, statement, args...)
		return nil
	}
	var expected []core.Task
	var execution, jit, wall []float64
	for i := range 4 {
		if !production {
			explain(s.pool)
		} else if err := s.withTaskListReader(ctx, explain); err != nil {
			t.Fatal(err)
		} else if plan.JIT.Functions != 0 {
			t.Fatalf("%s compiled %d functions", label, plan.JIT.Functions)
		}
		start := time.Now()
		rows, err := list(ctx, filter)
		elapsed := time.Since(start)
		if err != nil || len(rows) != filter.Limit {
			t.Fatalf("%s rows=%d: %v", label, len(rows), err)
		}
		if i == 0 { // Discard the warmup but check all subsequent results against it.
			expected = rows
			continue
		}
		if !reflect.DeepEqual(rows, expected) {
			t.Fatalf("%s changed scoped rows or order", label)
		}
		execution = append(execution, plan.Execution)
		jit = append(jit, plan.JIT.Timing.Total)
		wall = append(wall, float64(elapsed)/float64(time.Millisecond))
	}
	slices.Sort(execution)
	slices.Sort(jit)
	slices.Sort(wall)
	t.Logf("%s median execution=%.3f ms JIT=%.3f ms list wall=%.3f ms", label, execution[1], jit[1], wall[1])
	return expected
}

func migrateLegacyProbeTasks(t *testing.T, s *Store) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `ALTER TABLE tasks DROP COLUMN legacy_topology_probe;
		DROP INDEX network_diagnostic_probe_expiry_idx;
		DELETE FROM qcontrolhub_schema_migrations WHERE version>=119;
		INSERT INTO qcontrolhub_schema_migrations(version) VALUES(119)`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
}

// A manual task among recent legacy probes must not cause a full scan of
// the diagnostic archive, either to filter probes or to authorize that task.
func TestTaskListForegroundProbeLookup(t *testing.T) {
	s := openPerformanceStore(t)
	ctx := context.Background()
	user, scope := sharedTestUser(t, s, ctx, "task-landing")
	if _, err := s.pool.Exec(ctx, `INSERT INTO agents (id,name,owner_id,os,arch,capabilities,public_key,last_seen,enrolled_at)
		VALUES ('landing','node',$1,'linux','amd64','["mihomo"]',decode(repeat('ab',32),'hex'),now(),now())`, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO tasks (id,agent_id,owner_id,engine,action,status,attempt,created_at)
		SELECT 'task-'||i,'landing',$1,'mihomo','status','succeeded',1,now()-i*interval '1 second' FROM generate_series(1,200) i
		UNION ALL SELECT 'probe-'||i,NULL,$1,'','network-diagnostic','succeeded',1,now()+i*interval '1 second' FROM generate_series(1,4000) i`, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO network_diagnostic_sessions (id,owner_id,owner_admin,request_id,node1,node2,document,state,deadline)
		SELECT 'probe-'||i,$1,false,'run-'||i,'landing','',jsonb_build_object('topology_probe',i>1,
		'request','{"target_mode":"ip"}'::jsonb),'succeeded',now() FROM generate_series(1,4000) i`, user.ID); err != nil {
		t.Fatal(err)
	}
	migrateLegacyProbeTasks(t, s)
	if _, err := s.pool.Exec(ctx, `ANALYZE tasks; ANALYZE network_diagnostic_sessions; ANALYZE agents`); err != nil {
		t.Fatal(err)
	}
	filter := TaskFilter{View: "summary", Limit: 100}
	for _, actor := range []context.Context{scope, WithConfigScope(ctx, user.ID, true)} {
		rows, err := s.QueryTasks(actor, filter)
		if err != nil || len(rows) != 100 || rows[0].ID != "probe-1" || rows[1].ID != "task-1" || rows[99].ID != "task-99" {
			t.Fatalf("unexpected foreground window: %d rows, %v", len(rows), err)
		}
		statement, args := taskListStatement(actor, filter)
		err = s.withTaskListReader(actor, func(reader requestExecutor) error {
			plan := explainTaskStatement(t, actor, reader, "foreground", statement, args...)
			if walkPlan(plan.Plan.planNode, func(node planNode) bool {
				return node.RelationName == "network_diagnostic_sessions" && node.NodeType == "Seq Scan" && node.SharedHitBlocks+node.SharedReadBlocks > 0
			}) {
				t.Error("task list scanned the diagnostic archive for one manual diagnostic")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Opt-in only. Compare the real scoped statement and equal write batches, not
// an unscoped SELECT or a temporary copy missing the other production indexes.
func TestTaskListIndexMeasurements(t *testing.T) {
	if os.Getenv("QCH_TASK_LIST_MEASURE") != "1" || testing.Short() {
		t.Skip("performance fixture")
	}
	s := openPerformanceStore(t)
	ctx := context.Background()
	user, scope := sharedTestUser(t, s, ctx, "task-measure")
	// 100 nodes, 24 tenants, one hot tenant (~1/3), sparse failures and
	// groups of 20 identical creation timestamps, including shared activity.
	if _, err := s.pool.Exec(ctx, `INSERT INTO agents(id,name,owner_id,os,arch,capabilities,public_key,last_seen,enrolled_at)
		SELECT 'bench-'||i,'node-'||i,$1,'linux','amd64','["mihomo"]',decode(repeat(md5(i::text),2),'hex'),now(),now()
		FROM generate_series(0,99) i`, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO tasks(id,agent_id,owner_id,engine,action,status,created_at,output,error)
		SELECT 'task-'||i,'bench-'||(i%100),CASE WHEN i%3=0 THEN $1 ELSE 'other-'||(i%23) END,'mihomo','status',
		CASE WHEN i%41=0 THEN 'failed' WHEN i>119800 THEN 'pending' ELSE 'succeeded' END,
		now() - ((120000-i)/20)*interval '1 minute', repeat('x',512),CASE WHEN i%41=0 THEN 'test' END
		FROM generate_series(1,120000) i`, user.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `ANALYZE agents; ANALYZE tasks`); err != nil {
		t.Fatal(err)
	}
	filters := []TaskFilter{{Status: core.TaskFailed}, {Status: core.TaskSucceeded}, {AgentID: "bench-21"}}
	for i := range filters {
		filters[i].View, filters[i].Limit = "summary", 100
	}
	for _, candidate := range []string{"baseline", "status", "agent_id"} {
		t.Run(candidate, func(t *testing.T) {
			if candidate == "baseline" {
				// Use the same fixture but separate prepared-plan caches for the two modes.
				pool, err := pgxpool.NewWithConfig(ctx, s.pool.Config())
				if err != nil {
					t.Fatal(err)
				}
				defer pool.Close()
				control := &Store{pool: &requestPool{pool}}
				var jit string
				if err := pool.QueryRow(ctx, "SHOW jit").Scan(&jit); err != nil {
					t.Fatal(err)
				}
				t.Logf("default jit=%s", jit)
				for _, filter := range filters {
					before := measureTaskListRead(t, control, scope, filter, false)
					after := measureTaskListRead(t, s, scope, filter, true)
					if !reflect.DeepEqual(before, after) {
						t.Fatalf("production changed scoped results for %+v", filter)
					}
				}
			}
			tx, err := s.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			if candidate != "baseline" {
				if _, err := tx.Exec(ctx, `CREATE INDEX task_list_candidate ON tasks(owner_id,`+candidate+`,created_at DESC,id DESC)`); err != nil {
					t.Fatal(err)
				}
				var size int64
				if err := tx.QueryRow(ctx, `SELECT pg_relation_size('task_list_candidate')`).Scan(&size); err != nil {
					t.Fatal(err)
				}
				t.Logf("candidate size=%d bytes", size)
				// The temporary index is only visible inside its creating transaction.
				request := context.WithValue(scope, requestTransactionKey{}, tx)
				for _, filter := range filters {
					measureTaskListRead(t, s, request, filter, true)
				}
			}
			explainTaskStatement(t, ctx, tx, "insert 1000", `INSERT INTO tasks(id,owner_id,agent_id,engine,action,status,created_at)
				SELECT 'write-'||i,$1,'bench-'||(i%100),'mihomo','status','pending',now() FROM generate_series(1,1000) i`, user.ID)
			explainTaskStatement(t, ctx, tx, "finish 1000", `UPDATE tasks SET status='succeeded',finished_at=now() WHERE id=ANY(ARRAY(SELECT 'write-'||i FROM generate_series(1,1000) i))`)
		})
	}
}
