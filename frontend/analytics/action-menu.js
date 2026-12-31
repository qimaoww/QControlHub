import { positionElement } from './motion.js';
import { button, node } from './ui.js';

// Keep the floating panel in its invoker's dialog so nested modals retain native focus handling.
export function anchoredPopover(anchor, panel, { alignEnd = false, fitAround = null, bottomBoundary = null } = {}) {
  const lifetime = new AbortController();
  const owner = anchor.closest('dialog') || document.body;
  if (!anchor.isConnected || !owner.isConnected) return () => {};
  panel.setAttribute('popover', 'auto');
  panel.returnFocus = anchor;
  const attached = panel.isConnected;
  if (!attached) owner.append(panel);
  function cleanup() {
    anchor.setAttribute('aria-expanded', 'false');
    lifetime.abort();
    if (!attached) panel.remove();
  }
  function close() {
    if (panel.isConnected && panel.matches(':popover-open')) {
      try { panel.hidePopover(); return; } catch { /* Detached or closing. */ }
    }
    cleanup();
  }
  function position() {
    if (!anchor.isConnected || !anchor.getClientRects().length || !panel.isConnected) { close(); return; }
    const rect = (fitAround || anchor).getBoundingClientRect(), margin = 8;
    const bottom = Math.min(innerHeight, bottomBoundary?.getBoundingClientRect().top ?? innerHeight);
    if (fitAround) {
      const room = Math.max(rect.top, bottom - rect.bottom) - margin - 4;
      positionElement(panel, { maxHeight: Math.max(0, room) });
    }
    const bounds = panel.getBoundingClientRect();
    const left = alignEnd ? rect.right - bounds.width : rect.left;
    const above = bottom - rect.bottom < bounds.height + margin && rect.top > bottom - rect.bottom;
    const top = above ? rect.top - bounds.height - 4 : rect.bottom + 4;
    positionElement(panel, {
      left: Math.max(margin, Math.min(left, innerWidth - bounds.width - margin)),
      top: Math.max(margin, Math.min(top, bottom - bounds.height - margin)),
    });
  }
  panel.addEventListener(attached ? 'beforetoggle' : 'toggle', event => {
    if (event.newState === 'closed') cleanup();
  }, { signal: lifetime.signal });
  owner.addEventListener('close', close, { signal: lifetime.signal });
  window.addEventListener('hashchange', close, { signal: lifetime.signal });
  window.addEventListener('resize', position, { signal: lifetime.signal });
  document.addEventListener('scroll', event => { if (!panel.contains(event.target)) position(); }, { capture: true, signal: lifetime.signal });
  const observer = new ResizeObserver(position);
  observer.observe(panel); observer.observe(anchor);
  if (fitAround) observer.observe(fitAround);
  lifetime.signal.addEventListener('abort', () => observer.disconnect(), {once:true});
  anchor.setAttribute('aria-expanded', 'true');
  try { panel.showPopover({source:anchor}); }
  catch { cleanup(); return () => {}; }
  position();
  return close;
}

export function actionMenu(title, controls) {
  const items = controls.filter(Boolean);
  return button('更多', event => {
    const anchor = event.currentTarget;
    const menu = node('div', {className:'a-action-menu', role:'menu', 'aria-label':title},
      items.filter(item => !item.classList.contains('danger')), items.filter(item => item.classList.contains('danger')));
    for (const item of items) item.setAttribute('role','menuitem');
    openMenu(anchor, menu);
  }, {glyph:'more', 'aria-label':title, 'aria-haspopup':'menu', 'aria-expanded':'false', className:'a-row-more', disabled:!items.length});
}

function openMenu(anchor, menu) {
  const lifetime = new AbortController();
  const {signal} = lifetime;
  menu.addEventListener('beforetoggle', event => {
    if (event.newState === 'closed') lifetime.abort();
  }, {signal});
  const close = anchoredPopover(anchor, menu, {alignEnd:!anchor.classList.contains('a-footer-more')});
  const focusable = () => [...menu.querySelectorAll('[role=menuitem]:not(:disabled):not([hidden])')];
  menu.addEventListener('keydown', e => {
    const options = focusable(), at = options.indexOf(document.activeElement);
    if (['Escape','Tab'].includes(e.key)) { close(); anchor.focus(); if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); } return; }
    const index = {ArrowDown:at+1, ArrowUp:at-1, Home:0, End:options.length-1}[e.key];
    if (index !== undefined && options.length) {
      e.preventDefault(); options[(index + options.length) % options.length].focus();
    }
  }, {signal});
  menu.addEventListener('click', e => {
    if (e.target.closest('[role=menuitem]:not(:disabled)')) { close(); if (document.activeElement === document.body) anchor.focus(); }
  }, {signal});
  focusable()[0]?.focus({preventScroll:true});
}

// Move the actual controls, not copies. Keep them in the form while the
// popover is closed so input state and in-flight mutations survive rotation.
export function compactFooter(form, tools, extra = []) {
  const footer = form.querySelector(':scope > .a-actions');
  const compact = matchMedia('(max-width:767px), (max-height:500px) and (orientation:landscape)');
  const items = [...tools.querySelectorAll('button')];
  const panel = node('div', {className:'a-action-menu', role:'menu', 'aria-label':'更多操作', popover:'auto'});
  const more = button('更多', event => {
    if (panel.matches(':popover-open')) panel.hidePopover();
    else openMenu(event.currentTarget, panel);
  }, {
    glyph:'more', className:'a-footer-more', 'aria-haspopup':'menu', 'aria-expanded':'false',
  });
  const update = () => { more.hidden = [...items, ...extra].every(item => item.hidden); };
  const observer = new MutationObserver(update);
  const layout = () => {
    if (compact.matches) {
      tools.replaceWith(more, panel);
      panel.append(...items.slice(0, 1), ...extra, ...items.slice(1));
      for (const item of panel.children) item.setAttribute('role', 'menuitem');
      update();
    } else if (more.parentNode) {
      if (panel.matches(':popover-open')) panel.hidePopover();
      for (const item of panel.children) item.removeAttribute('role');
      tools.prepend(...items);
      more.replaceWith(tools, ...extra);
      panel.remove();
    }
  };
  footer.prepend(tools, ...extra);
  layout();
  return box => {
    compact.addEventListener('change', layout);
    for (const item of items) observer.observe(item, {attributes:true, attributeFilter:['hidden']});
    box.addEventListener('close', () => {
      compact.removeEventListener('change', layout);
      observer.disconnect();
    }, {once:true});
  };
}
