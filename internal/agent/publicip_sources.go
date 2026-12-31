package agent

import (
	"context"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const publicIPSourceWorkers = 4

// Routed addresses are candidates for a local bind, never public results.
// Include private sources: different source addresses may use different NATs.
func probeSources(interfaces []core.HostNetworkInterface, ipv4 bool) []netip.Addr {
	var sources []netip.Addr
	for _, iface := range interfaces {
		for _, raw := range iface.Addresses {
			ip, err := core.DiagnosticAddress(raw)
			if err != nil || ip.Is4() != ipv4 || slices.Contains(sources, ip) {
				continue
			}
			sources = append(sources, ip)
			if len(sources) == core.MaxPublicIPBindingsPerFamily {
				return sources
			}
		}
	}
	return sources
}

// Keep the normal single-source path. For multiple sources, use a small pool
// and collect in input order so completion order cannot change the selection.
func probeRoutes(ctx context.Context, sources []netip.Addr, seed string, probe func(context.Context) string) (string, []core.PublicIPBinding) {
	if len(sources) < 2 {
		return probe(ctx), nil
	}
	primary := seed
	results := make([]core.PublicIPBinding, len(sources))
	var workers sync.WaitGroup
	if seed == "" {
		// A stalled default route must not exhaust the budget of a working one.
		workers.Go(func() { primary = probe(ctx) })
	}
	width := min(publicIPSourceWorkers, len(sources))
	for start := range width {
		workers.Go(func() {
			for i := start; i < len(sources) && ctx.Err() == nil; i += width {
				local := sources[i].String()
				if local == seed {
					continue
				}
				attempt := context.WithValue(ctx, probeSourceKey{}, sources[i])
				// Reserve time for later sources even when this route stalls.
				if deadline, ok := ctx.Deadline(); ok && i+width < len(sources) {
					remaining := 1 + (len(sources)-1-i)/width
					limited, cancel := context.WithTimeout(attempt, time.Until(deadline)/time.Duration(remaining))
					results[i].Address = probe(limited)
					cancel()
				} else {
					results[i].Address = probe(attempt)
				}
				results[i].LocalAddress = local
			}
		})
	}
	workers.Wait()
	seen := make(map[string]bool, len(results))
	bindings := results[:0]
	for _, result := range results {
		if result.Address == "" || seen[result.Address] {
			continue
		}
		if primary == "" {
			primary = result.Address
		}
		seen[result.Address] = true
		if result.Address == primary && result.LocalAddress == primary {
			// The default address is directly bindable, as on single-IP hosts.
			continue
		}
		bindings = append(bindings, result)
	}
	return primary, bindings
}

func (prober *PublicIPProber) discoverFamily(ctx context.Context, panel panelIPProbe, family int, seed string, sources []netip.Addr) (string, []core.PublicIPBinding) {
	client := prober.httpV4
	if family == 1 {
		client = prober.httpV6
	}
	start := time.Now()
	panelCtx := ctx
	if len(sources) > 1 {
		var cancel context.CancelFunc
		panelCtx, cancel = context.WithDeadline(ctx, start.Add(publicIPPanelTimeout))
		defer cancel()
	}
	primary, bindings := probeRoutes(panelCtx, sources, seed, func(attempt context.Context) string {
		return panel.probeFamily(attempt, client, family == 0)
	})
	// Do not contact an external service if the panel verified even one
	// route for this family. All attempts share the existing family budget.
	if primary != "" || ctx.Err() != nil {
		return primary, bindings
	}
	fallbackCtx, cancel := context.WithDeadline(ctx, start.Add(publicIPProbeTimeout))
	defer cancel()
	return probeRoutes(fallbackCtx, sources, "", func(attempt context.Context) string {
		deadline, _ := attempt.Deadline()
		return probePublicIPFallback(attempt, prober.fallback[family], family == 0, deadline)
	})
}

// Snapshots held by the telemetry writer are immutable. Replace only the
// completed family and preserve stable IPv4-before-IPv6 order.
func (prober *PublicIPProber) replaceBindingsLocked(family int, bindings []core.PublicIPBinding) {
	other := slices.DeleteFunc(slices.Clone(prober.bindings), func(b core.PublicIPBinding) bool {
		return strings.Contains(b.Address, ":") == (family == 1)
	})
	if family == 0 {
		prober.bindings = slices.Concat(bindings, other)
	} else {
		prober.bindings = slices.Concat(other, bindings)
	}
}
