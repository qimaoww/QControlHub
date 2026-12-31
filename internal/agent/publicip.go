package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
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
	withdrawn             [2]bool
	interfaces            []core.HostNetworkInterface
	config                publicIPProbeRuntimeConfig
	local                 bool
	generation            [2]uint64
	wake                  [2]chan struct{}
	inflight              [2]chan struct{}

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
		wake:     [2]chan struct{}{make(chan struct{}, 1), make(chan struct{}, 1)},
	}
	if ipv4 != "" || ipv6 != "" {
		prober.local = true
		prober.config = publicIPProbeRuntimeConfig{endpoints: [2][]string{compactProbeEndpoints(ipv4, ""), compactProbeEndpoints(ipv6, "")}, source: core.PublicIPProbeSourceAgent}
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

// Run each family independently. A slow or changing IPv6 path must not
// postpone IPv4 verification, or reset the IPv4 timer (and vice versa).
func (prober *PublicIPProber) Run(ctx context.Context) {
	if prober == nil {
		return
	}
	var workers sync.WaitGroup
	for family := range prober.wake {
		workers.Go(func() {
			for ctx.Err() == nil {
				delay := prober.probeFamily(ctx, family)
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
				case <-prober.wake[family]:
				case <-timer.C:
				}
				timer.Stop()
			}
		})
	}
	workers.Wait()
}

func (prober *PublicIPProber) probeFamily(ctx context.Context, family int) time.Duration {
	prober.mu.Lock()
	interval := prober.interval
	if done := prober.inflight[family]; done != nil {
		prober.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return interval
	}
	// The snapshot below includes any refresh already queued before this lock.
	select {
	case <-prober.wake[family]:
	default:
	}
	config := prober.config
	endpoints := config.endpoints[family]
	if len(endpoints) == 0 {
		prober.mu.Unlock()
		return interval
	}
	generation := prober.generation[family]
	client := prober.httpV4
	if family == 1 {
		client = prober.httpV6
	}
	done := make(chan struct{})
	prober.inflight[family] = done
	prober.mu.Unlock()

	address := probePublicIPFamily(ctx, client, endpoints, family == 0)
	prober.mu.Lock()
	close(done)
	prober.inflight[family] = nil
	if generation != prober.generation[family] || ctx.Err() != nil {
		prober.mu.Unlock()
		return interval
	}
	previous := prober.addresses[family]
	now := time.Now().UTC()
	if previous != "" && previous != address {
		prober.changedAt[family] = now
	}
	prober.addresses[family] = address
	if address == "" {
		prober.sources[family] = ""
		prober.observedAt[family] = time.Time{}
		// Retry once after losing a verified IP, including withdrawal during
		// rotation. Never poll a persistently unavailable family every minute.
		if previous != "" || prober.withdrawn[family] {
			interval = minPublicIPProbeEvery
		}
	} else {
		prober.sources[family] = config.source
		prober.observedAt[family] = now
	}
	prober.withdrawn[family] = false
	prober.mu.Unlock()
	if previous != address {
		label := [2]string{"IPv4", "IPv6"}[family]
		if address == "" {
			slog.Info("cleared unverifiable public egress address", "family", label, "source", config.source)
		} else {
			slog.Info("verified public egress address", "family", label, "source", config.source)
		}
	}
	return interval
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
	for family := range prober.generation {
		prober.requestRefreshLocked(family)
	}
	prober.withdrawn = [2]bool{}
	prober.interfaces = nil
	prober.addresses = [2]string{}
	prober.sources = [2]string{}
	prober.observedAt, prober.changedAt = [2]time.Time{}, [2]time.Time{}
	prober.mu.Unlock()
	return nil
}

func (prober *PublicIPProber) requestRefreshLocked(family int) {
	// Discard responses that were started on the previous network or config.
	prober.generation[family]++
	select {
	case prober.wake[family] <- struct{}{}:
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
		if len(prober.config.endpoints[family]) == 0 || slices.Equal(interfaceBindings(previous, family), interfaceBindings(current, family)) {
			continue
		}
		prober.requestRefreshLocked(family)
		if address != "" && core.HasInterfaceAddress(previous, address) && !core.HasInterfaceAddress(current, address) {
			prober.withdrawn[family] = true
			prober.addresses[family], prober.sources[family] = "", ""
			prober.observedAt[family] = time.Time{}
			prober.changedAt[family] = time.Now().UTC()
		}
	}
}

// Only built on a changed interface snapshot, not on every metrics sample.
func interfaceBindings(interfaces []core.HostNetworkInterface, family int) [][2]string {
	bindings := make([][2]string, 0, len(interfaces))
	for _, iface := range interfaces {
		for _, address := range iface.Addresses {
			if strings.Contains(address, ":") == (family == 1) {
				bindings = append(bindings, [2]string{iface.Name, address})
			}
		}
	}
	return bindings
}

func (prober *PublicIPProber) Enabled() bool {
	if prober == nil {
		return false
	}
	prober.mu.Lock()
	defer prober.mu.Unlock()
	return len(prober.config.endpoints[0]) > 0 || len(prober.config.endpoints[1]) > 0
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
