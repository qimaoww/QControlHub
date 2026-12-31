package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const (
	defaultPublicIPProbeEvery = 5 * time.Minute
	minPublicIPProbeEvery     = time.Minute
	maxPublicIPProbeEvery     = 24 * time.Hour
	publicIPProbeTimeout      = 5 * time.Second
	publicIPProbeMaxBodyBytes = 64
	publicIPProbeUserAgent    = "QControlHub-Agent"
)

// PublicIPProber discovers the node's public egress address for each family
// with outbound probes to operator-selected echo services. The control plane's
// connection-derived observation can only ever see the family the WSS
// connection used, so these probes close the dual-stack blind spot for
// client-access address candidates.
type PublicIPProber struct {
	mu                    sync.Mutex
	addresses             [2]string
	sources               [2]string
	observedAt, changedAt [2]time.Time
	interfaces            []core.HostNetworkInterface
	config                publicIPProbeRuntimeConfig
	local                 bool
	generation            uint64
	wake                  chan struct{}
	inflight              chan struct{}

	httpV4   *http.Client
	httpV6   *http.Client
	interval time.Duration
}

type publicIPProbeRuntimeConfig struct {
	endpoints [2][]string
	source    string
}

// normalizePublicIPProbeEvery clamps the configured probe interval. Zero means
// the default cadence.
func normalizePublicIPProbeEvery(value time.Duration) time.Duration {
	if value == 0 {
		return defaultPublicIPProbeEvery
	}
	if value < minPublicIPProbeEvery {
		return minPublicIPProbeEvery
	}
	if value > maxPublicIPProbeEvery {
		return maxPublicIPProbeEvery
	}
	return value
}

// NewPublicIPProber builds a managed-capable prober from optional local
// operator-supplied endpoints. Local configuration is one endpoint per family;
// only managed zero-configuration supplies the approved same-family fallback.
// Probes use a direct connection so an operator proxy can never turn a proxy
// egress address into a node address.
func NewPublicIPProber(interval time.Duration, ipv4Endpoints, ipv6Endpoints []string) (*PublicIPProber, error) {
	ipv4, err := singleProbeEndpoint(ipv4Endpoints)
	if err != nil {
		return nil, fmt.Errorf("IPv4 public IP probe: %w", err)
	}
	ipv6, err := singleProbeEndpoint(ipv6Endpoints)
	if err != nil {
		return nil, fmt.Errorf("IPv6 public IP probe: %w", err)
	}
	config := core.PublicIPProbeConfig{IPv4Endpoint: ipv4, IPv6Endpoint: ipv6, IntervalSeconds: uint32(normalizePublicIPProbeEvery(interval) / time.Second)}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	prober := &PublicIPProber{
		httpV4:   publicIPProbeClient("tcp4"),
		httpV6:   publicIPProbeClient("tcp6"),
		interval: normalizePublicIPProbeEvery(interval),
		wake:     make(chan struct{}, 1),
	}
	if ipv4 != "" || ipv6 != "" {
		prober.local = true
		prober.config = publicIPProbeRuntimeConfig{endpoints: [2][]string{{ipv4}, {ipv6}}, source: core.PublicIPProbeSourceAgent}
	}
	return prober, nil
}

// singleProbeEndpoint returns the one explicit trust anchor for a family.
// Multiple endpoints are rejected so failure cannot silently switch owners.
func singleProbeEndpoint(configured []string) (string, error) {
	filtered := make([]string, 0, len(configured))
	for _, endpoint := range configured {
		if endpoint = strings.TrimSpace(endpoint); endpoint != "" {
			filtered = append(filtered, endpoint)
		}
	}
	if len(filtered) > 1 {
		return "", errors.New("exactly one endpoint per address family is allowed")
	}
	if len(filtered) == 0 {
		return "", nil
	}
	return filtered[0], nil
}

// Run probes configured families immediately and then on every tick. A failed
// family is cleared so a stale value cannot outlive its latest verification.
func (prober *PublicIPProber) Run(ctx context.Context) {
	if prober == nil {
		return
	}
	prober.probeAll(ctx)
	timer := time.NewTimer(prober.currentInterval())
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-prober.wake:
			prober.probeAll(ctx)
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(prober.currentInterval())
		case <-timer.C:
			prober.probeAll(ctx)
			timer.Reset(prober.currentInterval())
		}
	}
}

func (prober *PublicIPProber) probeAll(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	prober.mu.Lock()
	if prober.inflight != nil {
		done := prober.inflight
		prober.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return
	}
	done := make(chan struct{})
	prober.inflight = done
	config := prober.config
	generation := prober.generation
	clients := [2]*http.Client{prober.httpV4, prober.httpV6}
	prober.mu.Unlock()
	defer func() {
		prober.mu.Lock()
		close(done)
		prober.inflight = nil
		prober.mu.Unlock()
	}()

	results := [2]string{}
	var wait sync.WaitGroup
	for family, endpoints := range config.endpoints {
		if len(endpoints) == 0 || endpoints[0] == "" {
			continue
		}
		wait.Add(1)
		go func(family int, endpoints []string) {
			defer wait.Done()
			results[family] = probePublicIPFamily(ctx, clients[family], endpoints, family == 0)
		}(family, endpoints)
	}
	wait.Wait()

	prober.mu.Lock()
	if generation != prober.generation {
		prober.mu.Unlock()
		return
	}
	previous := prober.addresses
	for family := range results {
		now := time.Now().UTC()
		if previous[family] != "" && previous[family] != results[family] {
			prober.changedAt[family] = now
		}
		prober.observedAt[family] = time.Time{}
		if results[family] != "" {
			prober.observedAt[family] = now
		}
		prober.addresses[family] = results[family]
		if results[family] == "" {
			prober.sources[family] = ""
		} else {
			prober.sources[family] = config.source
		}
	}
	prober.mu.Unlock()
	for family, address := range results {
		if previous[family] == address {
			continue
		}
		label := "IPv6"
		if family == 0 {
			label = "IPv4"
		}
		if address == "" {
			slog.Info("cleared unverifiable public egress address", "family", label, "source", config.source)
		} else {
			slog.Info("verified public egress address", "family", label, "source", config.source)
		}
	}
}

