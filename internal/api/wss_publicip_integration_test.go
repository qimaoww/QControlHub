package api

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/jackc/pgx/v5"
	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

func TestAgentPublicIPRequiresUnambiguousPublicPeer(t *testing.T) {
	for _, tc := range []struct {
		name, remote, forwarded, want string
		disabled                      bool
	}{
		{"direct", "198.35.26.96:4023", "", "198.35.26.96", false},
		{"untrusted proxy", "198.35.26.96:4023", "198.35.26.97", "", false},
		{"relay", "104.16.0.1:4023", "", "", false},
		{"private", "10.0.0.1:4023", "", "", false},
		{"disabled", "198.35.26.96:4023", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := &Server{publicIPProbe: core.PublicIPProbeConfig{Enabled: !tc.disabled}}
			req := httptest.NewRequest(http.MethodGet, "/agent/v1/public-ip", nil)
			req.RemoteAddr = tc.remote
			if tc.forwarded != "" {
				req.Header.Set("X-Forwarded-For", tc.forwarded)
			}
			w := httptest.NewRecorder()
			server.agentPublicIP(w, req)
			if w.Body.String() != tc.want || (tc.want == "") != (w.Code == http.StatusNoContent) {
				t.Fatalf("unexpected panel result: %d %q", w.Code, w.Body.String())
			}
		})
	}
}

