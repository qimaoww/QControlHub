package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/coder/websocket"
	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
	"github.com/qimaoww/qcontrolhub/internal/trafficwire"
)

// Require a signed Agent request, not a browser/API key. Unlike an open
// IP echo, this shares the WSS identity, nonce and rate-limit checks.
func (s *Server) agentPublicIP(w http.ResponseWriter, request *http.Request) {
	// Bind even an empty result to this signed request. An intermediary
	// that ignores no-store must not replay a different node's address.
	w.Header().Set("CDN-Cache-Control", "no-store")
	w.Header().Set(authn.HeaderNonce, request.Header.Get(authn.HeaderNonce))
	address := authn.VerifiedAgentProbeIP(request, s.trustedProxies)
	if !s.publicIPProbe.Enabled || address == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(address))
}

func (s *Server) agentConnect(w http.ResponseWriter, request *http.Request) {
	// A proxy chain that cannot be unambiguously resolved (for example a CDN
	// edge followed by another untrusted hop) must never be stored or shown as
	// the Agent public address; VerifiedAgentPublicIP returns "" then, which
	// clears any stale observation.
	observedPublicIP := authn.VerifiedAgentPublicIP(request, s.trustedProxies)
	connection, err := websocket.Accept(w, request, &websocket.AcceptOptions{
		CompressionMode: websocket.CompressionDisabled,
		Subprotocols:    []string{trafficwire.Batched, trafficwire.Legacy},
	})
	if err != nil {
		slog.Warn("accept agent websocket", "agent_id", agentID(request), "error", err)
		return
	}
	defer connection.Close(websocket.StatusNormalClosure, "connection closed")
	if connection.Subprotocol() != trafficwire.Legacy && connection.Subprotocol() != trafficwire.Batched {
		_ = connection.Close(websocket.StatusPolicyViolation, "required subprotocol was not negotiated")
		return
	}
	connection.SetReadLimit(core.MaxCoreLogWireBytes)

	id := agentID(request)
	ctx, cancelConnection := context.WithCancel(request.Context())
	defer cancelConnection()
	connectionID, err := core.NewID("wss")
	if err != nil {
		return
	}
	trafficRefresh := s.registerConnection(id, connectionID, cancelConnection)
	timeZoneRefresh := s.agentTimeZoneRefreshChannel(id, connectionID)
	policyRefresh := s.agentPolicyRefreshChannel(id, connectionID)
	defer s.unregisterConnection(id, connectionID)
	// Subscribe before reading the owner's policy: a concurrent commit must
	// either be visible to the read or invalidate this session.
	panelSettings, settingsErr := s.store.AgentPanelSettings(ctx, id)
	if settingsErr != nil {
		slog.Warn("load agent policy settings", "agent_id", id, "error", settingsErr)
		return
	}
	agentPolicy, effectivePublicIPProbe := buildAgentSessionPolicy(s.publicIPProbe, panelSettings)
	webIP := authn.VerifiedWebIP(request, s.trustedProxies)
	if err := s.store.UpdateAgentPeerIPs(ctx, id, observedPublicIP, webIP); err != nil {
		// Address discovery is best-effort and must never take an authenticated
		// Agent offline. Do not log the observed address.
		slog.Warn("update agent WSS address observation", "agent_id", id, "error", err)
	}
	incoming := make(chan core.WireMessage, 1)
	readErrors := make(chan error, 1)
	go func() {
		for {
			var message core.WireMessage
			if err := trafficwire.Read(ctx, connection, false, &message); err != nil {
				readErrors <- err
				return
			}
			select {
			case incoming <- message:
			case <-ctx.Done():
				return
			}
		}
	}()

	// Listener accounting is created from saved node configurations, not from
	// quota forms. Reconcile before every session hello so a freshly installed
	// or long-offline Agent starts monitoring immediately after it connects.
	s.refreshPortTrafficMonitoring(ctx, id)
	trafficPolicies, err := s.store.AgentPortTrafficPolicies(ctx, id)
	if err != nil {
		slog.Error("load agent traffic policies", "agent_id", id, "error", err)
		return
	}
	// A downgraded node must advertise its current capabilities before we
	// report an oversized legacy set. Never send a truncated or empty fallback.
	waitForTrafficHello := connection.Subprotocol() == trafficwire.Legacy && len(trafficPolicies) > core.LegacyTrafficPorts
	if !waitForTrafficHello {
		if err := writeWire(ctx, connection, trafficPolicyHello(trafficPolicies, false, false)); err != nil {
			return
		}
	}
	taskTicker := time.NewTicker(wsIdleControlReconcileInterval)
	defer taskTicker.Stop()
	heartbeatTimeout := func() time.Duration {
		return time.Duration(panelSettings.AgentOfflineThresholdSeconds+5) * time.Second
	}
	heartbeatDeadline := core.NewAgentReportTimer(heartbeatTimeout())
	defer heartbeatDeadline.Stop()
	var lastSentChallenges []core.HTTPChallenge
	var lastStoredMetrics *core.HostMetrics
	var lastMetricsTrust store.PublicIPProbeTrust
	var lastMetricsStoredAt time.Time
	// Only heartbeat and metrics frames advance the peer's wire baseline.
	// Policy pushes and task settlements do not replace that ordered sample.
	var lastTrafficUsage []core.PortTrafficUsage
	persistedTraffic := make(map[string]persistedTrafficState)
	var lastDiagCapsJSON []byte
	var diagCapsSent bool
	nowInit := time.Now()
	allInboundBucket := newWSRateBucket(wsInboundGlobalRatePerSec, wsInboundGlobalBurst, nowInit)
	telemetryBucket := newWSRateBucket(wsInboundTelemetryRatePerSec, wsInboundTelemetryBurst, nowInit)
	var droppedTelemetry int
	var compactTelemetryCapable, trafficWatermarks bool
	var telemetryResyncNeeded bool
	var inFlightTask string
	var inFlightAction core.Action
	var recoveryIDs []string
	var nextRecoveryQuery time.Time
	// Dispatch is deferred until this connection has supplied a heartbeat that
	// was persisted. Reading the stored features before the first heartbeat
	// could observe a stale mihomo-development-source-v1 left by a previous
	// session and deliver a mirror task to an older Agent that ignores the
	// unknown core_source. Once the heartbeat is committed, ClaimTask and
	// RunningTask see the connection's real features and gate mirror work.
	var heartbeatReceived bool
	var networkDiagnostics bool
	var agentHasFeatureFromStore bool
	var agentHasManagedCertificates bool
	var lastManagedScan time.Time
	var managedPublicIPProbe bool
	var managedAgentPolicy bool
	var shortMetricsIntervals bool
	sendAgentPolicy := func() error {
		policy := compatibleAgentPolicy(agentPolicy, shortMetricsIntervals)
		return writeWire(ctx, connection, core.WireMessage{Type: core.WireAgentPolicy, AgentPolicy: &policy})
	}
	var managedProcessTimeZone bool
	var sharedEnginesSupported, independentEgressSupported bool
	var timeZoneAckRevision int64
	var timeZoneAckDeadline time.Time
	var lastTimeZoneAddressHash string
	defer func() {
		if timeZoneAckDeadline.IsZero() {
			return
		}
		cleanupContext, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = s.store.ResetAgentTimeZoneApplication(cleanupContext, id, timeZoneAckRevision)
	}()
	publicIPProbeTrust := func() store.PublicIPProbeTrust {
		if !heartbeatReceived || !managedPublicIPProbe {
			return store.PublicIPProbeTrust{}
		}
		return store.PublicIPProbeTrust{
			ControlPlaneIPv4: effectivePublicIPProbe.Enabled,
			ControlPlaneIPv6: effectivePublicIPProbe.Enabled,
		}
	}
	sendAgentTimeZone := func(force bool) error {
		if !heartbeatReceived {
			return nil
		}
		state, err := s.store.GetAgentTimeZone(ctx, id)
		if err != nil {
			return err
		}
		if !managedProcessTimeZone {
			if state.TimeZone != "" {
				_ = s.store.SetAgentTimeZoneStatus(ctx, id, state.Revision, "unsupported", "请升级 Agent 后再应用时区")
			}
			return nil
		}
		if state.Status == "unsupported" {
			if err := s.store.SetAgentTimeZoneStatus(ctx, id, state.Revision, "pending", ""); err != nil {
				return err
			}
			state.Status = "pending"
		}
		if !agentTimeZoneCommandNeeded(state, timeZoneAckRevision, force) {
			return nil
		}
		if err := s.store.SetAgentTimeZoneStatus(ctx, id, state.Revision, "applying", ""); err != nil {
			return err
		}
		command := core.AgentTimeZoneCommand{Revision: state.Revision, TimeZone: state.TimeZone}
		// Record the in-flight revision before writing. If the socket write
		// fails, the connection cleanup can move applying back to pending.
		timeZoneAckRevision = state.Revision
		timeZoneAckDeadline = time.Now().Add(15 * time.Second)
		if err := writeWire(ctx, connection, core.WireMessage{Type: core.WireAgentTimeZone, AgentTimeZone: &command}); err != nil {
			return err
		}
		return nil
	}
	reconcileTimeZoneMetrics := func(metrics *core.HostMetrics) error {
		if !heartbeatReceived || metrics == nil {
			return nil
		}
		addressHash := timeZoneAddressHash(agentTimeZoneAddress(core.Agent{Metrics: *metrics}))
		if addressHash == lastTimeZoneAddressHash {
			return nil
		}
		if _, err := s.resolveAgentTimeZone(ctx, id, false); err != nil {
			slog.Warn("reconcile agent process time zone", "agent_id", id, "error", err)
			return nil
		}
		lastTimeZoneAddressHash = addressHash
		return sendAgentTimeZone(false)
	}
	resumeRunning := true
	dispatchTask := func() error {
		if inFlightTask != "" || !heartbeatReceived {
			return nil
		}
		var task *core.Task
		var err error
		if resumeRunning {
			resumeRunning = false
			task, err = s.store.RunningTask(ctx, id)
		}
		if err == nil && task == nil {
			task, err = s.store.ClaimTask(ctx, id)
		}
		if err != nil {
			return err
		}
		if task == nil {
			return nil
		}
		if task.SharedTrafficID != "" {
			// Send the reservation and its current allowance before execution,
			// even when task-ready won the select race with policy-refresh.
			policies, err := s.store.AgentPortTrafficPolicies(ctx, id)
			if err != nil {
				return err
			}
			if err := writeWire(ctx, connection, trafficPolicyHello(policies, heartbeatReceived, trafficWatermarks)); err != nil {
				return err
			}
		}
		if err := writeWire(ctx, connection, core.WireMessage{Type: core.WireTask, Task: task}); err != nil {
			return err
		}
		inFlightTask = task.ID
		inFlightAction = task.Action
		return nil
	}
	taskReady := s.store.TaskReady(id)
	diagReady := s.store.DiagnosticReady(id)
	challengeReady := s.store.CertificateChallengeReady(id)
	var diagnosticRenewal <-chan time.Time
	reconcileDiagnostics := func() error {
		diagnosticRenewal = nil
		if !heartbeatReceived || !networkDiagnostics {
			return nil
		}
		commands, err := s.store.AgentDiagnosticCommands(ctx, id)
		if err != nil {
			slog.Warn("reconcile diagnostics", "error", err)
			return err
		}
		if len(commands) > 0 {
			if err = writeWire(ctx, connection, core.WireMessage{Type: core.WireDiagnostics, Diagnostics: commands}); err != nil {
				return err
			}
			// Renew active commands independently of progress notifications and
			// the idle scan. Leave time for scheduling and transport delays.
			renewal := s.diagnosticRenewalInterval
			if renewal <= 0 {
				renewal = core.DiagnosticCommandLease / 3
			}
			diagnosticRenewal = time.After(renewal)
		}
		return nil
	}
	reconcileCertificateChallenges := func() error {
		if !heartbeatReceived || !agentHasFeatureFromStore {
			return nil
		}
		routes, routeErr := s.store.AgentCertificateChallenges(ctx, id)
		if routeErr != nil {
			return routeErr
		}
		if sameHTTPChallenges(lastSentChallenges, routes) {
			return nil
		}
		if err := writeWire(ctx, connection, core.WireMessage{Type: core.WireCertificateChallenges, CertificateChallenges: routes}); err != nil {
			return err
		}
		lastSentChallenges = slices.Clone(routes)
		return nil
	}
	if err := dispatchTask(); err != nil {
		slog.Error("dispatch initial task for websocket", "agent_id", id, "error", err)
		return
	}

	for {
		select {
		case <-trafficRefresh:
			policies, err := s.store.AgentPortTrafficPolicies(ctx, id)
			if err != nil {
				return
			}
			if err := writeWire(ctx, connection, trafficPolicyHello(policies, heartbeatReceived, trafficWatermarks)); err != nil {
				return
			}
			if err := reconcileCertificateChallenges(); err != nil {
				return
			}
		case <-policyRefresh:
			updatedSettings, settingsErr := s.store.AgentPanelSettings(ctx, id)
			if settingsErr != nil {
				slog.Warn("reload agent policy settings", "agent_id", id, "error", settingsErr)
				return
			}
			panelSettings = updatedSettings
			agentPolicy, effectivePublicIPProbe = buildAgentSessionPolicy(s.publicIPProbe, panelSettings)
			heartbeatDeadline.SetInterval(heartbeatTimeout())
			if heartbeatReceived {
				if managedPublicIPProbe {
					probeConfig := effectivePublicIPProbe
					if err := writeWire(ctx, connection, core.WireMessage{Type: core.WirePublicIPProbe, PublicIPProbe: &probeConfig}); err != nil {
						return
					}
				}
				if managedAgentPolicy {
					if err := sendAgentPolicy(); err != nil {
						return
					}
				}
			}
		case <-timeZoneRefresh:
			if err := sendAgentTimeZone(false); err != nil {
				return
			}
		case <-ctx.Done():
			return
		case err := <-readErrors:
			status := websocket.CloseStatus(err)
			if status != websocket.StatusNormalClosure && status != websocket.StatusGoingAway && !errors.Is(err, context.Canceled) {
				slog.Warn("agent websocket read failed", "agent_id", id, "error", err)
			}
			return
		case <-heartbeatDeadline.C:
			_ = connection.Close(websocket.StatusPolicyViolation, "heartbeat timeout")
			return
		case message := <-incoming:
			now := time.Now()
			if !allInboundBucket.allow(now) {
				slog.Warn("agent websocket inbound frame flood", "agent_id", id, "type", message.Type)
				_ = connection.Close(websocket.StatusPolicyViolation, "inbound frame rate limit exceeded")
				return
			}
			switch message.Type {
			case core.WireManagedCertificateReport:
				if !heartbeatReceived || message.ManagedCertificateReport == nil {
					return
				}
				// Never log the envelope or its key material. Failed imports are
				// persisted as sanitized source status and retried on next scan.
				_ = s.store.ImportManagedCertificate(ctx, id, *message.ManagedCertificateReport)
			case core.WireDiagnosticResult:
				if !networkDiagnostics || message.DiagnosticResult == nil {
					return
				}
				if err := s.store.CompleteDiagnosticCommand(ctx, id, *message.DiagnosticResult); err != nil {
					slog.Warn("store diagnostic result", "error", err)
					return
				}
			case core.WireTopologyProbeReceipt:
				// The Agent can reconnect with a durable result queued before
				// its first heartbeat. It will resend until acknowledged.
				if !heartbeatReceived || !networkDiagnostics || message.DiagnosticResult == nil {
					continue
				}
				result := *message.DiagnosticResult
				err := s.store.CompleteTopologyProbeReceipt(ctx, id, result)
				if err != nil && !errors.Is(err, store.ErrNotFound) && !errors.Is(err, store.ErrForbidden) {
					slog.Warn("store topology probe receipt; Agent will retry", "agent_id", id, "error", err)
					continue
				}
				// ACK committed results, including duplicates, or retire
				// permanently inaccessible receipts without breaking WSS.
				ack := &core.TopologyProbeAck{ID: result.ID, Sequence: result.Sequence}
				if err := writeWire(ctx, connection, core.WireMessage{Type: core.WireTopologyProbeAck, TopologyProbeAck: ack}); err != nil {
					return
				}
			case core.WireHeartbeat:
				if message.Heartbeat == nil {
					_ = connection.Close(websocket.StatusPolicyViolation, "invalid heartbeat")
					return
				}
				if heartbeatReceived && !telemetryBucket.allow(now) {
					droppedTelemetry++
					if droppedTelemetry >= wsMaxDroppedTelemetryFrames {
						slog.Warn("agent websocket telemetry flood", "agent_id", id, "type", message.Type)
						_ = connection.Close(websocket.StatusPolicyViolation, "telemetry frame rate limit exceeded")
						return
					}
					if compactTelemetryCapable && !telemetryResyncNeeded {
						telemetryResyncNeeded = true
						if err := writeWire(ctx, connection, core.WireMessage{Type: core.WireTelemetryResync}); err != nil {
							return
						}
					}
					continue
				}
				droppedTelemetry = 0
				telemetryResyncNeeded = false
				if connection.Subprotocol() != trafficwire.Batched {
					message.Heartbeat.Features = slices.DeleteFunc(message.Heartbeat.Features, func(f string) bool { return f == core.AgentFeatureTrafficBatches })
				}
				compactTelemetryCapable = agentHasFeature(message.Heartbeat.Features, core.AgentFeatureCompactTelemetry)
				trafficWatermarks = compactTelemetryCapable && agentHasFeature(message.Heartbeat.Features, core.AgentFeatureTrafficWatermarks)
				networkDiagnostics = agentHasFeature(message.Heartbeat.Features, core.AgentFeatureNetworkDiagnostics)
				if message.Heartbeat.Diagnostics != nil {
					capsRaw, capsErr := json.Marshal(message.Heartbeat.Diagnostics)
					if capsErr != nil || !diagCapsSent || !bytes.Equal(capsRaw, lastDiagCapsJSON) {
						if err := s.store.UpdateDiagnosticCapabilities(ctx, id, message.Heartbeat.Diagnostics); err != nil {
							return
						}
						if capsErr == nil {
							lastDiagCapsJSON = capsRaw
							diagCapsSent = true
						}
					}
				}
				if message.Heartbeat.Metrics != nil {
					message.Heartbeat.Metrics.ObservedPublicIP = observedPublicIP
				}
				agentHasFeatureFromStore = agentHasFeature(message.Heartbeat.Features, core.AgentFeatureCertificates)
				agentHasManagedCertificates = (agentHasFeature(message.Heartbeat.Features, core.AgentFeatureCaddyCertificates) || agentHasFeature(message.Heartbeat.Features, core.AgentFeatureNodeCertificates))
				reportedManagedPublicIPProbe := agentHasFeature(message.Heartbeat.Features, core.AgentFeatureManagedPublicIPProbe)
				reportedManagedAgentPolicy := agentHasFeature(message.Heartbeat.Features, core.AgentFeatureManagedPolicy)
				reportedShortMetricsIntervals := agentHasFeature(message.Heartbeat.Features, core.AgentFeatureShortMetricsIntervals)
				reportedProcessTimeZone := agentHasFeature(message.Heartbeat.Features, core.AgentFeatureProcessTimeZone)
				reportedSharedEngines := agentHasFeature(message.Heartbeat.Features, core.AgentFeatureSharedEngines)
				reportedIndependentEgress := agentHasFeature(message.Heartbeat.Features, core.AgentFeatureIndependentEgress)
				capabilityChanged := heartbeatReceived && (reportedManagedPublicIPProbe != managedPublicIPProbe ||
					reportedManagedAgentPolicy != managedAgentPolicy || reportedShortMetricsIntervals != shortMetricsIntervals ||
					reportedProcessTimeZone != managedProcessTimeZone || reportedSharedEngines != sharedEnginesSupported ||
					reportedIndependentEgress != independentEgressSupported)
				trust := publicIPProbeTrust()
				if !heartbeatReceived || capabilityChanged {
					trust = store.PublicIPProbeTrust{}
				}
				if err := s.store.HeartbeatWithPublicIPProbeTrust(ctx, id, *message.Heartbeat, trust); err != nil {
					slog.Error("store agent heartbeat", "agent_id", id, "error", err)
					return
				}
				// Like metrics, each heartbeat owns freshly decoded rows. The
				// store normalizes a copy; task settlements never replace this baseline.
				lastTrafficUsage = message.Heartbeat.TrafficUsage
				recordPersistedTrafficUsage(persistedTraffic, message.Heartbeat.TrafficUsage, now)
				if message.Heartbeat.Metrics != nil {
					lastStoredMetrics = mergeCompactHostMetrics(lastStoredMetrics, *message.Heartbeat.Metrics)
					lastMetricsTrust = trust
					lastMetricsStoredAt = now
				} else {
					lastStoredMetrics = nil
				}
				heartbeatDeadline.MarkReport()
				if capabilityChanged {
					_ = connection.Close(websocket.StatusPolicyViolation, "agent features changed during session")
					return
				}
				if agentHasFeature(message.Heartbeat.Features, core.AgentFeatureTLSMigration) {
					if !heartbeatReceived {
						recoveryIDs, err = s.store.PendingTLSRecoveries(ctx, id)
						if err != nil {
							return
						}
					}
					if len(recoveryIDs) > 0 && !now.Before(nextRecoveryQuery) {
						// Check one receipt at a time, in round-robin order.
						taskID := recoveryIDs[0]
						recoveryIDs = append(recoveryIDs[1:], taskID)
						if err := writeWire(ctx, connection, core.WireMessage{Type: core.WireTLSRecoveryQuery, TaskID: taskID}); err != nil {
							return
						}
						nextRecoveryQuery = now.Add(time.Minute)
					}
				}
				if !heartbeatReceived {
					heartbeatReceived = true
					managedPublicIPProbe = reportedManagedPublicIPProbe
					managedAgentPolicy = reportedManagedAgentPolicy
					shortMetricsIntervals = reportedShortMetricsIntervals
					managedProcessTimeZone = reportedProcessTimeZone
					sharedEnginesSupported = reportedSharedEngines
					independentEgressSupported = reportedIndependentEgress
					s.setConnectionManagedPolicy(id, connectionID, managedAgentPolicy)
					// Until this heartbeat, cached features could have belonged
					// to a newer Agent. Only now may shared ports be unblocked.
					policies, err := s.store.AgentPortTrafficPolicies(ctx, id)
					if err != nil {
						return
					}
					// Acknowledge watermarks only after this connection's heartbeat.
					// Even an empty set matters if a share was revoked offline.
					if trafficWatermarks || waitForTrafficHello || hasSharedTrafficPolicies(trafficPolicies) || hasSharedTrafficPolicies(policies) {
						if err := writeWire(ctx, connection, trafficPolicyHello(policies, true, trafficWatermarks)); err != nil {
							return
						}
					}
					if managedPublicIPProbe {
						probeConfig := effectivePublicIPProbe
						if probeConfig.Enabled {
							probeConfig.InitialIP = authn.VerifiedAgentProbeIP(request, s.trustedProxies)
						}
						if err := writeWire(ctx, connection, core.WireMessage{Type: core.WirePublicIPProbe, PublicIPProbe: &probeConfig}); err != nil {
							return
						}
					}
					if managedAgentPolicy {
						if err := sendAgentPolicy(); err != nil {
							return
						}
					}
					if _, err := s.resolveAgentTimeZone(ctx, id, false); err != nil {
						slog.Warn("reconcile agent process time zone", "agent_id", id, "error", err)
					}
					if agent, err := s.store.GetAgent(ctx, id); err == nil {
						lastTimeZoneAddressHash = timeZoneAddressHash(agentTimeZoneAddress(agent))
					}
					if err := sendAgentTimeZone(true); err != nil {
						return
					}
					if err := dispatchTask(); err != nil {
						slog.Error("dispatch after first heartbeat", "agent_id", id, "error", err)
						return
					}
					if err := reconcileDiagnostics(); err != nil {
						return
					}
					if err := reconcileCertificateChallenges(); err != nil {
						return
					}
					if agentHasManagedCertificates {
						sources, sourceErr := s.store.AgentManagedCertificateSources(ctx, id)
						if sourceErr == nil {
							if len(sources) > 0 {
								if err := writeWire(ctx, connection, core.WireMessage{Type: core.WireManagedCertificateSources, ManagedCertificateSources: sources}); err != nil {
									return
								}
							}
							lastManagedScan = now
						}
					}
				} else if err := reconcileTimeZoneMetrics(message.Heartbeat.Metrics); err != nil {
					return
				}
			case core.WireMetrics:
				if message.Metrics == nil {
					_ = connection.Close(websocket.StatusPolicyViolation, "invalid metrics")
					return
				}
				if heartbeatReceived && !telemetryBucket.allow(now) {
					droppedTelemetry++
					if droppedTelemetry >= wsMaxDroppedTelemetryFrames {
						slog.Warn("agent websocket telemetry flood", "agent_id", id, "type", message.Type)
						_ = connection.Close(websocket.StatusPolicyViolation, "telemetry frame rate limit exceeded")
						return
					}
					if compactTelemetryCapable && (!telemetryResyncNeeded || message.TelemetryFullSync) {
						telemetryResyncNeeded = true
						if err := writeWire(ctx, connection, core.WireMessage{Type: core.WireTelemetryResync}); err != nil {
							return
						}
					}
					continue
				}
				droppedTelemetry = 0
				if !message.TrafficSampledAt.IsZero() {
					if !trafficWatermarks || message.TelemetryFullSync {
						_ = connection.Close(websocket.StatusPolicyViolation, "unexpected traffic watermark")
						return
					}
					// A missing traffic baseline must not discard independent host
					// metrics or prevent this valid frame from renewing liveness.
					var usage []core.PortTrafficUsage
					if !telemetryResyncNeeded {
						var ok bool
						usage, ok = trafficwire.ExpandSamples(lastTrafficUsage, message.TrafficUsage, message.TrafficSampledAt)
						if !ok {
							telemetryResyncNeeded = true
							if err := writeWire(ctx, connection, core.WireMessage{Type: core.WireTelemetryResync}); err != nil {
								return
							}
						}
					}
					message.TrafficUsage = usage
				}
				if message.TelemetryFullSync {
					telemetryResyncNeeded = false
					lastTrafficUsage = nil
					clear(persistedTraffic)
				}
				message.Metrics.ObservedPublicIP = observedPublicIP
				trust := publicIPProbeTrust()
				// Only a delta within this authenticated session can inherit the
				// prior bindings. Full snapshots and explicit [] must clear them.
				if compactTelemetryCapable && !message.TelemetryFullSync && lastStoredMetrics != nil &&
					lastMetricsTrust == trust && message.Metrics.PublicIPBindings == nil {
					message.Metrics.PublicIPBindings = lastStoredMetrics.PublicIPBindings
				}
				keepaliveMax := min(wsMaxUnchangedMetricsKeepalive, max(time.Second, time.Duration(panelSettings.AgentOfflineThresholdSeconds)*time.Second/2))
				shouldPersistMetrics := lastStoredMetrics == nil ||
					message.TelemetryFullSync ||
					!sameHostMetricsSnapshot(*lastStoredMetrics, *message.Metrics) ||
					lastMetricsTrust != trust ||
					now.Sub(lastMetricsStoredAt) >= keepaliveMax
				if shouldPersistMetrics {
					if err := s.store.UpdateAgentMetricsWithPublicIPProbeTrust(ctx, id, *message.Metrics, trust); err != nil {
						slog.Error("store agent metrics", "agent_id", id, "error", err)
						return
					}
					lastStoredMetrics = mergeCompactHostMetrics(lastStoredMetrics, *message.Metrics)
					lastMetricsTrust = trust
					lastMetricsStoredAt = now
				}
				if err := reconcileTimeZoneMetrics(message.Metrics); err != nil {
					return
				}
				if len(message.TrafficUsage) > 0 {
					toPersist := message.TrafficUsage
					if !message.TelemetryFullSync {
						toPersist = filterTrafficUsageForPersist(persistedTraffic, message.TrafficUsage, now)
					}
					if len(toPersist) > 0 {
						if err := s.store.UpdatePortTrafficUsage(ctx, id, toPersist, now.UTC()); err != nil {
							slog.Error("store agent traffic metrics", "agent_id", id, "error", err)
							return
						}
						recordPersistedTrafficUsage(persistedTraffic, toPersist, now)
					}
					// The reader decodes each frame into fresh storage, and the store
					// copies it before normalization. Keep this session's immutable rows.
					lastTrafficUsage = message.TrafficUsage
				}
				heartbeatDeadline.MarkReport()
			case core.WireCoreLogs:
				if message.CoreLogs == nil {
					_ = connection.Close(websocket.StatusPolicyViolation, "invalid core log batch")
					return
				}
				if err := s.store.StoreCoreLogs(ctx, id, *message.CoreLogs); err != nil {
					slog.Warn("store core log batch", "agent_id", id, "batch_id", message.CoreLogs.ID, "error", err)
					_ = connection.Close(websocket.StatusPolicyViolation, "core log batch rejected")
					return
				}
				if err := writeWire(ctx, connection, core.WireMessage{Type: core.WireCoreLogsAck, BatchID: message.CoreLogs.ID}); err != nil {
					return
				}
			case core.WireTLSRecoveryResult:
				if !slices.Contains(recoveryIDs, message.TaskID) || s.store.ConfirmTLSRecovery(ctx, id, message.TaskID, message.TLSRecovery) != nil {
					return
				}
				recoveryIDs = slices.DeleteFunc(recoveryIDs, func(id string) bool { return id == message.TaskID })
			case "tls-progress":
				if message.TLSProgress == nil || message.TLSProgress.TaskID != inFlightTask || s.store.RecordTLSMigrationPhase(ctx, id, *message.TLSProgress) != nil {
					return
				}
			case core.WireResult:
				if message.Result == nil || message.Result.TaskID == "" || message.Result.TaskID != inFlightTask {
					_ = connection.Close(websocket.StatusPolicyViolation, "unexpected task result")
					return
				}
				if len(message.TrafficUsage) > 0 {
					if err := s.store.UpdatePortTrafficUsage(ctx, id, message.TrafficUsage, now.UTC()); err != nil {
						slog.Warn("flush task traffic result", "agent_id", id, "error", err)
						return
					}
				}
				if err := s.completeAgentTask(ctx, id, message.Result.TaskID, &message.Result.Result); err != nil {
					slog.Warn("store task result", "agent_id", id, "task_id", message.Result.TaskID, "error", err)
					_ = connection.Close(websocket.StatusPolicyViolation, "task result rejected")
					return
				}
				if r := message.Result.Result.TLSMigration; inFlightAction == core.ActionMigrateTLS && r != nil && r.State == "recovery_incomplete" && r.Step == "restore" && !slices.Contains(recoveryIDs, message.Result.TaskID) {
					recoveryIDs = append(recoveryIDs, message.Result.TaskID)
				}
				if message.Result.Result.Success && (inFlightAction == core.ActionDeploy || inFlightAction == core.ActionImportExisting) {
					s.refreshAgentTrafficPolicies(id)
				}
				if err := writeWire(ctx, connection, core.WireMessage{Type: core.WireResultAck, TaskID: message.Result.TaskID}); err != nil {
					return
				}
				inFlightTask = ""
				if err := dispatchTask(); err != nil {
					slog.Error("dispatch next task for websocket", "agent_id", id, "error", err)
					return
				}
			case core.WireAgentTimeZoneResult:
				if !heartbeatReceived || !managedProcessTimeZone || message.AgentTimeZoneResult == nil {
					_ = connection.Close(websocket.StatusPolicyViolation, "unexpected Agent time zone result")
					return
				}
				result := *message.AgentTimeZoneResult
				if result.Revision < 1 || !core.ValidTimeZone(result.TimeZone) {
					_ = connection.Close(websocket.StatusPolicyViolation, "invalid Agent time zone result")
					return
				}
				if result.Revision != timeZoneAckRevision {
					continue
				}
				s.handleAgentTimeZoneResult(ctx, id, result)
				if result.Revision == timeZoneAckRevision {
					timeZoneAckDeadline = time.Time{}
					if result.Error == "" {
						timeZoneAckRevision = result.Revision
					}
				}
			default:
				_ = connection.Close(websocket.StatusUnsupportedData, "unsupported message type")
				return
			}
		case <-taskReady:
			if err := dispatchTask(); err != nil {
				slog.Error("dispatch signaled task for websocket", "agent_id", id, "error", err)
				return
			}
		case <-diagnosticRenewal:
			if err := reconcileDiagnostics(); err != nil {
				return
			}
		case <-diagReady:
			if err := reconcileDiagnostics(); err != nil {
				return
			}
		case <-challengeReady:
			if err := reconcileCertificateChallenges(); err != nil {
				return
			}
		case <-taskTicker.C:
			if diagnosticRenewal == nil {
				if err := reconcileDiagnostics(); err != nil {
					return
				}
			}
			if !timeZoneAckDeadline.IsZero() && !time.Now().Before(timeZoneAckDeadline) {
				_ = s.store.SetAgentTimeZoneStatus(ctx, id, timeZoneAckRevision, "failed", "Agent 响应超时，请重试")
				timeZoneAckDeadline = time.Time{}
			}
			if heartbeatReceived {
				if agentHasManagedCertificates && time.Since(lastManagedScan) > 30*time.Second {
					sources, sourceErr := s.store.AgentManagedCertificateSources(ctx, id)
					if sourceErr == nil {
						if err := writeWire(ctx, connection, core.WireMessage{Type: core.WireManagedCertificateSources, ManagedCertificateSources: sources}); err != nil {
							return
						}
					}
					lastManagedScan = time.Now()
				}
				if err := reconcileCertificateChallenges(); err != nil {
					return
				}
			}
			if err := dispatchTask(); err != nil {
				slog.Error("claim fallback task for websocket", "agent_id", id, "error", err)
				return
			}
		}
	}
}

func writeWire(parent context.Context, connection *websocket.Conn, message core.WireMessage) error {
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	return trafficwire.Write(ctx, connection, message)
}
