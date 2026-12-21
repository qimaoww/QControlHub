import { bindPreferenceFields } from "./preferences.js";
import { geoRegionDetails, regionFlagCode } from '../modules/region-model.js';
import { node, button, actions, field, muted, list, pathID } from './ui.js';

// Avoid requesting a failed public flag asset on every telemetry refresh.
const flagRetryAfter = new Map();

export function regionFlag(region, lazy = false) {
  const flag = node('span', { className: 'a-probe-flag', role: 'img', 'aria-label': region?.name || '国家／地区未知', title: region ? `${region.name} (${region.code})` : '国家／地区未知' });
  if (!region) { flag.textContent = '—'; return flag; }
  flag.dataset.regionCode = region.code;
  if (!retryRegionFlag(flag, lazy)) flag.textContent = region.code;
  return flag;
}

// Restore only the missing image. Shared assets (including CN/TW) use the
// same retry window, even when several rows fail in the same refresh.
export function retryRegionFlag(flag, lazy = false) {
  const code = regionFlagCode(flag.dataset.regionCode).toLowerCase();
  const retryAt = flagRetryAfter.get(code) || 0;
  if (Date.now() < retryAt) return false;
  const image = node('img', { src: `/api/v1/region-flags/${code}`, alt: '', decoding: 'async', loading: lazy ? 'lazy' : 'eager', draggable: 'false' });
  image.addEventListener('error', () => {
    // A delayed error from an older group must not extend or reopen its window.
    if ((flagRetryAfter.get(code) || 0) === retryAt) flagRetryAfter.set(code, Date.now() + 60_000);
    const parent = image.parentNode;
    if (parent) parent.replaceChildren(parent.dataset.regionCode);
  }, { once: true });
  flag.replaceChildren(image);
  return true;
}

// Every row for a legacy agent shares one in-flight lookup. Its identity
// changes on address changes and retries, including when the old read failed.
let regionReadID = 0;
function readLegacyRegion(ctx, agent) {
  const cache = ctx.state.data.agentRegions ||= new Map();
  const key = JSON.stringify([agent.id, agent.metrics?.public_ipv4, agent.metrics?.public_ipv6, agent.metrics?.observed_public_ip, agent.metrics?.network_interfaces]);
  let entry = cache.get(key);
  if (entry?.retryAt && Date.now() >= entry.retryAt) entry = null;
  if (!entry) {
    entry = { id: ++regionReadID, key };
    entry.request = ctx.api(`/agents/${pathID(agent.id)}/region`).then(value => {
      entry.region = geoRegionDetails(value?.country_code); entry.ready = true;
      return entry.region;
    }).catch(error => {
      if (error.intentionalCancellation || !ctx.current()) { if (cache.get(key) === entry) cache.delete(key); }
      else { entry.error = error; entry.ready = true; entry.retryAt = Date.now() + 60_000; }
      return null;
    });
    cache.set(key, entry);
  }
  return entry;
}

export function regionReadRevision(ctx, agent) {
  if (!agent || Object.hasOwn(agent, 'region_code') || !ctx.can('agents.read') || geoRegionDetails(agent.labels?.region_code)) return 0;
  return readLegacyRegion(ctx, agent).id;
}

export function nodeRegionFlag(ctx, agent, lazy = false) {
  const inline = geoRegionDetails(agent?.labels?.region_code) || geoRegionDetails(agent?.region_code);
  if (!agent || inline || Object.hasOwn(agent, 'region_code') || !ctx.can('agents.read')) return regionFlag(inline, lazy);
  const entry = readLegacyRegion(ctx, agent);
  const flag = regionFlag(entry.region, lazy);
  const showReadError = () => {
    if (!entry.error) return;
    flag.setAttribute('aria-label', '国家／地区读取失败');
    flag.title = `国家／地区读取失败：${entry.error.message}`;
  };
  showReadError();
  // Keyed table patches must mount the flag that owns the pending callback,
  // not merge it into an ID-only placeholder and discard the callback.
  if (!entry.ready) flag.dataset.refreshKey = `region-${entry.id}`;
  if (!entry.ready) void entry.request.then(region => {
    if (ctx.current() && flag.isConnected && ctx.state.data.agentRegions?.get(entry.key) === entry && !geoRegionDetails(agent.labels?.region_code) && !Object.hasOwn(agent, 'region_code')) {
      delete flag.dataset.refreshKey;
      const fresh = regionFlag(region, lazy);
      flag.replaceChildren(...fresh.childNodes);
      flag.setAttribute('aria-label', fresh.getAttribute('aria-label'));
      flag.title = fresh.title;
      if (region) flag.dataset.regionCode = region.code;
      showReadError();
    }
  });
  return flag;
}