func TestWSSManagedPublicIPProbeUsesCurrentSessionCapabilityWithPostgreSQL(t *testing.T) {
	databaseURL := os.Getenv("QCH_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("QCH_TEST_DATABASE_URL is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dataStore, err := store.Open(ctx, databaseURL, true)
	if err != nil {
		t.Fatalf("open PostgreSQL: %v", err)
	}
	defer dataStore.Close()

	trustedProxies, err := authn.ParseTrustedProxies([]string{"127.0.0.1/32"})
	if err != nil {
		t.Fatalf("parse trusted proxy fixture: %v", err)
	}
	handler := New(dataStore, Config{
		AdminToken: strings.Repeat("p", 48), TrustedProxies: trustedProxies,
		AgentBinary: []byte("test-agent-binary"), AgentVersion: "test-version",
		PublicIPProbe: core.PublicIPProbeConfig{
			Enabled:         true,
			IntervalSeconds: 300,
		},
	}).Handler()
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/agent/v1/connect" {
			r.Header.Set("X-Forwarded-For", "198.35.26.96, 172.69.135.152")
			r.Header.Set("CF-Connecting-IP", "198.35.26.96")
		}
		handler.ServeHTTP(w, r)
	}))
	defer httpServer.Close()

	agentID, privateKey := enrollWSSTestSourceAgent(t, ctx, httpServer.URL, databaseURL, dataStore, "wss-public-ip-capability")
	// A probe is a separate signed request. It must not replace the WSS
	// connection or trust arbitrary forwarded chains.
	check := func(request *http.Request, status int, address string) {
		t.Helper()
		response, err := httpServer.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		contents, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != status || response.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("probe status = %d, want %d, err = %v", response.StatusCode, status, err)
		}
		if status < 300 && (response.Header.Get(authn.HeaderNonce) != request.Header.Get(authn.HeaderNonce) || response.Header.Get("CDN-Cache-Control") != "no-store") {
			t.Error("signed address response lacks cache protection")
		}
		if status < 300 && string(contents) != address {
			t.Errorf("wrong panel observation: %q", contents)
		}
	}
	request, _ := http.NewRequestWithContext(ctx, http.MethodGet, httpServer.URL+"/agent/v1/public-ip", nil)
	check(request, http.StatusUnauthorized, "")
	for _, tc := range []struct {
		chain  string
		status int
		want   string
	}{
		{"198.35.26.96", 200, "198.35.26.96"},
		{"2001:4860:4860::8888", 200, "2001:4860:4860::8888"},
		{"10.0.0.1", 204, ""},
		{"198.35.26.96, 198.35.26.99", 204, ""},
		{"", 204, ""},
	} {
		request.Header.Set("X-Forwarded-For", tc.chain)
		if err := authn.SignRequest(request, nil, agentID, privateKey, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		check(request, tc.status, tc.want)
	}
	request.Header.Set("X-Forwarded-For", "242.1.2.3, 2606:4700::1")
	request.Header.Set("CF-Connecting-IP", "242.1.2.3")
	request.Header.Set("CF-Connecting-IPv6", "2001:4860:4860::8844")
	if err := authn.SignRequest(request, nil, agentID, privateKey, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	check(request, http.StatusOK, "2001:4860:4860::8844")
	check(request, http.StatusUnauthorized, "") // replay
	connection := dialPublicIPProbeWSS(t, ctx, httpServer.URL, agentID, privateKey)
	defer connection.Close(websocket.StatusNormalClosure, "test complete")

	managedMetrics := core.HostMetrics{
		PublicIPv4: "198.35.26.96", PublicIPv4Source: core.PublicIPProbeSourceControlPlane,
		PublicIPv6: "2001:4860:4860::8888", PublicIPv6Source: core.PublicIPProbeSourceControlPlane,
	}
	// Metrics-only traffic before the current connection's first complete
	// heartbeat cannot inherit the enrollment or previous session's features.
	if err := wsjson.Write(ctx, connection, core.WireMessage{Type: core.WireMetrics, Metrics: &managedMetrics}); err != nil {
		t.Fatalf("write pre-heartbeat metrics: %v", err)
	}
	waitRawPublicIPProbeRowAPI(t, ctx, databaseURL, agentID, "", "", "", "", nil)

	// The first capable heartbeat establishes this session's capability but
	// precedes configuration delivery, so managed values in that same envelope
	// are still untrusted.
	if err := wsjson.Write(ctx, connection, core.WireMessage{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{
		Version: "capable-v2", Features: []string{core.AgentFeatureManagedPublicIPProbe}, Metrics: &managedMetrics,
	}}); err != nil {
		t.Fatalf("write capable heartbeat: %v", err)
	}
	var probeConfig core.WireMessage
	if err := wsjson.Read(ctx, connection, &probeConfig); err != nil {
		t.Fatalf("read managed probe config: %v", err)
	}
	if probeConfig.Type != core.WirePublicIPProbe || probeConfig.PublicIPProbe == nil || !probeConfig.PublicIPProbe.Enabled || probeConfig.PublicIPProbe.InitialIP != "198.35.26.96" {
		t.Fatalf("managed probe message = %+v", probeConfig)
	}
	waitRawPublicIPProbeRowAPI(t, ctx, databaseURL, agentID, "", "", "", "", []string{core.AgentFeatureManagedPublicIPProbe})

	// Once the config was delivered, metrics-only and complete heartbeat paths
	// both accept the two explicitly configured families.
	if err := wsjson.Write(ctx, connection, core.WireMessage{Type: core.WireMetrics, Metrics: &managedMetrics}); err != nil {
		t.Fatalf("write trusted metrics: %v", err)
	}
	waitRawPublicIPProbeRowAPI(t, ctx, databaseURL, agentID, "198.35.26.96", core.PublicIPProbeSourceControlPlane, "2001:4860:4860::8888", core.PublicIPProbeSourceControlPlane, nil)
	if err := wsjson.Write(ctx, connection, core.WireMessage{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{
		Version: "capable-v2", Features: []string{core.AgentFeatureManagedPublicIPProbe}, Metrics: &managedMetrics,
	}}); err != nil {
		t.Fatalf("write stable capable heartbeat: %v", err)
	}
	waitRawPublicIPProbeRowAPI(t, ctx, databaseURL, agentID, "198.35.26.96", core.PublicIPProbeSourceControlPlane, "2001:4860:4860::8888", core.PublicIPProbeSourceControlPlane, []string{core.AgentFeatureManagedPublicIPProbe})

	// An in-session downgrade is persisted fail closed and forces a reconnect;
	// the current connection can no longer use its previously delivered config.
	if err := wsjson.Write(ctx, connection, core.WireMessage{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{
		Version: "legacy", Metrics: &managedMetrics,
	}}); err != nil {
		t.Fatalf("write downgraded heartbeat: %v", err)
	}
	waitRawPublicIPProbeRowAPI(t, ctx, databaseURL, agentID, "", "", "", "", []string{})
	var closed core.WireMessage
	if err := wsjson.Read(ctx, connection, &closed); websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
		t.Fatalf("downgraded connection close status = %v, want policy violation", err)
	}

	// A legacy reconnect starts without managed config. Its pre-heartbeat
	// managed metrics remain rejected, while the v1 missing-source local probe
	// compatibility path survives. A queued task is the next server message,
	// proving no managed config was inserted before it.
	legacy := dialPublicIPProbeWSS(t, ctx, httpServer.URL, agentID, privateKey)
	defer legacy.Close(websocket.StatusNormalClosure, "test complete")
	if err := wsjson.Write(ctx, legacy, core.WireMessage{Type: core.WireMetrics, Metrics: &managedMetrics}); err != nil {
		t.Fatalf("write legacy pre-heartbeat metrics: %v", err)
	}
	waitRawPublicIPProbeRowAPI(t, ctx, databaseURL, agentID, "", "", "", "", nil)
	task, err := dataStore.CreateTask(ctx, core.TaskRequest{AgentID: agentID, Action: core.ActionStatus, Engine: core.EngineMihomo})
	if err != nil {
		t.Fatalf("create legacy dispatch sentinel: %v", err)
	}
	legacyMetrics := core.HostMetrics{
		PublicIPv4: "198.35.26.96",
		PublicIPv6: "2001:4860:4860::8888", PublicIPv6Source: core.PublicIPProbeSourceControlPlane,
	}
	if err := wsjson.Write(ctx, legacy, core.WireMessage{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{
		Version: "legacy", Features: []string{"managed-public-ip-probe-v1"}, Metrics: &legacyMetrics,
	}}); err != nil {
		t.Fatalf("write legacy heartbeat: %v", err)
	}
	var dispatched core.WireMessage
	if err := wsjson.Read(ctx, legacy, &dispatched); err != nil {
		t.Fatalf("read legacy task sentinel: %v", err)
	}
	if dispatched.Type != core.WireTask || dispatched.Task == nil || dispatched.Task.ID != task.ID {
		t.Fatalf("legacy next message = %+v; want task %s and no managed config", dispatched, task.ID)
	}
	waitRawPublicIPProbeRowAPI(t, ctx, databaseURL, agentID, "198.35.26.96", "", "", "", []string{"managed-public-ip-probe-v1"})
}

