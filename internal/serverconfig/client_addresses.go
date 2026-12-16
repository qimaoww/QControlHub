package serverconfig

import (
	"net/netip"
	"sort"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/netpolicy"
)

type ClientAddressCandidate struct {
	Address       string
	Source        string
	Family        string
	ProfileOnly   bool
	TLSDomainOnly bool
}

func NormalizeClientAddressMode(value string) string {
	if value == core.SubStoreAddressModeIPv4 || value == core.SubStoreAddressModeIPv6 {
		return value
	}
	return core.SubStoreAddressModeAuto
}

// clientProfileAddress resolves the automatic address used by one listening
// endpoint. A requested family without a matching candidate falls back to the
// first available candidate so a profile never renders an empty address.
func clientProfileAddress(candidates []ClientAddressCandidate, mode string) ClientAddressCandidate {
	if mode == core.SubStoreAddressModeIPv4 || mode == core.SubStoreAddressModeIPv6 {
		for _, candidate := range candidates {
			if candidate.Family == mode {
				return candidate
			}
		}
	}
	if len(candidates) > 0 {
		return candidates[0]
	}
	return ClientAddressCandidate{}
}

func ManagedTLSClientDomain(input Input) string {
	if input.TLSMode == "caddy" || input.TLSMode == "nginx" || input.Protocol == ProtocolXHTTPTLS && input.TLSEnabled {
		return strings.TrimSpace(input.TLSServerName)
	}
	return ""
}

func ClientDialAddress(engine core.Engine, input Input, candidates []ClientAddressCandidate, labels map[string]string) (string, string, bool) {
	mode := core.SubStoreAddressModeAuto
	if value, exists := labels[core.ClientProfileFamilyLabel(engine, input.Listen, input.Port)]; exists {
		mode = NormalizeClientAddressMode(value)
	}
	address, overridden := strings.TrimSpace(labels[core.ClientProfileAddressLabel(engine, input.Listen, input.Port)]), false
	if address != "" {
		overridden = true
	} else {
		available := candidates
		if domain := ManagedTLSClientDomain(input); domain != "" && strings.TrimSpace(labels["client_address"]) == "" {
			available = append([]ClientAddressCandidate{{Address: domain, Family: "hostname"}}, candidates...)
		}
		address = clientProfileAddress(available, mode).Address
	}
	if !overridden && input.ClientAddress != "" {
		address, overridden = input.ClientAddress, true
	}
	if normalized, err := NormalizeClientAddress(address); err == nil {
		address = normalized
	}
	return address, mode, overridden
}

func ClientAddressFamily(address string) string {
	address = strings.TrimSpace(address)
	if strings.HasPrefix(address, "[") && strings.HasSuffix(address, "]") {
		address = strings.TrimSuffix(strings.TrimPrefix(address, "["), "]")
	}
	parsed, err := netip.ParseAddr(address)
	if err != nil {
		return "hostname"
	}
	if parsed.Unmap().Is4() {
		return core.SubStoreAddressModeIPv4
	}
	return core.SubStoreAddressModeIPv6
}

