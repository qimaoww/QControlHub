package store

import (
	"context"
	"crypto/cipher"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
	"github.com/qimaoww/qcontrolhub/internal/testdb"
)

func TestForwardChainRollbackAndConcurrentReplay(t *testing.T) {
	database := os.Getenv("QCH_TEST_DATABASE_URL")
	if database == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := context.Background()
	schema, err := testdb.IsolatePostgres(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer schema.Close(ctx)
	db, err := OpenWithConfigKey(ctx, schema.URL, true, strings.Repeat("t", 32))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	entry, _ := enrollTaskTestAgent(t, ctx, db)
	relay, _ := enrollTaskTestAgent(t, ctx, db)
	const engine = core.EngineMihomo
	for _, agent := range []core.Agent{entry, relay} {
		if err := db.Heartbeat(ctx, agent.ID, core.HeartbeatRequest{Features: agent.Features,
			Runtime: map[core.Engine]core.RuntimeState{engine: {Installed: true}}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.SetAgentClientAddress(ctx, relay.ID, "relay.example.test"); err != nil {
		t.Fatal(err)
	}
	const operation = "fwd_0000000000000001"
	writes := []ForwardWrite{
		{Config: core.Config{AgentID: entry.ID, Name: "entry", Engine: engine}, Input: serverconfig.Input{
			Protocol: serverconfig.ProtocolPortForward, Tag: "entry", Listen: "0.0.0.0", Port: 21001, Network: "tcp",
			TargetAddress: "relay.example.test", TargetPort: 24443,
			ForwardTarget: &serverconfig.ForwardTarget{AgentID: relay.ID, Engine: engine, Protocol: serverconfig.ProtocolPortForward, Tag: "relay", Port: 24443},
		}},
		{Config: core.Config{AgentID: relay.ID, Name: "relay", Engine: engine}, Input: serverconfig.Input{
			Protocol: serverconfig.ProtocolPortForward, Tag: "relay", Listen: "0.0.0.0", Port: 24443, Network: "tcp",
			TargetAddress: "destination.example.test", TargetPort: 443,
		}},
	}
	for i := range writes {
		writes[i].Config.Content, err = serverconfig.Generate(engine, writes[i].Input)
		if err != nil {
			t.Fatal(err)
		}
	}
	// The relay is written first. A bad generation at the entry must roll
	// back the relay's configuration, queued task and ready signal too.
	writes[0].Config.Version = 1
	if _, err := db.SaveForwardChain(ctx, operation, "hash", writes, nil); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale entry: %v", err)
	}
	if _, err := db.AgentConfig(ctx, relay.ID, engine); !errors.Is(err, ErrNotFound) {
		t.Fatalf("partial relay write: %v", err)
	}
	if task, err := db.ClaimTask(ctx, relay.ID); err != nil || task != nil {
		t.Fatalf("partial task: %+v %v", task, err)
	}
	select {
	case <-db.TaskReady(relay.ID):
		t.Fatal("notified before commit")
	default:
	}
	writes[0].Config.Version = 0
	type submission struct {
		chain ForwardChain
		err   error
	}
	results := make(chan submission, 2)
	for range 2 {
		go func() {
			chain, err := db.SaveForwardChain(ctx, operation, "hash", writes, nil)
			results <- submission{chain, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil {
		t.Fatalf("replay failed: %v %v", first.err, second.err)
	}
	if first.chain.Reused == second.chain.Reused || len(first.chain.Steps) != 2 || len(second.chain.Steps) != 2 {
		t.Fatal("expected one commit and one replay")
	}
	for i, step := range first.chain.Steps {
		if step.TaskID != second.chain.Steps[i].TaskID || step.ConfigVersion != 1 {
			t.Fatal("replay created a new deployment")
		}
	}
	// The picker needs every native port, not configuration bodies. The
	// original reader still returns editable content even without ID filters.
	picker, err := db.ForwardInstanceConfigs(ctx)
	if err != nil || len(picker) != 2 {
		t.Fatalf("indexed picker: %d %v", len(picker), err)
	}
	ports := map[string]int{entry.ID: 21001, relay.ID: 24443}
	for _, item := range picker {
		if item.Config.Content != "" || len(item.NativePorts) != 1 || item.NativePorts[0] != ports[item.Config.AgentID] {
			t.Fatal("picker did not use the versioned port inventory")
		}
	}
	full, err := db.ForwardConfigs(ctx)
	if err != nil || len(full) != 2 || full[0].Config.Content == "" || full[1].Config.Content == "" {
		t.Fatalf("full workspace read: %v", err)
	}
	legacy, err := db.encryptContent(`[{"Port":21001,"Tag":"entry"}]`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE config_forward_inventory SET content=$2 WHERE config_id=$1`, first.chain.Steps[0].ConfigID, legacy); err != nil {
		t.Fatal(err)
	}
	picker, err = db.ForwardInstanceConfigs(ctx)
	if err != nil || len(picker) != 2 {
		t.Fatalf("mixed picker: %v", err)
	}
	for _, item := range picker {
		if (item.Config.AgentID == entry.ID) != (item.Config.Content != "") {
			t.Fatal("only the workspace with a legacy projection should read its source")
		}
	}
	if err := db.CancelTask(ctx, first.chain.Steps[1].TaskID); err != nil {
		t.Fatal(err)
	}
	chain, err := db.ForwardChain(ctx, operation)
	if err != nil || chain.Steps[0].Status != core.TaskCanceled {
		t.Fatalf("cancel left a blocked task: %v", err)
	}
}

func TestForwardPickerExplicitEmptyInventory(t *testing.T) {
	database := os.Getenv("QCH_TEST_DATABASE_URL")
	if database == "" {
		t.Skip("requires PostgreSQL")
	}
	ctx := context.Background()
	schema, err := testdb.IsolatePostgres(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer schema.Close(ctx)
	db, err := OpenWithConfigKey(ctx, schema.URL, true, strings.Repeat("t", 32))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	agent, _ := enrollTaskTestAgent(t, ctx, db)
	config, err := db.SaveAgentConfig(ctx, core.Config{AgentID: agent.ID, Engine: core.EngineMihomo, Name: "outbound only", Content: "proxies: []\nrules: ['MATCH,DIRECT']\n"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	picker, err := db.ForwardInstanceConfigs(ctx)
	if err != nil || len(picker) != 1 || picker[0].NativePorts == nil || len(picker[0].NativePorts) != 0 || picker[0].Config.Content != "" {
		t.Fatalf("empty inventory fetched configuration body: %v", err)
	}
	// Upgrade an inventory written before port hints existed. The encrypted
	// projection remains usable and unknown ports cannot exclude a socket.
	if _, err := db.pool.Exec(ctx, `ALTER TABLE config_forward_inventory DROP COLUMN socket_version, DROP COLUMN socket_ports;
		DELETE FROM qcontrolhub_schema_migrations WHERE version>117;
		INSERT INTO qcontrolhub_schema_migrations(version) VALUES(117) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	_, combined, options, err := db.ForwardEditor(ctx)
	if err != nil || len(combined) != 1 || combined[0].NativePorts == nil || len(combined[0].NativePorts) != 0 || combined[0].Config.Content != "" || len(options) != 0 {
		t.Fatalf("legacy editor lost empty inventory: %v", err)
	}
	legacy, err := db.encryptContent("null")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE config_forward_inventory SET content=$2 WHERE config_id=$1`, config.ID, legacy); err != nil {
		t.Fatal(err)
	}
	picker, err = db.ForwardInstanceConfigs(ctx)
	if err != nil || len(picker) != 1 || picker[0].Config.Content != config.Content || picker[0].NativePorts != nil {
		t.Fatalf("legacy null index treated as verified empty: %v", err)
	}
}

// Count actual AEAD opens, including any accidental fallback to full bodies.
type forwardOpenCounter struct {
	cipher.AEAD
	count atomic.Int64
}

func (c *forwardOpenCounter) Open(dst, nonce, ciphertext, additional []byte) ([]byte, error) {
	c.count.Add(1)
	return c.AEAD.Open(dst, nonce, ciphertext, additional)
}

func TestForwardInventoryReadBudget(t *testing.T) {
	base := openPerformanceStore(t)
	ctx := WithConfigScope(t.Context(), "", true)
	const engine = core.EngineMihomo
	const size = 100
	var relay core.Config
	for i := range size {
		id, _ := seedPerformanceAgent(t, base, 0)
		content := "proxies: []\nrules: ['MATCH,DIRECT']\n"
		if i == 0 {
			if err := base.SetAgentClientAddress(ctx, id, "relay.example.test"); err != nil {
				t.Fatal(err)
			}
			var err error
			content, err = serverconfig.Generate(engine, serverconfig.Input{Protocol: serverconfig.ProtocolPortForward, Tag: "relay", Listen: "0.0.0.0", Port: 24443, Network: "tcp", TargetAddress: "entry.example.test", TargetPort: 21001})
			if err != nil {
				t.Fatal(err)
			}
		}
		saved, err := base.SaveAgentConfig(ctx, core.Config{AgentID: id, Engine: engine, Name: fmt.Sprintf("config-%d", i), Content: content}, 0)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			relay = saved
		}
	}
	trace := &queryBudget{}
	config := base.pool.Config()
	config.ConnConfig.Tracer = trace
	config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	key := base.cryptor.primary
	opens := &forwardOpenCounter{AEAD: key.aead}
	key.aead = opens
	db := &Store{pool: &requestPool{Pool: pool}, cryptor: &configCryptor{primary: key, keys: map[string]cryptorKey{key.id: key}}}
	check := func(name string, wantOpens, maxQueries int64) {
		t.Helper()
		got, queries := opens.count.Swap(0), trace.queries.Swap(0)
		t.Logf("%s: %d SQL (including transaction control), %d decryptions", name, queries, got)
		if got != wantOpens || queries > maxQueries {
			t.Fatalf("%s: SQL=%d opens=%d", name, queries, got)
		}
	}
	if _, err := db.ForwardInstanceConfigs(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ForwardOptions(ctx); err != nil {
		t.Fatal(err)
	}
	check("separate inventories", 2*size, 2)
	_, configs, options, err := db.ForwardEditor(ctx)
	if err != nil || len(configs) != size || len(options) != 1 {
		t.Fatalf("editor configs=%d targets=%d: %v", len(configs), len(options), err)
	}
	check("combined editor with agents", size, 6)
	entry := ForwardWrite{
		Config: core.Config{AgentID: "entry", Engine: engine}, Address: "entry.example.test",
		Input: serverconfig.Input{Protocol: serverconfig.ProtocolPortForward, Tag: "entry", Listen: "0.0.0.0",
			Port: 21001, Network: "tcp", TargetAddress: "destination.example.test", TargetPort: 443},
	}
	if _, _, err := db.PreviewForwardTargets(ctx, []ForwardWrite{entry}); err != nil {
		t.Fatal(err)
	}
	check("manual external", 0, 3)
	entry.Input.TargetAddress, entry.Input.TargetPort = "relay.example.test", 24443
	for _, explicit := range []bool{false, true} {
		if explicit {
			entry.Input.ForwardTarget = &options[0].Target
		}
		if _, _, err := db.PreviewForwardTargets(ctx, []ForwardWrite{entry}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("cycle via existing relay: %v", err)
		}
		check(fmt.Sprintf("cycle explicit=%t", explicit), 1, 4)
	}
	// A concurrent edit must turn a successful lookup into a conflict, not
	// a wait or a partially validated deployment. Retrying must be possible.
	writer, err := base.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `SELECT id FROM configs WHERE id=$1 FOR UPDATE`, relay.ID); err != nil {
		t.Fatal(err)
	}
	validate := func() error {
		tx, err := base.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		return base.validateForwardSources(ctx, tx, map[string]int{relay.ID: relay.Version}, nil, nil)
	}
	if err := validate(); !errors.Is(err, ErrConflict) {
		t.Fatalf("concurrent source edit: %v", err)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := validate(); err != nil {
		t.Fatalf("retry after concurrent edit: %v", err)
	}
	// A legacy writer can replace an inventory without updating its hints.
	if _, err := base.pool.Exec(ctx, `UPDATE config_forward_inventory SET socket_version=0,socket_ports='{}' WHERE config_id=$1`, relay.ID); err != nil {
		t.Fatal(err)
	}
	entry.Input.ForwardTarget = nil
	if _, _, err := db.PreviewForwardTargets(ctx, []ForwardWrite{entry}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("legacy cycle: %v", err)
	}
	check("stale hint", 1, 4)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := db.PreviewForwardTargets(canceled, []ForwardWrite{entry}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
	if pool.Stat().AcquiredConns() != 0 {
		t.Fatal("leaked preview connection")
	}
}
