import { createPoller } from "../modules/poller.js";

// Stable, keyed updates retain controls, native selection and scroll containers.
// Handlers are rebound to the latest resource without replacing live elements.
const events = new WeakMap();
export function listen(element, type, handler) {
  let bindings = events.get(element);
  if (!bindings) { bindings = new Map(); events.set(element, bindings); }
  if (bindings.has(type)) { bindings.get(type).handler = handler; return; }
  const binding = { handler };
  bindings.set(type, binding);
  element.addEventListener(type, event => binding.handler(event));
}
const key = element => element?.nodeType === 1 ? element.getAttribute('data-refresh-key') || (element.tagName === 'IMG' ? element.getAttribute('src') : '') || element.getAttribute('data-agent-id') || element.id || '' : '';
function syncSelectOptions(current, fresh) {
  const selection = current.value, fallback = fresh.value;
  const existing = new Map(Array.from(current.options, option => [option.value, option]));
  Array.from(fresh.options).forEach((incoming, index) => {
    const option = existing.get(incoming.value) || incoming;
    existing.delete(incoming.value);
    if (option.textContent !== incoming.textContent) option.textContent = incoming.textContent;
    if (current.options[index] !== option) current.insertBefore(option, current.options[index] || null);
  });
  for (const obsolete of existing.values()) obsolete.remove();
  const next = Array.from(current.options).some(option => option.value === selection) ? selection : fallback;
  if (current.value !== next) current.value = next;
}
export function patch(current, fresh) {
  if (current.nodeType !== fresh.nodeType || current.nodeName !== fresh.nodeName) { current.replaceWith(fresh); return fresh; }
  if (current.nodeType === 3) { if (current.data !== fresh.data) current.data = fresh.data; return current; }
  if (current.nodeType !== 1) return current;
  if (current.reconcileTable?.(fresh)) return current;
  // Incompatible tables carry closures bound to their own body and controls.
  if (current.tableState || fresh.tableState) { current.replaceWith(fresh); return fresh; }
  const bindings = events.get(fresh);
  bindings?.forEach((binding, type) => listen(current, type, binding.handler));
  // Edits, focus and disclosure state belong to the reader.
  const control = current.matches('input,textarea,select');
  for (const attr of [...current.attributes]) {
    if (control && ['value', 'checked', 'selected'].includes(attr.name) || current.tagName === 'DETAILS' && attr.name === 'open') continue;
    if (!fresh.hasAttribute(attr.name)) current.removeAttribute(attr.name);
  }
  for (const attr of fresh.attributes) {
    if (control && ['value', 'checked', 'selected'].includes(attr.name) || current.tagName === 'DETAILS' && attr.name === 'open') continue;
    if (attr.name === 'aria-expanded' && current.matches('[aria-haspopup=menu][aria-expanded=true]')) continue;
    if (current.getAttribute(attr.name) !== attr.value) current.setAttribute(attr.name, attr.value);
  }
  if (current.matches("select[data-refresh-options]")) syncSelectOptions(current, fresh);
  if (control) return current;
  const previous = [...current.childNodes], used = new Set();
  const keyed = new Map(previous.filter(child => key(child)).map(child => [key(child), child]));
  const children = [...fresh.childNodes].map((child, index) => {
    let match = key(child) ? keyed.get(key(child)) : previous[index];
    if (used.has(match) || key(match) !== key(child) || match?.nodeName !== child.nodeName) match = null;
    if (!match) return child;
    used.add(match); return patch(match, child);
  });
  const retained = new Set(children);
  previous.forEach(child => { if (!retained.has(child)) child.remove(); });
  children.forEach((child, index) => {
    if (current.childNodes[index] !== child) {
      if (current.moveBefore && child.parentNode === current && current.isConnected) current.moveBefore(child, current.childNodes[index] || null);
      else current.insertBefore(child, current.childNodes[index] || null);
    }
  });
  return current;
}

export function poll(ctx, run, delay = 2000) {
  return startPagePoller(ctx, run, delay).trigger;
}

// Callers that receive fresh data outside a tick can re-arm the same timer.
export function startPagePoller(ctx, run, delay) {
  const poller = createPoller({
    isActive: () => ctx.current(),
    coalesce: false,
    delay: () => typeof delay === 'function' ? delay() : delay,
    async run() {
      try { if (!document.hidden) await run(); }
      catch (error) { if (ctx.current() && error.name !== 'AbortError') ctx.onRefreshError?.(error); }
    },
  });
  document.addEventListener('visibilitychange', poller.trigger, { signal: ctx.signal });
  ctx.signal.addEventListener('abort', poller.stop, { once: true });
  poller.start();
  return poller;
}
