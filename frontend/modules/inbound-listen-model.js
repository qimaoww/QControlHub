// Shared inbound listen-address option builder; owns no DOM or browser state.

export const CUSTOM_LISTEN_PRESET = "custom";

function cleanAddress(raw) {
  let value = String(raw || "").trim();
  if (value.startsWith("[") && value.endsWith("]")) value = value.slice(1, -1).trim();
  if (!value || value.includes("%")) return "";
  return value;
}

function isWildcardOrLoopback(value) {
  const lower = value.toLowerCase();
  return lower === "0.0.0.0" || lower === "::" || lower === "127.0.0.1" || lower === "::1" || lower === "localhost";
}

// Prefer server-resolved listen_addresses (already metrics-gated and NAT-aware).
// Fall back to agent.metrics/node_ips only when speaking to an older panel.
export function normalizeListenAddresses(listenAddresses, agent) {
  const seen = new Set();
  const out = [];
  const push = (item) => {
    const address = cleanAddress(item?.address);
    if (!address || isWildcardOrLoopback(address) || seen.has(address)) return;
    seen.add(address);
    const family = item?.family === "ipv6" || address.includes(":") ? "ipv6" : "ipv4";
    const iface = String(item?.interface || "").trim();
    const publicAddress = cleanAddress(item?.public_address);
    out.push({
      address,
      family,
      source: String(item?.source || "interface"),
      ...(iface ? { interface: iface } : {}),
      ...(publicAddress ? { public_address: publicAddress } : {}),
    });
  };
  if (Array.isArray(listenAddresses)) {
    for (const item of listenAddresses) push(item);
    return out;
  }
  const interfaces = Array.isArray(agent?.metrics?.network_interfaces) ? agent.metrics.network_interfaces : [];
  if (interfaces.length) {
    const bindings = new Map();
    for (const item of Array.isArray(agent?.metrics?.public_ip_bindings) ? agent.metrics.public_ip_bindings : []) {
      const local = cleanAddress(item?.local_address);
      const pub = cleanAddress(item?.address);
      if (local && pub && !bindings.has(local)) bindings.set(local, pub);
    }
    for (const iface of interfaces) {
      for (const raw of Array.isArray(iface?.addresses) ? iface.addresses : []) {
        const address = cleanAddress(raw);
        if (!address || isWildcardOrLoopback(address)) continue;
        push({ address, source: "interface", interface: iface.name, public_address: bindings.get(address) || "" });
      }
    }
    return out;
  }
  for (const item of Array.isArray(agent?.node_ips) ? agent.node_ips : []) {
    push({ address: item?.address, source: item?.source || "probe", interface: item?.interface, public_address: item?.address });
  }
  return out;
}

export function formatListenCandidateLabel(candidate) {
  const details = [];
  if (candidate.interface) details.push(candidate.interface);
  if (candidate.public_address && candidate.public_address !== candidate.address) {
    details.push(`公网 ${candidate.public_address}`);
  }
  const suffix = details.length ? ` (${details.join(" · ")})` : "";
  return `节点 IP · ${candidate.address}${suffix}`;
}

export function listenPresetOptions(candidates = [], defaultListen = "0.0.0.0") {
  const primaryWildcard = defaultListen === "::" ? "::" : "0.0.0.0";
  const wildcards = primaryWildcard === "::"
    ? [["::", "全监听双栈 · ::"], ["0.0.0.0", "全监听 · 0.0.0.0"]]
    : [["0.0.0.0", "全监听 · 0.0.0.0"], ["::", "全监听双栈 · ::"]];
  const seen = new Set(wildcards.map(([value]) => value));
  const options = [...wildcards];
  for (const candidate of candidates) {
    if (!candidate?.address || seen.has(candidate.address)) continue;
    seen.add(candidate.address);
    options.push([candidate.address, formatListenCandidateLabel(candidate)]);
  }
  options.push([CUSTOM_LISTEN_PRESET, "自定义地址"]);
  return options;
}

export function matchListenPreset(value, options) {
  const trimmed = cleanAddress(value);
  if (trimmed && options.some(([optionValue]) => optionValue === trimmed && optionValue !== CUSTOM_LISTEN_PRESET)) {
    return trimmed;
  }
  return CUSTOM_LISTEN_PRESET;
}
