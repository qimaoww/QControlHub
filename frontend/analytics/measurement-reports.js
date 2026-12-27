import { positionElement } from './motion.js';
import { node, button, muted, icon, notice } from './ui.js';
import { createSVGEl, monotonePath } from './dashboard-panel.js';
import { measurementText } from './network-tools-privacy.js';
import { networkName } from './nexttrace-format.js';
import { redactDiagnostic } from '../modules/errors.js';

const box = (className, ...children) => node('div', {className}, children);
const fmt = (value, digits = 2, min = digits) => Number.isFinite(value)
  ? value.toLocaleString('zh-CN', {minimumFractionDigits:min, maximumFractionDigits:digits}) : '—';
const percent = value => Number.isFinite(value) ? fmt(value, 3, 0) + '%' : '—';
const mib = bytes => bytes / 1048576;
const rate = sample => sample.bits_per_second / 1e6;
const loss = sample => sample.lost_percent ?? (sample.packets > 0 ? sample.lost_packets * 100 / sample.packets : undefined);
const jitter = sample => sample.jitter_ms ?? sample.jitter;
const stat = ([title, value, unit, tone]) => box('mr-stat', muted(title), node('strong', {className:tone}, value, unit && muted(unit)));
const band = (...metrics) => box('mr-band', metrics.map(stat));
const green = value => value === 0 ? 'mr-good' : '';

// iperf3 emits loss/jitter at the receiver and retransmits at the sender.
// Bind by elapsed time, not ordinal: the peer may have a short final interval.
export function measurementOutput(session, result) {
  const out = result.output;
  if (session.request.parameters.tool !== 'iperf3' || !out) return out;
  const peer = session.results[session.id + '-server']?.output;
  const udp = session.request.parameters.protocol === 'udp';
  const reverse = session.request.parameters.reverse;
  if (!udp && !peer?.intervals?.length) return out;
  const intervals = (out.intervals || []).map(row => {
    const sample = row?.sum;
    if (!sample || (!udp && sample.retransmits != null)) return row;
    // Sender-only UDP reports can include placeholder zeros. Trust only
    // receiver samples, or actual loss counts on legacy peers without sender.
    const sum = {...sample};
    if (udp && (sample.sender === true || (sample.sender == null && !reverse && sample.lost_packets == null))) {
      for (const key of ['jitter','jitter_ms','lost_percent','lost_packets']) delete sum[key];
    }
    const match = peer?.intervals?.find(item => {
      const other = item?.sum;
      if (!other || other.omitted !== sample.omitted) return false;
      const overlap = Math.min(sample.end, other.end) - Math.max(sample.start, other.start);
      return overlap > Math.max(sample.end - sample.start, other.end - other.start) / 2;
    })?.sum;
    if (!match || (udp && (match.sender === true || reverse))) return {...row,sum};
    if (udp) sum.sender = false;
    const fields = udp ? ['lost_packets','packets','lost_percent','jitter_ms','jitter'] : ['retransmits'];
    for (const key of fields) if (match[key] != null) sum[key] = match[key];
    return {...row, sum};
  });
  const end = out.end || {};
  const peerEnd = peer?.end || {};
  const received = v => v && v.sender !== true && (v.lost_packets != null || v.lost_percent != null || jitter(v) != null);
  const stats = [end.sum_received,peerEnd.sum_received,reverse ? end.sum : peerEnd.sum];
  if (session.state !== 'running') stats.push(end.sum);
  const receiver = stats.find(received) || intervals.findLast(row=>received(row?.sum))?.sum;
  return {...out, intervals, receiver};
}

export function metricValue(record) {
  if (!Number.isFinite(record.value)) return '—';
  const digits = record.unit === '跳' ? 0 : record.unit === 'ms' ? 2 : 1;
  return `${fmt(record.value, digits)} ${record.unit}`;
}

