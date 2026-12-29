import { assert, assertDialogFooter, centerHit, resizeViewport, waitFor, delay } from './assertions.mjs';
import { startNativeNodes } from './agent-detail-actions.mjs';

export async function testShellLayoutRuntime({ mode }) {
  const mobile = mode.endsWith('mobile');
  assert.ok(matchMedia(mobile ? '(pointer:coarse)' : '(pointer:fine)').matches, '布局回归输入设备不符');
  assert.ok(innerWidth <= 820, '外壳回归没有窄窗口');
  await startNativeNodes();
  const layout = document.querySelector('.a-layout'), main = document.querySelector('.a-main'), top = document.querySelector('.a-top');
  const toggle = document.querySelector('.a-nav-toggle');
  toggle.focus(); toggle.click();
  const drawer = await waitFor(() => document.querySelector('dialog.a-drawer[open]'), '窄窗口导航未打开');
  assert.ok(drawer.matches(':modal'), '窄窗口导航不是原生模态');
  const link = drawer.querySelector('a[href="#client-access"]');
  link.focus(); link.click();
  await waitFor(() => document.querySelector('[data-client-agent]') && !drawer.isConnected, '导航未打开客户端或关闭抽屉');
  assert.equal(document.querySelector('.a-layout'), layout, '导航重建页面外壳');
  assert.equal(document.querySelector('.a-main'), main, '导航替换稳定的内容容器');
  assert.equal(document.querySelector('.a-top'), top, '导航重建顶栏');
  assert.ok(Number(getComputedStyle(top).zIndex) >= 10, '顶栏层级低于页内悬浮控件');
  const rail = document.querySelector('.a-layout > .a-rail');
  if (rail) assert.ok(Number(getComputedStyle(rail).zIndex) > Number(getComputedStyle(top).zIndex), '侧栏层级未高于顶栏');
  assert.equal(document.querySelector('.a-layout > .a-rail a[href="#client-access"]')?.getAttribute('aria-current'), 'page', '导航未更新选中状态');
  const root = document.documentElement, original = root.style.fontSize;
  try {
    for (const [hash, selector, title] of [
      ['#node-settings', 'article.a-node-card[data-agent-id]', '节点'], ['#settings-node-alpha', 'dialog[open] [data-refresh-key=mihomo]', '节点'],
      ['#client-access', '[data-client-agent]', '客户端接入'], ['#settings-engines', '#panel-settings-form', '面板设置'],
      ['#archive-config', '.a-main .a-card', '配置档案'],
    ]) {
      location.hash = hash;
      await waitFor(() => document.querySelector(selector) && document.querySelector('.a-top-title')?.textContent === title && !document.querySelector('.a-main [aria-busy=true]'), `路由未加载：${hash}`);
      for (const scale of ['90%', '100%', '110%', '135%']) {
        root.style.fontSize = scale;
        for (const animation of document.getAnimations()) if (Number.isFinite(animation.effect?.getComputedTiming().endTime)) animation.finish();
        assert.ok(root.scrollWidth <= innerWidth + 1, `${hash}/${scale} 页面横向溢出`);
        for (const panel of document.querySelectorAll('.a-layout,.a-work,.a-main,.a-node-card,.a-dialog[open],.a-card,.a-filterbar')) {
          if (!panel.checkVisibility()) continue;
          assert.ok(panel.scrollWidth <= panel.clientWidth + 1, `${hash}/${scale} 内容被裁切：${panel.className}`);
        }
      }
      root.style.fontSize = original;
    }
    const create = [...document.querySelectorAll('.a-top button')].find(button => button.textContent === '新建配置');
    create.click();
    await waitFor(() => document.querySelector('dialog[open] textarea[name=content]'), '配置编辑器未打开');
    assert.ok(document.querySelector('dialog[open]').scrollWidth <= document.querySelector('dialog[open]').clientWidth + 1, '配置编辑器横向溢出');
    if (mobile) await checkCompactEditor(document.querySelector('dialog[open]'));
    if (mobile) await checkEditorToasts(document.querySelector('dialog[open]'));
    document.querySelector('dialog[open] [aria-label=关闭]').click();
    await delay(20);
  } finally { root.style.fontSize = original; }
}

