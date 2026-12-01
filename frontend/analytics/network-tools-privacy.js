export function validMeasurementIP(value) {
  if (value.includes(':')) return /^[0-9a-f:.]+$/i.test(value) && URL.canParse(`http://[${value}]/`);
  const octets = value.split('.');
  return octets.length === 4 && octets.every(n => /^(0|[1-9]\d{0,2})$/.test(n) && Number(n) <= 255);
}

function maskLiteral(address) {
  if (!validMeasurementIP(address)) return address;
  if (!address.includes(':')) return address.split('.').slice(0, 2).join('.') + '.*.*';
  const groups = new URL(`http://[${address}]`).hostname.slice(1,-1).split(':');
  return (groups[0] || '0') + ':****::' + (groups.at(-1) || '0');
}

// Match address literals in messages while leaving ports, prefixes and DNS names intact.
// Validate each candidate to distinguish IPv6 from times and other colon-delimited values.
const ipv6Candidate = /(?<![\w*])(?:[\da-f]{1,4}:|::)[\da-f:.]*(?!\w)/gi;
const ipv4Candidate = /(?<![\w.])(?:\d{1,3}\.){3}\d{1,3}(?!\w|\.\w)/g;

export function measurementText(text, masked) {
  if (!masked || !text) return text;
  return text.replace(ipv6Candidate, token => {
    const address = token.replace(/\.+$/, '');
    return maskLiteral(address) + token.slice(address.length);
  }).replace(ipv4Candidate, maskLiteral);
}

export function measurementNodeName(ep, masked) {
  if (!ep.agent_id) return '自定义 IP';
  if (!ep.name || ep.name === ep.address) return '节点';
  return measurementText(ep.name, masked);
}