export function unreached(output) {
  const reason = output?.path_end?.reason ?? output?.StopReason?.reason;
  return output?.reached === false || output?.reached === 'false' || output?.received === 0 ||
    reason === 'unreachable' || reason === 'max_hops';
}

export function measurementUnreached(session) {
  return session.state === 'succeeded' && Object.values(session.results || {}).some(result => unreached(result.output));
}

// The result map is unordered. Use the same segment keys and direction as
// the controller rather than treating every non-"-reverse" key as forward.
export function pingDirections(session) {
  const {request, results = {}} = session;
  const nodes = request.nodes?.length > 2 ? request.nodes : [request.node1, request.node2];
  const multi = nodes.length > 2;
  const byID = new Map(Object.values(results).map(result => [result.id, result]));
  const rows = [];
  for (let i = 0; i + 1 < nodes.length; i++) {
    const left = nodes[i], right = nodes[i+1];
    for (const reverse of request.bidirectional ? [false,true] : [false]) {
      const suffix = multi ? (reverse ? 'r' : 'f') + i : reverse ? 'reverse' : 'forward';
      const direction = reverse ? '回程' : '去程';
      const label = multi ? (reverse ? `${i+2} → ${i+1}` : `${i+1} → ${i+2}`) : direction;
      const result = byID.get(`${session.id}-${suffix}`) || (!multi && [...byID.values()].find(r => r.id.endsWith('-reverse') === reverse));
      const first = left?.next_address ? {...left,address:left.next_address} : left;
      rows.push({label,reverse,first,second:right,result:result || undefined});
    }
  }
  return rows;
}

export function recentMetric(session) {
  if (measurementUnreached(session)) return '未到达';
  if (session.request.nodes?.length > 2) return `${session.request.nodes.length - 1} 段`;
  const first = Object.values(session.results || {}).find(r => !r.id.endsWith('-reverse') && !r.id.endsWith('-server'));
  const out = first?.output;
  if (!out) return '—';
  switch (session.request.parameters.tool) {
    case 'ping': return metricValue({value:out.avg_ms,unit:'ms'});
    case 'mtr': {
      const last = out.stats?.filter(Boolean).at(-1);
      if (last?.received === 0) return '未到达';
      const reached = (out.path_end || out.StopReason)?.reason === 'destination_reached' || out.reached === true;
      return reached && last?.received ? metricValue({value:last.avg_ms,unit:'ms'}) : '—';
    }
    case 'traceroute': return metricValue({value:Math.max(...(out.Hops || []).flat().map(h=>h?.TTL || 0)),unit:'跳'});
    case 'iperf3': return metricValue({value:throughputTotals(out).mean,unit:'Mbit/s'});
    default: return '—';
  }
}

function dataTable(headings, rows) {
  return box('mr-scroll', node('table', {className:'mr-table'},
    node('thead', {}, node('tr', {}, headings.map(label => node('th', {}, label)))),
    node('tbody', {}, rows.map(row => node('tr', {}, row.map(cell => node('td', {}, cell)))))));
}

export function throughputScale(speeds, mean, previous) {
  const low = Math.min(...speeds), high = Math.max(...speeds);
  const middle = Number.isFinite(mean) ? mean : (low + high) / 2;
  const spread = Math.max(middle * .05, (high - low) * .1, .001);
  const quantum = 10 ** Math.floor(Math.log10(Math.max(spread, high - low)));
  const min = Math.max(0, Math.floor(Math.min(low, middle - spread) / quantum) * quantum);
  const max = Math.ceil(Math.max(high, middle + spread) / quantum) * quantum;
  if (!previous) return {min,max};
  return {min:low < previous.min ? min : previous.min, max:high > previous.max ? max : previous.max};
}

