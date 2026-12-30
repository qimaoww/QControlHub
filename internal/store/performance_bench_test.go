package store

import (
	"context"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

// Delay actual PostgreSQL protocol writes, including prepare and transaction
// messages. This is synthetic transport latency, not a production measurement.
type delayedDatabaseConn struct {
	net.Conn
	delay  time.Duration
	writes *atomic.Int64
}

func (conn *delayedDatabaseConn) Write(data []byte) (int, error) {
	if conn.delay > 0 {
		time.Sleep(conn.delay)
	}
	conn.writes.Add(1)
	return conn.Conn.Write(data)
}

func openPerformanceStore(tb testing.TB) *Store {
	tb.Helper()
	db, _ := openIsolatedStore(tb, context.Background(), "performance-test-key-not-for-production")
	return db
}

func seedPerformanceAgent(tb testing.TB, dataStore *Store, ports int) (string, []core.PortTrafficUsage) {
	tb.Helper()
	ctx := context.Background()
	agentID, err := core.NewID("agt")
	if err != nil {
		tb.Fatal(err)
	}
	_, err = dataStore.pool.Exec(ctx, `INSERT INTO agents
		(id,name,os,arch,capabilities,public_key,last_seen,enrolled_at,runtime)
		VALUES ($1,'performance fixture','linux','amd64','["mihomo"]',decode(repeat(md5($1),2),'hex'),now(),now(),
		'{"mihomo":{"installed":true,"service_status":"active"}}')`, agentID)
	if err != nil {
		tb.Fatal(err)
	}
	start := time.Now().UTC().Truncate(time.Second)
	usages := make([]core.PortTrafficUsage, 0, ports)
	for index := range ports {
		id, err := core.NewID("trf")
		if err != nil {
			tb.Fatal(err)
		}
		_, err = dataStore.pool.Exec(ctx, `INSERT INTO port_traffic_policies
			(id,agent_id,name,engine,port,protocol,cycle,cycle_anchor,limit_bytes,created_at,updated_at)
			VALUES ($1,$2,'fixture','mihomo',$3,'both','monthly',$4,1000000,now(),now())`, id, agentID, 10000+index, start)
		if err != nil {
			tb.Fatal(err)
		}
		usages = append(usages, core.PortTrafficUsage{
			PolicyID: id, ResetGeneration: 1, ReceivedBytes: 100, UsedBytes: 100,
			PeriodStart: start, PeriodEnd: start.AddDate(0, 1, 0), EnforcementAvailable: true,
		})
	}
	return agentID, usages
}

func delayedPerformanceStore(tb testing.TB, source *Store, latency time.Duration) (*Store, *atomic.Int64) {
	tb.Helper()
	config := source.pool.Config()
	config.MaxConns, config.MinConns = 1, 0
	config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	dial := config.ConnConfig.DialFunc
	writes := &atomic.Int64{}
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		return &delayedDatabaseConn{Conn: conn, delay: latency, writes: writes}, nil
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(pool.Close)
	return &Store{pool: pool, cryptor: source.cryptor}, writes
}

func BenchmarkRemoteDatabase(b *testing.B) {
	benchmarkDatabase(b, 20*time.Millisecond)
}

func BenchmarkLocalDatabase(b *testing.B) {
	benchmarkDatabase(b, 0)
}

func benchmarkDatabase(b *testing.B, latency time.Duration) {
	for _, name := range []string{"logs32", "traffic16", "traffic64", "traffic256", "idle-task", "presence64"} {
		b.Run(name, func(b *testing.B) {
			base := openPerformanceStore(b)
			ctx := context.Background()
			ports := 0
			if strings.HasPrefix(name, "traffic") {
				fmt.Sscanf(name, "traffic%d", &ports)
			}
			agentID, usages := seedPerformanceAgent(b, base, ports)
			if name == "presence64" {
				for range 63 {
					seedPerformanceAgent(b, base, 0)
				}
			}
			measured, writes := delayedPerformanceStore(b, base, latency)
			now := time.Now().UTC()
			entries := make([]core.CoreLogEntry, core.MaxCoreLogBatchEntries)
			for index := range entries {
				entries[index] = core.CoreLogEntry{Engine: core.EngineMihomo, Level: "warning", Message: "benchmark log", LoggedAt: now}
			}
			operation := func(index int) error {
				switch name {
				case "logs32":
					return measured.StoreCoreLogs(ctx, agentID, core.CoreLogBatch{ID: fmt.Sprintf("log_%016x", index), Entries: entries})
				case "traffic16", "traffic64", "traffic256":
					return measured.UpdatePortTrafficUsage(ctx, agentID, usages, now.Add(time.Duration(index)*time.Second))
				case "idle-task":
					_, err := measured.ClaimTask(ctx, agentID)
					return err
				default:
					_, err := measured.AgentPresenceTransitions(ctx, now, 45*time.Second)
					return err
				}
			}
			// Warm the connection/statement cache outside the timed region.
			if err := operation(0); err != nil {
				b.Fatal(err)
			}
			writes.Store(0)
			b.ReportAllocs()
			b.ResetTimer()
			for index := 1; index <= b.N; index++ {
				if name == "presence64" {
					b.StopTimer()
					if _, err := base.pool.Exec(ctx, `UPDATE agents SET presence_notification_state='offline'`); err != nil {
						b.Fatal(err)
					}
					b.StartTimer()
				}
				if err := operation(index); err != nil {
					b.Fatal(err)
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(writes.Load())/float64(b.N), "wire-writes/op")
		})
	}
}

func BenchmarkRemoteLogVolume(b *testing.B) {
	for _, total := range []int{1000, 2000} {
		b.Run(fmt.Sprintf("write%d", total), func(b *testing.B) {
			base := openPerformanceStore(b)
			agentID, _ := seedPerformanceAgent(b, base, 0)
			measured, writes := delayedPerformanceStore(b, base, 20*time.Millisecond)
			ctx := context.Background()
			warmID, _ := core.NewID("log")
			if err := measured.StoreCoreLogs(ctx, agentID, core.CoreLogBatch{ID: warmID, Entries: []core.CoreLogEntry{{Engine: core.EngineMihomo, Level: "warning", Message: "warm"}}}); err != nil {
				b.Fatal(err)
			}
			writes.Store(0)
			b.ResetTimer()
			for range b.N {
				for offset := 0; offset < total; offset += core.MaxCoreLogBatchEntries {
					entries := make([]core.CoreLogEntry, min(core.MaxCoreLogBatchEntries, total-offset))
					for index := range entries {
						entries[index] = core.CoreLogEntry{Engine: core.EngineMihomo, Level: "warning", Message: "volume benchmark log"}
					}
					id, _ := core.NewID("log")
					if err := measured.StoreCoreLogs(ctx, agentID, core.CoreLogBatch{ID: id, Entries: entries}); err != nil {
						b.Fatal(err)
					}
				}
			}
			b.StopTimer()
			b.ReportMetric(float64(writes.Load())/float64(b.N), "wire-writes/op")
			b.ReportMetric(float64(total*b.N)/b.Elapsed().Seconds(), "logs/s")
		})
	}
}

func seedDeploymentHistory(tb testing.TB) *Store {
	tb.Helper()
	base := openPerformanceStore(tb)
	ctx := context.Background()
	_, err := base.pool.Exec(ctx, `
		INSERT INTO agents(id,name,os,arch,capabilities,public_key,last_seen,enrolled_at)
		SELECT 'agt_history_'||n,'history fixture','linux','amd64','[]',decode(repeat(md5(n::text),2),'hex'),now(),now()
		FROM generate_series(1,200) n;
		INSERT INTO tasks(id,agent_id,action,engine,status,created_at,finished_at)
		SELECT 'tsk_history_'||n,'agt_history_'||((n-1)%200+1),'deploy',
		       (ARRAY['mihomo','xray','sing-box','ss-rust'])[((n-1)/200)%4+1],
		       'succeeded',now()-n*interval '1 second',now()-n*interval '1 second'
		FROM generate_series(1,200000) n;
		ANALYZE tasks; ANALYZE agents;`)
	if err != nil {
		tb.Fatal(err)
	}
	return base
}

func BenchmarkLocalDeploymentHistory(b *testing.B) {
	base := seedDeploymentHistory(b)
	ctx := context.Background()
	if _, err := base.LatestDeployments(ctx); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		got, err := base.LatestDeployments(ctx)
		if err != nil || len(got) != 800 {
			b.Fatalf("deployments=%d, err=%v", len(got), err)
		}
	}
}

const connectionDeploymentHistory = 1000

func seedNamedConnectionLogs(tb testing.TB, db *Store, agentID string) []core.CoreLogEntry {
	tb.Helper()
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `UPDATE agents SET capabilities='["xray"]',supported_capabilities='["xray"]' WHERE id=$1`, agentID); err != nil {
		tb.Fatal(err)
	}
	config, err := db.SaveAgentConfig(ctx, core.Config{AgentID: agentID, Engine: core.EngineXray, Name: "fixture", Content: `{"inbounds":[{"tag":"entry","protocol":"vless","port":8443}]}`}, 0)
	if err != nil {
		tb.Fatal(err)
	}
	at := time.Now().UTC().Add(-time.Minute).Truncate(time.Minute)
	if _, err := db.pool.Exec(ctx, `INSERT INTO tasks(id,agent_id,action,engine,config_id,config_version,status,created_at,finished_at)
		SELECT 'tsk_history_'||n,$1,'deploy','xray',$2,1,'succeeded',stamp,stamp
		FROM generate_series(1,$3::int) n CROSS JOIN LATERAL (SELECT $4::timestamptz-n*interval '1 minute' AS stamp) d`, agentID, config.ID, connectionDeploymentHistory, at); err != nil {
		tb.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `ANALYZE tasks`); err != nil {
		tb.Fatal(err)
	}
	entries := make([]core.CoreLogEntry, core.MaxCoreLogBatchEntries)
	for i := range entries {
		entries[i] = core.CoreLogEntry{Engine: core.EngineXray, Level: "warning", LoggedAt: at.Add(time.Duration(i) * time.Millisecond),
			Message: fmt.Sprintf("from 198.51.100.9:%d accepted tcp:example.invalid:443 [entry -> direct]", 10000+i)}
	}
	return entries
}

