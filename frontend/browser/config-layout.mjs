import { readableConfigSource } from '../modules/code-format.js';
import { testJSONEditor } from './json-editor.mjs';
import { assert, delay, waitFor, toast } from "./assertions.mjs";

function checkMobileInventories(loading) {
  for (const selector of ['.a-inbound-inventory', '.a-outbound-inventory']) {
    const card = document.querySelector(`.a-live-page ${selector}`);
    const head = card.querySelector('.a-card-head');
    const row = card.querySelector('tbody tr');
    const title = head.querySelector('h2').getBoundingClientRect();
    const first = row.cells[0].getBoundingClientRect();
    assert.equal(getComputedStyle(card).backgroundColor, 'rgba(0, 0, 0, 0)', `${selector} 外层残留白底`);
    assert.ok(first.left - row.getBoundingClientRect().left >= 10 && Math.abs(title.left - first.left) <= 1,
      `${selector} 标题未与首列对齐`);
    if (loading) {
      const status = row.querySelector('[data-column*="状态"] .a-skeleton').getBoundingClientRect();
      assert.ok(row.cells[0].querySelector('.a-skeleton').offsetWidth >= 40 && status.width >= 56 && status.height > 0,
        `${selector} 首列或状态骨架塌缩`);
    } else {
      const action = head.querySelector('button').getBoundingClientRect();
      const rightInset = row.getBoundingClientRect().right - action.right;
      assert.ok(Math.abs(rightInset - (title.left - head.getBoundingClientRect().left)) <= 1, `${selector} 操作未与行卡内边距对齐`);
    }
  }
}

function checkScaledInventories() {
  const root = document.documentElement;
  const layout = document.querySelector('.a-layout');
  const page = document.querySelector('.a-live-page');
  const originalSize = root.style.fontSize;
  const originalWidth = page.style.maxWidth;
  const collapsed = layout.classList.contains('a-collapsed');
  try {
    root.style.fontSize = '135%';
    // Keep the 1280px smoke window in the same table range as 1440px with the rail open.
    if (innerWidth < 1440) layout.classList.add('a-collapsed');
    page.style.maxWidth = '53rem';
    assert.ok(root.scrollWidth <= root.clientWidth, '135% 字号下实时配置页面横向溢出');
    for (const name of ['入站配置', '出站配置']) {
      const scroll = page.querySelector(`.a-table-scroll[aria-label="${name}"]`);
      const row = scroll.querySelector('tbody tr');
      assert.equal(getComputedStyle(row).display, 'table-row', `${name} 未覆盖桌面表格态`);
      assert.ok(scroll.scrollWidth <= scroll.clientWidth, `${name} 135% 字号下表格横向溢出`);
      const cell = row.querySelector('td[data-column="操作"]');
      const buttons = cell.querySelectorAll('.a-actions > button');
      const status = row.querySelector('.a-live-port-state, .a-status-badge');
      if (name === '入站配置') {
        assert.equal(buttons.length, 5, '未覆盖完整入站操作');
        assert.ok(status.innerText.includes('尚未部署'), '未覆盖部署状态文字');
      }
      const first = buttons[0].getBoundingClientRect();
      assert.ok(first.left >= cell.getBoundingClientRect().left - 0.5, `${name} 135% 字号下首按钮越出操作列`);
      for (const part of [status, ...status.children]) {
        assert.ok(part.getBoundingClientRect().right <= first.left - 2, `${name} 135% 字号下状态与操作重叠`);
      }
    }
  } finally {
    root.style.fontSize = originalSize;
    page.style.maxWidth = originalWidth;
    layout.classList.toggle('a-collapsed', collapsed);
  }
}

