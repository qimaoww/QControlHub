package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	mathrand "math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/networkdiag"
	"github.com/qimaoww/qcontrolhub/internal/trafficwire"
)

// ErrIdentityRejected means the control plane rejected the persisted Agent
// identity. It is classified separately from transport failures so the
// reconnect loop can log actionable guidance, but it is retried like any other
// failure: clock skew outside the signing window, a control plane restored from
// a backup, and a re-enrolled identity all recover without a process restart.
var ErrIdentityRejected = errors.New("agent identity was rejected by the control plane")

var (
	wsPingInterval = 15 * time.Second
	wsPingTimeout  = 10 * time.Second
)

// nextReconnectBackoff doubles the reconnect delay without exceeding max.
func nextReconnectBackoff(current, max time.Duration) time.Duration {
	next := current * 2
	if next > max {
		return max
	}
	return next
}

// reconnectBackoffLimit returns the ceiling for the next reconnect delay. A
// rejected identity is retried slowly because it usually needs operator action,
// while a transport failure must recover quickly.
func reconnectBackoffLimit(rejected bool) time.Duration {
	if rejected {
		return identityRejectedMaxBackoff
	}
	return maxReconnectBackoff
}

func (c *Client) initializeNetworkDiagnostics(ctx context.Context) error {
	var err error
	c.diagnostics, err = networkdiag.New(ctx, filepath.Join(c.config.StatePath+".network-diagnostics", "journal.json"), &c.taskLifecycleMu)
	if err == nil {
		agentContext := ctx
		c.diagnostics.Prepare = func(ctx context.Context, tool string) error {
			err := prepareNetworkTool(ctx, tool)
			// Task cancellation must not poison capabilities published by the Agent.
			c.refreshDiagnosticCapabilities(agentContext)
			return err
		}
	}
	return err
}

func (c *Client) refreshDiagnosticCapabilities(ctx context.Context) {
	c.diagnosticRefreshMu.Lock()
	defer c.diagnosticRefreshMu.Unlock()
	if ctx.Err() != nil {
		return
	}
	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	capabilities := networkdiag.Capabilities(bounded)
	if bounded.Err() != nil {
		return
	}
	c.diagnosticCapabilitiesMu.Lock()
	c.diagnosticCapabilities = capabilities
	c.diagnosticCapabilitiesMu.Unlock()
}