func prepareTrafficSamples(tb testing.TB, usages []core.PortTrafficUsage) time.Time {
	tb.Helper()
	at := core.UTCDate(usages[0].PeriodStart).Add(time.Hour)
	for i := range usages {
		u := &usages[i]
		start, end, err := core.TrafficPeriodAt(u.PeriodStart, core.TrafficCycleMonthly, at)
		if err != nil {
			tb.Fatal(err)
		}
		u.PeriodStart, u.PeriodEnd = start, end
		u.CounterEpoch = "0123456789abcdef0123456789abcdef"
		u.LifetimeReceivedBytes = u.ReceivedBytes
		u.CollectedAt = at
		u.Accounting = &core.TrafficAccounting{Source: "core-api", Inbound: "entry", ClientReceived: u.ReceivedBytes}
	}
	return at
}

// Exercise the actual upload and accounting paths. The other local database
// benchmarks intentionally retain the older, timestamp-less Agent fixtures.
func BenchmarkPostgresHotWrites(b *testing.B) {
	ctx := context.Background()
	b.Run("named-logs", func(b *testing.B) {
		db := openPerformanceStore(b)
		agent, _ := seedPerformanceAgent(b, db, 0)
		entries := seedNamedConnectionLogs(b, db, agent)
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			for j := range entries {
				port := 10000 + (i*len(entries)+j)%50000
				entries[j].Message = fmt.Sprintf("from 198.51.100.9:%d accepted tcp:example.invalid:443 [entry -> direct]", port)
			}
			batch := core.CoreLogBatch{ID: fmt.Sprintf("log_%016x", i+1), Entries: entries}
			if err := db.StoreCoreLogs(ctx, agent, batch); err != nil {
				b.Fatal(err)
			}
		}
	})
	for _, active := range []bool{false, true} {
		b.Run(fmt.Sprintf("traffic64/active=%t", active), func(b *testing.B) {
			db := openPerformanceStore(b)
			agent, usages := seedPerformanceAgent(b, db, 64)
			at := prepareTrafficSamples(b, usages)
			if err := db.UpdatePortTrafficUsage(ctx, agent, usages, at); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				at = at.Add(time.Second)
				for i := range usages {
					u := &usages[i]
					u.CollectedAt = at
					if active {
						u.ReceivedBytes++
						u.UsedBytes++
						u.LifetimeReceivedBytes++
						u.Accounting.ClientReceived++
					}
				}
				if err := db.UpdatePortTrafficUsage(ctx, agent, usages, at); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
