package core

import (
	"net/netip"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/netpolicy"
)

const (
	NodeIPModeAuto       = "auto"
	NodeIPModeInterface  = "interface"
	NodeIPModeProbe      = "probe"
	NodeIPModeLabel      = "node_ip_mode"
	NodeIPInterfaceLabel = "node_ip_interface"
)

type NodeIP struct {
	Address   string `json:"address"`
	Source    string `json:"source"`
	Interface string `json:"interface,omitempty"`
}

// ResolveNodeIPs resolves the node's shared address policy separately for each
// family. A forced source must not silently fall back to another source.
func ResolveNodeIPs(metrics HostMetrics, labels map[string]string) []NodeIP {
	result := make([]NodeIP, 0, 2)
	mode := labels[NodeIPModeLabel]
	for _, ipv4 := range []bool{true, false} {
		public := func(raw string) string {
			ip, err := netip.ParseAddr(strings.Trim(strings.TrimSpace(raw), "[]"))
			if err != nil {
				return ""
			}
			ip = ip.Unmap()
			if ip.Is4() != ipv4 || !netpolicy.IsPublicAddress(ip) || netpolicy.IsCloudflareAddress(ip) {
				return ""
			}
			return ip.String()
		}
		var selected NodeIP
		switch mode {
		case NodeIPModeInterface, NodeIPModeProbe:
		default:
			for _, key := range []string{"client_address", "public_host", "public_ip"} {
				if address := public(labels[key]); address != "" {
					selected = NodeIP{Address: address, Source: key}
					break
				}
			}
		}
		if selected.Address == "" && mode != NodeIPModeInterface {
			value, source := metrics.PublicIPv6, metrics.PublicIPv6Source
			if ipv4 {
				value, source = metrics.PublicIPv4, metrics.PublicIPv4Source
			}
			if source == "" || source == PublicIPProbeSourceAgent || source == PublicIPProbeSourceControlPlane {
				if address := public(value); address != "" {
					selected = NodeIP{Address: address, Source: "probe"}
				}
			}
		}
		if selected.Address == "" && mode != NodeIPModeProbe {
			for _, iface := range metrics.NetworkInterfaces {
				if mode == NodeIPModeInterface && iface.Name != labels[NodeIPInterfaceLabel] {
					continue
				}
				for _, raw := range iface.Addresses {
					if address := public(raw); address != "" {
						selected = NodeIP{Address: address, Source: "interface", Interface: iface.Name}
						break
					}
				}
				if selected.Address != "" {
					break
				}
			}
		}
		if selected.Address == "" && mode != NodeIPModeInterface && mode != NodeIPModeProbe {
			selected = NodeIP{Address: public(metrics.ObservedPublicIP), Source: "observed"}
		}
		if selected.Address != "" {
			result = append(result, selected)
		}
	}
	return result
}
