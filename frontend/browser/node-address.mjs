import { testProxyReports, testReopenedProxyTasks } from './node-proxies.mjs';
import { assert, delay, waitFor } from './assertions.mjs';

export async function testNodeAddressRuntime({ testAPI, mode }) {
  const multi = location.hash === '#multi';
  let agent = testAPI.agents.find(agent => agent.id === 'alpha');
  agent.labels = { client_address: 'old.example', public_host: 'legacy.example', public_ip: '9.9.9.9', client_name: '保留名称', client_address_mode: 'ipv6' };
  agent.metrics = { public_ipv4: '93.184.216.34', public_ipv6: '2606:4700:4700::1111', network_interfaces: [{ name: 'eth0', addresses: ['198.35.26.96'] }] };
  const preview = new URLSearchParams(location.search).has('preview');
  if (multi) {
    agent.labels = { node_ip_mode: 'probe' };
    agent.node_ips = ['192.0.2.10', '192.0.2.11', '2001:db8::10', '2001:db8::11'].map(address => ({ address, source: 'probe' }));
    agent.metrics = { public_ipv4_source: 'control-plane-config', public_ipv6_source: 'control-plane-config' };
  } else if (preview) {
    agent.labels = { node_ip_mode: 'interface', node_ip_interface: 'eth0' };
    agent.node_ips = [{ address: '198.35.26.96', source: 'interface', interface: 'eth0' }];
  }
  location.hash = '#settings-node-alpha';
  const session = await (await fetch('/api/v1/auth/session')).json();
  (await import('../analytics/app.js')).startAnalytics({ app: document.querySelector('#app'), session });
  const form = await waitFor(() => document.querySelector('[data-node-address=alpha]'), '节点地址未加载');
  const dialog = form.closest('dialog'), input = form.elements.node_address, picker = form.elements.node_address_mode;
  if (preview) {
    dialog.querySelector('[data-ns-tab=node]').click();
    if (multi) {
      const status = form.querySelector('[role=status]');
      assert.equal(status.querySelector('.nm-ip-more').textContent, '+2');
      assert.ok(!status.textContent.includes(agent.node_ips[1].address), '同族出口未收起');
      status.scrollIntoView({ block: 'center' });
      return;
    }
    await waitFor(() => form.elements.node_ip_interface.value === 'eth0', '网卡设置预览未加载');
    form.elements.node_ip_interface.scrollIntoView({ block: 'center' });
    return;
  }
  const change = (control, value) => { control.value = value; control.dispatchEvent(new Event('input', { bubbles: true })); control.dispatchEvent(new Event('change', { bubbles: true })); };
  const settle = async () => { await waitFor(() => !document.querySelector('#app[aria-busy=true]'), '地址保存未结束'); await delay(30); };
  const refresh = async () => { document.dispatchEvent(new Event('visibilitychange')); await delay(160); };
  const save = async (confirmAddress = true) => {
    const submit = dialog.querySelector('.ns-footer button.primary');
    assert.ok(!submit.hidden && !submit.disabled, '节点设置保存按钮不可用');
    submit.click();
    if (confirmAddress) {
      const confirm = await waitFor(() => [...document.querySelectorAll('dialog[open]')].find(box => box !== dialog), '缺少地址影响确认');
      confirm.querySelector('button.primary').click();
    }
    await settle();
  };
  dialog.querySelector('[data-ns-tab=ports]').click();
  await testProxyReports(dialog, agent, refresh);
  dialog.querySelector('[data-ns-tab=node]').click();
  assert.equal(picker.value, 'manual'); assert.equal(input.value, 'old.example');
  change(input, 'draft.example'); input.focus(); input.setSelectionRange(2, 6);
  const scrollArea = form.closest('[data-settings-panel]');
  await delay(400); scrollArea.scrollTop = 100; const scroll = scrollArea.scrollTop;
  if (scrollArea.scrollHeight > scrollArea.clientHeight) assert.ok(scroll > 0, '地址设置区域无法滚动');
  await refresh();
  assert.equal(input.value, 'draft.example'); assert.equal(document.activeElement, input); assert.equal(input.selectionStart, 2); assert.equal(scrollArea.scrollTop, scroll);
  testAPI.profileSaveFailure = true;
  await save(); assert.equal(input.value, 'draft.example'); assert.equal(agent.labels.client_address, 'old.example');
  assert.match(document.querySelector('dialog[open] .a-toast.error:last-child').textContent, /服务暂不可用/);
  testAPI.profileSaveFailure = false;
  await save(); assert.equal(agent.labels.client_address, 'draft.example'); assert.equal(agent.labels.public_host, undefined); assert.equal(agent.labels.public_ip, undefined);
  assert.equal(agent.labels.client_name, '保留名称'); assert.equal(agent.labels.client_address_mode, 'ipv6');
  change(picker, 'auto'); assert.ok(input.disabled);
  await save(); assert.equal(agent.labels.client_address, undefined); assert.equal(picker.value, 'auto');
  assert.match(form.textContent, /93\.184\.216\.34/); assert.match(form.textContent, /自动获取/);
  change(picker, 'interface');
  const iface = form.elements.node_ip_interface;
  assert.ok(iface.required && !iface.disabled);
  change(iface, 'eth0');
  await save();
  assert.equal(agent.labels.node_ip_mode, 'interface');
  assert.equal(agent.labels.node_ip_interface, 'eth0');
  await refresh(); assert.equal(iface.value, 'eth0');
  change(picker, 'probe'); await save();
  assert.equal(agent.labels.node_ip_mode, 'probe');
  assert.equal(agent.labels.node_ip_interface, undefined);
  change(picker, 'manual'); change(input, '');
  const before = testAPI.profileSaves.length;
  form.requestSubmit(); await delay(30); assert.equal(testAPI.profileSaves.length, before);
  change(input, 'a'.repeat(60) + '.example');
  agent.status = 'offline'; agent.metrics = {}; agent.features = [];
  await refresh(); assert.match(form.textContent, /暂无公网地址/); assert.match(form.textContent, /公网探测未启用/);
  assert.equal(input.value, 'a'.repeat(60) + '.example');
  assert.ok(document.documentElement.scrollWidth <= innerWidth + 1, '地址设置导致页面溢出');
  assert.ok(form.scrollWidth <= form.clientWidth + 1, '地址表单溢出');
  // A confirmed write with a failed readback has a separate outcome.
  const originalFetch = window.fetch;
  window.fetch = async (url, options) => {
    const response = await originalFetch(url, options);
    if (String(url).endsWith('/client-address') && options?.method === 'PUT') testAPI.agentsFailure = true;
    return response;
  };
  await save(); assert.equal(agent.labels.client_address, input.value); assert.match(document.querySelector('.a-toast-region').textContent, /节点设置已保存，刷新失败/);
  testAPI.agentsFailure = false; window.fetch = originalFetch;
  change(picker, 'auto'); await save();
  assert.equal(agent.labels.client_address, undefined);
  await refresh(); assert.equal(picker.value, 'auto');
  assert.equal(dialog.querySelector('[data-settings-panel=node]').querySelectorAll('button[type=submit]').length, 1, '节点设置未统一保存入口');
  assert.equal(dialog.querySelector('.ns-footer button.primary').textContent, '保存更改');
  change(picker, 'manual'); change(input, 'combined.example');
  change(form.elements.name, '统一保存节点'); change(form.elements.mode, 'custom'); change(form.elements.time_zone, 'Asia/Tokyo');
  testAPI.timeZoneSaveFailure = true;
  await save();
  agent = testAPI.agents.find(agent => agent.id === 'alpha');
  assert.equal(agent.name, '统一保存节点'); assert.equal(agent.labels.client_address, 'combined.example');
  assert.equal(form.elements.time_zone.value, 'Asia/Tokyo');
  assert.match(document.querySelector('dialog[open] .a-toast.error:last-child').textContent, /部分设置已保存/);
  testAPI.timeZoneSaveFailure = false;
  await save(false);
  assert.equal(agent.time_zone.time_zone, 'Asia/Tokyo');
  // Revoked node authority closes the draft, so no stale target can submit.
  agent.can_manage = false; await refresh(); await waitFor(() => !dialog.open, '权限失效后仍保留地址表单');
  await testReopenedProxyTasks(agent, refresh);

}
