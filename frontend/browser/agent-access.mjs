import { assert, waitFor, delay, toast, resizeViewport } from './assertions.mjs';
import { openNodeSettings, startNativeNodes, openCoreSettings } from './agent-detail-actions.mjs';

const button = (text, root = document) => [...root.querySelectorAll('button')].find(item => item.textContent === text);
const modal = () => [...document.querySelectorAll('dialog[open]')].at(-1);
const fits = root => {
  assert.ok(document.documentElement.scrollWidth <= innerWidth, '节点页面横向溢出');
  const rect = root.getBoundingClientRect();
  assert.ok(rect.left >= 0 && rect.right <= innerWidth + 1 && root.scrollWidth <= root.clientWidth + 1, '节点或弹窗被裁切');
};
const settings = async id => {
  const card = await waitFor(() => document.querySelector(`article.a-node-card[data-agent-id="${id}"]`), '节点卡片未加载');
  if (button('节点设置',card)) await openNodeSettings(id);
  else {
    // A shared card links to the recipient's workspace. The legacy direct URL
    // still reaches a permission-scoped settings dialog.
    if (location.hash === `#settings-node-${id}`) {
      location.hash = '#node-settings';
      await waitFor(() => document.querySelector('article.a-node-card[data-agent-id]') !== card, '节点列表没有重载');
    }
    location.hash = `#settings-node-${id}`;
  }
  return await waitFor(() => document.querySelector('dialog.ns-dialog[open]'), '节点设置未加载');
};
const close = async box => { box.querySelector('[aria-label=关闭]').click(); await waitFor(() => !box.isConnected, '节点设置未关闭'); };

export async function testEmptyRuntime() {
  await startNativeNodes();
  assert.ok(document.querySelector('.a-empty')?.textContent.includes('暂无节点'), '空节点缺少空状态');
  assert.ok(button('添加节点'), '有权限用户缺少添加节点入口');
  assert.equal(document.querySelector('dialog'), null, '空列表自动展开添加节点');
  assert.equal(document.querySelector('.a-probe-batch form'), null, '空列表直接显示批量表单');
  fits(document.querySelector('.a-main'));
}

