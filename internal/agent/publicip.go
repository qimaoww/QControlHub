package agent

import (
	"context"
	"crypto/tls"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const (
	defaultPublicIPProbeEvery = 5 * time.Minute
	minPublicIPProbeEvery     = time.Minute
	publicIPProbeTimeout      = 5 * time.Second
	publicIPPanelTimeout      = 3 * time.Second
	publicIPProbeMaxBodyBytes = 64
	publicIPProbeUserAgent    = "QControlHub-Agent"
)

// PublicIPProber verifies each family with the panel before trying external echoes.
type PublicIPProber struct {
	mu                    sync.Mutex
	addresses             [2]string
	bindings              []core.PublicIPBinding
	sources               [2]string
	observedAt, changedAt [2]time.Time
	withdrawn             [2]bool
	interfaces            []core.HostNetworkInterface
	enabled               bool
	seeded                [2]bool
	cancel                [2]context.CancelFunc
	wake                  [2]chan struct{}
	inflight              [2]chan struct{}

	httpV4   *http.Client
	httpV6   *http.Client
	fallback [2]*http.Client
	interval time.Duration
}

func newPublicIPProber(tlsConfig *tls.Config) *PublicIPProber {
	// External echoes must never inherit the panel's private CA or client certificate.
	publicTLS := &tls.Config{MinVersion: tls.VersionTLS12}
	return &PublicIPProber{
		httpV4:   publicIPProbeClient("tcp4", tlsConfig),
		httpV6:   publicIPProbeClient("tcp6", tlsConfig),
		fallback: [2]*http.Client{publicIPProbeClient("tcp4", publicTLS), publicIPProbeClient("tcp6", publicTLS)},
		interval: defaultPublicIPProbeEvery,
		wake:     [2]chan struct{}{make(chan struct{}, 1), make(chan struct{}, 1)},
	}
}

// Run each family independently. A slow or changing IPv6 path must not
// postpone IPv4 verification, or reset the IPv4 timer (and vice versa).
func (prober *PublicIPProber) Run(ctx context.Context, panel panelIPProbe) {
	if prober == nil {
		return
	}
	var workers sync.WaitGroup
	for family := range prober.wake {
		workers.Go(func() {
			for ctx.Err() == nil {
				delay := prober.probeFamily(ctx, panel, family)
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

func (prober *PublicIPProber) probeFamily(ctx context.Context, panel panelIPProbe, family int) time.Duration {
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
	if !prober.enabled {
		prober.mu.Unlock()
		return interval
	}
	sources := probeSources(prober.interfaces, family == 0)
	seed := ""
	if prober.seeded[family] {
		// The initial WSS connection measured one route, not every source.
		prober.seeded[family] = false
		if len(sources) < 2 {
			prober.mu.Unlock()
			return interval
		}
		seed = prober.addresses[family]
	}
	done := make(chan struct{})
	probeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	prober.cancel[family] = cancel
	prober.inflight[family] = done
	prober.mu.Unlock()

	address, bindings := prober.discoverFamily(probeCtx, panel, family, seed, sources)
	prober.mu.Lock()
	close(done)
	prober.inflight[family] = nil
	prober.cancel[family] = nil
	if probeCtx.Err() != nil {
		prober.mu.Unlock()
		return interval
	}
	previous := prober.addresses[family]
	now := time.Now().UTC()
	if previous != "" && previous != address {
		prober.changedAt[family] = now
	}
	prober.addresses[family] = address
	prober.replaceBindingsLocked(family, bindings)
	if address == "" {
		prober.sources[family] = ""
		prober.observedAt[family] = time.Time{}
		// Retry once after losing a verified IP, including withdrawal during
		// rotation. Never poll a persistently unavailable family every minute.
		if previous != "" || prober.withdrawn[family] {
			interval = minPublicIPProbeEvery
		}
	} else {
		prober.sources[family] = core.PublicIPProbeSourceControlPlane
		prober.observedAt[family] = now
	}
	prober.withdrawn[family] = false
	prober.mu.Unlock()
	if previous != address {
		label := [2]string{"IPv4", "IPv6"}[family]
		if address == "" {
			slog.Info("cleared unverifiable public egress address", "family", label, "source", core.PublicIPProbeSourceControlPlane)
		} else {
			slog.Info("verified public egress address", "family", label, "source", core.PublicIPProbeSourceControlPlane)
		}
	}
	return interval
}

// ApplyManagedConfig never accepts a URL or reuses the handshake observation
// on a policy refresh. Each later verification needs a fresh connection.
func (prober *PublicIPProber) ApplyManagedConfig(config core.PublicIPProbeConfig) error {
	if prober == nil {
		return nil
	}
	if err := config.Validate(); err != nil {
		return err
	}
	interval := defaultPublicIPProbeEvery
	if config.IntervalSeconds != 0 {
		interval = time.Duration(config.IntervalSeconds) * time.Second
	}
	prober.mu.Lock()
	defer prober.mu.Unlock()
	if prober.enabled == config.Enabled && prober.interval == interval {
		return nil
	}
	initial := !prober.enabled && config.Enabled
	prober.enabled = config.Enabled
	prober.interval = interval
	for family := range prober.wake {
		prober.requestRefreshLocked(family)
	}
	if !config.Enabled {
		prober.withdrawn = [2]bool{}
		prober.interfaces = nil
		prober.addresses = [2]string{}
		prober.bindings = nil
		prober.sources = [2]string{}
		prober.observedAt, prober.changedAt = [2]time.Time{}, [2]time.Time{}
	}
	if !initial {
		return nil
	}
	if address, ok := verifiedProbeAddress(config.InitialIP); ok {
		family := 0
		if address.Is6() {
			family = 1
		}
		prober.seeded[family] = true
		prober.addresses[family] = address.String()
		prober.sources[family] = core.PublicIPProbeSourceControlPlane
		prober.observedAt[family] = time.Now().UTC()
	}
	return nil
}

func (prober *PublicIPProber) requestRefreshLocked(family int) {
	// Stop the old network/config's chain before it can start another request.
	if cancel := prober.cancel[family]; cancel != nil {
		cancel()
	}
	prober.seeded[family] = false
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
	m.PublicIPBindings = prober.bindings
	m.PublicIPv4Source, m.PublicIPv6Source = prober.sources[0], prober.sources[1]
	m.PublicIPv4ObservedAt, m.PublicIPv6ObservedAt = prober.observedAt[0], prober.observedAt[1]
	m.PublicIPv4ChangedAt, m.PublicIPv6ChangedAt = prober.changedAt[0], prober.changedAt[1]
}

// A nil list is a partial collection, not a removal. Keep NAT addresses
// until rechecked: they were never assigned to the local interface.
func (prober *PublicIPProber) observeInterfacesLocked(current []core.HostNetworkInterface) {
	if current == nil {
		return
	}
	previous := prober.interfaces
	if previous != nil && equalNetworkInterfaces(previous, current) {
		return
	}
	prober.interfaces = cloneNetworkInterfaces(current)
	// The first heartbeat precedes delivery of the managed policy. Retain
	// those bind candidates so a verified handshake can seed a multi-IP scan.
	if !prober.enabled {
		return
	}
	for family, address := range prober.addresses {
		if previous == nil && len(probeSources(current, family == 0)) < 2 {
			continue
		}
		if slices.Equal(interfaceBindings(previous, family), interfaceBindings(current, family)) {
			continue
		}
		prober.requestRefreshLocked(family)
		lost := address != "" && core.HasInterfaceAddress(previous, address) && !core.HasInterfaceAddress(current, address)
		if len(prober.bindings) > 0 {
			prober.bindings = slices.DeleteFunc(slices.Clone(prober.bindings), func(binding core.PublicIPBinding) bool {
				removed := strings.Contains(binding.LocalAddress, ":") == (family == 1) && !core.HasInterfaceAddress(current, binding.LocalAddress)
				if removed && binding.Address == address {
					lost = true
				}
				return removed
			})
		}
		if lost {
			prober.withdrawn[family] = true
			prober.addresses[family], prober.sources[family] = "", ""
			prober.changedAt[family] = time.Now().UTC()
			for _, binding := range prober.bindings {
				if strings.Contains(binding.Address, ":") == (family == 1) {
					prober.addresses[family] = binding.Address
					prober.sources[family] = core.PublicIPProbeSourceControlPlane
					break
				}
			}
			if prober.addresses[family] == "" {
				prober.observedAt[family] = time.Time{}
			}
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
	return prober.enabled
}
