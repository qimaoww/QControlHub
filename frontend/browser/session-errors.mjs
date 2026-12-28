import { assert, assertDialogFooter, waitFor, delay, toast } from './assertions.mjs';

// Exercise the shipped shell and transport with isolated HTTP responses.
export async function testSessionErrors(preview = '') {
  const app = document.querySelector('#app');
  let session = null, failure = null, loginFailure = null, logoutReply = null, holds = [], failureHold = null, loginCalls = 0, logoutCalls = 0;
  const failures = [];
  const identity = id => ({ user_id: id, username: id, role: 'user', csrf_token: `fixture-${id}`, permissions: ['tasks.read', 'settings.read'] });
  const expired = { error: '登录已过期，请重新登录。', detail: 'session expired' };
  const reply = (body, status = 200) => Response.json(body, { status });
  window.fetch = async (url, options = {}) => {
    const path = new URL(url, location.href).pathname.replace(/^\/api\/v1/, '');
    if (path === '/auth/login') { loginCalls++; if (loginFailure) return reply(loginFailure.body, loginFailure.status); session = identity('second'); return reply(session); }
    if (path === '/auth/logout') { logoutCalls++; session = null; return logoutReply || new Response(null, { status: 204 }); }
    if (path === '/auth/session') return session ? reply(session) : reply(expired, 401);
    if (path === '/tasks/failures') {
      failures.push(JSON.parse(options.body));
      if (failureHold) {
        const wait = failureHold;
        failureHold = null;
        await wait;
      }
      return reply({ id: 'tsk_fixture' });
    }
    if (path === '/tasks/tsk_fixture') {
      return reply({ id: 'tsk_fixture', action: 'browser_runtime', status: 'failed', operation: '页面 tasks', error: 'DOMException diagnostic preserved' });
    }
    if (path === '/site-branding') return reply({});
    if (failure && ['/tasks', '/settings', '/preferences/ui'].includes(path)) {
      if (failure === 'hold') return new Promise(resolve => holds.push({ resolve, signal: options.signal }));
      return reply(failure.body, failure.status);
    }
    if (path === '/tasks') return reply({ items: [], total: 0 });
    return reply({});
  };
  const { startAnalytics } = await import('../analytics/app.js');
  const { anchoredPopover } = await import('../analytics/action-menu.js');
  const { createResponsiveSVG, createSVGEl } = await import('../analytics/dashboard-panel.js');
  const start = authenticated => {
    session = authenticated;
    history.replaceState(null, '', `${location.pathname}${location.search}#tasks`);
    startAnalytics({ app, session });
  };
  const login = () => app.querySelector('.a-login form');
  const submit = async () => {
    const form = login();
    form.elements.username.value = 'fixture'; form.elements.token.value = 'fixture-password';
    form.requestSubmit();
    await waitFor(() => !form.matches('[aria-busy=true]'), 'login did not settle');
  };
  if (preview && preview !== 'logout') {
    if (preview === 'expired') { failure = { body: expired, status: 401 }; start(identity('first')); }
    else { start(null); if (preview !== 'initial') { loginFailure = { body: { error: preview === 'forbidden' ? '当前账号没有执行此操作的权限，请联系管理员。' : '用户名、密码或管理员令牌不正确，请检查后重试。', detail: preview === 'forbidden' ? 'token role does not permit this operation' : 'invalid admin token' }, status: preview === 'forbidden' ? 403 : 401 }; await submit(); } }
    await waitFor(login, 'preview login missing');
    return;
  }
  const resizeMessage = 'ResizeObserver loop completed with undelivered notifications.';
  async function checkBenignBrowserNotifications() {
    for (const message of [
      resizeMessage,
      'ResizeObserver loop limit exceeded',
      'ResizeObserver loop limit exceeded.',
      'Script error.',
      'Script error',
    ]) {
      const event = new ErrorEvent('error', { message, cancelable: true });
      assert.ok(window.dispatchEvent(event), 'browser diagnostics should not be canceled');
    }
    await delay();
    assert.ok(!document.querySelector('.a-toast.error'), 'benign browser notification was shown as a page failure');
    assert.equal(failures.length, 0, 'benign browser notification created a failed task');
  }
  start(null);
  await checkBenignBrowserNotifications();
  assert.equal(app.querySelector('.a-login').textContent.includes('过期'), false, 'initial visit claims expiration');
  for (const [status, body, expected] of [
    [401, { error: 'invalid admin token' }, '用户名、密码或管理员令牌不正确'],
    [401, { error: '用户名、密码或管理员令牌不正确，请检查后重试。', detail: 'invalid admin token' }, '用户名、密码或管理员令牌不正确'],
    [403, { error: 'missing or invalid CSRF token' }, '页面安全凭据已失效'],
    [403, { error: '当前账号没有执行此操作的权限，请联系管理员。', detail: 'token role does not permit this operation' }, '当前账号没有执行此操作的权限'],
    [429, { error: 'too many authentication failures' }, '登录失败次数过多'],
    [503, { error: '服务暂不可用，请稍后重试。' }, '服务暂不可用'],
  ]) {
    loginFailure = { status, body }; await submit();
    assert.ok(toast(expected) && !login().querySelector(':scope > .a-notice'), `wrong login feedback for ${status}`);
    assert.ok(!document.body.textContent.includes('登录已过期') && !document.body.textContent.includes('未能保存到任务') && !document.body.textContent.includes('原始错误'), 'login error contains unrelated diagnostics');
    assert.ok(!login().querySelector('button[type=submit]').disabled, 'failed login cannot retry');
  }
  loginFailure = null; await submit();
  await waitFor(() => app.querySelector('.a-main'), 'login recovery did not show shell');
  assert.equal(loginCalls, 7, 'login submits were duplicated');
  assert.ok(!document.body.textContent.includes('登录失败次数过多'), 'successful login retained an old error');
  await checkBenignBrowserNotifications();
  for (const event of [
    new ErrorEvent('error', { message: resizeMessage, error: new Error(resizeMessage) }),
    new PromiseRejectionEvent('unhandledrejection', { promise: Promise.resolve(), reason: resizeMessage }),
    new ErrorEvent('error', { message: `${resizeMessage} Application error` }),
    new ErrorEvent('error', { message: 'Script error.', error: new Error('Script error.') }),
    new ErrorEvent('error', { message: 'Script error.', filename: `${location.origin}/assets/analytics/app.js`, lineno: 10, colno: 2 }),
    new PromiseRejectionEvent('unhandledrejection', { promise: Promise.resolve(), reason: 'Script error.' }),
  ]) {
    window.dispatchEvent(event);
    const card = await waitFor(() => document.querySelector('.a-toast-region > .a-toast.error'), 'a real runtime failure was hidden');
    const report = failures.shift();
    assert.equal(report?.stage, 'browser_runtime', 'runtime failure was not retained');
    assert.equal(report.summary, event.message ?? event.reason, 'wrong runtime diagnostic');
    card.querySelector('.a-toast-close').click();
  }
  // A DOMException has a non-writable message getter; recordFailure wraps it,
  // and captureRuntimeFailure must pass the wrapped error so failureTaskID survives.
  window.dispatchEvent(new ErrorEvent('error', {
    message: 'DOMException diagnostic preserved',
    error: new DOMException('DOMException diagnostic preserved', 'DataError'),
  }));
  const domCard = await waitFor(() => document.querySelector('.a-toast-region > .a-toast.error'), 'DOMException failure was hidden');
  const domReport = failures.shift();
  assert.equal(domReport?.stage, 'browser_runtime', 'DOMException failure was not retained');
  assert.ok(!domCard.textContent.includes('未能保存到任务'), 'saved DOMException erroneously claimed retention failure');
  domCard.querySelector('.a-toast-message button').click();
  const taskDialog = await waitFor(() => document.querySelector('dialog[open]'), 'saved DOMException did not open task detail');
  assert.ok(taskDialog.textContent.includes('tsk_fixture'), 'saved DOMException lost its task ID');
  taskDialog.querySelector('[aria-label="关闭"]').click();
  await waitFor(() => !document.querySelector('dialog[open]'), 'task detail did not close');
  domCard.querySelector('.a-toast-close')?.click();
  // A runtime failure retained asynchronously before logout must not leak a toast onto the login screen.
  let releaseFailureHold;
  failureHold = new Promise(resolve => { releaseFailureHold = resolve; });
  window.dispatchEvent(new ErrorEvent('error', { message: 'stale pre-logout failure', error: new Error('stale pre-logout failure') }));
  await waitFor(() => failures.length === 1, 'pre-logout failure did not start retention');
  failures.shift();
  const logoutButton = app.querySelector('[title="退出登录"]');
  logoutButton.click(); logoutButton.click();
  await waitFor(login, 'logout did not show login');
  releaseFailureHold();
  await delay(80);
  assert.ok(!document.querySelector('.a-toast.error'), 'pre-logout runtime failure leaked onto login screen');
  assert.ok(!document.body.textContent.includes('过期'), 'logout claims expiration');

  failure = 'hold'; holds = []; start(identity('leaving'));
  await waitFor(() => holds.length >= 3, 'logout race reads were not started');
  let finishLogout;
  logoutReply = new Promise(resolve => { finishLogout = resolve; });
  app.querySelector('[title="退出登录"]').click();
  await waitFor(() => logoutCalls === 2, 'logout request was not started');
  for (const request of holds) request.resolve(reply(expired, 401));
  await waitFor(login, 'concurrent 401 did not settle logout');
  finishLogout(new Response(null, { status: 204 })); logoutReply = null;
  await waitFor(() => !app.matches('[aria-busy=true]'), 'logout did not settle');
  assert.ok(!document.body.textContent.includes('过期'), 'a concurrent 401 made explicit logout claim expiration');
  assert.equal(logoutCalls, 2, 'logout clicks started duplicate requests');
  if (preview === 'logout') return;

  for (const body of [expired, { error: 'session expired' }]) {
    failure = 'hold'; holds = []; start(identity('first'));
    await waitFor(() => holds.length >= 2, 'concurrent shell reads were not started');
    const requests = holds.splice(0);
    requests[0].resolve(reply(body, 401));
    await waitFor(login, '401 did not show login');
    assert.ok(requests.every(request => request.signal.aborted), 'expired session left requests running');
    const form = login(); form.elements.username.value = 'draft-user'; form.elements.token.value = 'draft-password';
    requests[1].resolve(reply(body, 401)); await delay(80);
    assert.equal(login(), form, 'concurrent 401 rebuilt the login form');
    assert.equal(form.elements.username.value, 'draft-user', 'concurrent 401 lost input');
    assert.equal(toast('登录已过期')?.dataset.message, '登录已过期，请重新登录。', 'expiration was duplicated');
    assert.equal(document.querySelectorAll('.a-toast').length, 1, '401 should open exactly one notification');
    location.hash = '#settings'; await delay(80);
    assert.equal(login(), form, 'anonymous navigation rebuilt the form');
    failure = null; await submit();
    await waitFor(() => app.querySelector('.a-main'), 'new account did not recover');
    for (const request of requests.slice(2)) request.resolve(reply(body, 401));
    await delay(100);
    assert.ok(!login() && app.textContent.includes('second') && !document.body.textContent.includes('登录已过期'), 'late 401 expired the replacement account');
  }
  assert.equal(failures.length, 0, 'authentication failures created failed tasks');
  failure = { body: { error: '权限不足', detail: '仅节点所有者可以修改。', request_id: 'req_permission_fixture' }, status: 403 };
  start(identity('reader'));
  const denied = await waitFor(() => toast('权限不足'), 'permission failure was not visible');
  denied.querySelector('.a-toast-message button').click();
  await waitFor(() => document.querySelector('dialog[open] .a-code'), 'permission failure details missing');
  assert.ok(!login(), '403 expired a valid session');
  assert.ok(document.querySelector('dialog[open] .a-code').textContent.includes('仅节点所有者可以修改。') && document.querySelector('dialog[open] .a-code').textContent.includes('req_permission_fixture'), 'useful diagnostic information was removed');
  const details = document.querySelector('dialog[open]');
  const footer = await assertDialogFooter(details, ['复制诊断', '关闭']);
  assert.ok(Math.abs(footer.lastElementChild.getBoundingClientRect().right - details.querySelector('.a-code').getBoundingClientRect().right) < 1,
    'diagnostic actions misaligned with output');
  footer.lastElementChild.click();
  assert.ok(!details.open, 'failure details did not close');
  // Detached popovers and height-settling responsive SVGs must not raise runtime
  // DOMExceptions or emit browser ResizeObserver loop errors.
  const detachedAnchor = document.createElement('button');
  const detachedPanel = document.createElement('div');
  const closeDetached = anchoredPopover(detachedAnchor, detachedPanel);
  closeDetached();
  const modal = document.createElement('dialog');
  const modalAnchor = document.createElement('button');
  const modalPanel = document.createElement('div');
  modal.append(modalAnchor);
  document.body.append(modal);
  modal.showModal();
  modal.addEventListener('close', () => modal.remove(), { once: true });
  anchoredPopover(modalAnchor, modalPanel);
  modal.close();
  await delay(40);
  assert.ok(!modalPanel.isConnected, 'closing modal leaked anchored popover');
  const nativeResizeLoops = [];
  const onNativeResizeLoop = event => {
    if (event.type === 'error' && event.error == null && String(event.message || '').startsWith('ResizeObserver loop'))
      nativeResizeLoops.push(event.message);
  };
  window.addEventListener('error', onNativeResizeLoop);
  const svgAbort = new AbortController();
  const svgBox = document.createElement('div');
  svgBox.style.width = '300px';
  const responsive = createResponsiveSVG('', svgAbort.signal, {
    height: 160,
    draw: ({ width, height }) => createSVGEl('svg', { width, height, viewBox: `0 0 ${width} ${height}` }),
  });
  svgBox.append(responsive.element);
  document.body.append(svgBox);
  for (let frame = 0; frame < 5; frame++) await new Promise(requestAnimationFrame);
  assert.ok(responsive.element.querySelector('svg'), 'responsive SVG did not render after resize');
  svgAbort.abort();
  svgBox.remove();
  window.removeEventListener('error', onNativeResizeLoop);
  assert.equal(nativeResizeLoops.length, 0, `responsive SVG emitted native ResizeObserver loop: ${nativeResizeLoops.join(', ')}`);
  assert.equal(failures.length, 0, 'popover or responsive SVG regression created failed tasks');
  failure = 'hold'; holds = []; start(identity('closing'));
  await waitFor(() => holds.length >= 3, 'page-lifetime reads were not started');
  window.dispatchEvent(new Event('pagehide'));
  for (const request of holds) request.resolve(reply(expired, 401));
  await delay(100);
  assert.ok(!login() && !document.body.textContent.includes('登录已过期'), 'destroyed page accepted a late 401');
}
