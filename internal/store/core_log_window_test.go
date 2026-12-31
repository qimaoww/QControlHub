package store

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestCoreLogWindowProofBounds(t *testing.T) {
	started := time.Unix(1234, 0)
	w := CoreLogWindow{started: started, upper: 1<<32 + 42, keys: sha256.Sum256([]byte("ordered rows"))}
	if !w.matches(started, w.upper+100, 5, 41, w.keys[:]) {
		t.Fatal("unmodified snapshot rejected")
	}
	if w.matches(started, w.upper+100, 5, 42, w.keys[:]) || w.matches(started, w.upper, 2, 17, w.keys[:]) ||
		w.matches(started, w.upper-1, 5, 17, w.keys[:]) || w.matches(started, w.upper+(1<<32), 5, 17, w.keys[:]) ||
		w.matches(started.Add(time.Second), w.upper, 5, 17, w.keys[:]) || w.matches(started, w.upper, 5, 17, nil) {
		t.Fatal("accepted concurrent writer, special XID, older snapshot, wrap, restart or missing keys")
	}
	changed := sha256.Sum256([]byte("same keys, different interior version"))
	if w.matches(started, w.upper, 5, 41, changed[:]) || w.matches(started, 0, 5, 41, w.keys[:]) ||
		w.matches(started, (1<<32)+(1<<31)+5, 5, 41, w.keys[:]) {
		t.Fatal("accepted changed digest, replica or ambiguous XID age")
	}
	for _, xid := range []int64{0, 1, 2, 42, 1<<32 - 1} {
		builder := coreLogWindowBuilder{window: w, digest: sha256.New(), writer: xid, version: []byte("tuple")}
		builder.add(2)
		builder.writer = 10
		builder.add(1)
		if builder.digest != nil {
			t.Fatalf("issued evidence despite invalid baseline writer %d", xid)
		}
	}
	for _, ids := range [][]int64{{2, 2}, {1, 2}} {
		builder := coreLogWindowBuilder{window: w, digest: sha256.New(), writer: 10, version: []byte("tuple")}
		for _, id := range ids {
			builder.add(id)
		}
		if builder.digest != nil {
			t.Fatalf("issued evidence for ambiguous order %v", ids)
		}
	}
}

func TestCoreLogVersionQuerySharesAuthorization(t *testing.T) {
	ctx := WithConfigScope(context.Background(), "recipient", false)
	for _, query := range []CoreLogQuery{{Limit: 2000}, {AgentID: "node", InstanceID: "main", UserID: "recipient", Before: 42, Level: "warning", Limit: 20}} {
		sql, args := authorizedCoreLogWindowStatement(ctx, query, []string{"mihomo"}, coreLogVersions)
		full, fullArgs := authorizedCoreLogWindowStatement(ctx, query, []string{"mihomo"}, coreLogEntriesWithVersions)
		for _, required := range []string{
			"agent_shared_instance_ownership", "sh.status='accepted'", "log.node_owner_id=r.node_owner_id", "log.owner_id=r.owner_id",
			"log.xmin", "ORDER BY log.id DESC LIMIT $2", "record_send(ROW(log.id,log.received_at,log.xmin,log.tableoid,log.ctid))",
			"RANGE BETWEEN CURRENT ROW AND CURRENT ROW",
		} {
			if !strings.Contains(sql, required) || !strings.Contains(full, required) {
				t.Fatalf("missing %s", required)
			}
		}
		if args[1] != query.Limit+1 || fullArgs[1] != args[1] {
			t.Fatal("window does not inspect the first excluded row on both paths")
		}
		if strings.Contains(sql, "log.message") || strings.Contains(sql, "log.service") {
			t.Fatal("unfiltered conditional read selected log contents")
		}
	}
}