function throughputChart(samples, mean, udp, duration, view) {
  const speeds = samples.map(rate);
  const low = Math.min(...speeds), high = Math.max(...speeds);
  const bounds = throughputScale(speeds,mean,view.scale);
  if (duration) view.scale = bounds;
  const {min,max} = bounds;
  const span = max - min;
  const elapsed = samples.at(-1).end;
  const end = duration || elapsed;
  const x = seconds => Math.min(100,100 * seconds / end);
  const y = speed => 100 * (max - speed) / span;
  const points = samples.map(s => [x((s.start + s.end) / 2), y(rate(s))]);
  const svg = createSVGEl('svg', {viewBox:'0 0 1000 240', preserveAspectRatio:'none', 'aria-hidden':true});
  const coords = points.map(([cx, cy]) => [cx * 10, cy * 2.4]);
  coords.unshift([x(samples[0].start) * 10, coords[0][1]]);
  const tail = x(elapsed);
  coords.push([tail * 10, coords.at(-1)[1]]);
  const path = monotonePath(coords, 0, 240, {flatEnds:true});
  svg.append(createSVGEl('path', {d:`${path} L${tail * 10} 240 L${coords[0][0]} 240 Z`,fill:'currentColor',opacity:.045}),
    createSVGEl('path', {d:path, stroke:'currentColor',fill:'none','stroke-width':2,'vector-effect':'non-scaling-stroke'}));
  const focus = box('mr-focus', node('i'));
  const plot = box('mr-plot', svg, focus);
  if (duration) {
    const dot = node('i',{className:'mr-tail'});
    positionElement(dot, {left:tail, top:points.at(-1)[1]}, '%');
    plot.append(dot);
  }
  const stepsY = 5;
  const precision = Math.max(0, 1 - Math.floor(Math.log10(span / stepsY)));
  for (let i = 0; i <= stepsY; i++) {
    const tick = max - span * i / stepsY;
    const line = box('mr-tick', muted(fmt(tick, precision, 0)));
    positionElement(line, {top:y(tick)}, '%');
    plot.prepend(line);
  }
  const scale = box('mr-axis');
  const steps = Math.min(5, Math.ceil(end));
  for (let i = 0; i <= steps; i++) scale.append(muted(fmt(end * i / steps, 2, 0) + 's'));
  const track = box('mr-loss');
  if (udp) {
    const peak = Math.max(...samples.map(s => loss(s) || 0));
    samples.forEach((sample, index) => {
      const bar = node('i', {title:percent(loss(sample))});
      positionElement(bar, {left:points[index][0], height:peak ? (loss(sample) || 0) / peak * 100 : 0}, '%');
      track.append(bar);
    });
  }
  const readout = muted('');
  const heading = box('mr-readout',node('b',{},'吞吐走势（Mbit/s）'),readout);
  const chart = box('mr-graph', plot, udp && track, scale);
  let index = 0;
  function reset() {
    focus.hidden = true;
    delete view.sample;
    readout.textContent = duration ? `当前 ${fmt(speeds.at(-1),1)} Mbit/s` : `范围 ${fmt(low,1)} – ${fmt(high,1)}`;
    for (const bar of track.children) bar.classList.remove('selected');
  }
  function select(i) {
    index = Math.max(0, Math.min(i, samples.length - 1));
    view.sample = index;
    const s = samples[index];
    focus.hidden = false;
    positionElement(focus, {left:points[index][0]}, '%');
    positionElement(focus.firstChild, {top:points[index][1]}, '%');
    for (const bar of track.children) bar.classList.toggle('selected', bar === track.children[index]);
    const period = `${fmt(s.start,2,0)}–${fmt(s.end,2,0)} s`;
    readout.textContent = `${period} · ${fmt(rate(s),1)} Mbit/s` +
      (udp ? ` · 抖动 ${fmt(jitter(s),3)} ms · 丢包 ${percent(loss(s))}` : '');
    chart.setAttribute('aria-valuenow', index + 1);
    chart.setAttribute('aria-valuetext', readout.textContent);
  }
  chart.tabIndex = 0;
  chart.setAttribute('role', 'slider');
  chart.setAttribute('aria-label', '吞吐分段');
  chart.setAttribute('aria-valuemin', 1);
  chart.setAttribute('aria-valuemax', samples.length);
  chart.onkeydown = event => {
    if (!['ArrowLeft','ArrowRight'].includes(event.key)) return;
    event.preventDefault();
    select(index + (event.key === 'ArrowLeft' ? -1 : 1));
  };
  chart.onpointermove = chart.onpointerdown = event => {
    const rect = plot.getBoundingClientRect();
    const t = Math.max(0, (event.clientX - rect.left) * end / rect.width);
    if (duration && t > elapsed) return reset();
    const i = samples.findIndex(s => s.end >= t);
    select(i < 0 ? samples.length - 1 : i);
  };
  chart.onpointerleave = chart.onpointercancel = chart.onblur = () => { if (chart.isConnected) reset(); };
  chart.onfocus = () => { if (chart.matches(':focus-visible')) select(index); };
  chart.setAttribute('aria-valuenow', 1);
  if (view.sample == null) reset(); else select(view.sample);
  return box('mr-chart', heading, chart);
}