func (c *Client) Run(ctx context.Context) error {
	defer closeAllNativeStatsClients()
	diagnosticErr := c.initializeNetworkDiagnostics(ctx)
	if diagnosticErr != nil {
		slog.Warn("network diagnostics unavailable", "error", diagnosticErr)
		c.diagnosticCapabilities = core.DiagnosticCapabilities{Tools: map[string]core.DiagnosticTool{}, Providers: map[string]string{}, Addresses: []string{}}
		for _, tool := range []string{"ping", "tcp_probe", "nexttrace", "iperf3"} {
			c.diagnosticCapabilities.Tools[tool] = core.DiagnosticTool{Error: "诊断状态不可用，请检查 Agent 日志"}
		}
	} else {
		c.diagnosticCapabilities = networkdiag.Capabilities(ctx)
	}
	if diagnosticErr == nil {
		refreshContext, stopRefresh := context.WithCancel(ctx)
		refreshDone := make(chan struct{})
		go func() {
			defer close(refreshDone)
			ticker := time.NewTicker(time.Minute)
			defer ticker.Stop()
			for {
				select {
				case <-refreshContext.Done():
					return
				case <-ticker.C:
					c.refreshDiagnosticCapabilities(refreshContext)
				}
			}
		}()
		defer func() { stopRefresh(); <-refreshDone }()
	}

	maintenance, stopMaintenance := context.WithCancel(ctx)
	maintenanceDone := make(chan struct{})
	go func() { defer close(maintenanceDone); c.maintainImportedResources(maintenance) }()
	defer func() { stopMaintenance(); <-maintenanceDone }()

	if executable, err := os.Executable(); err != nil {
		slog.Warn("locate running Agent executable for upgrade cleanup", "error", err)
	} else if removed, reclaimed, err := cleanupAgentUpgradeBackups(executable); err != nil {
		slog.Warn("clean stale Agent upgrade backups", "error", err)
	} else if removed > 0 {
		slog.Info("cleaned stale Agent upgrade backups", "files", removed, "bytes", reclaimed)
	}
	loaded, err := loadCredentials(c.config.StatePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("load agent credentials: %w", err)
	}
	if errors.Is(err, os.ErrNotExist) {
		if c.config.EnrollmentToken == "" {
			return errors.New("QCH_ENROLLMENT_TOKEN is required for first enrollment")
		}
		publicKey, privateKey, keyErr := ed25519.GenerateKey(rand.Reader)
		if keyErr != nil {
			return fmt.Errorf("generate agent identity: %w", keyErr)
		}
		loaded, err = c.enroll(ctx, publicKey, privateKey)
		if err != nil {
			return err
		}
		loaded.Server = c.serverHost
		if err := saveCredentials(c.config.StatePath, loaded); err != nil {
			return fmt.Errorf("save agent credentials: %w", err)
		}
	} else if c.shouldReenroll(loaded) {
		// Migrating to another control plane: re-enroll with the supplied token,
		// keep every installed core/config and traffic state on disk, and only
		// rotate the identity. The old panel's completed-task cache is dropped so
		// the migrated Agent never carries two control planes' state side by side.
		// Re-enrollment on the new panel is idempotent for a reusable token bound
		// to the node name.
		enrolled, enrollErr := c.reenroll(ctx)
		if enrollErr != nil {
			return enrollErr
		}
		loaded = enrolled
	} else if loaded.Server == "" {
		loaded.Server = c.serverHost
		if err := saveCredentials(c.config.StatePath, loaded); err != nil {
			return fmt.Errorf("record control-plane host: %w", err)
		}
	}
	c.creds = loaded
	// An older Agent can install this binary using the existing upgrade
	// protocol. Run the package check in the new process in that case too.
	go c.upgradeProxiesOnStartup(ctx)
	go c.observeProxies(ctx)
	if err := c.pruneDiagnosticSpool(); err != nil {
		slog.Warn("reclaim orphan task diagnostic cache", "error", core.DiagnosticText(err.Error()))
	}
	if err := c.executor.syncManagedCorePermissions(ctx); err != nil {
		slog.Warn("synchronize installed core runtime permissions; customized services require administrator review", "error", err)
	}
	if err := ensureManagedCoreLogStreaming(ctx, c.executor.Specs, c.executor.serviceManager()); err != nil {
		slog.Warn("prepare volatile managed core logs", "error", err)
	}
	// Reclaim snapshots and oversized live cache files before reconnecting.
	// The panel policy will expand this fail-safe minimum after authentication;
	// until then an Agent restart must not retain a larger prior allocation.
	c.logs.ApplyPolicy(core.AgentPolicy{CoreLogMaxMiB: 1, CoreLogRotateCount: 0})
	go c.executor.maintainTLSCertificates(ctx)
	go c.logs.Run(ctx)
	c.executor.migrateNativeAccounting(ctx)
	if c.traffic != nil {
		c.traffic.nativeSource = c.executor.nativeAccounting
		c.traffic.releaseProcess = c.executor.releaseProcessGroup
		c.traffic.processPorts = c.executor.sharedProcessPorts
		c.traffic.processSource = c.executor.sharedProcessAccounting
		c.traffic.sharedSource = c.executor.sharedAccounting
		c.traffic.haltShared = func(ctx context.Context, engine core.Engine) error {
			c.executor.specsMu.RLock()
			spec, exists := c.executor.Specs[engine]
			c.executor.specsMu.RUnlock()
			if !exists {
				return errors.New("shared core service is not configured")
			}
			c.executor.sharedStateMu.Lock()
			defer c.executor.sharedStateMu.Unlock()
			return stopSharedInstances(ctx, c.executor.serviceManager(), engine, spec, c.traffic.haltReason)
		}
		c.traffic.haltLegacyShared = func(ctx context.Context, engine core.Engine, ports []int) error {
			c.executor.specsMu.RLock()
			spec, exists := c.executor.Specs[engine]
			c.executor.specsMu.RUnlock()
			if !exists {
				return errors.New("shared core service is not configured")
			}
			return stopLegacySharedBase(ctx, c.executor.serviceManager(), engine, spec, ports)
		}
		c.traffic.inspectProxyIngresses = func(ctx context.Context, engine core.Engine, shareID string, grants []core.ProxyIngress) (bool, error) {
			return c.executor.reconcileSharedProxyIngresses(ctx, engine, shareID, grants)
		}
		c.traffic.haltShare = func(ctx context.Context, engine core.Engine, shareID string) error {
			c.executor.specsMu.RLock()
			base, exists := c.executor.Specs[engine]
			c.executor.specsMu.RUnlock()
			if !exists {
				return errors.New("shared core service is not configured")
			}
			spec, err := sharedInstanceSpec(engine, base, shareID, c.executor.serviceManager().Kind())
			if err != nil {
				return err
			}
			if _, err := os.Lstat(filepath.Dir(spec.ConfigPath)); errors.Is(err, os.ErrNotExist) {
				return nil
			} else if err != nil {
				return err
			}
			_, err = c.executor.serviceManager().command(ctx, spec.Service, core.ActionStop)
			if err == nil {
				c.executor.sharedStateMu.Lock()
				rememberSharedStopReason(spec, c.traffic.haltReason)
				c.executor.sharedStateMu.Unlock()
			}
			return errors.Join(err, stopServiceTLSFrontends(ctx, c.executor.serviceManager(), engine, spec))
		}
		if c.traffic.awaitingPolicies {
			for engine, spec := range c.executor.Specs {
				if err := stopSharedInstances(ctx, c.executor.serviceManager(), engine, spec); err != nil {
					return fmt.Errorf("stop unmetered shared instances before reconnect: %w", err)
				}
			}
		}
	}
	trafficContext, stopTraffic := context.WithCancel(ctx)
	trafficDone := c.traffic.Start(trafficContext)
	defer func() {
		stopTraffic()
		<-trafficDone
	}()
	if c.mainland != nil {
		restoreContext, restoreCancel := context.WithTimeout(ctx, 30*time.Second)
		if err := c.mainland.Restore(restoreContext, c.creds.AgentID); err != nil {
			slog.Warn("restore deployed mainland access policies", "error", err)
		}
		restoreCancel()
	}
	slog.Info("agent identity loaded", "agent_id", c.creds.AgentID, "server", c.websocketURL)
	backoff := time.Second
	// A rejected identity can recover without a restart, so the first rejection
	// of a streak drops local policies and logs actionable guidance; later retries
	// stay quieter until a healthy session resets the streak.
	identityRejectionHandled := false
	for {
		started := time.Now()
		err := c.runWebSocket(ctx)
		if ctx.Err() != nil {
			return nil
		}
		rejected := errors.Is(err, ErrIdentityRejected)
		if !rejected {
			identityRejectionHandled = false
		}
		if rejected && !identityRejectionHandled {
			// A rejected signature is not necessarily permanent: clock skew
			// outside the signing window, a control plane restored from a backup,
			// and a temporarily unavailable identity store all recover without
			// operator intervention. Retry instead of exiting so the node returns
			// to service on its own; local policies are dropped once per rejection
			// streak so a revoked identity stops enforcing stale rules, and the next
			// authenticated session re-applies the panel's policies.
			identityRejectionHandled = true
			slog.Error("control plane rejected the agent identity; retrying with backoff (if this persists, remove the state file and enroll again)",
				"error", err, "state_path", c.config.StatePath)
			cleanupContext, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
			if cleanupErr := c.traffic.ClearPolicies(cleanupContext); cleanupErr != nil {
				slog.Warn("remove traffic rules for rejected Agent identity", "error", cleanupErr)
			}
			if c.mainland != nil {
				if cleanupErr := c.mainland.Deploy(cleanupContext, nil, c.creds.AgentID); cleanupErr != nil {
					slog.Warn("remove mainland rules for rejected Agent identity", "error", cleanupErr)
				}
			}
			cleanupCancel()
		} else if rejected {
			slog.Warn("control plane still rejects the agent identity; retrying", "error", err, "reconnect_in", backoff)
		}
		if rejected && !c.reenrollAttempted && c.config.EnrollmentToken != "" && time.Since(c.lastReenrollAt) >= minReenrollInterval {
			// A replacement panel serving the same hostname but a fresh identity
			// store rejects the old identity. When an enrollment token is still
			// present, rotate the identity and reconnect instead of giving up; the
			// local cores, configs, and traffic state are untouched. Rotation is
			// rate limited because repeated failed enrollments block the control
			// plane's address, which would also block other nodes behind NAT.
			c.lastReenrollAt = time.Now()
			slog.Warn("control plane rejected identity; attempting one re-enroll", "error", err)
			reenrolled, reenrollErr := c.reenroll(ctx)
			if reenrollErr != nil {
				// A temporary panel outage or an already-consumed token must not
				// kill the process; the backoff below retries the rotation.
				slog.Warn("re-enroll after identity rejection failed", "error", reenrollErr)
			} else {
				c.reenrollAttempted = true
				c.creds = reenrolled
				continue
			}
		}
		// A short session that completed a keepalive round trip already
		// recovered. Do not add an old failure streak to its next outage.
		if c.sessionResponsive || time.Since(started) > time.Minute {
			backoff = time.Second
		}
		maxBackoff := reconnectBackoffLimit(rejected)
		if !rejected && backoff > maxBackoff {
			// A delay grown during a rejection streak must not slow down an
			// ordinary transport reconnect.
			backoff = maxBackoff
		}
		delay := backoff
		if !rejected {
			// Spread fleet reconnects over the last fifth of each backoff window.
			// Grow the original window, not the randomized wait.
			delay -= mathrand.N(backoff / 5)
			slog.Warn("WSS connection lost", "error", err, "reconnect_in", delay)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		backoff = nextReconnectBackoff(backoff, maxBackoff)
	}
}

// shouldReenroll reports whether the persisted identity must be rotated before
// connecting because the Agent is being pointed at a different control-plane
// host. A same-host replacement is detected by its rejected WebSocket identity
// and handled by the one-shot recovery path in Run.
func (c *Client) shouldReenroll(loaded credentials) bool {
	// Credentials written by releases before the control-plane migration
	// feature have no Server field. Treat them as belonging to the currently
	// configured panel and persist that host in Run instead of rotating a valid
	// identity during an ordinary in-place Agent update. A forced migration to a
	// replacement panel on the same host first tries the existing identity; the
	// 401 recovery path below then re-enrolls exactly once if that identity does
	// not exist on the replacement panel.
	return c.config.EnrollmentToken != "" && loaded.Server != "" && loaded.Server != c.serverHost
}

func (c *Client) reenroll(ctx context.Context) (credentials, error) {
	if c.config.EnrollmentToken == "" {
		return credentials{}, errors.New("QCH_ENROLLMENT_TOKEN is required to migrate control planes")
	}
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return credentials{}, fmt.Errorf("generate agent identity: %w", err)
	}
	enrolled, err := c.enroll(ctx, publicKey, privateKey)
	if err != nil {
		return credentials{}, err
	}
	// Drop the prior panel's completed-task cache so a migrated Agent does not
	// carry state from two control planes side by side.
	enrolled.Server = c.serverHost
	if err := saveCredentials(c.config.StatePath, enrolled); err != nil {
		return credentials{}, fmt.Errorf("save migrated agent credentials: %w", err)
	}
	return enrolled, nil
}

