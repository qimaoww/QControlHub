import { positionElement } from './motion.js';
import { node, actions, button, table, stack, field } from './ui.js';

// One live announcement and one rail per route or dialog. The live region is
// outside busy content and survives replacement of the dialog title/actions.
const headers = new WeakMap();
function readHeader(header) {
  if (headers.has(header)) return headers.get(header);
  const dialog = header.closest('dialog');
  const host = dialog || header.parentElement;
  const status = node('span', { className:'a-read-status', role:'status', 'aria-live':'polite' });
  const hint = node('span', { className:'a-read-hint', 'aria-hidden':'true', hidden:true });
  (dialog || header).append(status);
  if (!dialog) header.append(hint);
  const reads = new Set();
  const actions = header.querySelector('.a-top-inner > .a-actions');
  const title = header.querySelector('h1');
  const extras = header.querySelector('.a-top-title-extras');
  function update() {
    const visible = [...reads].filter(read => read.visible && read.regions.some(region =>
      region.isConnected && !(region.classList.contains('a-read-error') ? region.parentElement : region).closest('[hidden],dialog:not([open])')));
    header.toggleAttribute('data-loading-visible', visible.length > 0);
    const text = visible.length ? '正在读取…' : '';
    if (status.textContent !== text) status.textContent = text;
    if (!actions) return;
    const slow = visible.find(read => read.slow && read.label);
    hint.hidden = true;
    if (!slow || innerWidth < 768) return;
    const left = Math.max(title?.getBoundingClientRect().right || 0, extras?.getBoundingClientRect().right || 0);
    const right = actions.getBoundingClientRect().left - 12;
    hint.textContent = `正在读取${slow.label}…`;
    positionElement(hint, {right:header.getBoundingClientRect().right - right});
    hint.hidden = false;
    if (right - left < hint.offsetWidth + 12) hint.hidden = true;
  }
  const tabs = new MutationObserver(changes => {
    if (changes.some(change => change.target !== hint)) update();
  });
  const resize = new ResizeObserver(update);
  const group = { reads, update, tabs, resize, watch() {
    tabs.observe(host, { subtree:true, attributes:true, attributeFilter:['hidden','open'] });
    for (const part of [header, actions, title, extras]) if (part) resize.observe(part);
  } };
  headers.set(header, group);
  return group;
}

// A read can cross its deadline before an async page attaches its regions.
export function refreshReadHeader(header) {
  headers.get(header)?.update();
}

// Only foreground reads own progress. Deadlines are independent of animation
// preferences; synchronous page reads inherit time already spent importing.
export function beginRead(ctx, label, view, { signal = ctx.signal, background = false } = {}) {
  if (signal.aborted || background) return () => {};
  const regions = [view].flat().filter(Boolean);
  const group = ctx.readHeader && readHeader(ctx.readHeader);
  const read = { label, regions, visible:false, slow:false };
  regions.forEach(region => region.setAttribute('aria-busy', 'true'));
  if (group && !group.reads.size) group.watch();
  group?.reads.add(read);
  const start = ctx.entry?.start ?? performance.now();
  let finished = false;
  const timers = [];
  function at(ms, callback) {
    if (finished) return;
    const remaining = start + ms - performance.now();
    if (remaining <= 0) callback();
    else timers.push(setTimeout(() => at(ms, callback), Math.ceil(remaining)));
  }
  at(150, () => {
    read.visible = true;
    regions.forEach(region => region.dataset.loadingVisible = '');
    if (regions.some(region => !region.isConnected)) queueMicrotask(() => group?.update());
    group?.update();
  });
  at(800, () => { read.slow = true; group?.update(); });
  function finish() {
    if (finished) return;
    finished = true;
    timers.forEach(clearTimeout);
    signal.removeEventListener('abort', finish);
    group?.reads.delete(read);
    for (const region of regions) {
      const others = group && [...group.reads].filter(other => other.regions.includes(region));
      if (!others?.length) region.removeAttribute('aria-busy');
      if (!others?.some(other => other.visible)) delete region.dataset.loadingVisible;
    }
    if (group && !group.reads.size) { group.tabs.disconnect(); group.resize.disconnect(); }
    group?.update();
  }
  signal.addEventListener('abort', finish, {once:true});
  return finish;
}

