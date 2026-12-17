package trafficwire

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

// Run the actual websocket handshake and framing over an in-memory stream.
// This also keeps connection setup and socket buffering out of the benchmarks.
type snapshotPipe struct {
	*httptest.ResponseRecorder
	conn net.Conn
	peer *websocket.Conn
}

func (p *snapshotPipe) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return p.conn, bufio.NewReadWriter(bufio.NewReader(p.conn), bufio.NewWriter(p.conn)), nil
}

func (p *snapshotPipe) RoundTrip(req *http.Request) (*http.Response, error) {
	client, server := net.Pipe()
	p.conn = server
	peer, err := websocket.Accept(p, req, &websocket.AcceptOptions{Subprotocols: []string{Batched, Legacy}})
	if err != nil {
		client.Close()
		server.Close()
		return nil, err
	}
	p.peer = peer
	resp := p.Result()
	resp.Body = client
	return resp, nil
}

func snapshotPair(t testing.TB, protocol string) (*websocket.Conn, *websocket.Conn) {
	t.Helper()
	pipe := &snapshotPipe{ResponseRecorder: httptest.NewRecorder()}
	client, _, err := websocket.Dial(t.Context(), "ws://snapshot.test", &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: pipe}, Subprotocols: []string{protocol},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		client.CloseNow()
		pipe.peer.CloseNow()
	})
	client.SetReadLimit(core.MaxConfigEnvelopeBytes)
	pipe.peer.SetReadLimit(core.MaxCoreLogWireBytes)
	return client, pipe.peer
}

