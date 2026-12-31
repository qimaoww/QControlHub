//go:build linux

package main

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/api"
	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/store"
)

var version = "dev"

func main() {
	adminTokenDigest, err := adminTokenDigestFromEnv()
	if err != nil {
		slog.Error("invalid administrator token configuration", "error", err)
		os.Exit(1)
	}
	listenAddress := env("QCH_LISTEN", "127.0.0.1:8080")
	certFile := strings.TrimSpace(os.Getenv("QCH_TLS_CERT_FILE"))
	keyFile := strings.TrimSpace(os.Getenv("QCH_TLS_KEY_FILE"))
	if (certFile == "") != (keyFile == "") {
		slog.Error("QCH_TLS_CERT_FILE and QCH_TLS_KEY_FILE must be configured together")
		os.Exit(1)
	}
	behindTLSProxy := envBool("QCH_BEHIND_TLS_PROXY", false)
	allowInsecureHTTP := envBool("QCH_ALLOW_INSECURE_HTTP", false)
	secureTransport := certFile != "" || behindTLSProxy
	if !secureTransport && !isLoopbackListen(listenAddress) && !allowInsecureHTTP {
		slog.Error("refusing to expose authentication over cleartext HTTP", "listen", listenAddress, "hint", "configure TLS, set QCH_BEHIND_TLS_PROXY=true, or bind to loopback")
		os.Exit(1)
	}
	if allowInsecureHTTP && !secureTransport && !isLoopbackListen(listenAddress) {
		slog.Warn("INSECURE: authentication tokens will cross cleartext HTTP", "listen", listenAddress)
	}
	databaseURL := strings.TrimSpace(os.Getenv("QCH_DATABASE_URL"))
	if databaseURL == "" {
		slog.Error("QCH_DATABASE_URL is required")
		os.Exit(1)
	}
	trustedProxies, err := authn.ParseTrustedProxies(splitList(os.Getenv("QCH_TRUSTED_PROXY_CIDRS")))
	if err != nil {
		slog.Error("invalid QCH_TRUSTED_PROXY_CIDRS", "error", err)
		os.Exit(1)
	}
	probeInterval := envDuration("QCH_AGENT_PUBLIC_IP_PROBE_INTERVAL", 5*time.Minute)
	if probeInterval < time.Minute || probeInterval > 24*time.Hour {
		slog.Error("QCH_AGENT_PUBLIC_IP_PROBE_INTERVAL must be between 1m and 24h")
		os.Exit(1)
	}
	publicIPProbe := publicIPProbeConfigFromEnv(probeInterval)
	if err := publicIPProbe.Validate(); err != nil {
		slog.Error("invalid managed public IP probe configuration", "error", err)
		os.Exit(1)
	}
	startupTimeout, err := databaseStartupTimeout(os.Getenv("QCH_DATABASE_STARTUP_TIMEOUT"))
	if err != nil {
		slog.Error("invalid database startup timeout", "error", err)
		os.Exit(1)
	}
	startupContext, cancelStartup := context.WithTimeout(context.Background(), startupTimeout)
	allowInsecureDatabase := envBool("QCH_ALLOW_INSECURE_DATABASE", false)
	if allowInsecureDatabase {
		slog.Warn("remote PostgreSQL certificate verification is explicitly disabled")
	}
	configEncryptionKey, err := secretFromEnvOrFile("QCH_CONFIG_ENCRYPTION_KEY", "QCH_CONFIG_ENCRYPTION_KEY_FILE")
	if err != nil {
		slog.Error("load configuration encryption key", "error", err)
		os.Exit(1)
	}
	previousConfigEncryptionKeyList, err := secretFromEnvOrFile("QCH_CONFIG_ENCRYPTION_PREVIOUS_KEYS", "QCH_CONFIG_ENCRYPTION_PREVIOUS_KEYS_FILE")
	if err != nil {
		slog.Error("load previous configuration encryption keys", "error", err)
		os.Exit(1)
	}
	previousConfigEncryptionKeys := splitList(previousConfigEncryptionKeyList)
	if configEncryptionKey != "" {
		slog.Info("configuration payloads will be encrypted at rest")
	}
	slog.Info("opening PostgreSQL data store", "startup_timeout", startupTimeout)
	dataStore, err := store.OpenWithConfigKeyring(startupContext, databaseURL, allowInsecureDatabase, configEncryptionKey, previousConfigEncryptionKeys)
	if err == nil {
		if selection := strings.TrimSpace(os.Getenv("QCH_DEFAULT_AGENT_ENGINES")); selection != "" {
			var engines []core.Engine
			engines, err = core.ParseDefaultAgentEngines(selection)
			if err == nil {
				err = dataStore.InitializeDefaultAgentEngines(startupContext, engines)
			}
		}
	}
	cancelStartup()
	if err != nil {
		slog.Error("open data store", "error", err, "startup_timeout", startupTimeout)
		os.Exit(1)
	}
	defer dataStore.Close()

	var agentBinary []byte
	if binaryPath := strings.TrimSpace(os.Getenv("QCH_AGENT_BINARY_PATH")); binaryPath != "" {
		data, err := os.ReadFile(binaryPath)
		if err != nil {
			slog.Error("read QCH_AGENT_BINARY_PATH", "error", err)
			os.Exit(1)
		}
		agentBinary = data
		slog.Info("serving agent binary for one-click install", "path", binaryPath, "bytes", len(data))
	}
	var agentInstaller []byte
	if installerPath := strings.TrimSpace(os.Getenv("QCH_AGENT_INSTALLER_PATH")); installerPath != "" {
		data, err := os.ReadFile(installerPath)
		if err != nil {
			slog.Error("read QCH_AGENT_INSTALLER_PATH", "error", err)
			os.Exit(1)
		}
		agentInstaller = data
		slog.Info("serving add-node-credential-protected agent installer", "path", installerPath, "bytes", len(data))
	}

	apiServer := api.New(dataStore, api.Config{
		AdminTokenDigest:           adminTokenDigest,
		OperatorTokens:             splitList(os.Getenv("QCH_OPERATOR_TOKENS")),
		AuditorTokens:              splitList(os.Getenv("QCH_AUDITOR_TOKENS")),
		ReadonlyTokens:             splitList(os.Getenv("QCH_READONLY_TOKENS")),
		AllowedOrigins:             splitList(os.Getenv("QCH_CORS_ORIGINS")),
		SecureTransport:            secureTransport,
		DatabaseTLSVerified:        !allowInsecureDatabase,
		ConfigEncryptionConfigured: configEncryptionKey != "",
		TrustedProxies:             trustedProxies,
		AgentBinary:                agentBinary,
		AgentVersion:               version,
		ControlPlaneVersion:        version,
		AgentInstaller:             agentInstaller,
		WebhookSecret:              strings.TrimSpace(os.Getenv("QCH_WEBHOOK_SECRET")),
		PublicIPProbe:              publicIPProbe,
	})
	root := apiServer.Handler()

	server := &http.Server{
		Addr:              listenAddress,
		Handler:           root,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       20 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       90 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var workers sync.WaitGroup
	for _, worker := range []func(context.Context, *store.Store){janitor, pruneAccountHistory, runDashboardProbes, recordAgentMetricSamples, certificateMaintenance, cleanDeletedAgents, backfillClientConnectionLogs, maintainClientConnectionRollups, maintainClientConnectionHours, maintainTrafficRollups, maintainProbeRollups} {
		workers.Go(func() { worker(ctx, dataStore) })
	}
	workers.Go(func() { apiServer.MonitorAgentPresence(ctx) })
	workers.Go(func() { apiServer.MonitorPanelMetrics(ctx) })
	workers.Go(func() { startDiagnosticListener(ctx) })

	slog.Info("QControlHub control plane starting", "version", version, "listen", server.Addr, "tls", certFile != "", "behind_tls_proxy", behindTLSProxy)
	err = serveUntilStopped(ctx, server, func() error {
		if certFile != "" {
			return server.ListenAndServeTLS(certFile, keyFile)
		}
		return server.ListenAndServe()
	}, 10*time.Second)
	stop() // also stop workers when listen fails before a signal arrives
	join, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err = errors.Join(err, waitForWorkers(join, &workers)); err != nil {
		slog.Error("control plane stopped", "error", err)
		os.Exit(1)
	}
}

func waitForWorkers(ctx context.Context, workers *sync.WaitGroup) error {
	done := make(chan struct{})
	go func() { workers.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Shutdown closes the listener before it drains HTTP requests and does not
// track hijacked WebSockets. Keep the database open until both have stopped.
func serveUntilStopped(ctx context.Context, server *http.Server, listen func() error, timeout time.Duration) error {
	requests, cancelRequests := context.WithCancel(context.Background())
	defer cancelRequests()
	server.BaseContext = func(net.Listener) context.Context { return requests }
	var handlers sync.WaitGroup
	handler := server.Handler
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlers.Add(1)
		defer handlers.Done()
		handler.ServeHTTP(w, r)
	})
	served := make(chan error, 1)
	go func() { served <- listen() }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	shutdown, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil {
		cancelRequests()
		return errors.Join(err, server.Close())
	}
	// No new handlers can start after a successful Shutdown. Remaining
	// handlers have taken ownership of their connections (Agent WebSockets).
	cancelRequests()
	if err := <-served; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return waitForWorkers(shutdown, &handlers)
}
