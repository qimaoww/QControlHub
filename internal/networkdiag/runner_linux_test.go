//go:build linux

package networkdiag

import (
	"context"
	"encoding/json"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestBoundedServerAndDurableReplay(t *testing.T) {
	if _, err := exec.LookPath("iperf3"); err != nil {
		t.Skip("iperf3 unavailable")
	}
	cap := Capabilities(context.Background())
	if cap.Tools["iperf3"].Error != "" || len(cap.Addresses) == 0 {
		t.Skip("compatible iperf3 and node interface required")
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(cap.Addresses[0], "0"))
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	p := core.DiagnosticParameters{Tool: "iperf3", Protocol: "tcp", Provider: "disable-geoip", Count: 2, IntervalMS: 200, TimeoutMS: 200, MaxHops: 3, Size: 64, Port: port, Duration: 1, Streams: 1, Bandwidth: 1000000}
	c := core.DiagnosticCommand{ID: "ndg_local-server", SessionID: "ndg_local", Role: "server", Source: core.DiagnosticEndpoint{Address: cap.Addresses[0]}, Target: core.DiagnosticEndpoint{Address: cap.Addresses[0]}, Parameters: p, Deadline: time.Now().Add(30 * time.Second)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	path := filepath.Join(t.TempDir(), "journal")
	life := &sync.Mutex{}
	m, err := New(ctx, path, life)
	if err != nil {
		t.Fatal(err)
	}
	m.Apply([]core.DiagnosticCommand{c})
	wait := func(terminal bool) core.DiagnosticResult {
		t.Helper()
		until := time.Now().Add(15 * time.Second)
		for time.Now().Before(until) {
			r := m.Apply([]core.DiagnosticCommand{c})[0]
			if r.Terminal() == terminal && (terminal || r.State == "ready") {
				return r
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("server did not advance")
		return core.DiagnosticResult{}
	}
	r := wait(false)
	if !life.TryLock() {
		t.Fatal("ready server monopolized lifecycle mutex")
	}
	life.Unlock()
	// A second Agent cannot bypass admission against the same persisted identity.
	if other, e := New(ctx, path, life); e == nil {
		other.lock.Close()
		t.Fatal("duplicate Agent acquired journal")
	}
	c.Role = "stop"
	m.Apply([]core.DiagnosticCommand{c})
	r = wait(true)
	if !r.Cleaned || r.State != "canceled" {
		t.Fatalf("stop did not reap child: %+v", r)
	}
	c.Role = "server"
	if replay := m.Apply([]core.DiagnosticCommand{c})[0]; replay.State != r.State {
		t.Fatal("duplicate dispatch restarted server")
	}
	l, e := net.Listen("tcp", net.JoinHostPort(c.Source.Address, strings.Split(listener.Addr().String(), ":")[len(strings.Split(listener.Addr().String(), ":"))-1]))
	if e != nil {
		t.Fatal("server port not released", e)
	}
	l.Close()
	b, e := os.ReadFile(path)
	if e != nil || !json.Valid(b) {
		t.Fatal("terminal result was not durable", e)
	}
}

func TestCommandValidation(t *testing.T) {
	p := core.DiagnosticParameters{Tool: "mtr", Protocol: "tcp", Provider: "disable-geoip", Count: 2, IntervalMS: 200, TimeoutMS: 200, MaxHops: 3, Size: 64, Port: 443, Duration: 1, Streams: 1, Bandwidth: 1000}
	c := core.DiagnosticCommand{Role: "probe", Source: core.DiagnosticEndpoint{Address: "2001:db8::1"}, Target: core.DiagnosticEndpoint{Address: "2001:db8::2"}, Parameters: p}
	_, args, e := Args(c)
	if e != nil {
		t.Fatal(e)
	}
	if len(args) != 1 || args[0] != "network-trace-stream" {
		t.Fatalf("trace must use built-in stream: %v", args)
	}
	for _, target := range []string{"--help", "192.0.2.1\n--tcp", "127.0.0.1", "fe80::1%eth0"} {
		c.Target.Address = target
		if _, _, err := Args(c); err == nil {
			t.Errorf("accepted target %q", target)
		}
	}
	c.Target.Address = "2001:db8::2"
	c.Parameters.Size = 63
	if _, _, err := Args(c); err == nil {
		t.Fatal("accepted undersized IPv6 TCP packet")
	}
}

func TestIperfReverseClientArguments(t *testing.T) {
	p := core.DiagnosticParameters{Tool: "iperf3", Protocol: "tcp", Provider: "disable-geoip", Count: 1, IntervalMS: 200, TimeoutMS: 200, MaxHops: 3, Port: 5201, Size: 64, Duration: 1, Streams: 1, Reverse: true}
	c := core.DiagnosticCommand{Role: "client", Source: core.DiagnosticEndpoint{Address: "192.0.2.1"}, Target: core.DiagnosticEndpoint{Address: "192.0.2.2"}, Parameters: p, ByteLimit: 4096}
	for _, role := range []string{"client", "server"} {
		c.Role = role
		_, args, err := Args(c)
		if err != nil || slices.Contains(args, "--reverse") != (role == "client") || (role == "client" && !slices.Contains(args, "--bytes")) {
			t.Fatalf("role %s: %v, %v", role, args, err)
		}
	}
	p.Tool = "traceroute"
	if p.Validate(false) == nil {
		t.Fatal("accepted reverse on traceroute")
	}
}

func TestRestartReclaimsOnlyJournaledProcess(t *testing.T) {
	if _, err := exec.LookPath("iperf3"); err != nil {
		t.Skip("iperf3 unavailable")
	}
	start := func() *exec.Cmd {
		t.Helper()
		cmd := exec.Command("iperf3", "--server", "--port", "0")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if e := cmd.Start(); e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		return cmd
	}
	owned, other := start(), start()
	c := core.DiagnosticCommand{ID: "ndg_recovery-server", SessionID: "ndg_recovery", Role: "server"}
	path := filepath.Join(t.TempDir(), "journal")
	entries := map[string]*entry{c.ID: {PID: owned.Process.Pid, ProcessStart: processStart(owned.Process.Pid), BootID: bootID(), Command: c, Result: core.DiagnosticResult{ID: c.ID, State: "ready"}}}
	b, _ := json.Marshal(entries)
	if e := os.WriteFile(path, b, 0600); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m, e := New(ctx, path, &sync.Mutex{})
	if e != nil {
		t.Fatal(e)
	}
	r := m.Apply([]core.DiagnosticCommand{c})[0]
	if !r.Cleaned || r.State != "failed" {
		t.Fatalf("restart did not confirm reclaim: %+v", r)
	}
	if e := other.Process.Signal(syscall.Signal(0)); e != nil {
		t.Fatal("unrelated server was killed", e)
	}
}

func TestJournalRejectsForeignOrUnsafeState(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "journal")
	target := filepath.Join(dir, "other")
	if e := os.WriteFile(target, []byte("{}"), 0600); e != nil {
		t.Fatal(e)
	}
	if e := os.Symlink(target, path); e != nil {
		t.Fatal(e)
	}
	if _, e := New(context.Background(), path, &sync.Mutex{}); e == nil {
		t.Fatal("accepted symlinked process journal")
	}
}

func TestIdleServerExpiresAndKeepsUnrelatedListener(t *testing.T) {
	if _, e := exec.LookPath("iperf3"); e != nil {
		t.Skip("iperf3 unavailable")
	}
	caps := Capabilities(context.Background())
	if caps.Tools["iperf3"].Error != "" || len(caps.Addresses) == 0 {
		t.Skip("compatible iperf3/interface required")
	}
	listener, e := net.Listen("tcp", net.JoinHostPort(caps.Addresses[0], "0"))
	if e != nil {
		t.Fatal(e)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	unrelated, e := net.Listen("tcp", net.JoinHostPort(caps.Addresses[0], "0"))
	if e != nil {
		t.Fatal(e)
	}
	defer unrelated.Close()
	p := core.DiagnosticParameters{Tool: "iperf3", Protocol: "tcp", Provider: "disable-geoip", Count: 1, IntervalMS: 200, TimeoutMS: 200, MaxHops: 1, Size: 64, Port: port, Duration: 1, Streams: 1, Bandwidth: 1000000}
	c := core.DiagnosticCommand{ID: "ndg_idle-server", Role: "server", Source: core.DiagnosticEndpoint{Address: caps.Addresses[0]}, Target: core.DiagnosticEndpoint{Address: caps.Addresses[0]}, Parameters: p}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	ready := false
	r := runProcess(ctx, c, func() { ready = true }, func(int) error { return nil })
	if !ready || !r.Cleaned || !r.Terminal() {
		t.Fatalf("idle server: %+v ready=%v", r, ready)
	}
	released, e := net.Listen("tcp", net.JoinHostPort(c.Source.Address, strconv.Itoa(port)))
	if e != nil {
		t.Fatal("idle server leaked listener", e)
	}
	released.Close()
	if conn, e := net.DialTimeout("tcp", unrelated.Addr().String(), time.Second); e != nil {
		t.Fatal("unrelated listener closed", e)
	} else {
		conn.Close()
	}
}

func TestProviderReadinessAndSecretRedaction(t *testing.T) {
	t.Setenv("IPDBONE_API_ID", "")
	t.Setenv("IPDBONE_API_KEY", "")
	t.Setenv("NEXTTRACE_IPINFOLOCALPATH", filepath.Join(t.TempDir(), "missing.mmdb"))
	t.Setenv("NEXTTRACE_CHUNZHENURL", "http://127.0.0.1:1")
	c := Capabilities(context.Background())
	if c.Providers["IPInfo"] != "" || c.Providers["IPInsight"] != "" || c.Providers["ipdb.one"] == "" || c.Providers["IPInfoLocal"] == "" || c.Providers["chunzhen"] == "" {
		t.Fatalf("incorrect preparation: %+v", c.Providers)
	}
	t.Setenv("IPDBONE_API_ID", "task-provider-id")
	t.Setenv("IPDBONE_API_KEY", "task-provider-secret")
	if got := redactProviderSecrets(map[string]any{"message": "error task-provider-secret task-provider-id"}).(map[string]any)["message"]; got != "error [redacted] [redacted]" {
		t.Fatalf("credential escaped: %s", got)
	}
	p := core.DiagnosticParameters{Tool: "traceroute", Protocol: "icmp", Provider: "DN42", Count: 1, IntervalMS: 200, TimeoutMS: 200, MaxHops: 2, Size: 64, Port: 443, Duration: 1, Streams: 1, Bandwidth: 1000}
	_, args, e := Args(core.DiagnosticCommand{Role: "probe", Source: core.DiagnosticEndpoint{Address: "192.0.2.1"}, Target: core.DiagnosticEndpoint{Address: "192.0.2.2"}, Parameters: p})
	if e != nil || len(args) != 1 || args[0] != "network-trace-stream" || p.Provider != "DN42" {
		t.Fatalf("DN42 silently replaced: %v %v", args, e)
	}
}

func TestUnconfirmedCleanupBlocksNewWork(t *testing.T) {
	caps := Capabilities(context.Background())
	if len(caps.Addresses) == 0 {
		t.Skip("node interface required")
	}
	old := core.DiagnosticCommand{ID: "ndg_uncertain-server", SessionID: "ndg_uncertain", Role: "server"}
	path := filepath.Join(t.TempDir(), "journal")
	data, _ := json.Marshal(map[string]*entry{old.ID: {Command: old, PID: os.Getpid(), ProcessStart: processStart(os.Getpid()), Result: core.DiagnosticResult{ID: old.ID, State: "failed", Cleaned: false}}})
	if e := os.WriteFile(path, data, 0600); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m, e := New(ctx, path, &sync.Mutex{})
	if e != nil {
		t.Fatal(e)
	}
	p := core.DiagnosticParameters{Tool: "ping", Protocol: "icmp", Provider: "disable-geoip", Count: 1, IntervalMS: 200, TimeoutMS: 200, MaxHops: 1, Size: 64, Port: 443, Duration: 1, Streams: 1, Bandwidth: 1000}
	c := core.DiagnosticCommand{ID: "ndg_next-forward", SessionID: "ndg_next", Role: "probe", Source: core.DiagnosticEndpoint{Address: caps.Addresses[0]}, Target: core.DiagnosticEndpoint{Address: "198.51.100.2"}, Parameters: p, Deadline: time.Now().Add(time.Minute)}
	r := m.Apply([]core.DiagnosticCommand{c})[0]
	if r.State != "failed" || !strings.Contains(r.Error, "其他网络诊断") || !m.Active() {
		t.Fatalf("uncertain process ownership did not block new work: %+v", r)
	}
}

func TestAutomaticPreparationCanStopAndDoesNotReplay(t *testing.T) {
	caps := Capabilities(context.Background())
	if len(caps.Addresses) == 0 {
		t.Skip("node interface required")
	}
	t.Setenv("PATH", t.TempDir()) // iperf3 is genuinely absent from executable lookup.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	life := &sync.Mutex{}
	m, err := New(ctx, filepath.Join(t.TempDir(), "journal"), life)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	var calls int
	m.Prepare = func(ctx context.Context, tool string) error {
		calls++
		if tool != "iperf3" {
			t.Errorf("unexpected install %s", tool)
		}
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	p := core.DiagnosticParameters{Tool: "iperf3", Protocol: "tcp", Provider: "disable-geoip", Count: 1, IntervalMS: 200, TimeoutMS: 200, MaxHops: 1, Size: 64, Port: 5201, Duration: 1, Streams: 1}
	c := core.DiagnosticCommand{ID: "ndg_prepare-client", SessionID: "ndg_prepare", Role: "client", Source: core.DiagnosticEndpoint{Address: caps.Addresses[0]}, Target: core.DiagnosticEndpoint{Address: "192.0.2.1"}, Parameters: p, Deadline: time.Now().Add(time.Minute)}
	m.Apply([]core.DiagnosticCommand{c})
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("installation did not start")
	}
	if got := m.Apply([]core.DiagnosticCommand{c})[0]; got.Stage != "installing" {
		t.Fatalf("missing installation state: %+v", got)
	}
	stop := c
	stop.Role = "stop"
	m.Apply([]core.DiagnosticCommand{stop})
	until := time.Now().Add(5 * time.Second)
	for time.Now().Before(until) {
		r := m.Apply([]core.DiagnosticCommand{c})[0]
		if r.Terminal() {
			if r.State != "canceled" || !r.Cleaned || calls != 1 {
				t.Fatalf("installation replayed or did not stop: %+v calls=%d", r, calls)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("stop blocked behind installation lifecycle lock")
}

func TestTopologyPingRequiresASecondCompleteLossRound(t *testing.T) {
	for _, tc := range []struct {
		name, state, message string
		topology             bool
		replies              int
		confirmed            bool
	}{
		{name: "verified zero replies", state: "succeeded", topology: true, confirmed: true},
		{name: "reply during confirmation", state: "succeeded", topology: true, replies: 1},
		{name: "failed confirmation", state: "failed", topology: true, message: "socket error"},
		{name: "ordinary manual ping", state: "succeeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rounds := 0
			c := core.DiagnosticCommand{TopologyPing: tc.topology, Parameters: core.DiagnosticParameters{Count: 5}}
			got := measurePing(context.Background(), c, func(_ context.Context, _ core.DiagnosticCommand, count int) (core.DiagnosticResult, pingReport) {
				rounds++
				switch rounds {
				case 1:
					if count != 5 {
						t.Fatalf("initial probe count = %d", count)
					}
					return core.DiagnosticResult{State: "succeeded"}, pingReport{Sent: count}
				case 2:
					if count != 3 {
						t.Fatalf("confirmation count = %d", count)
					}
					return core.DiagnosticResult{State: tc.state, Error: tc.message}, pingReport{Sent: count, Received: tc.replies, Reached: tc.replies > 0}
				default:
					t.Fatal("unexpected additional probe round")
					return core.DiagnosticResult{}, pingReport{}
				}
			})
			var report pingReport
			if err := json.Unmarshal(got.Output, &report); err != nil || report.VerifiedLoss != tc.confirmed ||
				got.State != tc.state || report.Reached != (tc.replies > 0) ||
				(tc.topology && (rounds != 2 || report.Sent != 8)) || (!tc.topology && rounds != 1) {
				t.Fatalf("run = %+v, report = %+v, error = %v", got, report, err)
			}
		})
	}
}

func TestTopologyReceiptSurvivesRestartUntilMatchingAck(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	path := filepath.Join(t.TempDir(), "journal.json")
	m, err := New(ctx, path, &sync.Mutex{})
	if err != nil {
		t.Fatal(err)
	}
	const id = "ndg_receipt-forward"
	now := time.Now()
	command := core.DiagnosticCommand{ID: id, TopologyPing: true, Deadline: now.Add(time.Minute)}
	result := core.DiagnosticResult{ID: id, State: "succeeded", Sequence: 2, Cleaned: true, At: now}
	m.mu.Lock()
	err = m.record(&entry{Command: command, Result: result}, now)
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	const rejectedID = "ndg_rejected-forward"
	rejected := m.Apply([]core.DiagnosticCommand{{
		ID: rejectedID, SessionID: "ndg_rejected", Role: "probe", TopologyPing: true,
		Deadline: now.Add(time.Minute), Parameters: core.DiagnosticParameters{Tool: "ping"},
	}})
	if len(rejected) != 1 || rejected[0].State != "failed" || !rejected[0].Cleaned || rejected[0].Sequence != 1 {
		t.Fatalf("rejected probe did not produce a sequenced receipt: %+v", rejected)
	}
	select {
	case <-m.TopologyReceiptsReady():
	default:
		t.Fatal("rejected probe did not notify the delivery loop")
	}
	cancel()

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	for until := time.Now().Add(2 * time.Second); ; {
		m, err = New(ctx2, path, &sync.Mutex{})
		if err == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if pending := m.PendingTopologyReceipts(); len(pending) != 2 || pending[0].ID != id || pending[0].Sequence != 2 ||
		pending[1].ID != rejectedID || pending[1].Sequence != 1 {
		t.Fatalf("unacknowledged receipt lost on restart: %+v", pending)
	}
	if err := m.AcknowledgeTopologyReceipt(core.TopologyProbeAck{ID: rejectedID, Sequence: 1}); err != nil {
		t.Fatalf("acknowledge rejected probe: %v", err)
	}
	if err := m.AcknowledgeTopologyReceipt(core.TopologyProbeAck{ID: id, Sequence: 1}); err != nil || len(m.PendingTopologyReceipts()) != 1 {
		t.Fatalf("stale acknowledgment retired a newer receipt: %v", err)
	}
	if err := m.AcknowledgeTopologyReceipt(core.TopologyProbeAck{ID: id, Sequence: 2}); err != nil || len(m.PendingTopologyReceipts()) != 0 {
		t.Fatalf("matching acknowledgment did not retire receipt: %v", err)
	}
	raw, err := os.ReadFile(path)
	var entries map[string]entry
	if err != nil || json.Unmarshal(raw, &entries) != nil || !entries[id].TopologyAcknowledged || !entries[rejectedID].TopologyAcknowledged {
		t.Fatalf("acknowledgment was not durable: %v", err)
	}
}
