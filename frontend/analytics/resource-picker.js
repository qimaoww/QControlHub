import { positionElement } from './motion.js';
import { node, icon, field, statusBadge } from './ui.js';
import { anchoredPopover } from './action-menu.js';

let sequence = 0;

export function selectMenuOpen(select) {
  return select.matches(':open') || Boolean(select.nextElementSibling?.matches('.a-resource-trigger[aria-expanded=true]'));
}

// Delay cosmetic changes while the user is choosing, but never keep revoked
// options. The empty value is the page's permanent unfiltered choice.
export function keepOpenOptions(select, choices, key = ([id]) => id) {
  if (!selectMenuOpen(select)) return false;
  const allowed = new Set(choices.map(key));
  return Array.from(select.options).every(option => !option.value || allowed.has(option.value));
}

function resourceName(option) {
  if (option?.closest('select')?.dataset.resourceKind) return '';
  return option?.querySelector('.a-probe-name strong')?.textContent.trim() || '';
}
function duplicateNames(select) {
  const seen = new Set(), duplicates = new Set();
  for (const option of select.options) {
    const name = resourceName(option);
    if (option.hidden || !name || !option.value) continue;
    if (seen.has(name)) duplicates.add(name);
    seen.add(name);
  }
  return duplicates;
}
function optionLabel(option, qualified) {
  if (!option) return ['—'];
  const parts = [...option.childNodes].map(child => child.cloneNode(true));
  if (qualified) parts.push(node('small',{className:'a-resource-id'}, ' · ' + option.value));
  return parts;
}

// Keep the successful form control for FormData, validation, preferences and async option loads.
export function resourceField(label, name, value, {searchLabel = '搜索节点', ...attrs}) {
  const wrapper = field(label, name, value, attrs);
  const select = wrapper.querySelector('select');
  select.dataset.searchLabel = searchLabel;
  select.hidden = true;
  select.tabIndex = -1;
  const current = node('span', {className:'a-resource-current'});
  const trigger = node('button', {type:'button', id:select.id+'-picker', className:'a-resource-trigger',
    'aria-haspopup':'listbox', 'aria-expanded':'false'}, current, icon('chevron'));
  const caption = wrapper.querySelector('label');
  caption.htmlFor = trigger.id;
  caption.id = trigger.id+'-label';
  current.id = trigger.id+'-value';
  trigger.setAttribute('aria-labelledby',caption.id+' '+current.id);
  select.after(trigger);
  let rendered;
  function sync() {
    trigger.disabled = select.disabled;
    for (const attribute of ['aria-invalid','aria-errormessage','aria-describedby']) {
      if (select.hasAttribute(attribute)) trigger.setAttribute(attribute,select.getAttribute(attribute));
      else trigger.removeAttribute(attribute);
    }
    const option = select.selectedOptions[0];
    const qualified = Boolean(resourceName(option)) && duplicateNames(select).has(resourceName(option));
    const signature = JSON.stringify([option?.innerHTML,qualified && option.value]);
    if (signature !== rendered) {
      current.replaceChildren(...optionLabel(option,qualified));
      rendered = signature;
    }
  }
  // Application callers also restore select.value without emitting a change event.
  for (const key of ['value','selectedIndex']) {
    const descriptor = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype,key);
    Object.defineProperty(select,key,{configurable:true,get:descriptor.get,set(next){ descriptor.set.call(this,next); sync(); }});
  }
  new MutationObserver(sync).observe(select,{subtree:true,childList:true,characterData:true,attributes:true});
  select.addEventListener('change',sync);
  select.addEventListener('resource-reset',sync);
  select.addEventListener('invalid',()=>trigger.focus());
  sync();
  return wrapper;
}

