// An endpoint's display name is public. An address used in place of a name is not.
export function validMeasurementIP(value) {
  if (value.includes(':')) return /^[0-9a-f:.]+$/i.test(value) && URL.canParse(`http://[${value}]/`);
  const octets = value.split('.');
  return octets.length === 4 && octets.every(n => /^(0|[1-9]\d{0,2})$/.test(n) && Number(n) <= 255);
}

export function measurementAddress(address, masked) {
  if (!masked || !address || address === '*') return address;
  if (!validMeasurementIP(address)) return '已隐藏';
  if (!address.includes(':')) return address.split('.').slice(0, 2).join('.') + '.*.*';
  const groups = new URL(`http://[${address}]`).hostname.slice(1,-1).split(':');
  return (groups[0] || '0') + ':****::' + (groups.at(-1) || '0');
}

export function measurementNodeName(ep, masked) {
  if (!ep.agent_id) return '自定义 IP';
  if (!ep.name || ep.name === ep.address) return '节点';
  return masked && ep.address ? ep.name.replaceAll(ep.address, measurementAddress(ep.address, true)) : ep.name;
}