func ClientAddressCandidates(agent core.Agent) []ClientAddressCandidate {
	if mode := agent.Labels[core.NodeIPModeLabel]; mode == core.NodeIPModeProbe || mode == core.NodeIPModeInterface {
		ips := netpolicy.ResolveNodeIPs(agent.Metrics, agent.Labels)
		result := make([]ClientAddressCandidate, 0, len(ips))
		for _, ip := range ips {
			source := "Agent 公网探测"
			if ip.Interface != "" {
				source = "网卡 " + ip.Interface
			}
			result = append(result, ClientAddressCandidate{Address: ip.Address, Source: source, Family: ClientAddressFamily(ip.Address)})
		}
		return result
	}
	result := make([]ClientAddressCandidate, 0, 8)
	seen := make(map[string]struct{})
	labelSources := []struct {
		key    string
		Source string
	}{
		{key: "client_address", Source: "手动设置"},
		{key: "public_host", Source: "节点公网域名"},
		{key: "public_ip", Source: "节点公网 IP"},
	}
	for _, item := range labelSources {
		key := item.key
		if value := strings.TrimSpace(agent.Labels[key]); value != "" {
			if _, exists := seen[value]; !exists {
				seen[value] = struct{}{}
				result = append(result, ClientAddressCandidate{Address: value, Source: item.Source, Family: ClientAddressFamily(value)})
			}
		}
	}
	// The Agent probes each family outbound, so both routable egress addresses
	// are known even when the control-plane connection itself used only one.
	for _, probed := range []struct {
		value      string
		provenance string
		wantIPv4   bool
	}{
		{agent.Metrics.PublicIPv4, agent.Metrics.PublicIPv4Source, true},
		{agent.Metrics.PublicIPv6, agent.Metrics.PublicIPv6Source, false},
	} {
		if probed.provenance != "" && probed.provenance != core.PublicIPProbeSourceAgent && probed.provenance != core.PublicIPProbeSourceControlPlane {
			continue
		}
		address := authn.NormalizePublicIP(probed.value)
		parsed, parseErr := netip.ParseAddr(address)
		if parseErr != nil || address == "" || parsed.Is4() != probed.wantIPv4 || netpolicy.IsCloudflareAddress(parsed) {
			continue
		}
		if _, exists := seen[address]; !exists {
			seen[address] = struct{}{}
			family := "IPv6"
			if probed.wantIPv4 {
				family = "IPv4"
			}
			source := "Agent 本地直连探测 · " + family
			if probed.provenance == "" {
				source = "Agent 探测（来源未知） · " + family
			} else if probed.provenance == core.PublicIPProbeSourceControlPlane {
				source = "控制面配置的 Agent 直连探测 · " + family
			}
			result = append(result, ClientAddressCandidate{Address: address, Source: source, Family: ClientAddressFamily(address)})
		}
	}
	// Default-route interface addresses are the next fallback per family. Only
	// actual globally routable unicast addresses are accepted; private, CGNAT,
	// documentation, reserved, link-local, zoned and invalid values are dropped
	// so a non-routable interface can never be surfaced as a node address.
	for _, item := range PublicInterfaceAddresses(agent.Metrics.NetworkInterfaces) {
		if _, exists := seen[item.Address]; !exists {
			seen[item.Address] = struct{}{}
			result = append(result, ClientAddressCandidate{Address: item.Address, Source: "Agent 默认路由接口 " + item.name, Family: ClientAddressFamily(item.Address)})
		}
	}
	// The WSS observation is now only populated when the proxy chain resolved
	// unambiguously, so it is a strictly verified fallback; an ambiguous chain
	// clears the value on reconnect, never surfacing a relay as the node.
	if address := authn.NormalizePublicIP(agent.Metrics.ObservedPublicIP); address != "" {
		parsed, parseErr := netip.ParseAddr(address)
		if parseErr == nil && !netpolicy.IsCloudflareAddress(parsed) {
			family := "IPv4"
			if strings.Contains(address, ":") {
				family = "IPv6"
			}
			if _, exists := seen[address]; !exists {
				seen[address] = struct{}{}
				result = append(result, ClientAddressCandidate{Address: address, Source: "已验证连接来源 · " + family, Family: ClientAddressFamily(address)})
			}
		}
	}
	return result
}

type publicInterfaceAddress struct {
	Address string
	name    string
	Family  int
}

// PublicInterfaceAddresses returns the globally routable unicast addresses of
// the reported default-route interfaces, IPv4 before IPv6, de-duplicated and
// sorted. authn.NormalizePublicIP reuses the IANA special-purpose denylist so
// private, CGNAT, documentation, reserved, link-local and invalid values never
// become node address candidates.
func PublicInterfaceAddresses(interfaces []core.HostNetworkInterface) []publicInterfaceAddress {
	addresses := make([]publicInterfaceAddress, 0, 8)
	for _, networkInterface := range interfaces {
		for _, raw := range networkInterface.Addresses {
			normalized := authn.NormalizePublicIP(raw)
			if normalized == "" {
				continue
			}
			parsed, err := netip.ParseAddr(normalized)
			if err != nil || netpolicy.IsCloudflareAddress(parsed) {
				continue
			}
			family := 1
			if !strings.Contains(normalized, ":") {
				family = 0
			}
			addresses = append(addresses, publicInterfaceAddress{Address: normalized, name: networkInterface.Name, Family: family})
		}
	}
	sort.SliceStable(addresses, func(i, j int) bool {
		if addresses[i].Family != addresses[j].Family {
			return addresses[i].Family < addresses[j].Family
		}
		if addresses[i].name != addresses[j].name {
			return addresses[i].name < addresses[j].name
		}
		return addresses[i].Address < addresses[j].Address
	})
	deduped := addresses[:0]
	seen := make(map[string]struct{}, len(addresses))
	for _, address := range addresses {
		if _, exists := seen[address.Address]; exists {
			continue
		}
		seen[address.Address] = struct{}{}
		deduped = append(deduped, address)
	}
	return deduped
}

func CloneClientLabels(labels, preferences map[string]string) map[string]string {
	result := make(map[string]string, len(labels)+len(preferences))
	for key, value := range labels {
		if !strings.HasPrefix(key, "client_profile_") {
			result[key] = value
		}
	}
	for key, value := range preferences {
		result[key] = value
	}
	return result
}
