package store

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const sharedProbeAddressReason = "相邻节点使用同一探测 IP，无法区分两端；请选择不同地址"

func probeHopSharesAddress(a, b core.DiagnosticEndpoint, left, right string) bool {
	return (a.UseNodeIP || b.UseNodeIP) && left != "" && left == right
}

func sameProbeEndpointSetting(a, b core.DiagnosticEndpoint) bool {
	if a.AgentID != b.AgentID || a.InstanceID != b.InstanceID || a.UseNodeIP != b.UseNodeIP {
		return false
	}
	if !a.UseNodeIP {
		return a.Address == b.Address
	}
	// Following endpoints store an IP as a family selector. Refreshing the
	// literal in an edit does not change which node or family is monitored.
	left, leftErr := core.DiagnosticAddress(a.Address)
	right, rightErr := core.DiagnosticAddress(b.Address)
	return leftErr == nil && rightErr == nil && left.Is4() == right.Is4()
}

func probeNodeAddressData(labelsRaw, metricsRaw []byte, observed string) (map[string]string, core.HostMetrics, error) {
	var labels map[string]string
	var metrics core.HostMetrics
	if err := json.Unmarshal(labelsRaw, &labels); err != nil {
		return nil, metrics, err
	}
	if err := decodeAgentMetrics(metricsRaw, observed, &metrics); err != nil {
		return nil, metrics, err
	}
	return labels, metrics, nil
}

func currentProbeAddress(ep core.DiagnosticEndpoint, nodeIPs []core.NodeIP) string {
	if !ep.UseNodeIP {
		return ep.Address
	}
	saved, err := core.DiagnosticAddress(ep.Address)
	if err == nil {
		for _, candidate := range nodeIPs {
			if ip, err := core.DiagnosticAddress(candidate.Address); err == nil && ip.Is4() == saved.Is4() {
				return candidate.Address
			}
		}
	}
	return ""
}

// A public NAT address is a destination, not an address the local kernel
// can bind. Reuse the metrics' default-route interface without teaching old
// Agents a new wire command; a single same-family local address is safe too.
func probeBindAddress(ep core.DiagnosticEndpoint, locals []string, metrics core.HostMetrics) string {
	ip, err := core.DiagnosticAddress(ep.Address)
	if err != nil {
		return ""
	}
	if slices.Contains(locals, ep.Address) {
		return ep.Address
	}
	var compatible []string
	for _, local := range locals {
		if addr, err := core.DiagnosticAddress(local); err == nil && addr.Is4() == ip.Is4() && !slices.Contains(compatible, local) {
			compatible = append(compatible, local)
		}
	}
	for _, iface := range metrics.NetworkInterfaces {
		for _, address := range iface.Addresses {
			if slices.Contains(compatible, address) {
				return address
			}
		}
	}
	if len(compatible) == 1 {
		return compatible[0]
	}
	return ""
}

func validateTopologyAddress(ep core.DiagnosticEndpoint, locals []string, nodeIPs []core.NodeIP, metrics core.HostMetrics, needsBind bool) error {
	_, err := topologyEndpointBinding(ep, locals, nodeIPs, metrics, needsBind)
	return err
}

func topologyEndpointBinding(ep core.DiagnosticEndpoint, locals []string, nodeIPs []core.NodeIP, metrics core.HostMetrics, needsBind bool) (string, error) {
	ep.Address = currentProbeAddress(ep, nodeIPs)
	if ep.Address == "" {
		return "", fmt.Errorf("%w: 节点当前没有所选协议族的公网 IP，请检查节点地址设置", ErrInvalid)
	}
	if !slices.Contains(locals, ep.Address) &&
		!slices.ContainsFunc(nodeIPs, func(nodeIP core.NodeIP) bool { return nodeIP.Address == ep.Address }) {
		return "", fmt.Errorf("%w: 地址未分配给该节点，也不是节点当前的公网 IP", ErrInvalid)
	}
	if !needsBind {
		return "", nil
	}
	bind := probeBindAddress(ep, locals, metrics)
	if bind == "" {
		return "", fmt.Errorf("%w: 节点没有可用于该协议族的本地探测网卡地址", ErrInvalid)
	}
	return bind, nil
}