function throughputTotals(out) {
  const sums = (out.intervals || []).map(row => row?.sum).filter(Boolean);
  const end = out.end || {};
  const sample = [end.sum_received,end.sum,end.sum_sent].find(s => Number.isFinite(s?.bits_per_second)) || {};
  const total = key => sums.length && sums.every(s => Number.isFinite(s[key])) ? sums.reduce((sum,s) => sum + s[key],0) : undefined;
  const seconds = sample.seconds ?? total('seconds');
  const bytes = sample.bytes ?? total('bytes');
  const mean = sample.bits_per_second != null ? rate(sample) : bytes * 8 / seconds / 1e6;
  return {sums,seconds,bytes,mean,end,total};
}

function throughput(out, udp, runningDuration, view) {
  const {sums,seconds,bytes,mean,end,total} = throughputTotals(out);
  const measured = sums.filter(s => Number.isFinite(rate(s)) && s.start >= 0 && s.end > s.start);
  const duration = runningDuration ? ['已测时长',fmt(seconds,1),`/ ${runningDuration} s`] : ['时长',fmt(seconds,1),'s'];
  const receiver = out.receiver || {};
  const volume = ['传输量', fmt(mib(bytes),1), 'MiB'];
  const stats = udp ? [['抖动',fmt(jitter(receiver),3),'ms'], ['丢包率',percent(loss(receiver)), '', loss(receiver) > 0 ? 'mr-warn' : ''],duration]
    : [volume,duration,['重传', end.sum_sent?.retransmits ?? total('retransmits') ?? '—']];
  const table = dataTable(['时段 (s)','吞吐 (Mbit/s)','传输量 (MiB)',...(udp ? ['抖动 (ms)','丢包 / 总包','丢包率'] : ['重传'])],
    sums.map(s => [`${fmt(s.start,3,0)}–${fmt(s.end,3,0)}`,node('b',{},fmt(rate(s),3)),fmt(mib(s.bytes),3),
      ...(udp ? [fmt(jitter(s),3),`${s.lost_packets ?? '—'} / ${s.packets ?? '—'}`,percent(loss(s))] : [s.retransmits ?? '—'])]));
  table.hidden = !view.expanded;
  const action = muted(table.hidden ? '展开' : '收起');
  const toggle = button([`分段明细（${sums.length}）`,udp && muted(`传输量 ${volume[1]} MiB`),action,icon('chevron')], () => {
    view.expanded = table.hidden;
    table.hidden = !view.expanded;
    action.textContent = table.hidden ? '展开' : '收起';
    toggle.setAttribute('aria-expanded', String(!table.hidden));
  }, {className:'mr-expand','aria-expanded':String(!table.hidden)});
  return [band(['平均吞吐',fmt(mean,1),'Mbit/s'],...stats), measured.length ? throughputChart(measured,mean,udp,runningDuration,view) : muted(runningDuration ? '等待测量' : '未产生有效吞吐分段'),
    sums.length > 0 && box('mr-detail',toggle,table)];
}