func TestWSSManagedAgentPolicyDeliversValidPolicyWithPostgreSQL(t *testing.T) {
	databaseURL := os.Getenv("QCH_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("QCH_TEST_DATABASE_URL is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dataStore, err := store.Open(ctx, databaseURL, true)
	if err != nil {
		t.Fatalf("open PostgreSQL: %v", err)
	}
	defer dataStore.Close()

	httpServer := httptest.NewServer(New(dataStore, Config{AdminToken: strings.Repeat("m", 48)}).Handler())
	defer httpServer.Close()
	agentID, privateKey := enrollWSSTestSourceAgent(t, ctx, httpServer.URL, databaseURL, dataStore, "wss-managed-policy")
	connection := dialPublicIPProbeWSS(t, ctx, httpServer.URL, agentID, privateKey)
	defer connection.Close(websocket.StatusNormalClosure, "test complete")
	if err := wsjson.Write(ctx, connection, core.WireMessage{Type: core.WireHeartbeat, Heartbeat: &core.HeartbeatRequest{
		Version: "managed-policy-v1", Features: []string{core.AgentFeatureManagedPolicy},
	}}); err != nil {
		t.Fatalf("write managed-policy heartbeat: %v", err)
	}
	var message core.WireMessage
	if err := wsjson.Read(ctx, connection, &message); err != nil {
		t.Fatalf("read managed Agent policy: %v", err)
	}
	if message.Type != core.WireAgentPolicy || message.AgentPolicy == nil {
		t.Fatalf("managed Agent policy = %+v", message)
	}
	if err := message.AgentPolicy.Validate(); err != nil {
		t.Fatalf("managed Agent policy is invalid: %+v: %v", message.AgentPolicy, err)
	}
}

func dialPublicIPProbeWSS(t *testing.T, ctx context.Context, base, agentID string, privateKey ed25519.PrivateKey) *websocket.Conn {
	t.Helper()
	connection := dialPolicySocket(t, ctx, base, agentID, privateKey)
	var hello core.WireMessage
	if err := wsjson.Read(ctx, connection, &hello); err != nil || hello.Type != core.WireHello || hello.PublicIPProbe != nil {
		t.Fatalf("initial capability-neutral hello = %+v, %v", hello, err)
	}
	return connection
}

func dialPolicySocket(t *testing.T, ctx context.Context, base, agentID string, privateKey ed25519.PrivateKey, protocols ...string) *websocket.Conn {
	t.Helper()
	if len(protocols) == 0 {
		protocols = []string{"qcontrolhub.agent.v1"}
	}
	websocketURL := "ws" + strings.TrimPrefix(base, "http") + "/agent/v1/connect"
	handshake, _ := http.NewRequestWithContext(ctx, http.MethodGet, websocketURL, nil)
	if err := authn.SignRequest(handshake, nil, agentID, privateKey, time.Now().UTC()); err != nil {
		t.Fatalf("sign WSS handshake: %v", err)
	}
	handshake.Header.Set("X-Forwarded-For", "192.0.2.44")
	connection, response, err := websocket.Dial(ctx, websocketURL, &websocket.DialOptions{
		HTTPHeader: handshake.Header, Subprotocols: protocols,
	})
	if err != nil {
		if response != nil {
			t.Fatalf("dial WSS: %v (%s)", err, response.Status)
		}
		t.Fatalf("dial WSS: %v", err)
	}
	return connection
}

func TestWSSPolicyRefreshDuringHandshake(t *testing.T) {
	url := os.Getenv("QCH_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("QCH_TEST_DATABASE_URL is not configured")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	db, err := store.Open(ctx, url, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	server := New(db, Config{AdminToken: strings.Repeat("m", 48)})
	httpServer := httptest.NewServer(server.Handler())
	defer httpServer.Close()
	id, key := enrollWSSTestSourceAgent(t, ctx, httpServer.URL, url, db, "handshake-refresh")
	control, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close(ctx)
	tx, err := control.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `LOCK TABLE panel_settings IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	socket := dialPolicySocket(t, ctx, httpServer.URL, id, key)
	defer socket.CloseNow()
	for {
		var waiting bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM pg_stat_activity WHERE pg_backend_pid() = ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		time.Sleep(time.Millisecond)
	}
	// A session that has not advertised hot reload must reconnect on refresh.
	server.RefreshAgentPolicy(id)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var hello core.WireMessage
	if err := wsjson.Read(ctx, socket, &hello); err == nil || websocket.CloseStatus(err) < 0 {
		t.Fatalf("invalidated handshake returned type=%q err=%v", hello.Type, err)
	}
	fresh := dialPublicIPProbeWSS(t, ctx, httpServer.URL, id, key)
	defer fresh.CloseNow()
}

func waitRawPublicIPProbeRowAPI(t *testing.T, ctx context.Context, databaseURL, agentID, ipv4, ipv4Source, ipv6, ipv6Source string, features []string) {
	t.Helper()
	connection, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatalf("connect for raw Agent row: %v", err)
	}
	defer connection.Close(ctx)
	wantFeatures, _ := json.Marshal(features)
	for attempt := 0; attempt < 100; attempt++ {
		var gotIPv4, gotIPv4Source, gotIPv6, gotIPv6Source *string
		var featuresMatch bool
		err = connection.QueryRow(ctx, `
			SELECT live.metrics->>'public_ipv4', live.metrics->>'public_ipv4_source',
			       live.metrics->>'public_ipv6', live.metrics->>'public_ipv6_source',
			       CASE WHEN $2::jsonb IS NULL THEN true ELSE agents.features=$2::jsonb END
			FROM agents
			JOIN agent_live_state live ON live.agent_id = agents.id
			WHERE agents.id=$1`, agentID, nullableJSON(features, wantFeatures)).Scan(&gotIPv4, &gotIPv4Source, &gotIPv6, &gotIPv6Source, &featuresMatch)
		deref := func(value *string) string {
			if value == nil {
				return ""
			}
			return *value
		}
		if err == nil && deref(gotIPv4) == ipv4 && deref(gotIPv4Source) == ipv4Source && deref(gotIPv6) == ipv6 && deref(gotIPv6Source) == ipv6Source && featuresMatch {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("raw Agent public IP row did not reach ipv4=%q source=%q ipv6=%q source=%q features=%v: %v", ipv4, ipv4Source, ipv6, ipv6Source, features, err)
}

func nullableJSON(features []string, encoded []byte) any {
	if features == nil {
		return nil
	}
	return encoded
}