export function bindResourcePickers(signal) {
  let open;
  // Cloning an option for a picker does not copy the original flag's error listener.
  document.addEventListener('error',event => {
    if (document.body.dataset.page === 'node-settings') return;
    const flag = event.target.parentElement;
    if (event.target.tagName === 'IMG' && flag?.matches('.a-probe-flag[data-region-code]')) flag.replaceChildren(flag.dataset.regionCode);
  }, {capture:true,signal});
  document.addEventListener('reset',event => queueMicrotask(() => {
    for (const select of event.target.querySelectorAll('.a-field select[hidden]')) select.dispatchEvent(new Event('resource-reset'));
  }),{signal});
  if (!CSS.supports('appearance', 'base-select')) bindSelectedFlags(signal);
  function target(event) {
    const explicit = event.target.closest?.('.a-resource-trigger');
    if (explicit && !explicit.matches(':disabled')) return explicit.previousElementSibling;
    const select = event.target.closest?.('select');
    return select && document.body.dataset.page !== 'node-settings' && !select.matches(':disabled') &&
      !select.multiple && select.querySelector('option .a-probe-name') ? select : null;
  }
  function show(select) {
    if (open?.select === select && open.panel.matches(':popover-open')) return;
    const anchor = select.hidden ? select.nextElementSibling : select;
    const searchLabel = select.dataset.searchLabel || '搜索节点';
    const id = 'a-resource-options-' + ++sequence;
    const search = node('input', {type:'search', placeholder:searchLabel, 'aria-label':searchLabel, role:'combobox',
      autocomplete:'off', 'aria-controls':id, 'aria-expanded':'true', 'aria-autocomplete':'list'});
    const list = node('div', {className:'a-picker-options', role:'listbox', id, 'aria-label':select.closest('.a-field')?.querySelector('label')?.textContent || '节点'});
    const panel = node('div', {className:'a-resource-picker', 'data-resource-kind':select.dataset.resourceKind}, search, list);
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
      const isNodePicker = !select.dataset.resourceKind && Boolean(select.querySelector('option .a-probe-name'));
      panel.classList.toggle('a-node-picker', isNodePicker);
      visible = [...select.options].filter(o => !o.hidden && (o.textContent+' '+o.value+' '+(o.querySelector('.a-probe-flag')?.dataset.regionCode || o.querySelector('[data-region-code]')?.dataset.regionCode || '')).toLocaleLowerCase().includes(query));
      const duplicates = select.hidden ? duplicateNames(select) : new Set();
      active = -1;
      list.replaceChildren(...visible.map((option,i) => {
        const name = isNodePicker ? option.querySelector('.a-probe-name') : null;
        const status = option.dataset.status || name?.dataset.status || "unknown";
        const badge = name && (status === 'online' ? statusBadge('在线', 'ok') :
          status === 'offline' ? statusBadge('离线', 'bad') : statusBadge('未知'));
        if (badge) {
          badge.classList.add('a-picker-status');
          badge.dataset.status = status;
        }
        return node('div', {role:'option',id:id+'-'+i,'aria-selected':String(option.selected), 'aria-disabled':String(option.matches(':disabled'))},
          node('span',{className:'a-picker-label'}, optionLabel(option,duplicates.has(resourceName(option)))),
          badge,
          option.selected && icon('check'));
      }));
      if (!visible.length) list.append(node('p',{className:'a-empty'},'没有匹配项'));
      const selected = visible.findIndex(o=>o.selected && !o.matches(':disabled'));
      highlight(selected >= 0 ? selected : visible.findIndex(o=>!o.matches(':disabled')));
    }
    render();
    const width = anchor.getBoundingClientRect().width;
    if (panel.classList.contains('a-node-picker')) positionElement(panel, {minWidth:Math.min(Math.max(width, 320), innerWidth - 24)});
    else positionElement(panel, {width:select.dataset.resourceKind === 'address' ? width : Math.max(240, width)});
    const close = anchoredPopover(anchor,panel);
    open = {select,panel};
    function choose(index) {
      const option = visible[index];
      if (!option || !select.contains(option) || option.matches(':disabled') || select.matches(':disabled')) return;
      close(); anchor.focus({preventScroll:true});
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
      if (e.key === 'Tab') { close(); anchor.focus(); return; }
      if (!['Escape','ArrowDown','ArrowUp','Enter'].includes(e.key)) return;
      e.preventDefault(); e.stopPropagation();
      if (e.key === 'Escape') { close(); anchor.focus(); }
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