// Round the quarter-scale up to a readable step: 0.349 ms spans 0–0.4 ms.
export function latencyCeiling(maxima) {
  const maximum = Math.max(0, ...maxima.filter(Number.isFinite));
  if (!maximum) return 1;
  const unit = 10 ** Math.floor(Math.log10(maximum / 4));
  const step = [1, 2, 2.5, 5, 10].find(n => 4 * n * unit >= maximum) ?? 10;
  return Number((4 * step * unit).toPrecision(12));
}

function latencyAxis(ceiling) {
  return box('mr-axis mr-latency-axis', muted('0 ms'), muted(fmt(ceiling / 2,6,0)), muted(`${fmt(ceiling,6,0)} ms`));
}

function distributionHeading(title) {
  return box('mr-distribution-head', node('span',{},title),
    box('mr-legend', node('span',{},'平均'), node('span',{},'最大')));
}

function range(average, maximum, ceiling) {
  // Clip both fills to a single rounded end, with a flat join even for a short tail.
  const mean = node('i',{className:'mr-mean'});
  const extent = node('i',{className:'mr-max'},mean);
  positionElement(extent, {width:maximum / ceiling * 100}, '%');
  positionElement(mean, {width:maximum > 0 ? average / maximum * 100 : 0}, '%');
  return box('mr-range',extent);
}

function ping(results) {
  const ceiling = latencyCeiling(results.map(r => r.output?.received > 0 ? r.output.max_ms : null));
  const track = out => !out ? muted('等待测量') : out.received > 0 && [out.avg_ms,out.max_ms].every(Number.isFinite)
    ? range(out.avg_ms,out.max_ms,ceiling) : muted('未收到目标响应');
  const direction = result => result.label;
  const short = text => node('span',{className:'mr-mobile'},text);
  const full = text => node('span',{className:'mr-desktop'},text);
  const header = box('mr-ping-head', muted('方向'),muted('均值'),distributionHeading('分布（ms）'),
    muted('最低'),muted('峰值'),muted('标准差'),muted('丢包'),muted('发 / 收'),short('区间'));
  const rows = results.map(result => {
    const out = result.output || {};
    const latency = key => out.received ? fmt(out[key],3) : '—';
    return box('mr-ping',node('b',{},direction(result)),
      node('strong',{},result.waiting ? muted('等待测量') : [out.received ? fmt(out.avg_ms) : '—',muted('ms')]),
      box('mr-distribution',!result.waiting && (result.output ? track(out) : muted('未产生测量数据'))),node('span',{},latency('min_ms')),node('span',{},latency('max_ms')),
      node('span',{},latency('stdev_ms')),node('span',{},percent(out.loss_percent)),
      node('span',{},`${out.sent ?? '—'} / ${out.received ?? '—'}`),
      short(out.received ? `${latency('min_ms')}–${latency('max_ms')}` : '—'));
  });
  const mobile = box('mr-tracks',distributionHeading('延迟分布（ms）'),
    results.map(result => box('mr-track',muted(direction(result)),track(result.waiting ? null : result.output || {}))),latencyAxis(ceiling));
  return box('mr-pings',header,rows,box('mr-ping-axis',latencyAxis(ceiling)),mobile);
}

const asn = geo => geo?.asnumber || geo?.asn ? 'AS' + String(geo.asnumber || geo.asn).replace(/^AS/i,'') : '—';
function attribution(geo, masked, provider, error) {
  const parts = [...new Set([asn(geo),networkName(geo),geo?.country,geo?.prov,geo?.city,geo?.district,geo?.owner,geo?.isp,geo?.domain].filter(s => s && s !== '—'))];
  if (/timeout|超时/i.test(JSON.stringify([geo,error]))) parts.push('归属查询超时');
  else if (!parts.length && provider !== 'disable-geoip') parts.push('归属未知');
  return measurementText(parts.join(' · '), masked);
}