export function skeletonBlock(lines = 3) {
  return node('div', {className:'a-skeleton-block', 'aria-hidden':'true'},
    Array.from({length:lines}, () => node('i', {className:'a-skeleton'})));
}

export function readRegion(ctx, label, read, apply, { active = () => true, clear = () => {}, view, retry: allowRetry = true, blocking = true, keepFailureOnPoll = false, onRetry } = {}) {
  let lastError = '', dismissError;
  const retry = button('重新读取', () => void load(), { title:`重新读取${label}` });
  const element = node('div', {hidden:true, className:'a-read-error'});
  let controller, generation = 0, ready = false, pending;
  const current = expected => ctx.current() && active() && expected === generation;
  function load({ background = false, signal: callerSignal } = {}) {
    if (pending) {
      if (!keepFailureOnPoll || background || element.hidden) return pending;
      // The retry control is still visible during a silent recovery attempt.
      // Give the user's explicit retry a fresh deadline instead of joining it.
      controller.abort();
    }
    controller = new AbortController();
    const expected = ++generation;
    const signals = [ctx.signal, controller.signal];
    if (callerSignal) signals.push(callerSignal);
    pending = run(expected, background, AbortSignal.any(signals)).finally(() => { if (generation === expected) pending = null; });
    return pending;
  }
  async function run(expected, background, signal) {
    const regions = [typeof view === 'function' ? view() : view].flat().filter(Boolean);
    if (!background && !element.hidden) {
      if (!ready && onRetry) {
        dismissError?.();
        lastError = '';
        onRetry();
      }
      element.hidden = true;
      element.replaceChildren();
    }
    if (!ready && !(background && keepFailureOnPoll)) for (const region of regions) {
      if (region.tableState?.failed) region.setLoading(true);
      region.querySelectorAll('[data-read-failed]').forEach(item => item.setLoading?.(true));
    }
    const finish = beginRead(ctx, blocking ? label : '', regions.length ? regions : element, {signal, background});
    try {
      const value = await read(signal);
      if (!current(expected) || signal.aborted) return;
      apply(value, {background});
      dismissError?.();
      lastError = '';
      if (!element.hidden) element.hidden = true;
      ready = true;
      return value;
    } catch (error) {
      if (!current(expected) || signal.aborted || error.name === 'AbortError' || error.intentionalCancellation) return;
      // Revoked data must not stay interactive while the failure is recorded.
      if ([401, 403, 404].includes(error.status)) { ready = false; clear(); }
      await ctx.recordFailure?.(error, label, 'region_loading');
      if (!current(expected) || signal.aborted) return;
      if (!ready) for (const root of regions) {
        root.setReadError?.();
        root.querySelectorAll('[data-reading-table]').forEach(table => table.setReadError?.());
        root.querySelectorAll('[data-read-placeholder]').forEach(block => block.remove());
      }
      const message = `${label}${ready ? '（保留上次数据）' : ''}：${error.message}`;
      if (!background || message !== lastError) {
        dismissError?.();
        dismissError = ctx.announce(message, 'error');
      }
      lastError = message;
      if (allowRetry && (allowRetry !== 'initial' || !ready) && element.hidden) {
        element.replaceChildren(node('span', {className:'a-retry-scope'}, label), actions(retry));
        element.hidden = false;
      }
    } finally { finish(); }
  }
  return { element, load, get ready() { return ready; }, stop() {
    generation++; controller?.abort(); dismissError?.(); pending = null; element.hidden = true; element.replaceChildren();
  } };
}

export const loadingTable = (columns, label, options = {}) => table(columns, [], { ...options, label, loading: true });