export function nodeName(ctx, agent, peers = []) {
  const duplicate = peers instanceof Set ? peers.has(agent?.name) : list(peers).some(item => item?.id !== agent?.id && item?.name === agent?.name);
  const label = duplicate
    ? node('span', { className: 'a-probe-label' },
      node('strong', { title: agent?.name || agent?.id || '节点' }, agent?.name || agent?.id || '节点'),
      node('small', { className: 'a-probe-id', title: agent?.id || '' }, agent?.id || ''))
    : node('strong', { title: agent?.name || agent?.id || '节点' }, agent?.name || agent?.id || '节点');
  return node('span', { className: 'a-probe-name', 'data-status': agent?.status }, nodeRegionFlag(ctx, agent), label);
}

function regionOptions(codes) {
  const common = ['CN', 'HK', 'MO', 'TW', 'SG', 'JP', 'US', 'GB', 'DE', 'FR', 'KR', 'CA', 'AU', 'NL', 'IN'];
  const rank = code => common.indexOf(code) < 0 ? common.length : common.indexOf(code);
  const english = globalThis.Intl?.DisplayNames ? new Intl.DisplayNames(['en'], { type: 'region' }) : null;
  return codes.map(geoRegionDetails).filter(Boolean).map(region => ({ ...region, english: english?.of(region.code) || region.code }))
    .sort((left, right) => rank(left.code) - rank(right.code) || left.name.localeCompare(right.name, 'zh-CN'));
}

async function saveRegion(ctx,agent,countryCode,signal) {
  const saved=await ctx.api(`/agents/${pathID(agent.id)}/region`,{method:'PUT',body:{country_code:countryCode},signal});
  if (ctx.current()) for (const key of ctx.state.data.agentRegions?.keys() || []) {
    if (JSON.parse(key)[0]===agent.id) ctx.state.data.agentRegions.delete(key);
  }
  return saved;
}