export function tracePaths(hops, count) {
  const groups = new Map();
  for (const hop of hops.flat()) {
    if (!hop?.TTL) continue;
    const group = groups.get(hop.TTL) || {ttl:hop.TTL, paths:new Map(), slot:0};
    const ip = hop.Success ? (hop.Address?.IP || hop.Address || '*') : '*';
    const path = group.paths.get(ip) || {ip,host:hop.Hostname,geo:hop.Geo,error:hop.Error,times:[]};
    path.geo ||= hop.Geo;
    path.times[group.slot++] = ip === '*' ? '*' : fmt(hop.RTT / 1e6);
    group.paths.set(ip,path);
    groups.set(hop.TTL,group);
  }
  return [...groups.values()].sort((a,b) => a.ttl - b.ttl).map(group => ({ttl:group.ttl,paths:[...group.paths.values()].map(path => ({
    ...path, times:Array.from({length:Math.max(count,group.slot)},(_,i) => path.times[i] ?? '—'),
  }))}));
}

function trace(out, request, masked, directions) {
  const p = request.parameters, rows = tracePaths(out.Hops || [],p.count);
  const reason = out.StopReason?.reason, reached = reason === 'destination_reached';
  const stop = {destination_reached:'目标已响应',max_hops:'已达最大跳数',unreachable:'路径不可达'}[reason] || '未确认';
  const protocol = p.protocol.toUpperCase();
  const slots = Math.max(p.count,...rows.flatMap(row => row.paths.map(path => path.times.length)));
  const samples = path => Array.from({length:slots},(_,i) => node('span',{},path.times[i] ?? '—'));
  return [band(['路径跳数',rows.at(-1)?.ttl ?? '—','跳'],
    ['协议端口',p.protocol === 'icmp' ? protocol : `${protocol} ${p.port}`],['终止原因',stop,'',reached ? 'mr-good' : ''],['方向',request.bidirectional ? '双向' : '单向']),
    box('mr-section',node('b',{},`跳点路径（每跳 ${p.count} 次探测）`),directions),
    box('mr-trace', muted('各次 RTT（ms）'),rows.map(row => box('mr-hop' + (row === rows.at(-1) && reached ? ' target' : ''),node('b',{},row.ttl),
      box('mr-paths',row.paths.map(path => box('mr-path',box('mr-host',node('b',{},measurementText(path.ip,masked)),
        path.host && muted(measurementText(path.host,masked)),muted(path.ip === '*' ? '探测超时，未响应' : attribution(path.geo,masked,p.provider,path.error))),
        box('mr-rtt',samples(path))))))))];
}

