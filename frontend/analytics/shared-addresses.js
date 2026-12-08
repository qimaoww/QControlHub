import { publicAddressRows } from '../modules/agent-address-model.js';
import { node } from './ui.js';

export function sharedAddresses(agent) {
  const addresses = publicAddressRows(agent.metrics || {}, agent.labels || {}, agent.features || []);
  return node('dl', { className:'a-shared-addresses' }, addresses.map(row =>
    node('div', {}, node('dt', {}, row.label), node('dd', {dir:'ltr'}, row.ok ? row.value : '未上报'))));
}
