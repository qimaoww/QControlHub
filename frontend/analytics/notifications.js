import { node, button } from './ui.js';

// A manual popover enters the browser top layer. Hosting it in the newest
// modal keeps its dismiss button usable while the rest of the page is inert.
export function createNotifications(scope) {
  const region=node('div',{className:'a-toast-region',popover:'manual',role:'region','aria-label':'通知'});
  const entries=new Map();
  let stopTracking;
  function placeInDialog(dialog) {
    const controller = new AbortController();
    const {signal} = controller;
    const head = dialog.querySelector('.a-dialog-head');
    // A pending row action loses focus when disabled; keep its retry target
    // clear even after mutate() releases aria-busy.
    const retry = dialog.querySelector('button[aria-busy=true]');
    const footers = [...dialog.querySelectorAll('.a-dialog-footer, .ns-footer, .a-dialog-body > .a-actions:last-child, form > .a-actions:last-child')];
    const typedPosition = CSS.supports('bottom', 'attr(data-bottom type(<length>))');
    function visibleRect(el) {
      const {left, right, top, bottom} = el.getBoundingClientRect();
      const rect = {left, right, top: Math.max(0, top), bottom: Math.min(innerHeight, bottom)};
      // A scrolled editor can extend behind both the header and the footer.
      // Only the part inside each scrollport is an obstacle.
      for (let parent = el.parentElement; parent && parent !== dialog; parent = parent.parentElement) {
        if (getComputedStyle(parent).overflowY === 'visible') continue;
        const start = parent.getBoundingClientRect().top + parent.clientTop;
        rect.top = Math.max(rect.top, start);
        rect.bottom = Math.min(rect.bottom, start + parent.clientHeight);
      }
      return rect;
    }
    function layout(event) {
      if (signal.aborted || (event?.type === 'focusin' && region.contains(event.target))) return;
      const inset = parseFloat(getComputedStyle(region).getPropertyValue('--toast-inset'));
      const bounds = region.getBoundingClientRect();
      const active = dialog.contains(document.activeElement) ? document.activeElement : null;
      const focus = active?.matches('input, textarea, select, [contenteditable]') ? active : null;
      const action = active?.matches('form button') ? active : retry;
      const obstacles = [head, focus, action, ...footers].filter(Boolean).map(visibleRect)
        .filter(rect => rect.right > bounds.left && rect.left < bounds.right && rect.bottom > rect.top)
        .sort((a, b) => a.top - b.top);
      // Merge overlapping intervals while sweeping from the top. Do not let
      // a partially obscured field create a fictitious gap under the header.
      const gaps = [];
      let start = 0;
      for (const rect of [...obstacles, {top: innerHeight, bottom: innerHeight}]) {
        if (rect.top > start) gaps.push({top: start, bottom: rect.top, height: rect.top - start});
        start = Math.max(start, rect.bottom);
      }
      gaps.sort((a, b) => b.height - a.height || b.bottom - a.bottom);
      const best = gaps[0];
      if (!best) return;
      const offset = Math.min(inset, Math.max(0, (best.height - region.scrollHeight) / 2));
      if (typedPosition) {
        region.dataset.bottom = innerHeight - best.bottom + offset + 'px';
        if (region.scrollHeight > best.height) region.dataset.maxHeight = best.height + 'px';
        else delete region.dataset.maxHeight;
        return;
      }
      // Without typed attr(), use stylesheet positions and check their actual
      // bounds (including safe areas) rather than assuming a footer height.
      const slots = best.top === 0 ? ['top', 'above-footer', 'below-header', 'bottom']
        : ['above-footer', 'below-header', 'top', 'bottom'];
      for (const slot of slots) {
        region.dataset.toastSlot = slot;
        const rect = region.getBoundingClientRect();
        if (gaps.some(gap => rect.top >= gap.top && rect.bottom <= gap.bottom)) return;
      }
      region.dataset.toastSlot = best.top === 0 ? 'top' : 'above-footer';
    }
    const observer = new ResizeObserver(layout);
    for (const el of [dialog, ...footers, ...region.children]) observer.observe(el);
    for (const type of ['focusin', 'scroll', 'transitionend'])
      dialog.addEventListener(type, layout, {capture:true, signal});
    dialog.addEventListener('focusout', event => {
      if (!region.contains(event.relatedTarget)) queueMicrotask(layout);
    }, {signal});
    window.addEventListener('resize', layout, {signal});
    layout();
    // A transform on the opening sheet changes its bounds without a resize.
    for (const animation of dialog.getAnimations()) {
      animation.finished.then(layout, () => {});
    }
    return () => {
      controller.abort();
      observer.disconnect();
      delete region.dataset.toastSlot;
      delete region.dataset.bottom;
      delete region.dataset.maxHeight;
    };
  }
  function position() {
    stopTracking?.(); stopTracking = null;
    const target=[...document.querySelectorAll('dialog.a-dialog[open]')].at(-1)||document.body;
    try { if(region.matches(':popover-open'))region.hidePopover(); } catch { /* Native fallback. */ }
    if(region.parentElement!==target)target.append(region);
    if(entries.size)try { region.showPopover(); } catch { /* Fixed placement remains available. */ }
    if (entries.size && target !== document.body) stopTracking = placeInDialog(target);
  }
  function dismiss(card, animate = false) {
    const entry = entries.get(card);
    if (!entry) return;
    clearTimeout(entry.timer);
    entries.delete(card);
    if (animate) scope.motion?.notificationExit(card);
    card.remove();
    if (!entries.size) {
      stopTracking?.(); stopTracking = null;
      try { region.hidePopover(); } catch { /* Native fallback. */ }
    }
  }
  function clear() { for(const card of [...entries.keys()])dismiss(card); }
  function show(message,tone='ok',onDetails) {
    if(!scope.current()||!message)return;
    if(tone==='ok')for(const card of [...entries.keys()])if(card.dataset.tone==='ok')dismiss(card);
    const previous=[...entries.keys()].find(card=>card.dataset.message===String(message)&&card.dataset.tone===tone);
    if(previous)dismiss(previous);
    while(entries.size>=2)dismiss(entries.keys().next().value);
    const card=node('div',{className:`a-notice a-toast ${tone}`,role:tone==='error'?'alert':'status','data-tone':tone,'data-message':String(message),'aria-atomic':'true'},
      node('span',{className:'a-toast-message'},message));
    if(onDetails)card.querySelector('.a-toast-message').append(node('br'),button('查看详情',onDetails));
    card.append(button('',()=>dismiss(card,true),{glyph:'close',title:'关闭通知','aria-label':'关闭通知',className:'a-icon-button a-toast-close'}));
    card.addEventListener('keydown',event => {
      if (event.key !== 'Escape') return;
      event.preventDefault(); event.stopPropagation();
      const owner = region.closest('dialog');
      dismiss(card,true);
      owner?.querySelector('.a-dialog-head [aria-label="关闭"]')?.focus({preventScroll:true});
    });
    const entry = {timer: null};
    entries.set(card, entry);
    region.append(card);
    position();
    // Theme timers are cancelled when motion stops or the tab is hidden.
    // The notification owns its timeout until dismissal or scope disposal.
    const pause = () => clearTimeout(entry.timer);
    const arm = () => {
      if (!entries.has(card)) return;
      pause();
      if (card.matches(':hover') || card.contains(document.activeElement)) return;
      entry.timer = setTimeout(() => dismiss(card, true), tone === 'error' ? 9000 : 5000);
    };
    card.addEventListener('pointerenter', pause);
    card.addEventListener('pointerleave', arm);
    card.addEventListener('focusin', pause);
    card.addEventListener('focusout', () => queueMicrotask(arm));
    arm();
    return card;
  }
  scope.own(()=>{clear();region.remove();});
  return {show,clear,position,dismiss};
}