func TestLogValidatorRechecksInteriorRows(t *testing.T) {
	s := openPerformanceStore(t)
	ctx := context.Background()
	owner, scope := sharedTestUser(t, s, ctx, "window-owner")
	_, foreign := sharedTestUser(t, s, ctx, "window-other")
	id, _ := seedPerformanceAgent(t, s, 0)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE agents SET owner_id=$2 WHERE id=$1`, id, owner.ID)
	// Hold an unrelated assigned XID older than every log in the window.
	// No assumptions about outstanding transactions in other test schemas.
	conn, err := pgx.ConnectConfig(ctx, s.pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, "SELECT pg_current_xact_id()"); err != nil {
		t.Fatal(err)
	}
	batch := core.CoreLogBatch{ID: "log_123456789abcdef0"}
	for _, msg := range []string{"first", "original", "last"} {
		batch.Entries = append(batch.Entries, core.CoreLogEntry{Engine: core.EngineMihomo, Level: "warning", Message: msg})
	}
	if err := s.StoreCoreLogs(ctx, id, batch); err != nil {
		t.Fatal(err)
	}
	q := CoreLogQuery{AgentID: id, Limit: 2000}
	check := func(scope context.Context, q CoreLogQuery, w CoreLogWindow, want bool) {
		t.Helper()
		got, err := s.CoreLogWindowUnchanged(scope, q, w)
		if err != nil || got != want {
			t.Fatalf("unchanged=%t want=%t err=%v", got, want, err)
		}
	}
	for _, query := range []CoreLogQuery{q, {}, {AgentID: id, Engine: core.EngineMihomo, Search: "orig", Level: "warning"}} {
		entries, w, err := s.ListCoreLogsWithWindow(scope, query)
		if err != nil || len(entries) == 0 {
			t.Fatalf("baseline: %v", err)
		}
		check(scope, query, w, true)
		check(foreign, query, w, false)
	}
	// The same older XID now writes an interior row. Its commit does not
	// increase max(xmin), so checking only the newest version is insufficient.
	if _, err := tx.Exec(ctx, `UPDATE core_logs SET message='private' WHERE agent_id=$1 AND message='original'`, id); err != nil {
		t.Fatal(err)
	}
	entries, original, err := s.ListCoreLogsWithWindow(scope, q)
	if err != nil || len(entries) != 3 || entries[1].Message != "original" {
		t.Fatalf("old snapshot: %v", err)
	}
	check(scope, q, original, true)
	request := context.WithValue(scope, requestTransactionKey{}, tx)
	check(request, q, original, false)
	private, uncommitted, err := s.ListCoreLogsWithWindow(request, q)
	if err != nil || len(private) != 3 || private[1].Message != "private" || uncommitted != (CoreLogWindow{}) {
		t.Fatalf("request transaction should return its own rows without reusable evidence: %v", err)
	}
	if _, err := tx.Exec(ctx, `UPDATE core_logs SET message='updated' WHERE agent_id=$1 AND message='private'`, id); err != nil {
		t.Fatal(err)
	}
	check(request, q, uncommitted, false)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	check(scope, q, original, false)
	entries, updated, err := s.ListCoreLogsWithWindow(scope, q)
	if err != nil || len(entries) != 3 || entries[1].Message != "updated" {
		t.Fatalf("new snapshot: %v", err)
	}
	check(scope, q, updated, true)
	expired, cancel := context.WithDeadline(scope, time.Now().Add(-time.Second))
	defer cancel()
	if same, err := s.CoreLogWindowUnchanged(expired, q, updated); same || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline: %t %v", same, err)
	}
	exec(`DELETE FROM core_logs WHERE agent_id=$1 AND message='updated'`, id)
	check(scope, q, updated, false)
	_, deleted, err := s.ListCoreLogsWithWindow(scope, q)
	if err != nil {
		t.Fatal(err)
	}
	check(scope, q, deleted, true)
	batch.ID = "log_123456789abcdef1"
	if err := s.StoreCoreLogs(ctx, id, batch); err != nil {
		t.Fatal(err)
	}
	check(scope, q, deleted, false)
	_, beforeDrop, err := s.ListCoreLogsWithWindow(scope, q)
	if err != nil {
		t.Fatal(err)
	}
	check(scope, q, beforeDrop, true)
	exec("UPDATE panel_users SET disabled=true WHERE id=$1", owner.ID)
	check(scope, q, beforeDrop, false)
	if _, _, err := s.ListCoreLogsWithWindow(scope, q); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoked scope: %v", err)
	}
	exec("UPDATE panel_users SET disabled=false WHERE id=$1", owner.ID)
	check(scope, q, beforeDrop, true)
	// Drop only the synthetic receive partition in this test's isolated schema.
	exec("DROP TABLE " + pgx.Identifier{coreLogPartitionName(entries[0].ReceivedAt)}.Sanitize())
	check(scope, q, beforeDrop, false)
}

func TestLogValidatorReusedKeysAndLimitTies(t *testing.T) {
	s := openPerformanceStore(t)
	ctx := WithConfigScope(context.Background(), "", true)
	id, _ := seedPerformanceAgent(t, s, 0)
	day := time.Now().UTC().Truncate(24 * time.Hour)
	if _, err := s.pool.Exec(ctx, `INSERT INTO core_log_batches(id,agent_id,received_at) VALUES ('log_123456789abcdef0',$1,$2),('log_123456789abcdef1',$1,$2::timestamptz+interval '24 hours')`, id, day); err != nil {
		t.Fatal(err)
	}
	insert := func(received time.Time, message string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `INSERT INTO core_logs(id,batch_id,entry_index,agent_id,engine,level,message,logged_at,received_at,instance_id,owner_id,node_owner_id)
			VALUES (42,(SELECT id FROM core_log_batches WHERE received_at=$3),1,$1,'mihomo','warning',$2,$3,$3,'main','','')`, id, message, received); err != nil {
			t.Fatal(err)
		}
	}
	q := CoreLogQuery{Engine: core.EngineMihomo, Limit: 1}
	read := func(want string) CoreLogWindow {
		t.Helper()
		rows, proof, err := s.ListCoreLogsWithWindow(ctx, q)
		if err != nil || len(rows) != 1 || rows[0].Message != want {
			t.Fatalf("read %q: %v, %v", want, rows, err)
		}
		if same, err := s.CoreLogWindowUnchanged(ctx, q, proof); err != nil || !same {
			t.Fatalf("unambiguous proof: %t, %v", same, err)
		}
		return proof
	}
	insert(day, "first")
	first := read("first")
	if _, err := s.pool.Exec(ctx, `DELETE FROM core_logs WHERE agent_id=$1 AND id=42`, id); err != nil {
		t.Fatal(err)
	}
	insert(day, "replacement")
	if same, err := s.CoreLogWindowUnchanged(ctx, q, first); err != nil || same {
		t.Fatalf("replaced primary key: %t, %v", same, err)
	}
	replacement := read("replacement")
	insert(day.AddDate(0, 0, 1), "same id in another partition")
	if same, err := s.CoreLogWindowUnchanged(ctx, q, replacement); err != nil || same {
		t.Fatalf("ambiguous limit boundary: %t, %v", same, err)
	}
	for _, query := range []CoreLogQuery{q, {AgentID: id, Limit: 1}, {AgentID: id, Limit: 2}} {
		rows, proof, err := s.ListCoreLogsWithWindow(ctx, query)
		if err != nil || len(rows) != query.Limit || proof != (CoreLogWindow{}) {
			t.Fatalf("duplicate IDs must keep the bounded full read without a proof: limit=%d rows=%d err=%v", query.Limit, len(rows), err)
		}
	}
	q.Before = 42
	if rows, proof, err := s.ListCoreLogsWithWindow(ctx, q); err != nil || len(rows) != 0 || proof != (CoreLogWindow{}) {
		t.Fatalf("empty cursor: %v, %v", rows, err)
	}
}

// Synthetic driver for isolating Go-side materialization from SQL execution.
// Both paths call the production store. The database benchmark below is the
// separate check for index/heap costs and the actual PostgreSQL aggregate.
type logWindowFixture struct {
	storePool
	proof       CoreLogWindow
	message     []byte
	metadataErr error
}

type logWindowRows struct {
	pgx.Rows
	remaining int
	message   []byte
	version   [78]byte // record_send: field count, five type/length pairs and values
}

func (r *logWindowRows) Close()     {}
func (r *logWindowRows) Err() error { return nil }
func (r *logWindowRows) Next() bool { return r.remaining > 0 }
func (r *logWindowRows) Scan(dest ...any) error {
	*dest[0].(*int64) = int64(r.remaining)
	*dest[1].(*string) = "agt_0000000000000001"
	*dest[2].(*core.Engine) = core.EngineMihomo
	*dest[3].(*string) = "warning"
	*dest[4].(*string) = string(r.message)
	*dest[5].(*time.Time) = time.Unix(int64(r.remaining), 0)
	*dest[6].(*time.Time) = time.Unix(1700000000, 0)
	*dest[7].(*string) = "main"
	*dest[8].(*string) = ""
	*dest[9].(*string) = ""
	if len(dest) == 14 {
		// Reuse the driver buffer each row, as a real DriverBytes scan can.
		binary.BigEndian.PutUint64(r.version[12:20], uint64(r.remaining))
		*dest[10].(*int64) = 20
		*dest[11].(*pgtype.DriverBytes) = r.version[:]
		*dest[12].(*time.Time) = time.Unix(1234, 0)
		*dest[13].(*int64) = 100
	}
	r.remaining--
	return nil
}
func (f *logWindowFixture) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	if f.metadataErr != nil && strings.Contains(sql, "version_key") {
		return nil, f.metadataErr
	}
	return &logWindowRows{remaining: 2000, message: f.message}, nil
}
func (f *logWindowFixture) QueryRow(context.Context, string, ...any) pgx.Row { return f }
func (f *logWindowFixture) Scan(dest ...any) error {
	if f.metadataErr != nil {
		return f.metadataErr
	}
	*dest[0].(*time.Time) = f.proof.started
	*dest[1].(*int64) = 1000
	*dest[2].(*int64) = 20
	*dest[3].(*int64) = 20
	*dest[4].(*[]byte) = f.proof.keys[:]
	return nil
}

func TestCoreLogWindowMetadataFallback(t *testing.T) {
	fixture := &logWindowFixture{message: []byte("diagnostic line")}
	s := &Store{pool: fixture}
	ctx := WithConfigScope(context.Background(), "", true)
	query := CoreLogQuery{Engine: core.EngineMihomo, Limit: 2000}
	rows, proof, err := s.ListCoreLogsWithWindow(ctx, query)
	if err != nil || len(rows) != 2000 || proof.upper != 100 {
		t.Fatalf("baseline: %d, %v", len(rows), err)
	}
	// Independently model the ordered bytea aggregate, not the builder result.
	var version [78]byte
	h := sha256.New()
	for id := 2000; id > 0; id-- {
		binary.BigEndian.PutUint64(version[12:20], uint64(id))
		h.Write(version[:])
	}
	h.Sum(fixture.proof.keys[:0])
	fixture.proof.started = time.Unix(1234, 0)
	if same, err := s.CoreLogWindowUnchanged(ctx, query, proof); !same || err != nil {
		t.Fatalf("baseline not reusable: %t, %v", same, err)
	}
	fixture.metadataErr = errors.New("version unavailable")
	if same, err := s.CoreLogWindowUnchanged(ctx, query, proof); same || !errors.Is(err, fixture.metadataErr) {
		t.Fatalf("conditional failure: %t, %v", same, err)
	}
	rows, proof, err = s.ListCoreLogsWithWindow(ctx, query)
	if err != nil || len(rows) != 2000 || rows[0].Message != "diagnostic line" || proof != (CoreLogWindow{}) {
		t.Fatalf("missing ordinary fallback: %d, %v", len(rows), err)
	}
}

func BenchmarkCoreLogWindowGo2000(b *testing.B) {
	fixture := &logWindowFixture{message: []byte(strings.Repeat("diagnostic line ", 10))}
	s := &Store{pool: fixture}
	ctx := WithConfigScope(context.Background(), "", true)
	_, proof, err := s.ListCoreLogsWithWindow(ctx, CoreLogQuery{Engine: core.EngineMihomo, Limit: 2000})
	if err != nil || proof.upper == 0 {
		b.Fatalf("baseline: %v", err)
	}
	fixture.proof = proof
	benchmarkLogWindow(b, s, ctx, proof)
}

func BenchmarkCoreLogWindowPostgres2000(b *testing.B) {
	s := openPerformanceStore(b)
	ctx := WithConfigScope(context.Background(), "", true)
	id, _ := seedPerformanceAgent(b, s, 0)
	if _, err := s.pool.Exec(ctx, `INSERT INTO core_log_batches(id,agent_id,received_at) VALUES ('log_123456789abcdef0',$1,now())`, id); err != nil {
		b.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO core_logs(batch_id,entry_index,agent_id,engine,level,message,logged_at,received_at,instance_id,owner_id,node_owner_id)
		SELECT 'log_123456789abcdef0',i,$1,'mihomo','warning',repeat('diagnostic line ',10),now(),(SELECT received_at FROM core_log_batches WHERE id='log_123456789abcdef0'),'main','','' FROM generate_series(1,2000) i`, id); err != nil {
		b.Fatal(err)
	}
	entries, proof, err := s.ListCoreLogsWithWindow(ctx, CoreLogQuery{Engine: core.EngineMihomo, Limit: 2000})
	if err != nil || len(entries) != 2000 {
		b.Fatalf("baseline rows=%d err=%v", len(entries), err)
	}
	benchmarkLogWindow(b, s, ctx, proof)
}

func benchmarkLogWindow(b *testing.B, s *Store, ctx context.Context, proof CoreLogWindow) {
	query := CoreLogQuery{Engine: core.EngineMihomo, Limit: 2000}
	b.Run("full-read-and-clean", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			entries, err := s.ListCoreLogs(ctx, query)
			if err != nil || len(entries) != 2000 {
				b.Fatalf("read rows=%d err=%v", len(entries), err)
			}
		}
	})
	b.Run("full-read-with-proof", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			entries, current, err := s.ListCoreLogsWithWindow(ctx, query)
			if err != nil || len(entries) != 2000 || current.keys != proof.keys || current.upper == 0 {
				b.Fatalf("baseline rows=%d err=%v", len(entries), err)
			}
		}
	})
	b.Run("unchanged", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			ok, err := s.CoreLogWindowUnchanged(ctx, query, proof)
			if err != nil || !ok {
				b.Fatalf("unchanged=%t err=%v", ok, err)
			}
		}
	})
}
