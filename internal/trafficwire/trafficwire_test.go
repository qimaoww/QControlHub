package trafficwire

import (
	"context"
	"fmt"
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

func TestBatchedTrafficTransfer(t *testing.T) {
	policies := make([]core.PortTrafficPolicy, core.LegacyTrafficPorts+1)
	usage := make([]core.PortTrafficUsage, len(policies))
	for i := range policies {
		id := fmt.Sprintf("trf_%016x", i)
		policies[i] = core.PortTrafficPolicy{ID: id, Port: i + 1}
		usage[i] = core.PortTrafficUsage{PolicyID: id, ReceivedBytes: uint64(i)}
	}
	hello := core.WireMessage{Type: core.WireHello, TrafficPolicies: policies, CompactTelemetry: true}
	messages := []core.WireMessage{
		{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{Version: "test", TrafficUsage: usage}},
		{Type: core.WireMetrics, TelemetryFullSync: true, Metrics: &core.HostMetrics{}, TrafficUsage: usage},
		{Type: core.WireResult, Result: &core.TaskResultEnvelope{TaskID: "test"}, TrafficUsage: usage},
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{Batched}})
		if err != nil {
			done <- err
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(core.MaxCoreLogWireBytes)
		if err = Write(ctx, conn, hello); err != nil {
			done <- err
			return
		}
		for _, want := range messages {
			var got core.WireMessage
			if err = Read(ctx, conn, false, &got); err != nil {
				done <- err
				return
			}
			if !reflect.DeepEqual(got, want) {
				done <- fmt.Errorf("incomplete %s", want.Type)
				return
			}
		}
		done <- nil
	}))
	defer server.Close()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), &websocket.DialOptions{Subprotocols: []string{Batched, Legacy}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(core.MaxCoreLogWireBytes)
	var got core.WireMessage
	if err = Read(ctx, conn, true, &got); err != nil || !reflect.DeepEqual(got, hello) {
		t.Fatalf("complete policy snapshot: %d %v", len(got.TrafficPolicies), err)
	}
	for _, msg := range messages {
		if err := Write(ctx, conn, msg); err != nil {
			t.Fatal(err)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestInterruptedAndOutOfOrderPoliciesPreserveActiveSet(t *testing.T) {
	for _, mode := range []string{"disconnect", "offset", "commit", "legacy"} {
		t.Run(mode, func(t *testing.T) {
			protocol := Batched
			if mode == "legacy" {
				protocol = Legacy
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{protocol}})
				if err != nil {
					return
				}
				defer conn.CloseNow()
				part := core.WireMessage{Type: partType, BatchID: "trf_1234567890abcdef", TrafficTotal: 2, TrafficPolicies: []core.PortTrafficPolicy{{Port: 1}}}
				if err = wsjson.Write(r.Context(), conn, part); err != nil {
					return
				}
				switch mode {
				case "offset":
					_ = wsjson.Write(r.Context(), conn, part)
				case "commit":
					part.TrafficOffset = 1
					_ = wsjson.Write(r.Context(), conn, part)
					_ = wsjson.Write(r.Context(), conn, core.WireMessage{Type: core.WireHello, BatchID: "another"})
				}
			}))
			defer server.Close()
			conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), &websocket.DialOptions{Subprotocols: []string{protocol}})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.CloseNow()
			prior := core.WireMessage{Type: core.WireHello, TrafficPolicies: []core.PortTrafficPolicy{{Port: 123}}}
			got := prior
			if err := Read(t.Context(), conn, true, &got); err == nil || !reflect.DeepEqual(prior, got) {
				t.Fatalf("partial snapshot published: %+v %v", got, err)
			}
		})
	}
}