export function nodeRegionFields(ctx,agent,available,signal) {
  const mode=field('国家／地区','region_mode','auto',{options:[['auto','自动识别'],['manual','手动指定']]});
  const search=field('搜索国家／地区','region_search','',{type:'search',placeholder:'中文、英文或地区代码'});
  const select=mode.querySelector('select'), input=search.querySelector('input');
  const choices=node('div',{className:'ns-region-options','aria-label':'可选国家／地区'});
  const current=node('div',{className:'ns-region-current'});
  const change=button('更改地区',()=>setPicker(manual.hidden),{'aria-controls':'ns-region-picker'});
  const retry=button('重新读取地区',()=>void load());
  const manual=node('div',{id:'ns-region-picker',className:'ns-region-picker'},search,choices,retry);
  const view=node('div',{className:'ns-region'},mode,node('div',{className:'ns-region-selection'},current,change),manual);
  let baseline,selected,regions,loading=false;
  const dirty=()=>select.value!==(baseline?'manual':'auto') || select.value==='manual' && selected!==baseline;
  function showCurrent() {
    const awaitingDetection = select.value === 'auto' && Boolean(baseline);
    const r=geoRegionDetails(select.value==='manual'?selected:awaitingDetection?'':agent.region_code);
    const value=r?.code || '';
    const key=select.value+'-'+value+'-'+awaitingDetection;
    if(current.dataset.value!==key){
      current.dataset.value=key;
      current.replaceChildren(regionFlag(r),r?r.name:awaitingDetection?'保存后自动识别':select.value==='auto'?'暂无识别结果':'请选择地区');
    }
  }
  function drawOptions() {
    const q=input.value.trim().toLowerCase();
    const hits=(regions || []).filter(r=>[r.name,r.english,r.code].some(v=>v.toLowerCase().includes(q)));
    choices.replaceChildren(...hits.map(r=>button([regionFlag(r,true),r.name,muted(r.code)],()=>{
      selected=r.code;
      for(const b of choices.children)b.setAttribute('aria-pressed',String(b.dataset.regionChoice===selected));
      setPicker(false);change.focus();showCurrent();view.dispatchEvent(new Event('change',{bubbles:true}));
    },{'data-region-choice':r.code,'aria-pressed':String(selected===r.code)})));
    if(regions && !hits.length)choices.append(muted('没有匹配的国家／地区'));
  }
  async function load() {
    if(regions || loading || !available())return;
    loading=true;retry.hidden=true;choices.setAttribute('aria-busy','true');
    try{
      const codes=list(await ctx.api('/regions',{signal}));
      if(!available())return;
      regions=regionOptions(codes);drawOptions();
    } catch(error){
      if(!signal.aborted && available()){ctx.announce(error.message,'error');retry.hidden=false;}
    } finally{loading=false;choices.removeAttribute('aria-busy');}
  }
  function setPicker(open) {
    manual.hidden = !open;
    change.setAttribute('aria-expanded', String(open));
    change.textContent = open ? '收起' : '更改地区';
    if (open) {
      input.value = '';
      if (regions) drawOptions();
      else void load();
      input.focus({ preventScroll: true });
    }
  }
  function modeChanged(open = true) {
    change.hidden = select.value !== 'manual';
    if (!change.hidden && !selected) selected = geoRegionDetails(agent.region_code)?.code || '';
    setPicker(!change.hidden && open);
    showCurrent();
  }
  function reset() {
    baseline=geoRegionDetails(agent.labels?.region_code)?.code || '';
    selected=baseline;select.value=baseline?'manual':'auto';input.value='';
    modeChanged(false);
  }
  function update() {
    if(!dirty() && baseline!==(geoRegionDetails(agent.labels?.region_code)?.code || ''))reset();
    else showCurrent();
  }
  async function save() {
    if(!dirty() || !available())return;
    if(select.value==='manual' && !regions?.some(r=>r.code===selected))throw new Error('请选择已加载的国家／地区');
    const saved=await saveRegion(ctx,agent,select.value==='manual'?selected:'',signal);
    if(!available())return;
    agent.labels={...agent.labels};
    if(saved.country_code)agent.labels.region_code=saved.country_code;
    else {delete agent.labels.region_code;agent.region_code='';}
    reset();
  }
  select.addEventListener('change',modeChanged);input.addEventListener('input',drawOptions);
  input.addEventListener('keydown',e=>{if(e.key==='Enter')e.preventDefault();});
  retry.hidden=true;queueMicrotask(()=>{if(available())reset();});
  return {view,save,dirty,reset,update};
}