function mtr(out, request, masked, directions, options) {
  const hops = (out.stats || []).filter(Boolean), last = hops.at(-1);
  const reached = !unreached(out) && ((out.path_end || out.StopReason)?.reason === 'destination_reached' || out.reached === true);
  const target = reached && last?.received ? last : null;
  const heading = node('b'), reading = muted(''), view = box('mr-mtr');
  const names = ['图形','数据'];
  const hopLoss = h => node('span',{className:h === target ? green(h.loss_percent) : ''},percent(h.loss_percent));
  function select(mode) {
    const data = mode === 'data';
    switches.forEach((el,index) => el.setAttribute('aria-pressed',String(index === Number(data))));
    heading.textContent = data ? '逐跳数据' : '逐跳延迟（ms）';
    reading.textContent = '';
    if (data) {
      view.replaceChildren(dataTable(['跳数','响应主机','ASN','网络','丢包','发/收','最近(ms)','平均(ms)','最佳(ms)','最差(ms)','标准差(ms)'],hops.map(h => [h.ttl,
        box('mr-host',node('b',{},measurementText(h.ip || '*',masked)),muted(measurementText([h.host,attribution(h.geo,masked,request.parameters.provider)].filter(Boolean).join(' · '),masked))),asn(h.geo),
        measurementText(h.geo?.owner || h.geo?.isp || networkName(h.geo),masked),hopLoss(h),`${h.snt}/${h.received}`,
        ...[h.last_ms,h.avg_ms,h.best_ms,h.wrst_ms,h.stdev_ms].map(value => h.received ? fmt(value) : '—')])));
      return;
    }
    const hasLatency = h => h.received > 0 && h.ip !== '*' && [h.avg_ms,h.wrst_ms].every(Number.isFinite);
    const ceiling = latencyCeiling(hops.filter(hasLatency).map(h => h.wrst_ms));
    const rows = hops.map(h => {
      const received = hasLatency(h);
      const highlight = () => {
        for (const row of rows) row.classList.toggle('selected',row === item);
        reading.textContent = `第 ${h.ttl} 跳　` + (received ? `最佳 ${fmt(h.best_ms,3)}　平均 ${fmt(h.avg_ms,3)}　最差 ${fmt(h.wrst_ms,3)} ms` : '未响应');
      };
      const item = node('button',{type:'button',className:'mr-hop-stat',onpointerenter:highlight,onclick:highlight,onfocus:highlight},
        node('b',{},h.ttl),box('mr-host',node('b',{},measurementText(h.ip || '*',masked)),muted(h.ip ? [measurementText(h.host,masked),attribution(h.geo,masked,request.parameters.provider)].filter(Boolean).join(' · ') : '中间跳点未响应')),
        box('mr-scale',received ? range(h.avg_ms,h.wrst_ms,ceiling) : muted('未响应')),
        node('b',{},received ? `${fmt(h.avg_ms)} ms` : '—'),hopLoss(h));
      return item;
    });
    view.replaceChildren(box('mr-hop-stat mr-labels',muted('跳数'),muted('响应主机'),distributionHeading(`延迟分布（0 – ${fmt(ceiling,6,0)} ms）`),muted('平均'),muted('丢包')),
      ...rows,box('mr-hop-stat mr-axis-end',latencyAxis(ceiling)));
    view.onfocusout = view.onpointerleave = event => {
      if (view.contains(event.type === 'focusout' ? event.relatedTarget : document.activeElement)) return;
      for (const row of rows) row.classList.remove('selected');
      reading.textContent = '';
    };
  }
  const switches = names.map((name,i) => button(name,() => {
    const mode = i ? 'data' : 'graph';
    options.remember('mtr_view',mode);
    select(mode);
  }));
  select(options.preferences.get('mtr_view'));
  return [band(['目标平均延迟',fmt(target?.avg_ms),'ms'],['目标丢包',percent(target?.loss_percent),'',green(target?.loss_percent)],['路径',last?.ttl ?? '—','跳'],['轮次',`${out.iteration ?? '—'} / ${request.parameters.count}`]),
    box('mr-section',heading,reading,directions,box('a-view-control',switches)),view];
}

// Older agents and archived reports can carry the raw iperf3 control error.
// Only translate the summary; the separate diagnostic text stays verbatim.
export function formatDiagnosticError(tool, message) {
  if (tool !== 'iperf3' || !message) return message;
  const text = String(message).toLowerCase();
  if (text.includes('unable to receive parameters from client'))
    return 'iperf3 服务端未能接收客户端测速参数；请检查两端所选网卡地址、网络连通性、端口防火墙及 iperf3 版本兼容';
  if (text.includes('unable to send parameters to server'))
    return 'iperf3 客户端未能向服务端发送测速参数；请检查两端所选网卡地址、网络连通性、端口防火墙及 iperf3 版本兼容';
  if (text.includes('control socket has closed unexpectedly'))
    return 'iperf3 控制连接意外中断；请检查两端网络稳定性和端口防火墙';
  if (text.includes('unable to connect to server'))
    return 'iperf3 无法连接测速服务端；请检查目标端口、防火墙和两端网络连通性';
  return message;
}

