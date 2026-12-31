//go:build linux

package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestWebSocketAppliesShortManagedMetricsIntervals(t *testing.T) {
	requireAgentRoot(t)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 16*time.Second)
	defer cancel()

	readCadence := func(conn *websocket.Conn) error {
		if err := wsjson.Write(ctx, conn, core.WireMessage{Type: core.WireHello}); err != nil {
			return err
		}
		var heartbeat core.WireMessage
		if err := wsjson.Read(ctx, conn, &heartbeat); err != nil {
			return err
		}
		if heartbeat.Heartbeat == nil || !slices.Contains(heartbeat.Heartbeat.Features, core.AgentFeatureShortMetricsIntervals) {
			return fmt.Errorf("Agent did not advertise the short interval policy")
		}
		for _, seconds := range []uint32{2, 3} {
			policy := core.DefaultPanelSettings().AgentPolicy()
			policy.MetricsIntervalSeconds = seconds
			started := time.Now()
			if err := wsjson.Write(ctx, conn, core.WireMessage{Type: core.WireAgentPolicy, AgentPolicy: &policy}); err != nil {
				return err
			}
			if seconds == 3 {
				// A log-only policy refresh must not defer the pending sample.
				time.Sleep(2 * time.Second)
				policy.CoreLogMaxMiB = 1
				if err := wsjson.Write(ctx, conn, core.WireMessage{Type: core.WireAgentPolicy, AgentPolicy: &policy}); err != nil {
					return err
				}
			}
			for {
				var message core.WireMessage
				if err := wsjson.Read(ctx, conn, &message); err != nil {
					return err
				}
				if message.Type == core.WireMetrics {
					want, elapsed := time.Duration(seconds)*time.Second, time.Since(started)
					if elapsed < want-400*time.Millisecond || elapsed > want+1500*time.Millisecond {
						return fmt.Errorf("policy %ds: first metrics frame arrived after %s", seconds, elapsed)
					}
					break
				}
			}
		}
		return nil
	}
	result := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"qcontrolhub.agent.v1"}})
		if err != nil {
			result <- err
			return
		}
		defer conn.CloseNow()
		result <- readCadence(conn)
	}))
	defer server.Close()
	client, err := NewClient(ClientConfig{ServerURL: server.URL, StatePath: filepath.Join(t.TempDir(), "state.json"),
		HeartbeatEvery: 30 * time.Second, MetricsEvery: 30 * time.Second}, testClientExecutor(t))
	if err != nil {
		t.Fatal(err)
	}
	client.traffic.backend = &fakeTrafficBackend{counters: map[string]uint64{}}
	client.creds = credentials{AgentID: "agt_0123456789abcdef", PrivateKey: authn.EncodePrivateKey(key)}
	done := make(chan error, 1)
	go func() { done <- client.runWebSocket(ctx) }()
	select {
	case err := <-result:
		if err != nil {
			t.Error(err)
		}
	case <-ctx.Done():
		t.Error(ctx.Err())
	}
	cancel()
	<-done
}