async function checkCompactEditor(dialog) {
  for (const [width, height] of [[390,844],[360,800],[320,700],[844,390],[667,375]]) {
    await resizeViewport(width, height);
    const footer = await assertDialogFooter(dialog, ['更多','取消','保存配置']);
    const rect = dialog.getBoundingClientRect();
    if (width < height) {
      assert.equal(getComputedStyle(dialog).borderRadius, '16px 16px 0px 0px');
      assert.equal(rect.bottom, height);
      assert.ok(rect.height <= height * .86 + 1 && footer.offsetHeight === 68);
    } else {
      assert.ok(Math.abs(rect.height - height + 12) <= 1 && footer.offsetHeight === 52);
    }
    for (const part of [dialog,...dialog.querySelectorAll('form,fieldset,.a-dialog-footer')]) {
      assert.ok(part.scrollWidth <= part.clientWidth, `${width} 弹窗横向溢出 ${part.tagName}`);
    }
    const more = footer.querySelector('.a-footer-more');
    more.click();
    const menu = footer.querySelector('.a-action-menu:popover-open');
    assert.equal([...menu.children].map(control => control.textContent).join('|'), '导入文件|保留草稿并关闭|校验与部署已保存配置');
    assert.ok(!menu.hasAttribute('style') && menu.getBoundingClientRect().bottom <= more.getBoundingClientRect().top);
    menu.hidePopover();
  }
}

async function checkEditorToasts(dialog) {
  await resizeViewport(667, 375);
  const editor = dialog.querySelector('textarea[name=content]');
  const check = [...dialog.querySelectorAll('button')].find(button => button.textContent === '校验与部署已保存配置');
  const head = dialog.querySelector('.a-dialog-head');
  const footer = dialog.querySelector('.a-dialog-footer');
  const supports = CSS.supports;
  const initial = editor.value;
  try {
    editor.value = Array.from({length:31}, (_, i) => `line ${i + 1}: [MATCH, DIRECT]`).join('\n');
    for (const fallback of [false, true]) {
      if (fallback) CSS.supports = (...args) => args[1]?.includes('attr(data-bottom') ? false : supports.apply(CSS, args);
      const more = footer.querySelector('.a-footer-more');
      assert.ok(more && !more.hidden, '短横屏未收纳配置工具');
      more.click();
      const menu = footer.querySelector('.a-action-menu:popover-open');
      assert.ok(menu?.contains(check) && !menu.hasAttribute('style'), '配置部署入口未在菜单内或违反 CSP');
      check.focus();
      check.click();
      const toast = await waitFor(() => dialog.querySelector('.a-toast.error'), '配置未保存提示缺失');
      const region = toast.parentElement;
      editor.focus();
      editor.setSelectionRange(editor.value.length, editor.value.length);
      editor.scrollTop = editor.scrollHeight;
      editor.scrollIntoView({block:'end'});
      await Promise.allSettled(dialog.getAnimations({subtree:true}).filter(a => Number.isFinite(a.effect.getTiming().iterations)).map(a => a.finished));
      await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
      assert.equal(document.activeElement, editor);
      assert.ok(toast.textContent.includes('请先保存配置'));
      if (fallback) assert.ok(region.dataset.toastSlot && !region.dataset.bottom, '未使用非 typed attr 回退');
      const rect = toast.getBoundingClientRect();
      const header = head.getBoundingClientRect(), bar = footer.getBoundingClientRect();
      const field = editor.getBoundingClientRect();
      const visible = {top:Math.max(header.bottom, field.top), bottom:Math.min(bar.top, field.bottom)};
      assert.ok(visible.bottom - visible.top > 4 * parseFloat(getComputedStyle(editor).lineHeight), '未覆盖末尾四行编辑区');
      assert.ok(rect.height > 0 && rect.top >= 0 && rect.bottom <= innerHeight);
      for (const obstacle of [header, bar, visible]) {
        assert.ok(rect.bottom <= obstacle.top || rect.top >= obstacle.bottom, `短横屏提示遮挡标题、输入区或底栏: ${fallback} ${rect.top}–${rect.bottom} vs ${obstacle.top}–${obstacle.bottom}, ${JSON.stringify(region.dataset)} focus ${field.top}–${field.bottom}`);
      }
      centerHit(head.querySelector('[aria-label=关闭]'));
      centerHit(footer.querySelector('[type=submit]'));
      const close = toast.querySelector('.a-toast-close');
      centerHit(close);
      close.click();
      assert.ok(!region.matches('[data-toast-slot],[data-bottom],[data-max-height],[style]'), '通知定位未清理');
    }
  } finally {
    CSS.supports = supports;
    editor.value = initial;
  }
}