function checkOutboundPair(grid) {
  const [left, right] = [...grid.children].map(field => field.getBoundingClientRect());
  const bounds = grid.getBoundingClientRect();
  assert.ok(left.width > 0 && Math.abs(left.width - right.width) <= 1 && Math.abs(right.right - bounds.right) <= 1,
    '出站字段未等宽铺满');
  if (innerWidth <= 640) assert.ok(right.top >= left.bottom && right.left === left.left, '手机出站字段未折为单列');
  else assert.ok(right.left >= left.right && right.top === left.top, '桌面出站字段未在同一行');
}

async function checkPendingRefresh() {
  const fetchFixture = window.fetch;
  const workspace = Promise.withResolvers(), order = Promise.withResolvers();
  let workspaceRequested = false, orderRequested = false;
  window.fetch = async (url, options) => {
    const path = new URL(url, location.href).pathname;
    if (path.endsWith('/workspace') && !workspaceRequested) {
      workspaceRequested = true;
      return workspace.promise;
    }
    if (path.endsWith('/preferences/node-order')) {
      orderRequested = true;
      await order.promise;
    }
    return fetchFixture(url, options);
  };
  const page = () => document.querySelector('.a-live-page');
  const checkToolbar = () => assert.ok(Math.abs(page().querySelector('.a-live-target').getBoundingClientRect().top -
    page().getBoundingClientRect().top) <= 1, '读取提示挤占节点工具栏');
  try {
    [...document.querySelectorAll('.a-top button')].find(b => b.textContent === '刷新').click();
    await waitFor(() => workspaceRequested && orderRequested, '刷新未发起配置和排序读取');
    checkToolbar();
    if (innerWidth <= 480) {
      await waitFor(() => page().querySelector('.a-skeleton-row .a-skeleton')?.checkVisibility({visibilityProperty:true}), '刷新未显示骨架');
      checkMobileInventories(true);
    }
    workspace.resolve(Response.json({error:'节点配置暂时不可用'}, {status:503}));
    const retry = await waitFor(() => [...page().querySelectorAll('button')].find(b => b.textContent === '重新读取' && b.checkVisibility()), '读取失败缺少重试');
    assert.ok(toast('节点配置暂时不可用'), '读取失败提示被隐藏');
    retry.click();
    await waitFor(() => page().querySelector('textarea[name=content]:not(:disabled)') && document.querySelector('.a-top .a-live-saved .a-save-state'), '重试未恢复工作区');
    checkToolbar();
    order.resolve();
    await waitFor(() => !page().querySelector('[aria-busy=true]'), '排序读取未结束');
    checkToolbar();
  } finally {
    order.resolve();
    window.fetch = fetchFixture;
  }
}