function iperfServerFailed(session) {
  return session.request?.parameters?.tool === 'iperf3' && session.request.target_mode !== 'ip' &&
    session.results?.[session.id + '-server']?.state === 'failed';
}

// The controller keeps the session active until the client acknowledges cleanup.
export function measurementRunState(session) {
  if (['preparing','ready','running'].includes(session.state) && iperfServerFailed(session) && session.results[session.id + '-server'].cleaned)
    return 'stopping';
  return session.state;
}

export function measurementReport(session, options) {
  const {request} = session, p = request.parameters, masked = options.masked();
  const view = options.view || {};
  const results = Object.values(session.results || {}).filter(r => !r.id.endsWith('-server'));
  const body = box('mr-body mr-' + p.tool + '-body');
  const running = ['running','preparing','ready'].includes(session.state);
  const serverFailed = iperfServerFailed(session);
  const activeRun = running && !serverFailed;
  const byDirection = reverse => results.find(r => r.id.endsWith('-reverse') === reverse);
  const directions = request.bidirectional && p.tool !== 'ping' && box('a-view-control', ['去程','回程'].map((label,i) => button(label, () => {
    view.reverse = Boolean(i);
    options.directionChanged?.(view.reverse);
    render();
  })));
  if (directions) directions.setAttribute('aria-label','测量方向');
  function render() {
    const reverse = Boolean(request.bidirectional && view.reverse);
    if (directions) [...directions.children].forEach((el,i) => el.setAttribute('aria-pressed',String(Boolean(i) === reverse)));
    const result = byDirection(reverse);
    const out = result && measurementOutput(session,result);
    const content = [];
    const errors = new Set();
    const server = session.results?.[session.id+'-server'];
    for (const r of [server,...(p.tool === 'ping' ? results : [result])]) {
      const error = r?.error || r?.output?.error;
      if (error && error !== '测量已停止') errors.add(measurementText(redactDiagnostic(formatDiagnosticError(p.tool, error)),masked));
    }
    if (p.tool === 'iperf3' && request.target_mode !== 'ip' && session.state === 'failed' && !results.length && !errors.size)
      errors.add('接收端已结束，客户端未完成连接。');
    for (const error of errors) content.push(notice(error,'error'));
    if (p.tool === 'ping') {
      const rows = pingDirections(session).map(({label,result}) => ({
        label, output:result?.output,
        waiting:running && !result?.output?.sent && !result?.output?.received,
      }));
      content.push(ping(rows));
    } else if (p.tool === 'iperf3') {
      // An error-only JSON envelope is not a partial measurement.
      const measured = out && (!serverFailed || out.intervals?.length || out.end);
      if (measured || activeRun) content.push(...throughput(out || {},p.protocol === 'udp',activeRun && p.duration,view));
      else content.push(muted(running ? '服务端已异常退出，正在停止客户端' : '未产生测量数据'));
    } else if (!out || (running && p.tool === 'mtr' && !out.stats?.length)) {
      content.push(directions,muted(running ? '等待测量' : '未产生测量数据'));
    } else if (p.tool === 'traceroute') content.push(...trace(out,request,masked,directions));
    else content.push(...mtr(out,request,masked,directions,options));
    if (out && ['mtr','traceroute'].includes(p.tool) && p.provider && p.provider !== 'disable-geoip') {
      const hops = p.tool === 'mtr' ? out.stats : out.Hops?.flat();
      const responding = (hops || []).filter(h => h?.ip || h?.Success);
      const failed = responding.some(h => ['timeout','error'].includes((h.Geo || h.geo)?.source));
      const count = responding.filter(h => h.Geo || h.geo).length;
      const status = failed ? '部分地址查询失败' : !count ? '未返回归属信息' : count < responding.length ? '部分地址未返回归属信息' : '已返回归属信息';
      content.push(node('footer',{className:'a-tools-foot'},muted(`IP 查询：${p.provider} · ${status}`)));
    }
    body.replaceChildren(...content.filter(Boolean));
  }
  render();
  return body;
}
