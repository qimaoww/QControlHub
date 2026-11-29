import { node, icon } from './ui.js';
import { anchoredPopover } from './action-menu.js';

let sequence = 0;

export function bindResourcePickers(signal) {
  let open;
  if (!CSS.supports('appearance', 'base-select')) bindSelectedFlags(signal);
  function target(event) {
    const select = event.target.closest?.('select');
    return select && document.body.dataset.page !== 'node-settings' && !select.matches(':disabled') &&
      !select.multiple && select.querySelector('option .a-probe-name') ? select : null;
  }
  function show(select) {
    if (open?.select === select && open.panel.matches(':popover-open')) return;
    const id = 'a-resource-options-' + ++sequence;
    const search = node('input', {type:'search', placeholder:'搜索节点', 'aria-label':'搜索节点', role:'combobox',
      autocomplete:'off', 'aria-controls':id, 'aria-expanded':'true', 'aria-autocomplete':'list'});
    const list = node('div', {className:'a-picker-options', role:'listbox', id, 'aria-label':select.labels?.[0]?.textContent || '节点'});
    const panel = node('div', {className:'a-resource-picker'}, search, list);
    let visible = [], active = -1;
    function highlight(index) {
      if (active >= 0) list.children[active]?.removeAttribute('data-active');
      active = index;
      const item = list.children[index];
      if (item?.id) {
        item.dataset.active = ''; search.setAttribute('aria-activedescendant', item.id);
        item.scrollIntoView({block:'nearest'});
      } else search.removeAttribute('aria-activedescendant');
    }
    function render() {
      const query = search.value.trim().toLocaleLowerCase();
      visible = [...select.options].filter(o => !o.hidden && (o.textContent+' '+o.value+' '+(o.querySelector('[data-region-code]')?.dataset.regionCode || '')).toLocaleLowerCase().includes(query));
      active = -1;
      list.replaceChildren(...visible.map((option,i) => {
        const name = option.querySelector('.a-probe-name');
        const status = option.dataset.status || name?.dataset.status || "unknown";
        return node('div', {role:'option',id:id+'-'+i,'aria-selected':String(option.selected), 'aria-disabled':String(option.matches(':disabled'))},
          node('span',{className:'a-picker-label'}, [...option.childNodes].map(child => child.cloneNode(true))),
          name && node('span',{className:'a-picker-status','data-status':status,role:'img','aria-label':status==='online'?'在线':status==='offline'?'离线':'状态未知'}),
          option.selected && icon('check'));
      }));
      if (!visible.length) list.append(node('p',{className:'a-empty'},'没有匹配的节点'));
      const selected = visible.findIndex(o=>o.selected && !o.matches(':disabled'));
      highlight(selected >= 0 ? selected : visible.findIndex(o=>!o.matches(':disabled')));
    }
    render();
    panel.style.setProperty('--picker-width', Math.max(240,select.getBoundingClientRect().width)+'px');
    const close = anchoredPopover(select,panel);
    open = {select,panel};
    function choose(index) {
      const option = visible[index];
      if (!option || !select.contains(option) || option.matches(':disabled') || select.matches(':disabled')) return;
      close(); select.focus({preventScroll:true});
      if (select.value === option.value) return;
      select.value = option.value;
      select.dispatchEvent(new Event('input',{bubbles:true}));
      select.dispatchEvent(new Event('change',{bubbles:true}));
    }
    function navigate(step) {
      if (!visible.length) return;
      for (let n=1;n<=visible.length;n++) {
        const next=(active+n*step+visible.length*2)%visible.length;
        if (!visible[next].matches(':disabled')) { highlight(next); break; }
      }
    }
    list.addEventListener('click', e => {
      const item = e.target.closest('[role=option]');
      if (item) choose([...list.children].indexOf(item));
    });
    search.addEventListener('input', render);
    search.addEventListener('keydown', e => {
      if (e.isComposing) return;
      if (e.key === 'Tab') { close(); select.focus(); return; }
      if (!['Escape','ArrowDown','ArrowUp','Enter'].includes(e.key)) return;
      e.preventDefault(); e.stopPropagation();
      if (e.key === 'Escape') { close(); select.focus(); }
      else if (e.key === 'Enter') choose(active);
      else navigate(e.key === 'ArrowDown' ? 1 : -1);
    });
    const observer = new MutationObserver(render);
    observer.observe(select,{subtree:true, childList:true,characterData:true,attributes:true,attributeFilter:['disabled','selected','data-region-code','data-status']});
    panel.addEventListener('toggle', e=>{
      if (e.newState === 'closed') { observer.disconnect(); if (open?.panel === panel) open = null; }
    });
    search.focus({preventScroll:true});
  }
  document.addEventListener('pointerdown', event => { if (event.button===0 && target(event)) event.preventDefault(); }, {capture:true,signal});
  document.addEventListener('mousedown', event => { if (event.button===0 && target(event)) event.preventDefault(); }, {capture:true,signal});
  document.addEventListener('click', event => {
    const select = target(event);
    if (select) { event.preventDefault(); show(select); }
  }, {capture:true,signal});
  document.addEventListener('keydown', event => {
    const select = target(event);
    if (select && ['Enter',' ','ArrowDown','ArrowUp'].includes(event.key)) { event.preventDefault(); show(select); }
  }, {capture:true,signal});
  signal.addEventListener('abort',()=>open?.panel.hidePopover(),{once:true});
}

// Older native selects paint option text only. Put the selected flag over the
// same grid cell as the control, including when a saved filter is restored.
function bindSelectedFlags(signal) {
  function update() {
    if (document.body.dataset.page === 'node-settings') return;
    for (const select of document.querySelectorAll('.a-field select:not([hidden])')) {
      const flag = select.selectedOptions[0]?.querySelector('.a-probe-flag');
      const previous = select.parentElement.querySelector(':scope > .a-selected-flag');
      if (!flag) { previous?.remove(); continue; }
      const key = [flag.dataset.regionCode,flag.title,flag.textContent,flag.querySelector('img')?.src].join('|');
      if (previous?.dataset.flag === key) continue;
      const mirror = node('span', {className:'a-selected-flag','data-flag':key,'aria-hidden':'true'}, flag.cloneNode(true));
      if (previous) previous.replaceWith(mirror);
      else select.after(mirror);
    }
  }
  const observer = new MutationObserver(update);
  observer.observe(document.body,{subtree:true,childList:true,characterData:true});
  document.addEventListener('change',update,{signal});
  document.addEventListener('reset',()=>queueMicrotask(update),{signal});
  signal.addEventListener('abort',()=>observer.disconnect(),{once:true});
  update();
}
