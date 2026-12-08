//go:build linux

package networkdiag

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestFullDiagnosticJournalMakesRoomForNewCommands(t *testing.T) {
	now := time.Now().UTC()
	entries := make(map[string]*entry)
	for i := range diagnosticJournalLimit {
		c := core.DiagnosticCommand{
			ID: fmt.Sprintf("ndg_old_%03d", i), Role: "probe", Deadline: now.Add(-time.Minute),
		}
		r := core.DiagnosticResult{ID: c.ID, State: "succeeded", Cleaned: true, At: now.Add(-time.Duration(diagnosticJournalLimit-i) * time.Minute)}
		entries[c.ID] = &entry{Command: c, Result: r}
	}
	replay := entries["ndg_old_000"]
	replay.Command.Deadline = now.Add(time.Minute)
	recent := entries["ndg_old_001"]
	recent.Result.At = now
	evict := entries["ndg_old_002"].Command
	path := filepath.Join(t.TempDir(), "journal")
	encoded, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m, err := New(ctx, path, &sync.Mutex{})
	if err != nil {
		t.Fatal(err)
	}

	// Use a real start command. Holding the lifecycle lock prevents network
	// I/O without bypassing command validation, journal admission or replay.
	addresses := Capabilities(ctx).Addresses
	if len(addresses) == 0 {
		t.Skip("node interface required")
	}
	c := core.DiagnosticCommand{
		ID: "ndg_new-forward", SessionID: "ndg_new", Role: "probe", Deadline: now.Add(time.Minute),
		Source:     core.DiagnosticEndpoint{Address: addresses[0]},
		Target:     core.DiagnosticEndpoint{Address: "192.0.2.1"},
		Parameters: core.DiagnosticParameters{Tool: "ping", Protocol: "icmp", Provider: "disable-geoip", Count: 1, IntervalMS: 200, TimeoutMS: 200, MaxHops: 1, Size: 56, Port: 443, Duration: 1, Streams: 1},
	}
	m.life.Lock()
	got := m.Apply([]core.DiagnosticCommand{c})[0]
	m.life.Unlock()
	if got.Error != "节点正在执行部署或升级" {
		t.Fatalf("new probe was not admitted to the journal: %+v", got)
	}
	stop := c
	stop.ID, stop.Role = "ndg_stopped-forward", "stop"
	if got := m.Apply([]core.DiagnosticCommand{stop})[0]; got.State != "canceled" {
		t.Fatalf("stop was not recorded: %+v", got)
	}

	encoded, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]*entry
	if err := json.Unmarshal(encoded, &saved); err != nil {
		t.Fatal(err)
	}
	if len(saved) != diagnosticJournalLimit || saved[evict.ID] != nil || saved["ndg_old_003"] != nil {
		t.Fatal("journal did not retain its bound and retire the oldest eligible results")
	}
	for _, id := range []string{replay.Command.ID, recent.Command.ID, c.ID, stop.ID} {
		if saved[id] == nil {
			t.Errorf("lost journal record %s", id)
		}
	}
	if got := m.Apply([]core.DiagnosticCommand{replay.Command})[0]; got.State != "succeeded" {
		t.Fatalf("recent command did not replay its original result: %+v", got)
	}
	if got := m.Apply([]core.DiagnosticCommand{evict})[0]; !got.Terminal() {
		t.Fatalf("expired command was restarted: %+v", got)
	}
}

func TestDiagnosticJournalProtectsRunningAndUncleanedEntries(t *testing.T) {
	now := time.Now().UTC()
	m := &Manager{entries: make(map[string]*entry)}
	for i := range diagnosticJournalLimit {
		c := core.DiagnosticCommand{ID: fmt.Sprintf("ndg_protected_%03d", i), Deadline: now.Add(-time.Hour)}
		r := core.DiagnosticResult{ID: c.ID, State: "failed", At: now.Add(-time.Hour)}
		if i%2 == 0 {
			r.State, r.Cleaned = "running", true
		}
		m.entries[c.ID] = &entry{Command: c, Result: r}
	}
	c := core.DiagnosticCommand{ID: "ndg_next"}
	if err := m.record(&entry{Command: c}, now); err != errDiagnosticJournalFull {
		t.Fatalf("protected entries did not prevent admission: %v", err)
	}

	old := m.entries["ndg_protected_001"]
	old.Result.Cleaned = true
	m.path = filepath.Join(t.TempDir(), "journal")
	if err := os.Mkdir(m.path+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if err := m.record(&entry{Command: c}, now); err == nil || err == errDiagnosticJournalFull {
		t.Fatalf("expected a write error after retirement, got %v", err)
	}
	if m.entries[old.Command.ID] != old || m.entries[c.ID] != nil || len(m.entries) != diagnosticJournalLimit {
		t.Fatal("failed journal write did not restore the previous entries")
	}
}

func TestIndependentTopologyPingsDoNotTakeDeploymentLock(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addresses := Capabilities(ctx).Addresses
	if len(addresses) == 0 {
		t.Skip("node interface required")
	}
	life := &sync.Mutex{}
	manager, err := New(ctx, filepath.Join(t.TempDir(), "journal"), life)
	if err != nil {
		t.Fatal(err)
	}
	source := core.DiagnosticEndpoint{Address: addresses[0]}
	params := core.DiagnosticParameters{
		Tool: "ping", Protocol: "icmp", Provider: "disable-geoip", Count: 2, IntervalMS: 200,
		TimeoutMS: 200, MaxHops: 1, Size: 56, Port: 443, Duration: 1, Streams: 1,
	}
	commands := make([]core.DiagnosticCommand, 0, core.MaxConcurrentTopologyPings+2)
	for i := range core.MaxConcurrentTopologyPings + 2 {
		id := fmt.Sprintf("ndg_fixture_%02d", i)
		commands = append(commands, core.DiagnosticCommand{
			ID: id + "-forward", SessionID: id, IndependentTopologyPing: i > 0, Role: "probe",
			Source: source, Target: source, Parameters: params, Deadline: time.Now().Add(3 * time.Second),
		})
	}
	life.Lock()
	results := manager.Apply(commands)
	life.Unlock()
	if results[0].Error != "节点正在执行部署或升级" {
		t.Fatalf("foreground diagnostic bypassed the deployment lock: %+v", results[0])
	}
	for _, result := range results[1 : len(results)-1] {
		if result.State != "running" {
			t.Fatalf("topology ping was blocked by a deployment or another topology ping: %+v", result)
		}
	}
	if last := results[len(results)-1]; last.Error != "节点拓扑探测并发已满" || !last.Cleaned {
		t.Fatalf("topology concurrency limit not enforced: %+v", last)
	}
	if manager.Active() {
		t.Fatal("independent topology pings still block deployment or upgrade")
	}
	cancel()
	manager.wg.Wait()
}
