package store

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const sharedProbeAddressReason = "相邻节点使用同一探测 IP，无法区分两端；请选择不同地址"

func sameProbeEndpointSetting(a, b core.DiagnosticEndpoint) bool {
	return a.AgentID == b.AgentID && a.InstanceID == b.InstanceID && a.Port == b.Port &&
		sameProbeAddressSetting(a, b) && sameProbeAddressSetting(a.SegmentEndpoint(true), b.SegmentEndpoint(true))
}

func sameProbeAddressSetting(a, b core.DiagnosticEndpoint) bool {
	return a.UseNodeIP == b.UseNodeIP && a.Address == b.Address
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
	return matchingProbeAddress(ep.Address, nodeIPs, "")
}

func matchingProbeAddress(preferred string, nodeIPs []core.NodeIP, exclude string) string {
	saved, err := core.DiagnosticAddress(preferred)
	if err != nil {
		return ""
	}
	var first string
	for _, candidate := range nodeIPs {
		if candidate.Address == exclude {
			continue
		}
		if candidate.Address == preferred {
			return preferred
		}
		if first == "" {
			if ip, err := core.DiagnosticAddress(candidate.Address); err == nil && ip.Is4() == saved.Is4() {
				first = candidate.Address
			}
		}
	}
	return first
}

// Keep explicit choices. When a saved address rotates onto the other
// endpoint's NAT, try a distinct verified exit only on the stale side.
func resolveProbeSegment(left, right core.DiagnosticEndpoint, sources, targets []core.NodeIP) (string, string) {
	a, b := currentProbeAddress(left, sources), currentProbeAddress(right, targets)
	if (a == "" || b == "") && left.UseNodeIP && right.UseNodeIP {
		for _, candidate := range sources {
			if other := matchingProbeAddress(candidate.Address, targets, candidate.Address); other != "" {
				return candidate.Address, other
			}
		}
	}
	if a == "" || a != b {
		return a, b
	}
	if a != left.Address {
		if other := matchingProbeAddress(a, sources, b); other != "" {
			return other, b
		}
	}
	if b != right.Address {
		if other := matchingProbeAddress(b, targets, a); other != "" {
			return a, other
		}
	}
	return a, b
}

// A public NAT address is a destination, not an address the local kernel
// can bind. Reuse the metrics' default-route interface without teaching old
// Agents a new wire command; a single same-family local address is safe too.
func probeBindAddress(ep core.DiagnosticEndpoint, locals []string, metrics core.HostMetrics) string {
	ip, err := core.DiagnosticAddress(ep.Address)
	if err != nil {
		return ""
	}
	// A source-bound observation can distinguish multiple NAT exits on the
	// same interface. Never substitute an unrelated local address for it.
	if ep.UseNodeIP {
		for _, binding := range metrics.PublicIPBindings {
			if binding.Address != ep.Address {
				continue
			}
			if core.HasInterfaceAddress(metrics.NetworkInterfaces, binding.LocalAddress) ||
				metrics.NetworkInterfaces == nil && slices.Contains(locals, binding.LocalAddress) {
				return binding.LocalAddress
			}
			return ""
		}
	}
	// Interface metrics can refresh before diagnostic capabilities. A
	// following endpoint must not bind an old address during that gap.
	if slices.Contains(locals, ep.Address) || ep.UseNodeIP && core.HasInterfaceAddress(metrics.NetworkInterfaces, ep.Address) {
		return ep.Address
	}
	var compatible []string
	for _, local := range locals {
		if addr, err := core.DiagnosticAddress(local); err == nil && addr.Is4() == ip.Is4() && !slices.Contains(compatible, local) {
			compatible = append(compatible, local)
		}
	}
	var routed string
	for _, iface := range metrics.NetworkInterfaces {
		for _, address := range iface.Addresses {
			if slices.Contains(compatible, address) {
				return address
			}
			if ep.UseNodeIP && routed == "" {
				if local, err := core.DiagnosticAddress(address); err == nil && local.Is4() == ip.Is4() {
					routed = address
				}
			}
		}
	}
	if routed != "" {
		return routed
	}
	if len(compatible) == 1 {
		return compatible[0]
	}
	return ""
}

// A dual-stack relay can have two different local bindings in one session.
// Keep reading the agent-only keys used by sessions created before this change.
func diagnosticBindKey(ep core.DiagnosticEndpoint) string {
	return ep.AgentID + "/" + ep.Address
}

func diagnosticBindAddress(d core.DiagnosticSession, ep core.DiagnosticEndpoint) string {
	if bind := d.BindAddresses[diagnosticBindKey(ep)]; bind != "" {
		return bind
	}
	return d.BindAddresses[ep.AgentID]
}

func bindProbeEndpoint(ep core.DiagnosticEndpoint, meta probeEndpointMeta, needsBind bool, bindings map[string]string) string {
	if ep.Address == "" {
		return "Agent 尚未探测到所选地址族的公网 IP"
	}
	if !slices.Contains(meta.addresses, ep.Address) &&
		!slices.ContainsFunc(meta.nodeIPs, func(nodeIP core.NodeIP) bool { return nodeIP.Address == ep.Address }) {
		return "地址未分配给该节点，也不是节点当前的公网 IP"
	}
	if !needsBind {
		return ""
	}
	bind := probeBindAddress(ep, meta.addresses, meta.metrics)
	if bind == "" {
		return "节点没有可用于该协议族的本地探测网卡地址"
	}
	if bind != ep.Address {
		bindings[diagnosticBindKey(ep)] = bind
	}
	return ""
}

type probePathSnapshot struct {
	nodes         []core.DiagnosticEndpoint
	bindings      map[string]string
	segmentIssues []string
}

// Resolve a snapshot without changing the caller's saved family preferences.
// Only two following endpoints can negotiate a different family. Never infer
// a private destination from an Agent's local bind addresses.
func resolveProbePath(path []core.DiagnosticEndpoint, metas []probeEndpointMeta, bidirectional, custom bool) (probePathSnapshot, error) {
	snapshot := probePathSnapshot{nodes: slices.Clone(path), bindings: make(map[string]string), segmentIssues: make([]string, len(path))}
	resolved, bindings := snapshot.nodes, snapshot.bindings
	var firstErr error
	for i := 0; i+1 < len(path); i++ {
		left, right := path[i].SegmentEndpoint(true), path[i+1].SegmentEndpoint(false)
		left.Address, right.Address = resolveProbeSegment(left, right, metas[i].nodeIPs, metas[i+1].nodeIPs)
		if i == 0 {
			resolved[i].Address = left.Address
		} else if left.Address != resolved[i].Address || path[i].NextAddress != "" {
			resolved[i].NextAddress, resolved[i].NextUseNodeIP = left.Address, left.UseNodeIP
		}
		resolved[i+1].Address = right.Address
		reason := bindProbeEndpoint(left, metas[i], true, bindings)
		if reason == "" && !custom {
			reason = bindProbeEndpoint(right, metas[i+1], bidirectional, bindings)
		}
		if reason == "" && (left.Address == right.Address || bindings[diagnosticBindKey(left)] == right.Address || bindings[diagnosticBindKey(right)] == left.Address) {
			reason = sharedProbeAddressReason
		}
		if reason != "" {
			snapshot.segmentIssues[i] = fmt.Sprintf("第 %d 段：%s", i+1, reason)
			if firstErr == nil {
				firstErr = fmt.Errorf("%w: %s", ErrInvalid, snapshot.segmentIssues[i])
			}
		}
	}
	return snapshot, firstErr
}
