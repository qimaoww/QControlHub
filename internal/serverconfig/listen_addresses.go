package serverconfig

import (
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/netpolicy"
)

const (
	ListenModeWildcard  = "wildcard"
	ListenModeAgent     = "agent"
	ListenModeAgentIPv4 = "agent_ipv4"
	ListenModeAgentIPv6 = "agent_ipv6"
)

// ListenAddressCandidate describes one host-bindable address discovered from an
// Agent. Local interface addresses come first because server cores bind local
// sockets; NAT public addresses are exposed as metadata rather than unbindable
// listener literals when interface addresses are known.
type ListenAddressCandidate struct {
	Address       string `json:"address"`
	Family        string `json:"family"`
	Source        string `json:"source"`
	Interface     string `json:"interface,omitempty"`
	PublicAddress string `json:"public_address,omitempty"`
}

func parseBindableIP(raw string) (netip.Addr, bool) {
	trimmed := strings.Trim(strings.TrimSpace(raw), "[]")
	if trimmed == "" || strings.Contains(trimmed, "%") {
		return netip.Addr{}, false
	}
	ip, err := netip.ParseAddr(trimmed)
	if err != nil {
		return netip.Addr{}, false
	}
	ip = ip.Unmap()
	if !ip.IsValid() || !ip.IsGlobalUnicast() || ip.IsUnspecified() || ip.IsLoopback() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || netpolicy.IsCloudflareAddress(ip) {
		return netip.Addr{}, false
	}
	return ip, true
}

func parsePublicLiteralIP(raw string) (netip.Addr, bool) {
	ip, ok := parseBindableIP(raw)
	if !ok || !netpolicy.IsPublicAddress(ip) {
		return netip.Addr{}, false
	}
	return ip, true
}

func ipFamilyName(ip netip.Addr) string {
	if ip.Is4() {
		return core.SubStoreAddressModeIPv4
	}
	return core.SubStoreAddressModeIPv6
}

func probedPublicByFamily(metrics core.HostMetrics) (string, string) {
	var v4, v6 string
	validSource := func(source string) bool {
		return source == "" || source == core.PublicIPProbeSourceAgent || source == core.PublicIPProbeSourceControlPlane
	}
	if validSource(metrics.PublicIPv4Source) {
		if ip, ok := parsePublicLiteralIP(metrics.PublicIPv4); ok && ip.Is4() {
			v4 = ip.String()
		}
	}
	if validSource(metrics.PublicIPv6Source) {
		if ip, ok := parsePublicLiteralIP(metrics.PublicIPv6); ok && !ip.Is4() {
			v6 = ip.String()
		}
	}
	return v4, v6
}