export function nodeRegion(ctx, agent, onSaved) {
  const search = field('搜索国家／地区', 'region_search', '', { type: 'search', placeholder: '中文、英文名称或代码', autocomplete: 'off' });
  const choices = node('div', { className: 'a-region-options', role: 'group', 'aria-label': '国家／地区' });
  const selectedText = node('div', { className: 'a-actions a-muted' });
  const automatic = button('恢复自动识别', () => select(''), { 'aria-pressed': 'false' });
  const retry = button('重试加载', () => void load()); retry.hidden = true;
  const initial = geoRegionDetails(agent.labels?.region_code)?.code || '';
  let selected = initial, regions = [], loading = true, changed = false;
  const controller = new AbortController();
  const signal = AbortSignal.any([ctx.signal, controller.signal]);
  const form = ctx.form([actions(automatic, selectedText), search, choices, actions(retry)], '保存国家／地区', async () => {
    if (loading || (selected && !regions.some(region => region.code === selected))) throw new Error('请选择可用的国家／地区。');
    const saved = await saveRegion(ctx,agent,selected,signal);
    if (!ctx.current() || !box.open) return;
    await onSaved(saved.country_code || '');
    if (!ctx.current() || !box.open) return;
    changed = false; ctx.setDirty(false); box.close(); ctx.announce(saved.country_code ? '国家／地区已保存' : '已恢复自动识别');
  });
  const submit = form.querySelector('button[type=submit]');
  const box = ctx.dialog(`${agent.name} · 国家／地区`, form, {surface:'a-node-sheet',glyph:'server'});
  form.lastElementChild.prepend(button('取消', () => box.querySelector('[aria-label=关闭]').click()));
  bindPreferenceFields(ctx, 'node-region', [search], { restore: () => { if (box.open && !loading) draw(); } });
  function select(code) {
    selected = code; changed = selected !== initial; ctx.setDirty(changed);
    automatic.setAttribute('aria-pressed', String(!selected));
    selectedText.replaceChildren(...(selected ? [regionFlag(geoRegionDetails(selected)), `当前选择 · ${geoRegionDetails(selected).name}`] : ['跟随节点公网 IP']));
    choices.querySelectorAll('[data-region-choice]').forEach(control => control.setAttribute('aria-pressed', String(control.dataset.regionChoice === selected)));
  }
  function draw() {
    const query = search.querySelector('input').value.trim().toLowerCase();
    const matches = regions.filter(region => `${region.name} ${region.english} ${region.code}`.toLowerCase().includes(query));
    choices.replaceChildren(...matches.map(region => {
      const control = button('', () => select(region.code), { className: 'a-region-option', 'data-region-choice': region.code, 'aria-pressed': String(selected === region.code), 'aria-label': `${region.name} (${region.code})` });
      control.append(regionFlag(region, true), node('span', {}, region.name), muted(region.code));
      return control;
    }));
    if (!matches.length) choices.append(muted(query ? '没有匹配的国家／地区' : '暂无可用国家／地区'));
  }
  async function load() {
    loading = true; submit.disabled = true; retry.hidden = true;
    choices.replaceChildren(muted('正在加载国家／地区…'));
    try {
      const codes = list(await ctx.api('/regions', { signal }));
      if (!ctx.current() || !box.open) return;
      regions = regionOptions(codes);
      loading = false; draw(); select(selected); submit.disabled = !regions.length;
    } catch (error) {
      if (!ctx.current() || !box.open || error.name === 'AbortError') return;
      choices.replaceChildren(); ctx.announce(error.message, 'error'); retry.hidden = false;
    }
  }
  search.addEventListener('input', () => { if (!loading) draw(); });
  search.addEventListener('keydown', event => { if (event.key === 'Enter') event.preventDefault(); });
  submit.addEventListener('mutationend', () => { submit.disabled = loading; });
  box.onRequestClose = async () => { if (!changed || await ctx.confirm('存在未保存的更改，确定关闭？', '放弃更改')) box.close(); };
  const close = () => { controller.abort(); box.close(); };
  ctx.signal.addEventListener('abort', close, { once: true });
  box.addEventListener('close', () => { ctx.setDirty(false); controller.abort(); ctx.signal.removeEventListener('abort', close); }, { once: true });
  select(selected); void load();
  return box;
}

export function nodeDialogContext(ctx, agent) {
  const subject = () => ({subject:nodeName(ctx,agent), subjectName:agent.name});
  return {...ctx,
    dialog:(title,body,options)=>ctx.dialog(title,body,{...options,...subject()}),
    confirm:(message,label,options)=>ctx.confirm(message,label,{...subject(),...options}),
  };
}

export function duplicateNodeNames(agents) {
  const names = new Set(), duplicates = new Set();
  for (const {name} of agents) {
    if (names.has(name)) duplicates.add(name);
    names.add(name);
  }
  return duplicates;
}
