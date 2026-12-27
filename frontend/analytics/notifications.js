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
    function layout(event) {
      if (signal.aborted || (event?.type === 'focusin' && region.contains(event.target))) return;
      const inset = parseFloat(getComputedStyle(region).getPropertyValue('--toast-inset'));
      const bounds = region.getBoundingClientRect();
      const focus = dialog.querySelector('input:focus, textarea:focus, select:focus, [contenteditable]:focus');
      const overlaps = rect => rect.right > bounds.left && rect.left < bounds.right && rect.height && rect.bottom > 0 && rect.top < innerHeight;
      const bars = footers.map(el => el.getBoundingClientRect()).filter(overlaps);
      let bottom = Math.min(innerHeight, ...bars.map(rect => rect.top));
      const action = dialog.querySelector('form button:focus') || retry;
      const obstacles = [head, focus, action].filter(Boolean).map(el => el.getBoundingClientRect())
        .filter(overlaps).sort((a, b) => b.top - a.top);
      // Prefer the gap above the footer. On short sheets a focused field may
      // leave more room above the header than inside the sheet itself.
      let best = {bottom, height: 0};
      for (const rect of [...obstacles, {top:0, bottom:0}]) {
        const height = bottom - rect.bottom - 2 * inset;
        if (height > best.height) best = {bottom, height};
        if (height >= region.scrollHeight) break;
        bottom = Math.min(bottom, rect.top);
      }
      region.dataset.bottom = innerHeight - best.bottom + inset + 'px';
      if (region.scrollHeight > best.height) region.dataset.maxHeight = best.height + 'px';
      else delete region.dataset.maxHeight;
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
    const entry=entries.get(card);if(!entry)return;
    scope.clearTimer(entry.timer);entries.delete(card);if(animate)scope.motion?.notificationExit(card);card.remove();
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
    const entry={timer:null};entries.set(card,entry);region.append(card);position();
    const arm=()=>{
      scope.clearTimer(entry.timer);
      if(!card.matches(':hover')&&!card.contains(document.activeElement))entry.timer=scope.timer(()=>dismiss(card,true),tone==='error'?9000:5000);
    };
    const pause=()=>scope.clearTimer(entry.timer);
    card.addEventListener('pointerenter',pause);card.addEventListener('pointerleave',arm);
    card.addEventListener('focusin',pause);card.addEventListener('focusout',()=>queueMicrotask(()=>{if(entries.has(card)&&scope.current())arm();}));
    arm();
    return card;
  }
  scope.own(()=>{clear();region.remove();});
  return {show,clear,position,dismiss};
}