func BenchmarkTrafficSnapshot(b *testing.B) {
	for _, tc := range []struct{ count, width int }{{6400, 0}, {1024, 8192}} {
		rows := make([]core.PortTrafficUsage, tc.count)
		for i := range rows {
			rows[i] = core.PortTrafficUsage{PolicyID: fmt.Sprintf("trf_%016x", i), ReceivedBytes: uint64(i), EnforcementError: strings.Repeat("w", tc.width)}
		}
		msg := core.WireMessage{Type: core.WireMetrics, TrafficUsage: rows}
		for _, decode := range []bool{false, true} {
			b.Run(fmt.Sprintf("rows=%d/decode=%t", tc.count, decode), func(b *testing.B) {
				client, server := snapshotPair(b, Batched)
				ctx := b.Context()
				done := make(chan error, 1)
				go func() {
					defer server.CloseNow()
					for {
						if decode {
							var received core.WireMessage
							if err := Read(ctx, server, false, &received); err != nil {
								done <- err
								return
							}
							if len(received.TrafficUsage) != tc.count {
								done <- fmt.Errorf("received %d records", len(received.TrafficUsage))
								return
							}
						} else {
							_, r, err := server.Reader(ctx)
							if err != nil {
								done <- err
								return
							}
							n, err := io.Copy(io.Discard, r)
							if err != nil {
								done <- err
								return
							}
							if n > 128 { // The empty metrics commit is the only short frame.
								continue
							}
						}
						done <- nil
					}
				}()
				b.ReportAllocs()
				for b.Loop() {
					if err := Write(ctx, client, msg); err != nil {
						b.Fatal(err)
					}
					if err := <-done; err != nil {
						b.Fatal(err)
					}
				}
				client.CloseNow()
				<-done
			})
		}
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	client, server := snapshotPair(t, Batched)
	usage := make([]core.PortTrafficUsage, core.MaxTrafficPorts)
	for i := range usage {
		usage[i] = core.PortTrafficUsage{PolicyID: fmt.Sprintf("trf_%016x", i), UsedBytes: uint64(i)}
	}
	policies := make([]core.PortTrafficPolicy, core.LegacyTrafficPorts+1)
	for i := range policies {
		policies[i] = core.PortTrafficPolicy{ID: usage[i].PolicyID, Name: strings.Repeat("\"<&", 400)}
	}
	messages := []core.WireMessage{
		{Type: core.WireHello, TrafficPolicies: policies[:1]},
		{Type: core.WireHello, TrafficPolicies: policies[:core.LegacyTrafficPorts]},
		{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{TrafficUsage: usage[:1]}},
		{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{TrafficUsage: usage[:2], Version: "test"}},
		{Type: core.WireMetrics, TrafficUsage: usage[:1], TrafficSampledAt: time.Unix(500, 0).UTC()},
		{Type: core.WireHello, TrafficPolicies: policies, CompactTelemetry: true},
		{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{TrafficUsage: usage, Version: "test"}},
		{Type: core.WireMetrics, TrafficUsage: usage[:257], Metrics: &core.HostMetrics{}, TelemetryFullSync: true},
		{Type: core.WireResult, TrafficUsage: usage[:513], Result: &core.TaskResultEnvelope{TaskID: "settled"}},
	}
	for _, msg := range messages {
		from, to := client, server
		if msg.Type == core.WireHello {
			from, to = server, client
		}
		done := make(chan error, 1)
		go func() { done <- Write(ctx, from, msg) }()
		var received core.WireMessage
		if err := Read(ctx, to, msg.Type == core.WireHello, &received); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil || !reflect.DeepEqual(msg, received) {
			t.Fatalf("%s did not round trip: %v", msg.Type, err)
		}
	}
}

func TestSnapshotByteLimits(t *testing.T) {
	last := maxSnapshotBytes - core.MaxCoreLogWireBytes
	if checkPartSize(last, core.MaxCoreLogWireBytes) != nil || checkPartSize(last+1, core.MaxCoreLogWireBytes) == nil || checkPartSize(0, core.MaxCoreLogWireBytes+1) == nil {
		t.Fatal("individual and cumulative byte limits diverged")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client, server := snapshotPair(t, Batched)
	usage := make([]core.PortTrafficUsage, core.LegacyTrafficPorts+1)
	usage[0].EnforcementError = "a"
	part := core.WireMessage{Type: partType, BatchID: "trf_1234567890abcdef", TrafficTotal: len(usage), TrafficUsage: usage[:1]}
	header, err := json.Marshal(part)
	if err != nil {
		t.Fatal(err)
	}
	usage[0].EnforcementError = strings.Repeat("x", core.MaxCoreLogWireBytes-len(header)+1)
	msg := core.WireMessage{Type: core.WireMetrics, TrafficUsage: usage}
	done := make(chan error, 1)
	go func() { done <- Write(ctx, client, msg) }()
	for i := range 3 {
		_, data, err := server.Read(ctx)
		if err != nil || len(data) > core.MaxCoreLogWireBytes || i == 0 && len(data) != core.MaxCoreLogWireBytes {
			t.Fatalf("frame %d: size=%d err=%v", i, len(data), err)
		}
		var frame core.WireMessage
		if err := json.Unmarshal(data, &frame); err != nil {
			t.Fatal(err)
		}
		if i == 1 && (frame.TrafficOffset != 1 || len(frame.TrafficUsage) != core.LegacyTrafficPorts) {
			t.Fatalf("record on the byte boundary was lost: %d/%d", frame.TrafficOffset, len(frame.TrafficUsage))
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	usage[0].EnforcementError += "x"
	if err := Write(ctx, client, msg); err == nil || !strings.Contains(err.Error(), "record exceeds") {
		t.Fatalf("oversized record: %v", err)
	}
	if err := Write(ctx, client, core.WireMessage{Type: core.WireMetrics, TrafficUsage: make([]core.PortTrafficUsage, core.MaxTrafficPorts+1)}); err == nil {
		t.Fatal("oversized count accepted")
	}
}

func TestSnapshotRejectsPartialOrInvalidFrames(t *testing.T) {
	const part = `{"type":"traffic_part","batch_id":"trf_1234567890abcdef","traffic_total":2,"traffic_policies":[{}]}`
	for name, frames := range map[string][]string{
		"offset":     {part, part},
		"count":      {strings.Replace(part, `:2,`, `:65536,`, 1)},
		"incomplete": {strings.Replace(part, `:2,`, `:65535,`, 1)},
		"direction":  {strings.Replace(part, "traffic_policies", "traffic_usage", 1)},
		"mixed":      {strings.Replace(part, `"traffic_policies"`, `"traffic_usage":[{}],"traffic_policies"`, 1)},
		"task":       {strings.Replace(part, `"traffic_policies"`, `"task":{},"traffic_policies"`, 1)},
		"commit":     {strings.Replace(part, `:2,`, `:1,`, 1), `{"type":"hello","batch_id":"other"}`},
		"large":      {part + strings.Repeat(" ", core.MaxCoreLogWireBytes)},
		"dense":      {strings.Replace(part, "[{}]", "["+strings.Repeat("{},", core.LegacyTrafficPorts)+"{}]", 1)},
	} {
		t.Run(name, func(t *testing.T) {
			client, server := snapshotPair(t, Batched)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				defer server.CloseNow()
				for _, frame := range frames {
					if err := server.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
						done <- err
						return
					}
				}
				done <- nil
			}()
			prior := core.WireMessage{Type: core.WireHello, TrafficPolicies: []core.PortTrafficPolicy{{Port: 101}}}
			got := prior
			err := Read(ctx, client, true, &got)
			if err == nil || !reflect.DeepEqual(prior, got) {
				t.Fatal("invalid snapshot was published")
			}
			if name != "incomplete" && !strings.Contains(err.Error(), "traffic") {
				t.Fatalf("expected frame rejection, not a connection error: %v", err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSnapshotLegacyAndCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	client, server := snapshotPair(t, Legacy)
	done := make(chan error, 1)
	go func() {
		done <- server.Write(ctx, websocket.MessageText, []byte(`{"type":"hello","traffic_policies":[{"port":1}]}`))
	}()
	var got core.WireMessage
	if err := Read(ctx, client, true, &got); err != nil || len(got.TrafficPolicies) != 1 || !got.TrafficPolicies[0].AutoBlock || !got.TrafficPolicies[0].MonitoringEnabled {
		t.Fatalf("lost old policy defaults: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	legacy := core.WireMessage{Type: core.WireMetrics, TrafficUsage: make([]core.PortTrafficUsage, core.LegacyTrafficPorts)}
	go func() { done <- Write(ctx, client, legacy) }()
	var single core.WireMessage
	if err := wsjson.Read(ctx, server, &single); err != nil || !reflect.DeepEqual(single, legacy) {
		t.Fatalf("old reader cannot consume the full single frame: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	msg := core.WireMessage{Type: core.WireHello, TrafficPolicies: make([]core.PortTrafficPolicy, core.LegacyTrafficPorts+1)}
	go func() { done <- Write(ctx, server, msg) }()
	var notice core.WireMessage
	if err := wsjson.Read(ctx, client, &notice); err != nil || notice.Error != core.TrafficUpgradeRequired || <-done == nil {
		t.Fatalf("legacy upgrade notice: %+v %v", notice, err)
	}
	client, server = snapshotPair(t, Batched)
	go func() { done <- Write(ctx, server, msg) }()
	if _, _, err := client.Read(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("sender ignored cancellation: %v", err)
	}
	if err := Read(ctx, client, true, &got); !errors.Is(err, context.Canceled) || got.TrafficPolicies[0].Port != 1 {
		t.Fatalf("reader published an incomplete snapshot: %v", err)
	}
}