func (c *Client) enroll(ctx context.Context, publicKey ed25519.PublicKey, privateKey ed25519.PrivateKey) (credentials, error) {
	request := core.EnrollRequest{
		Name:         c.config.Name,
		Version:      c.config.Version,
		OS:           operatingSystemPlatform(),
		Arch:         runtime.GOARCH,
		Capabilities: c.config.Capabilities,
		Features:     c.advertisedFeatures(),
		Labels:       c.config.Labels,
		PublicKey:    authn.EncodePublicKey(publicKey),
	}
	var response core.EnrollResponse
	if err := c.doJSON(ctx, http.MethodPost, "/agent/v1/enroll", c.config.EnrollmentToken, "", request, &response); err != nil {
		return credentials{}, fmt.Errorf("enroll agent: %w", err)
	}
	if response.AgentID == "" {
		return credentials{}, errors.New("control plane returned incomplete enrollment credentials")
	}
	return credentials{AgentID: response.AgentID, PrivateKey: authn.EncodePrivateKey(privateKey)}, nil
}

func (c *Client) runWebSocket(ctx context.Context) error {
	c.sessionResponsive = false
	// A managed probe choice is scoped to the current authenticated WSS
	// session. Clear it before reconnect so an older/downgraded control plane
	// that omits the capability-gated config cannot leave stale addresses behind.
	if err := c.publicIP.ApplyManagedConfig(core.PublicIPProbeConfig{}); err != nil {
		return err
	}
	privateKey, err := c.cachedPrivateKey(c.creds.PrivateKey)
	if err != nil {
		return err
	}
	// Bound the entire handshake, including a proxy/server that accepts TCP
	// but never returns HTTP headers. The established session keeps ctx, not
	// this short-lived context, so healthy long-running connections survive.
	timeout := c.handshakeTimeout
	if timeout <= 0 {
		timeout = webSocketHandshakeTimeout
	}
	handshakeContext, handshakeCancel := context.WithTimeout(ctx, timeout)
	defer handshakeCancel()
	handshake, err := http.NewRequestWithContext(handshakeContext, http.MethodGet, c.websocketURL, nil)
	if err != nil {
		return err
	}
	if err := authn.SignRequest(handshake, nil, c.creds.AgentID, privateKey, time.Now().UTC()); err != nil {
		return err
	}
	connection, response, err := websocket.Dial(handshakeContext, c.websocketURL, &websocket.DialOptions{
		HTTPClient:      c.http,
		HTTPHeader:      handshake.Header,
		CompressionMode: websocket.CompressionDisabled,
		Subprotocols:    []string{trafficwire.Batched, trafficwire.Legacy},
	})
	handshakeCancel()
	if err != nil {
		if response != nil {
			defer response.Body.Close()
			contents, _ := io.ReadAll(io.LimitReader(response.Body, 8<<10))
			if response.StatusCode == http.StatusUnauthorized {
				return fmt.Errorf("%w: WSS handshake returned %s: %s", ErrIdentityRejected, response.Status, strings.TrimSpace(string(contents)))
			}
			return fmt.Errorf("WSS handshake returned %s: %s", response.Status, strings.TrimSpace(string(contents)))
		}
		return explainTLSError(err)
	}
	defer connection.Close(websocket.StatusNormalClosure, "agent reconnecting")
	if connection.Subprotocol() != trafficwire.Legacy && connection.Subprotocol() != trafficwire.Batched {
		return errors.New("control plane did not negotiate the QControlHub Agent subprotocol")
	}
	connection.SetReadLimit(core.MaxConfigEnvelopeBytes)
	slog.Info("WSS session established", "agent_id", c.creds.AgentID)

	challenges := &certificateChallengeService{}
	defer challenges.Close()
	sessionContext, cancel := context.WithCancelCause(ctx)
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel(nil)

	// Keep credentials and in-flight probes scoped to this authenticated
	// session. Never take the probe destination from a wire message.
	directPanel := c.directPanelConnection(response.Request)
	panel := panelIPProbe{endpoint: c.config.ServerURL + "/agent/v1/public-ip", agentID: c.creds.AgentID, privateKey: privateKey}
	workers.Go(func() { c.publicIP.Run(sessionContext, panel) })

	incoming := make(chan core.WireMessage, 4)
	outbox := newWireOutbox(16)
	telemetryBaseline := newCompactTelemetryState()
	var compactEnabled atomic.Bool
	// Seed the first heartbeat. Only the metrics worker advances the CPU
	// and network baselines after this, including during heartbeat bursts.
	var latestHost atomic.Pointer[core.HostMetrics]
	latestHost.Store(c.collectHostMetrics(sessionContext))

	go func() {
		for {
			var message core.WireMessage
			if err := trafficwire.Read(sessionContext, connection, true, &message); err != nil {
				cancel(err)
				return
			}
			select {
			case incoming <- message:
			case <-sessionContext.Done():
				return
			}
		}
	}()
	go func() {
		for {
			message, ok := outbox.Pop(sessionContext)
			if !ok {
				return
			}
			c.prepareTelemetry(&message, latestHost.Load())
			if compactEnabled.Load() {
				switch message.Type {
				case core.WireHeartbeat:
					telemetryBaseline.RecordHeartbeat(message)
				case core.WireMetrics:
					message = telemetryBaseline.CompactMetrics(message)
				}
			}
			writeContext, writeCancel := context.WithTimeout(sessionContext, 15*time.Second)
			err := trafficwire.Write(writeContext, connection, message)
			writeCancel()
			if err != nil {
				cancel(err)
				return
			}
		}
	}()

	if pingInterval, pingTimeout := wsPingInterval, wsPingTimeout; pingInterval > 0 && pingTimeout > 0 {
		workers.Add(1)
		go func() {
			defer workers.Done()
			ping := func() error {
				pingContext, pingCancel := context.WithTimeout(sessionContext, pingTimeout)
				defer pingCancel()
				return connection.Ping(pingContext)
			}
			ticker := time.NewTicker(pingInterval)
			defer ticker.Stop()
			for {
				select {
				case <-sessionContext.Done():
					return
				case <-ticker.C:
					err := ping()
					// A busy peer can miss a pong while still accepting telemetry.
					// Confirm a timeout once, but never retry a broken transport.
					if errors.Is(err, context.DeadlineExceeded) && sessionContext.Err() == nil {
						err = ping()
					}
					if err == nil {
						c.sessionResponsive = true
						continue
					}
					if errors.Is(err, context.DeadlineExceeded) {
						cancel(fmt.Errorf("websocket keepalive ping: %v", err))
					} else {
						cancel(fmt.Errorf("websocket keepalive ping: %w", err))
					}
					return
				}
			}
		}()
	}

	heartbeatTrigger := make(chan struct{}, 1)
	var pendingPolicyApply, refreshRuntime atomic.Bool
	triggerHeartbeat := func(applyPolicies bool) {
		if applyPolicies {
			pendingPolicyApply.Store(true)
		} else {
			// Initial heartbeats and explicit refreshes must survive a
			// coalesced periodic tick, including after reconnect.
			refreshRuntime.Store(true)
		}
		select {
		case heartbeatTrigger <- struct{}{}:
		default:
		}
	}
	workers.Add(1)
	go func() {
		defer workers.Done()
		var survey heartbeatSurvey
		for {
			select {
			case <-sessionContext.Done():
				return
			case <-heartbeatTrigger:
				if pendingPolicyApply.Swap(false) {
					if err := c.tryApplyTrafficPolicies(sessionContext); err != nil {
						cancel(err)
						return
					}
				}
				if refreshRuntime.Swap(false) {
					survey = heartbeatSurvey{}
				}
				heartbeatMsg := c.collectHeartbeat(sessionContext, &survey)
				if sessionContext.Err() != nil {
					return
				}
				outbox.EnqueueHeartbeat(heartbeatMsg)
			}
		}
	}()

	// A policy update can block the control loop and the full heartbeat on
	// the same traffic lock. Keep fresh host samples flowing independently.
	metricsTimer := core.NewAgentReportTimer(c.config.MetricsEvery)
	defer metricsTimer.Stop()
	workers.Add(1)
	go func() {
		defer workers.Done()
		for {
			select {
			case <-sessionContext.Done():
				return
			case <-metricsTimer.C:
				metricsTimer.MarkReport()
				latestHost.Store(c.collectHostMetrics(sessionContext))
				extra := &core.HostMetrics{ClockSync: c.cachedClockSyncSnapshot(sessionContext), BBR: c.bbr.Cached()}
				outbox.EnqueueMetric(core.WireMessage{Type: core.WireMetrics, Metrics: extra, TrafficUsage: c.traffic.publishedSnapshot()})
			}
		}
	}()

	heartbeatTimer := core.NewAgentReportTimer(c.config.HeartbeatEvery)
	defer heartbeatTimer.Stop()
	var logReady <-chan struct{}
	if c.logs != nil {
		logReady = c.logs.Ready()
	}
	logFallbackTicker := time.NewTicker(10 * time.Second)
	defer logFallbackTicker.Stop()

	triggerHeartbeat(false)
	managedScan := make(chan struct{}, 1)
	var activeTask string
	var sentLogBatch string
	var topologyReady <-chan struct{}
	var topologyRetry <-chan time.Time
	flushTopologyReceipts := func() error {
		pending := c.diagnostics.PendingTopologyReceipts()
		topologyRetry = nil
		if len(pending) > 0 {
			topologyRetry = time.After(core.DiagnosticCommandLease / 3)
		}
		for i := range pending {
			message := core.WireMessage{Type: core.WireTopologyProbeReceipt, DiagnosticResult: &pending[i]}
			if err := outbox.EnqueueHigh(sessionContext, message); err != nil {
				return err
			}
		}
		return nil
	}
	flushLogs := func() {
		if sentLogBatch != "" || c.logs == nil {
			return
		}
		if batch := c.logs.pendingBatch(); batch != nil {
			if outbox.TryEnqueueLogs(core.WireMessage{Type: core.WireCoreLogs, CoreLogs: batch}) {
				sentLogBatch = batch.ID
			}
		}
	}
	flushLogs()
	for {
		select {
		case <-sessionContext.Done():
			if ctx.Err() != nil {
				return nil
			}
			return context.Cause(sessionContext)
		case <-heartbeatTimer.C:
			heartbeatTimer.MarkReport()
			triggerHeartbeat(true)
			if c.committedUpgradeAwaitingRestart() {
				go c.reexecAfterUpgrade()
			}
		case <-c.runtimeRefresh:
			triggerHeartbeat(false)
		case <-topologyReady:
			if err := flushTopologyReceipts(); err != nil {
				return err
			}
		case <-topologyRetry:
			if err := flushTopologyReceipts(); err != nil {
				return err
			}
		case <-logReady:
			flushLogs()
		case <-logFallbackTicker.C:
			flushLogs()
		case message := <-incoming:
			switch message.Type {
			case core.WireManagedCertificateSources:
				select {
				case managedScan <- struct{}{}:
					sources := message.ManagedCertificateSources
					go func() {
						defer func() { <-managedScan }()
						c.syncManagedCertificates(sessionContext, sources, outbox.High())
					}()
				default:
				}
			case core.WireCertificateChallenges:
				_ = challenges.Replace(sessionContext, message.CertificateChallenges)
				continue
			case core.WireHello:
				if message.TopologyProbeReceipts && c.diagnostics != nil && topologyReady == nil {
					topologyReady = c.diagnostics.TopologyReceiptsReady()
					if err := flushTopologyReceipts(); err != nil {
						return err
					}
				}
				if message.CompactTelemetry {
					telemetryBaseline.mu.Lock()
					telemetryBaseline.watermarks = message.TrafficWatermarks
					telemetryBaseline.mu.Unlock()
					compactEnabled.Store(true)
				}
				// The result ACK can be lost after the control plane committed
				// it. A subsequent authenticated connection must not leave the
				// old process running forever with a new binary on disk.
				if c.committedUpgradeAwaitingRestart() {
					go c.reexecAfterUpgrade()
				}
				// Retain the persisted quota and nftables enforcement during the
				// handshake. A provisional denial is not a share revocation.
				if message.TrafficPoliciesPending {
					continue
				}
				if err := c.receiveTrafficPolicies(sessionContext, message.TrafficPolicies); err != nil {
					return fmt.Errorf("apply control-plane traffic policies: %w", err)
				}
				continue
			case core.WireTLSRecoveryQuery:
				receipt, err := readTLSMigrationReceipt(message.TaskID)
				if err == nil && receipt.State == "rolled_back" {
					if err := outbox.EnqueueHigh(sessionContext, core.WireMessage{Type: core.WireTLSRecoveryResult, TaskID: message.TaskID, TLSRecovery: receipt}); err != nil {
						return err
					}
				}
				continue
			case core.WireTelemetryResync:
				telemetryBaseline.Invalidate()
				continue
			case core.WirePublicIPProbe:
				if message.PublicIPProbe == nil {
					return errors.New("control plane returned an invalid public IP probe configuration")
				}
				probe := *message.PublicIPProbe
				if !directPanel {
					// A proxied WSS handshake observes the proxy, not the node.
					probe.InitialIP = ""
				}
				if err := c.publicIP.ApplyManagedConfig(probe); err != nil {
					return fmt.Errorf("control plane supplied invalid public IP probe configuration: %w", err)
				}
				continue
			case core.WireAgentPolicy:
				if message.AgentPolicy == nil {
					return errors.New("control plane returned an invalid agent policy")
				}
				if err := c.applyAgentPolicy(sessionContext, *message.AgentPolicy); err != nil {
					return fmt.Errorf("apply control-plane agent policy: %w", err)
				}
				newHeartbeat := time.Duration(message.AgentPolicy.HeartbeatIntervalSeconds) * time.Second
				newMetrics := time.Duration(message.AgentPolicy.MetricsIntervalSeconds) * time.Second
				heartbeatTimer.SetInterval(newHeartbeat)
				metricsTimer.SetInterval(newMetrics)
				if c.traffic != nil {
					c.traffic.SetMetricsInterval(newMetrics)
				}
				continue
			case core.WireAgentTimeZone:
				if message.AgentTimeZone == nil || message.AgentTimeZone.Revision < 1 || message.AgentTimeZone.Revision < c.timeZoneRevision {
					return errors.New("control plane returned an invalid or stale Agent time zone")
				}
				result := core.AgentTimeZoneResult{Revision: message.AgentTimeZone.Revision, TimeZone: message.AgentTimeZone.TimeZone}
				if activeTask != "" {
					// Replacing the process while a system operation is running can
					// interrupt that operation. Report a retryable failure instead;
					// the panel keeps the requested revision and can retry after the
					// task result has been acknowledged.
					result.Error = "Agent 正在执行任务，请稍后重试"
				} else {
					// Tasks can continue across a WSS reconnect. Serialize against
					// the process-wide task lifecycle before replacing the process,
					// and do not race an in-progress Agent upgrade.
					if !c.taskLifecycleMu.TryLock() {
						result.Error = "Agent 正在执行任务，请稍后重试"
					} else {
						if c.upgradePending {
							result.Error = "Agent 正在升级，请稍后重试"
						} else {
							restart, err := c.prepareAgentTimeZone(*message.AgentTimeZone)
							if err != nil {
								result.Error = "Agent 无法应用此时区"
							} else if restart {
								if err := c.restartForAgentTimeZone(message.AgentTimeZone.TimeZone); err != nil {
									result.Error = "Agent 无法重启以应用时区"
								} else {
									return errors.New("Agent process restart returned")
								}
							} else {
								// The requested process zone is already active.
							}
						}
						c.taskLifecycleMu.Unlock()
					}
				}
				if err := outbox.EnqueueHigh(sessionContext, core.WireMessage{Type: core.WireAgentTimeZoneResult, AgentTimeZoneResult: &result}); err != nil {
					return err
				}
				continue
			case core.WireTopologyProbeAck:
				if topologyReady != nil && message.TopologyProbeAck != nil {
					if err := c.diagnostics.AcknowledgeTopologyReceipt(*message.TopologyProbeAck); err != nil {
						slog.Warn("save topology probe acknowledgment", "error", err)
					}
				}
				continue
			case core.WireDiagnostics:
				for _, command := range message.Diagnostics {
					if command.Source.AgentID != c.creds.AgentID {
						return errors.New("diagnostic source does not match Agent")
					}
				}
				results := []core.DiagnosticResult{}
				if c.diagnostics != nil {
					results = c.diagnostics.Apply(message.Diagnostics)
				} else {
					for _, command := range message.Diagnostics {
						results = append(results, core.DiagnosticResult{ID: command.ID, State: "failed", Cleaned: command.TopologyPing, Error: "诊断执行状态不可用", At: time.Now().UTC()})
					}
				}
				for _, result := range results {
					copyResult := result
					if err := outbox.EnqueueHigh(sessionContext, core.WireMessage{Type: core.WireDiagnosticResult, DiagnosticResult: &copyResult}); err != nil {
						return err
					}
				}
			case core.WireTask:
				if message.Task == nil || activeTask != "" || !c.validTask(*message.Task) {
					return errors.New("control plane returned an invalid or concurrent task envelope")
				}
				task := *message.Task
				activeTask = task.ID
				// A transient WSS disconnect must not terminate an in-flight system
				// operation. Execution follows the Agent process lifetime; only result
				// delivery follows this individual websocket session.
				go c.executeTaskForSession(ctx, sessionContext, task, outbox.High())
			case core.WireResultAck:
				if message.TaskID == "" || message.TaskID != activeTask {
					return errors.New("control plane acknowledged an unexpected task")
				}
				slog.Info("task result acknowledged", "task_id", message.TaskID)
				c.acknowledgeTaskResult(message.TaskID)
				activeTask = ""
			case core.WireCoreLogsAck:
				if message.BatchID == "" || message.BatchID != sentLogBatch || !c.logs.Acknowledge(message.BatchID) {
					return errors.New("control plane acknowledged an unexpected core log batch")
				}
				sentLogBatch = ""
				flushLogs()
			case core.WireError:
				return fmt.Errorf("control plane WSS error: %s", message.Error)
			default:
				return fmt.Errorf("unsupported control-plane message type %q", message.Type)
			}
		}
	}
}

func (c *Client) maintainImportedResources(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		updateCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		err := c.executor.RefreshImportedResources(updateCtx)
		cancel()
		if err != nil {
			slog.Warn("refresh imported resource generation", "error", core.DiagnosticText(err.Error()))
		}
		c.maintainExistingDiscovery(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (c *Client) maintainExistingDiscovery(ctx context.Context) {
	e := c.executor
	if e.RefreshExistingSources == nil || !e.HasExistingDiscoveryIssues() || !e.mainOperationMu.TryLock() {
		return
	}
	defer e.mainOperationMu.Unlock()
	if e.refreshExistingDiscoveryIssues(ctx, "") {
		select {
		case c.runtimeRefresh <- struct{}{}:
		default:
		}
	}
}