export async function testConfigLayoutRuntime({ testAPI }) {
  const styles = document.createElement("link"); styles.rel = "stylesheet"; styles.href = "/assets/analytics/theme.css";
  const styled = new Promise((resolve, reject) => { styles.onload = resolve; styles.onerror = reject; }); document.head.append(styles); await styled;
  const session = await (await fetch("/api/v1/auth/session")).json();
  (await import("../analytics/app.js")).startAnalytics({ app: document.querySelector("#app"), session });
  const root = () => document.querySelector(".a-main");
  const target = () => root()?.querySelector(".a-target-form");
  const editor = () => root()?.querySelector('textarea[name="content"]');
  const configForm = () => editor()?.form;
  const button = (text, within = root()) => [...within.querySelectorAll("button")].find(control => control.textContent === text);
  const settled = async () => { await waitFor(() => target() && editor() && !document.querySelector('#app[aria-busy=true],.a-main [aria-busy=true]'), "配置页面未就绪"); await delay(30); };
  const change = (control, value) => { control.focus(); control.value = value; control.dispatchEvent(new Event("change", { bubbles: true })); };
  const input = (control, value) => { control.value = value; control.dispatchEvent(new Event("input", { bubbles: true })); };
  const confirm = async label => { const dialog = await waitFor(() => [...document.querySelectorAll("dialog[open]")].find(box => box.querySelector("h2")?.textContent === label && !box.querySelector('[aria-busy=true]')), `缺少确认：${label}`); return dialog; };
  const close = async dialog => { dialog.querySelector('[aria-label="关闭"]').click(); await waitFor(() => !dialog.open, "弹窗未关闭"); await delay(30); };
  const cancel = async (label, action = "取消") => { const box = await confirm(label); button(action, box).click(); await waitFor(() => !box.open, "确认未取消"); await delay(30); };
  const accepts = async (label, action = label) => { const box = await confirm(label); button(action, box).click(); await waitFor(() => !box.open, "确认未接受"); await settled(); };
  await settled();
  assert.equal(target().elements.engine.options.length, 4, "缺少已安装内核");
  assert.equal(document.querySelectorAll('.a-rail a[href="#agents"]').length, 0, "仍存在重复预设导航");
  const previewMode = new URLSearchParams(location.search).has("preview");
  if (!previewMode) {
    if (innerWidth <= 480) checkMobileInventories(false);
    if (innerWidth >= 1280) checkScaledInventories();
    const inboundAction = label => {
      button('更多', root().querySelector('.a-inbound-inventory')).click();
      button(label, document.querySelector('.a-action-menu:popover-open')).click();
    };
    inboundAction('删除');
    const deletion = await confirm('删除入站');
    const submit = await waitFor(() => deletion.querySelector('form [type=submit].danger'), '缺少删除确认按钮');
    assert.ok(!deletion.classList.contains('wide') && deletion.offsetWidth <= 520, '删除入站使用了宽编辑框');
    assert.equal(submit.textContent, '删除入站');
    assert.equal(getComputedStyle(submit).backgroundColor, 'rgb(24, 24, 27)');
    await close(deletion);
    inboundAction('访问限制');
    const access = await confirm('入站访问限制');
    button('保存并部署', access).click();
    const saving = await confirm('保存并部署');
    const agent = testAPI.agents.find(item => item.id === target().elements.agent.value);
    assert.equal(saving.textContent.split(agent.name).length, 2, '保存确认应仅显示一次节点名');
    assert.ok(saving.querySelector('.a-confirm-facts .a-probe-name')?.textContent.includes(agent.name), '目标节点未在确认详情中显示');
    await cancel('保存并部署');
    await close(access);
    button('添加出站').click();
    const outbound = await confirm('添加出站');
    const mode = await waitFor(() => outbound.querySelector('[data-outbound-mode]'), '缺少出站来源');
    checkOutboundPair(outbound.querySelector('[data-outbound-builder] > .a-form-grid'));
    change(mode, 'node');
    checkOutboundPair(outbound.querySelector('[data-outbound-node] > .a-form-grid'));
    button('取消', outbound).click();
    await accepts('放弃更改');
    await checkPendingRefresh();
    for (const [hash, agent, engine] of [
      ["#agents", "alpha", "xray"], ["#preset-node-bravo", "bravo", "xray"],
      ["#agent-config?agent=charlie&engine=sing-box", "charlie", "sing-box"],
      ["#live-config?agent=alpha&engine=xray", "alpha", "xray"],
    ]) {
      const previousTarget = target();
      location.hash = hash;
      await waitFor(() => target() && target() !== previousTarget && target().elements.agent.value === agent && target().elements.engine.value === engine && editor(), `旧链接目标未保留：${hash}`); await settled();
      assert.equal(editor().value, readableConfigSource(testAPI.layoutConfigs.get(`${agent}-${engine}`).content,engine), "源码与链接目标不符");
      if (testAPI.agents.find(item => item.id === agent).status === "offline") {
        assert.ok(root().textContent.includes("离线"), "离线节点无状态提示");
        assert.ok(configForm().querySelector("[type=submit]").disabled, "离线仍允许部署");
      }
    }
    const singBox = target().querySelector('[data-choice="sing-box"]');
    singBox.focus(); singBox.click(); await waitFor(() => target()?.elements.engine.value === "sing-box" && editor(), "切换内核失败"); await settled();
    assert.equal(document.activeElement, target().querySelector('[data-choice="sing-box"]'), "切换内核丢失分段按钮焦点");
    assert.ok(location.hash.includes("engine=sing-box"), "内核未写入安全链接");
    const source = editor(), original = source.value, draft = `${original}\n`;
    assert.ok(!source.readOnly && !root().querySelector("[data-config-preview]"), "完整源码不能直接编辑");
    input(source, draft); source.focus(); source.setSelectionRange(1, 3);
    for (const tool of [button("通用配置项"), button("添加入站")]) {
      assert.ok(tool, "缺少通用配置或入站工具"); tool.click(); await cancel("打开编辑工具");
      assert.equal(source.value, draft, "取消编辑工具丢失源码草稿"); assert.equal(source.selectionStart, 1); assert.equal(source.selectionEnd, 3);
      assert.equal(editor(), source, "打开工具重建源码编辑器");
      assert.equal(source.closest(".a-editor").getAnimations().length, 0, "工具操作重复播放源码动画");
    }
    const accessReads = testAPI.calls.filter(call => call.path === "/access-controls").length;
    button("更多").click();
    button("访问限制",document.querySelector(".a-action-menu:popover-open")).click(); await delay(40);
    assert.equal(testAPI.calls.filter(call => call.path === "/access-controls").length, accessReads, "未保存源码仍读取可提交的访问限制");
    assert.equal(source.value, draft, "访问限制覆盖源码草稿");
    button("重置修改").click(); assert.equal(source.value, original); assert.ok(button("重置修改").disabled, "重置后仍显示待重置");
    input(source, draft); input(source, original); assert.ok(button("重置修改").disabled, "回到原值仍标记未保存");
    input(source, draft);
    change(target().elements.agent, "bravo"); await cancel("离开页面", "继续编辑");
    assert.equal(editor(), source); assert.equal(source.value, draft); assert.equal(target().elements.agent.value, "alpha", "取消节点切换显示错误目标");
    change(target().elements.engine, "mihomo"); await cancel("离开页面", "继续编辑");
    assert.equal(target().elements.engine.value, "sing-box"); assert.equal(source.value, draft, "取消内核切换丢失草稿");
    change(target().elements.engine, "mihomo"); await accepts("离开页面", "放弃并离开");
    assert.equal(target().elements.engine.value, "mihomo"); assert.equal(editor().value, testAPI.layoutConfigs.get("alpha-mihomo").content);
    change(target().elements.engine, "xray"); await settled(); await waitFor(() => target().elements.engine.value === "xray", "无法返回 Xray");
    button("源码",document.querySelector(".a-live-view")).click(); button("通用配置项").focus(); button("通用配置项").click();
    const common = await confirm("通用配置项");
    change(common.querySelector('[name="mutation"]'), "modify");
    await waitFor(() => common.querySelector('[name="fragment"]').value.includes("1.1.1.1"), "通用配置未通过字段 API 读取");
    assert.equal(editor().value, readableConfigSource(testAPI.layoutConfigs.get("alpha-xray").content,"xray"));
    common.dispatchEvent(new Event("cancel", { cancelable: true })); await waitFor(() => !common.open, "Escape 未关闭工具弹窗");
    assert.equal(document.activeElement, button("通用配置项"), "关闭工具未恢复焦点");
    button("保存历史",document.querySelector(".a-top")).click(); const history = await confirm("节点配置历史");
    button("预览", history).click(); await waitFor(() => history.querySelector("pre")?.textContent.includes("inbounds"), "历史未从 API 读取预览"); await close(history);
    const form = configForm(), baseline = editor().value;
    input(form.elements.name, "源码保存后的名称"); input(form.elements.description, "保存后重置基线"); input(editor(), `${baseline}\n`);
    let finish; testAPI.layoutSaveGate = new Promise(resolve => { finish = resolve; });
    form.requestSubmit(); await waitFor(() => form.getAttribute("aria-busy") === "true", "保存未锁定表单");
    assert.ok(button("重置修改").disabled, "保存中可重置草稿");
    const submitting = editor().value; button("格式化 JSON").click(); assert.equal(editor().value, submitting, "保存中格式化改变待提交源码");
    const deployment = await confirm("部署并重启"); button("部署并重启", deployment).click();
    finish(); testAPI.layoutSaveGate = null; await settled();
    await close(await confirm("任务详情"));
    assert.ok(button("重置修改").disabled, "已保存仍显示待重置");
    input(form.elements.name, "丢弃此修改"); input(form.elements.description, "丢弃此说明"); input(editor(), "{}"); button("重置修改").click();
    assert.equal(form.elements.name.value, "源码保存后的名称"); assert.equal(form.elements.description.value, "保存后重置基线"); assert.equal(editor().value, readableConfigSource(submitting,"xray"), "重置回到旧保存内容");
    // A clean source must leave without an unnecessary discard prompt.
    change(target().elements.engine, "sing-box"); await waitFor(() => target()?.elements.engine.value === "sing-box" && editor(), "保存并重置后仍阻止导航"); await settled();

    const writesBeforeOpen = testAPI.calls.filter(call => call.method === "POST" && /\/configs\//.test(call.path)).length;
    change(target().elements.engine, "ss-rust"); await waitFor(() => target()?.elements.engine.value === "ss-rust" && editor(), "无法打开 SS Rust"); await settled();
    const readable = () => {
      assert.match(editor().value, /\n  "/, "SS Rust 正文没有实际缩进换行");
      const style = getComputedStyle(editor()), metrics = document.createElement("canvas").getContext("2d");
      metrics.font = `${style.fontSize} ${style.fontFamily}`;
      const widths = [...' iW0{}"'].map(char => metrics.measureText(char).width);
      assert.ok(Math.max(...widths) - Math.min(...widths) < 0.01, "SS Rust 源码字体不等宽，缩进层级不清晰");
      assert.ok(editor().value.includes("9007199254740993"), "SS Rust 大整数精度丢失");
      assert.equal(editor().value, editor().defaultValue, "自动格式化未同步基线");
      assert.ok(button("重置修改").disabled, "自动格式化误报未保存");
    };
    await document.fonts.ready;
    readable();
    assert.equal(testAPI.calls.filter(call => call.method === "POST" && /\/configs\//.test(call.path)).length, writesBeforeOpen, "首次展示自动保存了配置");
    const beforeReads = testAPI.calls.filter(call => call.method === "POST").length;
    const ssBaseline = editor().value;
    button("格式化 JSON").click(); button("格式化 JSON").click();
    assert.equal(editor().value, ssBaseline, "重复格式化不稳定"); readable();
    assert.equal(testAPI.calls.filter(call => call.method === "POST").length, beforeReads, "展示或格式化自动写入");
    for (let round = 0; round < 2; round++) {
      input(editor(), editor().value.trim()); button("格式化 JSON").click();
      configForm().requestSubmit(); const deployment = await confirm("部署并重启"); button("部署并重启", deployment).click();
      await settled(); await close(await confirm("任务详情")); readable();
      assert.equal(editor().value, ssBaseline, "保存回填压缩正文");
      input(editor(), "{}"); button("重置修改").click(); assert.equal(editor().value, ssBaseline, "重置基线错误");
      change(target().elements.engine, "xray"); await waitFor(() => target()?.elements.engine.value === "xray" && editor(), "离开 SS Rust 误报草稿"); await settled();
      change(target().elements.engine, "ss-rust"); await waitFor(() => target()?.elements.engine.value === "ss-rust" && editor(), "重新进入失败"); await settled(); readable();
    }
    input(editor(), '{"server":'); button("格式化 JSON").click();
    assert.equal(editor().value, '{"server":', "无效 JSON 被替换");
    assert.ok(!button("重置修改").disabled, "无效草稿未保留");
    button("重置修改").click(); readable();
    button("读取托管配置").click(); await settled();
    await waitFor(() => button("重置修改").disabled, "托管配置读取未结束"); readable();
    const ssConfig = testAPI.layoutConfigs.get("alpha-ss-rust"), validContent = ssConfig.content;
    change(target().elements.engine, "sing-box"); await waitFor(() => target()?.elements.engine.value === "sing-box" && editor(), "读取后无法离开"); await settled();
    ssConfig.content = '{"server":';
    change(target().elements.engine, "ss-rust"); await waitFor(() => target()?.elements.engine.value === "ss-rust" && editor(), "无法读取无效历史配置"); await settled();
    assert.equal(editor().value, ssConfig.content, "无效历史正文未原样保留");
    assert.equal(editor().defaultValue, ssConfig.content, "无效正文误报草稿");
    assert.ok(toast('JSON 语法错误'), "无效历史正文缺少提示");
    assert.ok(button("重置修改").disabled, "无效正文自动产生修改");
    ssConfig.content = validContent;
    change(target().elements.engine, "sing-box"); await waitFor(() => target()?.elements.engine.value === "sing-box" && editor(), "无效正文阻止离开"); await settled();
    await testJSONEditor({change,target,editor,settled,button});
  }
  button("可视化",document.querySelector(".a-live-view")).click();
  const inbound = root().querySelector('[aria-label="入站配置"]');
  assert.ok(inbound.checkVisibility() && button("添加入站") && button("保存历史",document.querySelector(".a-top")), "对象视图缺少入站或历史入口");
  const compact = matchMedia('(max-width: 768px)').matches;
  const touchTargets = matchMedia('(max-width: 640px), (pointer: coarse)').matches;
  assert.ok(document.querySelector(compact ? '.a-live-mobile-view .a-live-view' : '.a-top-title-extras .a-live-view'));
  assert.equal(target().querySelectorAll('label').length, 0, '工作区仍有浮动标签');
  const source = target().querySelector('select[name=source]');
  if (touchTargets) {
    assert.ok(source.getBoundingClientRect().height >= 44, '配置来源选择区不足 44px');
    if (getComputedStyle(source).appearance === 'base-select') {
      assert.ok(source.querySelector('button').getBoundingClientRect().height >= 44, '配置来源下拉触发器不足 44px');
    }
  } else assert.equal(Math.round(source.getBoundingClientRect().height), 34);
  assert.equal([...inbound.querySelectorAll('th')].map(item => item.textContent).join('/'), '端口/入站标签/监听/协议/状态/操作');
  const outbound = root().querySelector(".a-outbound-inventory");
  assert.equal([...outbound.querySelectorAll('th')].map(item => item.textContent).join('/'), '名称/类型/绑定入站/目标状态/操作');
  const direct = outbound.querySelector('tbody tr');
  assert.ok(direct?.cells[1].querySelector('.a-live-type') && direct.cells[3].querySelector('.a-status-badge.ok'), '缺少中性类型芯片或启用状态');
  assert.equal([...direct.cells[4].querySelectorAll('button')].map(item => item.textContent).join('/'), '修改/停用/删除', '出站操作未直接展示');
  for (const row of [inbound.querySelector('tbody tr'), direct]) {
    const cell = row.cells[row.cells.length - 1];
    const bounds = cell.getBoundingClientRect();
    for (const control of cell.querySelectorAll('.a-actions > button')) {
      const rect = control.getBoundingClientRect();
      assert.equal(Math.round(rect.height), touchTargets ? 44 : 30, '行内按钮高度不一致');
      if (touchTargets) assert.ok(rect.width >= 44, '行内按钮触控区不足');
      assert.ok(rect.left >= bounds.left - 1 && rect.right <= bounds.right + 1, '行内操作超出操作列');
    }
  }
  const toolbar = target().closest(".a-live-target").getBoundingClientRect();
  for (const card of [inbound.closest(".a-card"), root().querySelector(".a-outbound-inventory")]) {
    const bounds = card.getBoundingClientRect();
    assert.ok(Math.abs(bounds.left - toolbar.left) <= 1 && Math.abs(bounds.right - toolbar.right) <= 1,
      "可视化列表未与节点工具栏对齐");
  }
  assert.ok(!root().querySelector(".a-live-source-preview").checkVisibility(), "可视化视图仍显示源码预览");
  button("源码",document.querySelector(".a-live-view")).click();
  const workspace=editor().closest(".a-card");
  assert.ok(!inbound.checkVisibility() && workspace.querySelector('.a-live-source-preview').checkVisibility(), "对象与源码视图未独立切换");
  const preview = workspace.querySelector(".a-live-source-preview pre");
  assert.equal(preview.textContent,
    readableConfigSource(editor().value, target().elements.engine.value), "切换后未展示当前源码");
  if (!compact && innerHeight >= 720) {
    const gap = innerHeight - workspace.getBoundingClientRect().bottom;
    assert.ok(gap >= 0 && gap <= 28, `源码卡片未贴近视口底部：${gap}px`);
    assert.equal(getComputedStyle(preview).overflowY, 'auto', '源码不是独立滚动区');
  }
  button("展开源码").click();
  assert.equal(getComputedStyle(preview).overflowY, 'visible', '展开后源码仍被内部滚动区限制');
  assert.ok(preview.parentElement.classList.contains('is-expanded'));
  button("收起源码").click();
  const heading=workspace.querySelector("h2"), style=getComputedStyle(heading);
  assert.ok(heading.clientHeight-parseFloat(style.paddingTop)-parseFloat(style.paddingBottom)<=parseFloat(style.lineHeight)+1,"源码标题换行");
  if (previewMode) return;
  const edit=button("编辑源码");
  edit.focus(); edit.click();
  const dialog=await confirm("编辑配置源码");
  await Promise.all(dialog.getAnimations().map(animation => animation.finished.catch(() => {})));
  const inputField=dialog.querySelector('textarea[name=content]'), frame=inputField.getBoundingClientRect(), panel=dialog.getBoundingClientRect();
  assert.ok(frame.width>0 && panel.right<=innerWidth+1 && frame.left>=panel.left+12 && frame.right<=panel.right-12,"源码编辑框溢出");
  assert.ok(button("重置修改",dialog) && button("格式化 JSON",dialog),"编辑弹窗缺少重置或格式化");
  if (!compact && innerHeight >= 720) {
    const body = dialog.querySelector('.a-dialog-body');
    const footer = inputField.form.querySelector(':scope > .a-actions:last-child').getBoundingClientRect();
    assert.ok(Math.abs(panel.height - Math.min(innerHeight * .92, innerHeight - 32)) <= 1, '源码弹窗未撑满视口');
    assert.ok(frame.height >= 320 && footer.top - frame.bottom <= 72 && footer.bottom <= panel.bottom,
      `弹窗编辑区未占满剩余空间：${frame.height}px，底部间距 ${footer.top - frame.bottom}px`);
    if (frame.height > 321) assert.ok(body.scrollHeight <= body.clientHeight + 1, '正常桌面视口出现双重内滚');
    for (const layer of dialog.querySelectorAll('.a-source-highlight:not([hidden]),.a-source-lines:not([hidden])')) {
      assert.ok(Math.abs(layer.getBoundingClientRect().height - frame.height) <= 2, '源码高亮或行号未随编辑框伸展');
    }
  }
  for(const control of target().querySelectorAll('select')){
    if(!control.checkVisibility())continue;
    const bounds=control.getBoundingClientRect();assert.ok(bounds.left>=0 && bounds.right<=innerWidth+1,"选择器溢出视口");
  }
  await close(dialog);assert.equal(document.activeElement,edit,"关闭源码编辑器未返回入口");
  assert.ok(document.documentElement.scrollWidth <= innerWidth + 1, "实时配置横向溢出");
}