// ListenAddressCandidates returns the deduplicated, bindable IP addresses read
// from the Agent. Callers must apply metrics redaction before invoking this if
// the principal lacks metrics.read.
func ListenAddressCandidates(agent core.Agent) []ListenAddressCandidate {
	bindingByLocal := make(map[string]string, len(agent.Metrics.PublicIPBindings))
	for _, binding := range agent.Metrics.PublicIPBindings {
		localIP, okLocal := parseBindableIP(binding.LocalAddress)
		publicIP, okPublic := parsePublicLiteralIP(binding.Address)
		if !okLocal || !okPublic || localIP.Is4() != publicIP.Is4() {
			continue
		}
		if _, exists := bindingByLocal[localIP.String()]; !exists {
			bindingByLocal[localIP.String()] = publicIP.String()
		}
	}
	probedV4, probedV6 := probedPublicByFamily(agent.Metrics)

	if len(agent.Metrics.NetworkInterfaces) > 0 {
		preferredIface := ""
		if agent.Labels[core.NodeIPModeLabel] == core.NodeIPModeInterface {
			preferredIface = strings.TrimSpace(agent.Labels[core.NodeIPInterfaceLabel])
		}
		type entry struct {
			candidate ListenAddressCandidate
			prefIface int
			familyOrd int
			publicOrd int
			order     int
		}
		entries := make([]entry, 0, 8)
		seen := make(map[string]struct{}, 8)
		order := 0
		for _, iface := range agent.Metrics.NetworkInterfaces {
			ifaceName := strings.TrimSpace(iface.Name)
			pref := 1
			if preferredIface != "" && ifaceName == preferredIface {
				pref = 0
			}
			for _, raw := range iface.Addresses {
				ip, ok := parseBindableIP(raw)
				if !ok {
					continue
				}
				canonical := ip.String()
				if _, duplicate := seen[canonical]; duplicate {
					continue
				}
				seen[canonical] = struct{}{}
				publicAddr := bindingByLocal[canonical]
				isPublic := netpolicy.IsPublicAddress(ip)
				if publicAddr == "" && isPublic {
					publicAddr = canonical
				}
				familyOrd := 1
				if ip.Is4() {
					familyOrd = 0
				}
				publicOrd := 2
				if isPublic {
					publicOrd = 0
				} else if publicAddr != "" {
					publicOrd = 1
				}
				entries = append(entries, entry{
					candidate: ListenAddressCandidate{
						Address:       canonical,
						Family:        ipFamilyName(ip),
						Source:        "interface",
						Interface:     ifaceName,
						PublicAddress: publicAddr,
					},
					prefIface: pref,
					familyOrd: familyOrd,
					publicOrd: publicOrd,
					order:     order,
				})
				order++
			}
		}
		sort.SliceStable(entries, func(i, j int) bool {
			if entries[i].prefIface != entries[j].prefIface {
				return entries[i].prefIface < entries[j].prefIface
			}
			if entries[i].familyOrd != entries[j].familyOrd {
				return entries[i].familyOrd < entries[j].familyOrd
			}
			if entries[i].publicOrd != entries[j].publicOrd {
				return entries[i].publicOrd < entries[j].publicOrd
			}
			return entries[i].order < entries[j].order
		})
		result := make([]ListenAddressCandidate, 0, len(entries))
		var v4Indexes, v6Indexes []int
		for _, item := range entries {
			idx := len(result)
			result = append(result, item.candidate)
			if item.candidate.Family == core.SubStoreAddressModeIPv4 {
				v4Indexes = append(v4Indexes, idx)
			} else {
				v6Indexes = append(v6Indexes, idx)
			}
		}
		// On single-IP NAT hosts where PublicIPBindings is omitted, annotate the
		// sole local address of that family with the verified probed public IP.
		if len(v4Indexes) == 1 && result[v4Indexes[0]].PublicAddress == "" && probedV4 != "" {
			result[v4Indexes[0]].PublicAddress = probedV4
		}
		if len(v6Indexes) == 1 && result[v6Indexes[0]].PublicAddress == "" && probedV6 != "" {
			result[v6Indexes[0]].PublicAddress = probedV6
		}
		return result
	}

	// Fallback when an Agent has not reported interface addresses yet (or for
	// shared users whose private NIC inventory was redacted by scopeAgentPresentation):
	// reuse verified literal node IPs (never hostnames or unverified relays).
	resolved := agent.NodeIPs
	if len(resolved) == 0 {
		resolved = netpolicy.ResolveNodeIPs(agent.Metrics, agent.Labels)
	}
	result := make([]ListenAddressCandidate, 0, len(resolved))
	seen := make(map[string]struct{}, len(resolved))
	for _, item := range resolved {
		ip, ok := parseBindableIP(item.Address)
		if !ok {
			continue
		}
		canonical := ip.String()
		if _, duplicate := seen[canonical]; duplicate {
			continue
		}
		seen[canonical] = struct{}{}
		source := item.Source
		if source == "client_address" || source == "public_host" || source == "public_ip" {
			source = "manual"
		}
		result = append(result, ListenAddressCandidate{
			Address:       canonical,
			Family:        ipFamilyName(ip),
			Source:        source,
			Interface:     item.Interface,
			PublicAddress: canonical,
		})
	}
	return result
}

// DefaultWildcardListen returns the wildcard listen address for a protocol.
func DefaultWildcardListen(protocol Protocol) string {
	if protocol.DefaultListen != "" {
		return protocol.DefaultListen
	}
	return "0.0.0.0"
}

// ResolveListenMode resolves an optional listen_mode against the Agent's
// bindable addresses. Empty or "wildcard" selects the protocol's default
// wildcard listen address.
func ResolveListenMode(agent core.Agent, protocol Protocol, mode string) (string, error) {
	mode = strings.TrimSpace(mode)
	if mode == "" || mode == ListenModeWildcard {
		return DefaultWildcardListen(protocol), nil
	}
	var wantFamily string
	switch mode {
	case ListenModeAgent:
	case ListenModeAgentIPv4:
		wantFamily = core.SubStoreAddressModeIPv4
	case ListenModeAgentIPv6:
		wantFamily = core.SubStoreAddressModeIPv6
	default:
		return "", fmt.Errorf("%w: listen_mode 仅支持 wildcard、agent、agent_ipv4 或 agent_ipv6", ErrInvalidPlanInput)
	}
	for _, candidate := range ListenAddressCandidates(agent) {
		if wantFamily == "" || candidate.Family == wantFamily {
			return candidate.Address, nil
		}
	}
	switch wantFamily {
	case core.SubStoreAddressModeIPv4:
		return "", fmt.Errorf("%w: 节点暂无可复用的 IPv4 监听地址", ErrInvalidPlanInput)
	case core.SubStoreAddressModeIPv6:
		return "", fmt.Errorf("%w: 节点暂无可复用的 IPv6 监听地址", ErrInvalidPlanInput)
	default:
		return "", fmt.Errorf("%w: 节点暂无可复用的监听地址", ErrInvalidPlanInput)
	}
}