export async function testSharedNodeRuntime({ mode, testAPI, populatedAgents }) {
  await startNativeNodes();
  const shared = document.querySelector('article.a-node-card[data-agent-id="alpha"]');
  assert.ok(shared.textContent.includes('共享实例') && shared.textContent.includes('在线'), '共享节点缺少归属或状态');
  assert.equal([...document.querySelectorAll('article.a-node-card')].filter(card => card.textContent.includes('共享实例')).length, 1, '自有节点被标记为共享');
  assert.ok(button('添加节点'), '共享接收者无法添加自有节点');
  if (mode.endsWith('mobile')) { assert.equal(innerWidth, 390); assert.ok(matchMedia('(pointer:coarse)').matches); }
  fits(shared);
  const preview = new URLSearchParams(location.search).has('preview');
  const checkRetry = !preview && mode === 'shared-node';
  testAPI.inboundFailure = checkRetry;
  shared.querySelector('footer a[href="#node-settings?instance=alpha"]').click();
  const page = await waitFor(() => document.querySelector('.a-instance-layout'), '本人共享实例未打开');
  assert.ok(page.innerText.includes('正在运行') && page.innerText.includes('有修改待部署'), '运行状态遮住待部署的配置');
  assert.ok(!page.querySelector('input[name=name],[data-engine-capability]') && !button('卸载内核',page), '本人实例暴露宿主设置');
  assert.ok(!button('重启服务',page).disabled && !button('停止服务',page).disabled, '本人实例动作与权限不符');
  const overview = page.querySelector('.a-shared-instance-overview');
  const sharedAddr = overview.querySelector('.a-shared-addresses');
  assert.equal(getComputedStyle(sharedAddr).borderTopWidth, '0px', '共享实例顶卡仍保留 IPv4/IPv6 带框子盒');
  assert.equal(overview.querySelectorAll('.a-instance-controls .primary').length, 1, '共享实例顶卡主按钮数量不唯一');
  assert.ok(overview.querySelector('.a-instance-service-group'), '共享实例服务操作未收纳为紧凑次级操作组');
  const driftBadge = page.querySelector('.a-instance-meta .a-status-badge.warn');
  assert.equal(driftBadge?.textContent.trim(), '有修改待部署', '标准状态胶囊重复运行状态或丢失待部署信息');
  if (checkRetry) {
    await waitFor(() => page.textContent.includes('入站不可用'), '首次入站读取失败未显示');
    const root = document.documentElement;
    const original = [innerWidth, innerHeight], fontSize = root.style.fontSize;
    const reads = () => testAPI.calls.filter(call => call.path.endsWith('/mihomo/workspace')).length;
    const prior = reads();
    testAPI.inboundFailure = false;
    let release;
    testAPI.inboundGate = new Promise(resolve => { release = resolve; });
    try {
      for (const width of [800, 801, 896, 897, 900, 960, 1024]) {
        await resizeViewport(width, 800);
        for (const scale of ['100%', '135%']) {
          root.style.fontSize = scale;
          fits(overview);
          for (const value of overview.querySelectorAll('.a-instance-facts-quota strong, .a-instance-facts-meta > :first-child strong')) {
            const rect = value.getBoundingClientRect();
            assert.ok(rect.width >= 100 && rect.height <= 3 * parseFloat(getComputedStyle(value).lineHeight) &&
              value.scrollWidth <= value.clientWidth + 1 && rect.right <= overview.getBoundingClientRect().right,
              `${width} ${scale} 共享额度或端口被压缩: ${rect.width} × ${rect.height}`);
          }
        }
      }
      root.style.fontSize = fontSize;
      await resizeViewport(...original);
      for (let n = 0; n < 70 && reads() === prior; n++) await delay(100);
      assert.equal(reads(), prior + 1, '五秒轮询未重新读取入站');
      // Keep the request open past the next poll as well as the slow-read threshold.
      for (let n = 0; n < 55; n++) {
        await delay(100);
        assert.ok(!document.querySelector('.a-top[data-loading-visible],.a-top .a-read-hint:not([hidden]),.a-shared-page [aria-busy=true]'), '后台重试触发前台进度');
        assert.ok(page.textContent.includes('入站不可用') && !page.querySelector('.a-skeleton-row'), '后台重试丢失原状态或回退冷骨架');
      }
      assert.equal(reads(), prior + 1, '重复轮询发出并发入站请求');
    } finally { release(); testAPI.inboundGate = null; }
  }
  await waitFor(() => page.querySelector('.a-instance-engines .a-empty')?.textContent.includes('尚未配置入站'), '空态入站表未呈现标准空态提示');
  assert.equal(page.querySelectorAll('.a-instance-engines .a-skeleton-row').length, 0, '空态入站表残留空白分割线伪行');
  fits(page);
  location.hash = '#node-settings?instance=bravo';
  await waitFor(() => toast('无法查看此共享实例') && !document.querySelector('.a-instance-layout'), '自有节点错误进入接收方界面');
  location.hash = '#node-settings';
  await waitFor(() => document.querySelector('article[data-agent-id=alpha]'), '未返回节点页');
  const box = await settings('alpha'); fits(box);
  assert.equal(box.querySelectorAll('[data-core-installed]').length, 1, '共享详情显示未授权内核');
  openCoreSettings(box);
  const core = box.querySelector('[data-refresh-key=mihomo]');
  assert.ok(core.querySelector('a[href*="live-config"]'), '共享内核缺少独立配置入口');
  assert.ok(!button('重启', core).disabled && !button('停止', core).disabled, '共享接收者不能操作本人实例');
  assert.ok(core.textContent.includes('正在运行') && core.textContent.includes('有修改待部署') && !core.textContent.includes('运行 · 有修改待部署'), '共享详情未去重或丢失保存与运行配置差异');
  assert.equal(box.querySelectorAll('[data-settings-panel=node] .a-card').length, 0, '共享详情基本资料残留嵌套卡片');
  assert.ok(!box.textContent.includes('host-only') && !box.querySelector('[title*="host-only"]'), '共享详情暴露宿主导入或资源更新错误');
  assert.ok(!box.querySelector('[data-engine-capability],input[name=name],[data-agent-timezone]'), '共享详情暴露宿主设置');
  for (const label of ['国家／地区', '卸载内核', '升级 Agent', '删除节点', '查看安装命令', '保存名称']) assert.ok(!button(label, box), `共享详情暴露宿主管理：${label}`);
  assert.ok(box.textContent.includes('所有者') && box.textContent.includes('端口'), '共享详情缺少授权范围');
  if (preview) return;
  if (mode.endsWith('mobile')) {
    await resizeViewport(360, 800);
    const status = core.querySelector('.ns-engine-top .a-muted');
    const original = document.documentElement.style.fontSize;
    for (const scale of ['100%', '135%']) {
      document.documentElement.style.fontSize = scale;
      assert.equal(status.textContent, '有修改待部署');
      assert.ok(status.clientWidth > 0 && status.scrollWidth <= status.clientWidth, `共享内核状态在 360 ${scale} 被截断`);
    }
    document.documentElement.style.fontSize = original;
    await resizeViewport(390, 844);
  }
  await close(box);
  const own = await settings('bravo'); fits(own); openCoreSettings(own);
  assert.ok(own.querySelector('input[name=name]') && button('卸载内核', own), '自有节点丢失管理入口');
  assert.ok(!own.textContent.includes('本人共享实例'), '自有节点显示共享身份');
  await close(own);
  let reopened = await settings('alpha'); openCoreSettings(reopened);
  const beforeTasks = testAPI.submittedTasks.length;
  button('重启', reopened.querySelector('[data-refresh-key=mihomo]')).click();
  const confirmation = await waitFor(() => modal() !== reopened && modal()?.textContent.includes('重启服务') && modal(), '共享实例重启没有确认');
  testAPI.agents[0].runtime.mihomo.instance.id = 'reallocated-instance';
  button('重启服务', confirmation).click();
  await waitFor(() => !reopened.isConnected && !document.querySelector('#app[aria-busy=true]'), '实例变化后仍保留旧设置');
  assert.equal(testAPI.submittedTasks.length, beforeTasks, '旧设置操作了重新分配的共享实例');
  reopened = await settings('alpha');
  testAPI.agents = [populatedAgents[1]];
  button('刷新', document.querySelector('.a-top')).click();
  await waitFor(() => !reopened.isConnected && !document.querySelector('article.a-node-card[data-agent-id="alpha"]'), '撤销后仍保留共享详情或操作');
}