export function dialogContext(ctx, box) {
  const controller = new AbortController();
  const signal = AbortSignal.any([ctx.signal, controller.signal]);
  box.addEventListener('close', () => controller.abort(), { once: true });
  return { ...ctx, signal, entry:null, readHeader:box.querySelector('.a-dialog-head'), current: () => ctx.current() && box.open && !signal.aborted,
    api: (path, options = {}) => ctx.api(path, { ...options, signal: options.signal || signal }) };
}

export function loadingForm(labels, submit = '保存') {
  const form = stack(node('fieldset', { className: 'a-form-fields a-stack', disabled: true },
    labels.map(label => {
      const multiline = {'完整配置':24, '配置正文':20, '当前配置':18}[label] || (/正文|源码|输出|出站配置|字段片段/.test(label) ? 12 : 0);
      const control = field(label, '', '', { disabled:true, multiline });
      return multiline ? node('div', {className:'a-editor'}, control) : control;
    })), actions(submit && button(submit, () => {}, { disabled:true })));
  form.classList.add('a-loading-form');
  return form;
}

function dialogPlaceholder(kind, labels, title, submit, cancel) {
  if (kind === 'split') {
    return node('div', {className:'a-panel-split'}, skeletonBlock(3), loadingTable(labels, title));
  }
  if (kind === 'table') return stack(loadingTable(labels, title), skeletonBlock());
  const placeholder = loadingForm(labels, submit);
  const fields = placeholder.firstElementChild;
  if (kind === 'switches') {
    fields.replaceChildren(node('div', {className:'a-policy-summary'}, node('i', {className:'a-skeleton'})),
      node('div', {className:'a-policy-switches'}, labels.map(label =>
        field(label, '', false, {type:'checkbox', role:'switch', disabled:true}))));
  } else if (kind === 'confirm') {
    fields.replaceChildren(node('dl', {className:'a-confirm-facts'}, labels.map(label =>
      node('div', {}, node('dt', {}, label), node('dd', {}, node('i', {className:'a-skeleton'}))))));
  } else if (kind === 'form' && labels.length > 2) {
    fields.replaceChildren(node('div', {className:'a-form-grid'}, [...fields.children]));
  }
  const footer = placeholder.lastElementChild;
  footer.classList.add('a-dialog-footer');
  footer.prepend(button('取消', cancel, {className:'a-form-cancel'}));
  return placeholder;
}

// The initial shell owns size and focus. The builder replaces only its payload.
export function preparedDialog(ctx, title, labels, build, {
  size = 'md', skeleton = 'form', submit = '保存并部署', closeWhilePending = false, ...presentation
} = {}) {
  const cancel = () => box.querySelector('.a-dialog-head [aria-label=关闭]').click();
  const content = stack(dialogPlaceholder(skeleton, labels, title, submit, cancel));
  const body = stack(content);
  body.classList.add('a-prepared-dialog');
  content.classList.add('a-prepared-content');
  const box = ctx.dialog(title, body, {size, layout:skeleton, wide:size === 'xl', closeWhilePending, ...presentation});
  box.setContent = element => {
    if (!box.open) return;
    const restoreCancel = content.contains(document.activeElement) && document.activeElement.matches('.a-form-cancel');
    box.prepareActions?.(element);
    content.replaceChildren(element);
    if (restoreCancel) (content.querySelector('.a-form-cancel') || box.querySelector('h2')).focus({preventScroll:true});
  };
  const local = dialogContext(ctx, box);
  let filled = false;
  local.dialog = (heading, element, options) => {
    if (!local.current()) return box;
    if (filled) return ctx.dialog(heading, element, options);
    filled = true;
    box.closeWhilePending = false;
    box.applyDialogOptions?.(options);
    if (box.setHeading) box.setHeading(heading);
    else box.querySelector('.a-dialog-head h2').textContent = heading;
    if (element) box.setContent(element);
    return box;
  };
  const read = readRegion(local, title, () => { filled = false; return build(local); }, () => { if (!filled && box.open) box.close(); }, {view:content});
  body.prepend(read.element);
  void read.load();
  return box;
}