func TestRunWebSocketAppliesCapabilityGatedPublicIPProbeMessage(t *testing.T) {
	requireAgentRoot(t)
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	heartbeatSeen := make(chan core.HeartbeatRequest, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		if request.URL.Path == "/agent/v1/public-ip" {
			if _, err := authn.VerifyRequest(request, nil, publicKey, time.Now().UTC()); err != nil {
				t.Errorf("unsigned panel IP request: %v", err)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set(authn.HeaderNonce, request.Header.Get(authn.HeaderNonce))
			_, _ = w.Write([]byte("198.35.26.96"))
			return
		}
		connection, err := websocket.Accept(w, request, &websocket.AcceptOptions{Subprotocols: []string{"qcontrolhub.agent.v1"}})
		if err != nil {
			return
		}
		defer connection.Close(websocket.StatusNormalClosure, "test complete")
		if err := wsjson.Write(request.Context(), connection, core.WireMessage{Type: core.WireHello}); err != nil {
			return
		}
		var heartbeat core.WireMessage
		if err := wsjson.Read(request.Context(), connection, &heartbeat); err != nil || heartbeat.Type != core.WireHeartbeat || heartbeat.Heartbeat == nil {
			return
		}
		heartbeatSeen <- *heartbeat.Heartbeat
		probe := core.PublicIPProbeConfig{Enabled: true, InitialIP: "2001:4860:4860::8888", IntervalSeconds: 300}
		if err := wsjson.Write(request.Context(), connection, core.WireMessage{Type: core.WirePublicIPProbe, PublicIPProbe: &probe}); err != nil {
			return
		}
		var final core.WireMessage
		_ = wsjson.Read(request.Context(), connection, &final)
	}))
	defer server.Close()

	client, err := NewClient(ClientConfig{
		ServerURL: server.URL, StatePath: filepath.Join(t.TempDir(), "agent-state.json"),
		HeartbeatEvery: 30 * time.Second, MetricsEvery: 30 * time.Second,
	}, testClientExecutor(t))
	if err != nil {
		t.Fatalf("new Client: %v", err)
	}
	// WireHello applies traffic policies before the probe message. Keep this
	// protocol test independent of host nftables and package installation.
	client.traffic.backend = &fakeTrafficBackend{counters: map[string]uint64{}}
	client.creds = credentials{AgentID: "agt_0123456789abcdef", PrivateKey: authn.EncodePrivateKey(privateKey)}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- client.runWebSocket(ctx) }()

	select {
	case heartbeat := <-heartbeatSeen:
		found := false
		for _, feature := range heartbeat.Features {
			found = found || feature == core.AgentFeatureManagedPublicIPProbe
		}
		if !found {
			t.Fatalf("initial heartbeat features = %v; managed capability missing", heartbeat.Features)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for initial heartbeat")
	}
	for {
		v4, v6, source4, source6 := client.publicIP.SnapshotWithSources()
		if v4 == "198.35.26.96" && v6 == "2001:4860:4860::8888" && source4 == core.PublicIPProbeSourceControlPlane && source6 == source4 {
			break
		}
		select {
		case err := <-finished:
			t.Fatalf("WSS ended before managed config applied: %v", err)
		case <-ctx.Done():
			t.Fatal("managed public IP probe message was not applied")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	if err := <-finished; err != nil {
		t.Fatalf("runWebSocket after cancellation: %v", err)
	}
}

func TestWebSocketReconnectRetainsEnforcementUntilVerifiedPolicy(t *testing.T) {
	requireAgentRoot(t)
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	manager, _, policies, _ := sharedTrafficFixture(t)
	const id = "agt_0123456789abcdef"
	for i := range policies {
		policies[i].AgentID = id
	}
	if err := manager.SetPolicies(context.Background(), policies, id); err != nil {
		t.Fatal(err)
	}
	halted := make(chan string, 8)
	manager.haltShare = func(_ context.Context, _ core.Engine, share string) error { halted <- share; return nil }
	heartbeatSeen, verify := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"qcontrolhub.agent.v1"}})
		if err != nil {
			return
		}
		defer connection.Close(websocket.StatusNormalClosure, "test complete")
		pending := append([]core.PortTrafficPolicy(nil), policies...)
		for i := range pending {
			quota := *pending[i].SharedQuota
			quota.Revoked = true
			pending[i].SharedQuota = &quota
		}
		if wsjson.Write(r.Context(), connection, core.WireMessage{Type: core.WireHello, TrafficPolicies: pending, TrafficPoliciesPending: true}) != nil {
			return
		}
		var heartbeat core.WireMessage
		if wsjson.Read(r.Context(), connection, &heartbeat) != nil || heartbeat.Heartbeat == nil {
			return
		}
		close(heartbeatSeen)
		select {
		case <-verify:
		case <-r.Context().Done():
			return
		}
		// A genuine post-verification revocation must still stop the instance.
		if wsjson.Write(r.Context(), connection, core.WireMessage{Type: core.WireHello, TrafficPolicies: pending}) != nil {
			return
		}
		var last core.WireMessage
		_ = wsjson.Read(r.Context(), connection, &last)
	}))
	defer server.Close()
	client, err := NewClient(ClientConfig{ServerURL: server.URL, StatePath: filepath.Join(t.TempDir(), "state.json"), HeartbeatEvery: 30 * time.Second, MetricsEvery: 30 * time.Second}, testClientExecutor(t))
	if err != nil {
		t.Fatal(err)
	}
	client.traffic = manager
	client.creds = credentials{AgentID: id, PrivateKey: authn.EncodePrivateKey(key)}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	finished := make(chan error, 1)
	go func() { finished <- client.runWebSocket(ctx) }()
	select {
	case <-heartbeatSeen:
	case <-ctx.Done():
		t.Fatal("missing heartbeat")
	}
	select {
	case share := <-halted:
		t.Fatalf("provisional handshake stopped %s", share)
	case <-time.After(100 * time.Millisecond):
	}
	if usage := manager.Snapshot(); len(usage) != len(policies) || usage[0].Blocked || !usage[0].EnforcementAvailable {
		t.Fatalf("handshake discarded quota enforcement: %+v", usage)
	}
	close(verify)
	select {
	case <-halted:
	case <-ctx.Done():
		t.Fatal("verified revocation did not stop instance")
	}
	cancel()
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}