export async function testReadonlyRuntime({ testAPI }) {
  await startNativeNodes();
  assert.ok(!button('添加节点') && !button('批量操作'), '只读用户可添加或批量操作节点');
  const box = await settings('alpha'); openCoreSettings(box);
  assert.equal(box.querySelector('input[name=name]'), null, '只读用户可修改节点名称');
  assert.ok(button('卸载内核', box)?.disabled, '只读用户可卸载内核');
  assert.ok(!button('国家／地区', box), '只读用户可修改国家／地区');
  for (const form of box.querySelectorAll('form')) form.requestSubmit();
  await delay(20);
  assert.ok(!testAPI.calls.some(call => call.method === 'PUT' && /\/(name|time-zone)$/.test(call.path)), '只读用户提交节点设置');
  assert.ok(!testAPI.calls.some(call => call.path === '/enrollment-tokens'), '无权限时读取添加记录');
  await close(box);
  location.hash = '#client-access';
  await waitFor(() => document.querySelector('[data-client-agent]'), '只读客户端页未渲染');
  assert.ok(!button('修改显示参数'), '只读用户可修改客户端参数');
  await waitFor(() => document.querySelector('[data-client-agent] .a-probe-flag img[src="/api/v1/region-flags/cn"]'), '只读客户端国家／地区旗帜缺失');
  fits(document.querySelector('.a-main'));
}
