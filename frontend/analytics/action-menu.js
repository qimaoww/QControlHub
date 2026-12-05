import { button, node } from './ui.js';

// Keep the floating panel in its invoker's dialog so nested modals retain native focus handling.
export function anchoredPopover(anchor, panel, { alignEnd = false } = {}) {
  const lifetime = new AbortController();
  const owner = anchor.closest('dialog') || document.body;
  panel.setAttribute('popover', 'auto');
  panel.returnFocus = anchor;
  owner.append(panel);
  function position() {
    if (!anchor.isConnected || !anchor.getClientRects().length) { panel.hidePopover(); return; }
    const rect = anchor.getBoundingClientRect(), margin = 8;
    const bounds = panel.getBoundingClientRect();
    const left = alignEnd ? rect.right - bounds.width : rect.left;
    const above = innerHeight - rect.bottom < bounds.height + margin && rect.top > innerHeight - rect.bottom;
    panel.style.setProperty('--popup-x', Math.max(margin, Math.min(left, innerWidth - bounds.width - margin)) + 'px');
    panel.style.setProperty('--popup-y', Math.max(margin, Math.min(above ? rect.top - bounds.height - 4 : rect.bottom + 4, innerHeight - bounds.height - margin)) + 'px');
  }
  panel.addEventListener('toggle', event => {
    if (event.newState === 'closed') {
      anchor.setAttribute('aria-expanded', 'false');
      lifetime.abort(); panel.remove();
    }
  });
  owner.addEventListener('close', () => panel.hidePopover(), { signal: lifetime.signal });
  window.addEventListener('hashchange', () => panel.hidePopover(), { signal: lifetime.signal });
  window.addEventListener('resize', position, { signal: lifetime.signal });
  document.addEventListener('scroll', event => { if (!panel.contains(event.target)) position(); }, { capture: true, signal: lifetime.signal });
  const observer = new ResizeObserver(position);
  observer.observe(panel); observer.observe(anchor);
  lifetime.signal.addEventListener('abort', () => observer.disconnect(), {once:true});
  anchor.setAttribute('aria-expanded', 'true');
  panel.showPopover({source:anchor});
  position();
  return () => panel.hidePopover();
}

export function actionMenu(title, controls) {
  const items = controls.filter(Boolean);
  return button('更多', event => {
    const anchor = event.currentTarget;
    const menu = node('div', {className:'a-action-menu', role:'menu', 'aria-label':title},
      items.filter(item => !item.classList.contains('danger')), items.filter(item => item.classList.contains('danger')));
    for (const item of items) item.setAttribute('role','menuitem');
    const close = anchoredPopover(anchor, menu, {alignEnd:true});
    const focusable = () => [...menu.querySelectorAll('[role=menuitem]:not(:disabled):not([hidden])')];
    menu.addEventListener('keydown', e => {
      const options = focusable(), at = options.indexOf(document.activeElement);
      if (['Escape','Tab'].includes(e.key)) { close(); anchor.focus(); if (e.key === 'Escape') { e.preventDefault(); e.stopPropagation(); } return; }
      const index = {ArrowDown:at+1, ArrowUp:at-1, Home:0, End:options.length-1}[e.key];
      if (index !== undefined && options.length) {
        e.preventDefault(); options[(index + options.length) % options.length].focus();
      }
    });
    menu.addEventListener('click', e => {
      if (e.target.closest('[role=menuitem]:not(:disabled)')) { close(); if (document.activeElement === document.body) anchor.focus(); }
    });
    focusable()[0]?.focus({preventScroll:true});
  }, {glyph:'more', 'aria-label':title, 'aria-haspopup':'menu', 'aria-expanded':'false', className:'a-row-more', disabled:!items.length});
}
