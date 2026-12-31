package netpolicy

import (
	"net/netip"
	"slices"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

// ResolveNodeIPs resolves the node's shared address policy separately for each
// family. A forced source must not silently fall back to another source.
func ResolveNodeIPs(metrics core.HostMetrics, labels map[string]string) []core.NodeIP {
	result := make([]core.NodeIP, 0, 2)
	mode := labels[core.NodeIPModeLabel]
	for _, ipv4 := range []bool{true, false} {
		public := func(raw string) string {
			ip, err := netip.ParseAddr(strings.Trim(strings.TrimSpace(raw), "[]"))
			if err != nil {
				return ""
			}
			ip = ip.Unmap()
			if ip.Is4() != ipv4 || !IsPublicAddress(ip) || IsCloudflareAddress(ip) {
				return ""
			}
			return ip.String()
		}
		var selected core.NodeIP
		switch mode {
		case core.NodeIPModeInterface, core.NodeIPModeProbe:
		default:
			for _, key := range []string{"client_address", "public_host", "public_ip"} {
				if address := public(labels[key]); address != "" {
					selected = core.NodeIP{Address: address, Source: key}
					break
				}
			}
		}
		if selected.Address == "" && mode != core.NodeIPModeInterface {
			value, source := metrics.PublicIPv6, metrics.PublicIPv6Source
			if ipv4 {
				value, source = metrics.PublicIPv4, metrics.PublicIPv4Source
			}
			if source == "" || source == core.PublicIPProbeSourceAgent || source == core.PublicIPProbeSourceControlPlane {
				if address := public(value); address != "" {
					selected = core.NodeIP{Address: address, Source: "probe"}
				}
			}
		}
		if selected.Address == "" && mode != core.NodeIPModeProbe {
			for _, iface := range metrics.NetworkInterfaces {
				if mode == core.NodeIPModeInterface && iface.Name != labels[core.NodeIPInterfaceLabel] {
					continue
				}
				for _, raw := range iface.Addresses {
					if address := public(raw); address != "" {
						selected = core.NodeIP{Address: address, Source: "interface", Interface: iface.Name}
						break
					}
				}
				if selected.Address != "" {
					break
				}
			}
		}
		if selected.Address == "" && mode != core.NodeIPModeInterface && mode != core.NodeIPModeProbe {
			selected = core.NodeIP{Address: public(metrics.ObservedPublicIP), Source: "observed"}
		}
		if selected.Address != "" {
			result = append(result, selected)
		}
		if selected.Source == "probe" {
			for _, binding := range metrics.PublicIPBindings {
				candidate := core.NodeIP{Address: public(binding.Address), Source: "probe"}
				if candidate.Address == "" || slices.Contains(result, candidate) {
					continue
				}
				// An old observation is not usable once its bound source is gone.
				if metrics.NetworkInterfaces != nil && !core.HasInterfaceAddress(metrics.NetworkInterfaces, binding.LocalAddress) {
					continue
				}
				result = append(result, candidate)
			}
		}
	}
	return result
}
