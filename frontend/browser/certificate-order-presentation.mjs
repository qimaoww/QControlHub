import { startAnalytics } from '../analytics/app.js';
import { formatDate } from '../analytics/appearance.js';
import { assert, waitFor } from './assertions.mjs';

// Render the production native page rather than checking retired HTML templates.
export async function testCertificateOrderPresentation() {
  window.dispatchEvent(new Event('pagehide'));
  const originalFetch = window.fetch;
  const session = { role: 'admin', user_id: 'certificate-order-presentation', username: 'certificate-review' };
  const scheduled = '2026-11-02T04:05:06Z';
  const certificate = { id: 'cert-presentation', name: 'TLS <img src=x onerror=alert(1)>', domains: ['example.test'],
    key_type: 'ecdsa256', source: 'acme', method: 'dns-api', version: 1234, owned: true, status: 'issued', saved_at: scheduled,
    not_after: new Date(Date.now() + 60 * 86400_000).toISOString() };
  const failed = { id: 'failed-cert', name: 'failed.example.test', source: 'acme', owned: true, status: 'failed' };
  const detail = { certificate, orders: [{ id: 'order', status: 'queued', stage: 'retry', error: 'not found', attempt: 2,
    next_attempt: scheduled, created_at: scheduled, challenges: [] }], bindings: [{ version: 5678, saved_at: scheduled }],
    grants: [], versions: [{ version: 1234, saved_at: scheduled }] };
  const reply = value => new Response(JSON.stringify(value), { headers: { 'Content-Type': 'application/json' } });
  window.fetch = (input, options) => {
    const url = new URL(input instanceof Request ? input.url : input, location.href);
    if (!url.pathname.startsWith('/api/v1/')) return originalFetch(input, options);
    const path = url.pathname.slice('/api/v1'.length);
    return Promise.resolve(reply(path === '/auth/session' ? session : path === '/certificates' ? { items: [certificate, failed], encryption_ready: true }
      : path === `/certificates/${certificate.id}` ? detail : path === '/settings' ? { time_zone: 'UTC' } : []));
  };
  try {
    document.querySelectorAll('dialog[open]').forEach(box => box.close());
    const app = Object.assign(document.createElement('div'), { id: 'certificate-presentation-test' });
    document.body.replaceChildren(app);
    history.replaceState(null, '', '#certificates');
    startAnalytics({ app, session });
    await waitFor(() => document.querySelector('[data-certificate-detail]'), 'native certificate list did not load');
    const sections = app.querySelector('nav[aria-label="证书分区"]');
    const stats = [...app.querySelectorAll('.a-panel-stats button')];
    for (const section of ['list', 'accounts', 'bindings', 'orders']) {
      sections.querySelector(`[data-panel-tab="${section}"]`).click();
      assert.ok(stats.every(button => button.checkVisibility()), `certificate totals hidden in ${section}`);
      assert.equal(stats.map(button => button.querySelector('strong').textContent).join(','), '2,1,0,1');
    }
    stats[3].click();
    assert.equal(sections.querySelector('[aria-pressed=true]').dataset.panelTab, 'list');
    assert.equal(stats[3].getAttribute('aria-pressed'), 'true');
    assert.equal(app.querySelectorAll('[data-certificate-detail]').length, 1);
    assert.equal(app.querySelector('[data-certificate-detail]').dataset.certificateDetail, failed.id);
    stats[0].click();
    assert.equal(app.querySelectorAll('[data-certificate-detail]').length, 2);
    assert.equal(document.querySelector('.a-main img'), null, 'certificate name became executable markup');
    document.querySelector('[data-certificate-detail]').click();
    const box = await waitFor(() => document.querySelector('dialog[open][data-certificate-id]'), 'native certificate detail did not open');
    await waitFor(() => !box.querySelector('[aria-busy=true]') && box.textContent.includes(formatDate(scheduled)), 'native certificate detail data did not complete');
    const text = box.textContent;
    assert.ok(!/v1234|1234|5678|第 0 次|版本历史/.test(text), 'internal revisions or invented attempts leaked into native detail');
    assert.ok(text.includes(formatDate(scheduled)), 'certificate record lost its actual saved/scheduled date');
    assert.ok(text.includes('等待自动重试'), 'queued retry was presented as a terminal failure');
    assert.ok(text.includes('暂无法确认具体资源或原因'), 'not found was attributed to an unconfirmed missing resource');
    assert.ok(text.includes('已执行 2 次') && text.includes('后台将自动继续申请'), 'retry attempt and continuation information disappeared');
    const tab = key => box.querySelector(`[data-panel-tab="${key}"]`);
    const panel = () => box.querySelector('[data-cert-records]');
    assert.equal(panel().dataset.certRecords, 'orders');
    tab('bindings').click();
    assert.equal(panel().getAttribute('aria-label'), '部署绑定');
    assert.ok(panel().textContent.includes(formatDate(scheduled)), 'binding date missing');
    tab('history').click();
    assert.ok(panel().textContent.includes('当前'), 'current certificate history missing');
    tab('grants').click();
    assert.ok(panel().querySelector('[data-certificate-grant-open]'), 'owner cannot grant access');
    box.querySelector('[data-certificate-refresh]').click();
    await waitFor(() => !box.querySelector('[data-certificate-refresh]').disabled, 'certificate refresh did not finish');
    assert.equal(tab('grants').getAttribute('aria-pressed'), 'true', 'refresh changed the active section');
    box.querySelector('[aria-haspopup=menu]').click();
    const menu = box.querySelector('[role=menu]:popover-open');
    assert.ok(menu.querySelector('.danger').textContent.includes('删除证书'), 'delete not in the danger group');
    menu.hidePopover();
    certificate.owned = false;
    box.querySelector('[data-certificate-refresh]').click();
    await waitFor(() => !tab('grants'), 'recipient retained the grant section');
    assert.equal(panel().dataset.certRecords, 'orders', 'recipient retained owner data');
    assert.equal(box.querySelector('[aria-haspopup=menu]'), null, 'recipient retained management controls');
    assert.equal(box.querySelector('img'), null, 'certificate name became executable markup in detail');
    box.close();
  } finally {
    window.dispatchEvent(new Event('pagehide'));
    window.fetch = originalFetch;
  }
}