func (prober *PublicIPProber) currentInterval() time.Duration {
	prober.mu.Lock()
	defer prober.mu.Unlock()
	return prober.interval
}

// ApplyManagedConfig atomically replaces the control-plane supplied config.
// A local Agent configuration is authoritative and cannot be silently
// overridden. Any accepted change clears cached values before a fresh probe.
func (prober *PublicIPProber) ApplyManagedConfig(config core.PublicIPProbeConfig) error {
	if prober == nil {
		return nil
	}
	config.IPv4Endpoint = strings.TrimSpace(config.IPv4Endpoint)
	config.IPv4FallbackEndpoint = strings.TrimSpace(config.IPv4FallbackEndpoint)
	config.IPv6Endpoint = strings.TrimSpace(config.IPv6Endpoint)
	config.IPv6FallbackEndpoint = strings.TrimSpace(config.IPv6FallbackEndpoint)
	if err := config.Validate(); err != nil {
		return err
	}
	prober.mu.Lock()
	if prober.local {
		prober.mu.Unlock()
		return nil
	}
	interval := defaultPublicIPProbeEvery
	if config.IntervalSeconds != 0 {
		interval = time.Duration(config.IntervalSeconds) * time.Second
	}
	endpoints := [2][]string{
		compactProbeEndpoints(config.IPv4Endpoint, config.IPv4FallbackEndpoint),
		compactProbeEndpoints(config.IPv6Endpoint, config.IPv6FallbackEndpoint),
	}
	next := publicIPProbeRuntimeConfig{endpoints: endpoints, source: core.PublicIPProbeSourceControlPlane}
	if reflect.DeepEqual(prober.config, next) && prober.interval == interval {
		prober.mu.Unlock()
		return nil
	}
	prober.config = next
	prober.interval = interval
	prober.generation++
	prober.addresses = [2]string{}
	prober.sources = [2]string{}
	prober.observedAt, prober.changedAt = [2]time.Time{}, [2]time.Time{}
	prober.mu.Unlock()
	prober.requestRefresh()
	return nil
}

func (prober *PublicIPProber) requestRefresh() {
	select {
	case prober.wake <- struct{}{}:
	default:
	}
}

// Snapshot returns the most recent probed public addresses.
func (prober *PublicIPProber) Snapshot() (ipv4, ipv6 string) {
	if prober == nil {
		return "", ""
	}
	prober.mu.Lock()
	defer prober.mu.Unlock()
	return prober.addresses[0], prober.addresses[1]
}

func (prober *PublicIPProber) SnapshotWithSources() (ipv4, ipv6, ipv4Source, ipv6Source string) {
	if prober == nil {
		return "", "", "", ""
	}
	prober.mu.Lock()
	defer prober.mu.Unlock()
	return prober.addresses[0], prober.addresses[1], prober.sources[0], prober.sources[1]
}

func (prober *PublicIPProber) applySnapshot(m *core.HostMetrics) {
	if prober == nil {
		return
	}
	prober.mu.Lock()
	defer prober.mu.Unlock()
	prober.observeInterfacesLocked(m.NetworkInterfaces)
	m.PublicIPv4, m.PublicIPv6 = prober.addresses[0], prober.addresses[1]
	m.PublicIPv4Source, m.PublicIPv6Source = prober.sources[0], prober.sources[1]
	m.PublicIPv4ObservedAt, m.PublicIPv6ObservedAt = prober.observedAt[0], prober.observedAt[1]
	m.PublicIPv4ChangedAt, m.PublicIPv6ChangedAt = prober.changedAt[0], prober.changedAt[1]
}

// A nil list is a partial collection, not a removal. Keep NAT addresses
// until rechecked: they were never assigned to the local interface.
func (prober *PublicIPProber) observeInterfacesLocked(current []core.HostNetworkInterface) {
	if current == nil || (len(prober.config.endpoints[0]) == 0 && len(prober.config.endpoints[1]) == 0) {
		return
	}
	previous := prober.interfaces
	if previous != nil && equalNetworkInterfaces(previous, current) {
		return
	}
	prober.interfaces = cloneNetworkInterfaces(current)
	if previous == nil {
		return
	}
	for family, address := range prober.addresses {
		if address != "" && core.HasInterfaceAddress(previous, address) && !core.HasInterfaceAddress(current, address) {
			prober.addresses[family], prober.sources[family] = "", ""
			prober.observedAt[family] = time.Time{}
			prober.changedAt[family] = time.Now().UTC()
		}
	}
	// An in-flight response might still describe the previous network.
	prober.generation++
	prober.requestRefresh()
}

func (prober *PublicIPProber) Enabled() bool {
	if prober == nil {
		return false
	}
	prober.mu.Lock()
	defer prober.mu.Unlock()
	return len(prober.config.endpoints[0]) > 0 && prober.config.endpoints[0][0] != "" || len(prober.config.endpoints[1]) > 0 && prober.config.endpoints[1][0] != ""
}

func compactProbeEndpoints(primary, fallback string) []string {
	endpoints := make([]string, 0, 2)
	if primary = strings.TrimSpace(primary); primary != "" {
		endpoints = append(endpoints, primary)
	}
	if fallback = strings.TrimSpace(fallback); fallback != "" {
		endpoints = append(endpoints, fallback)
	}
	return endpoints
}
