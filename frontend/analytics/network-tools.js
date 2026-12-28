import { measurementReport, measurementRunState, measurementUnreached, recentMetric } from './measurement-reports.js';
import { measurementArchive, measurementMenu, measurementParameters, measurementRow } from './measurement-records.js';
import { diagnosticAddresses, matchDiagnosticAddresses } from "../modules/agent-address-model.js";
import { resourceField } from './resource-picker.js';
import { segmentedField } from './preset-picker.js';
import {
  node,
  button,
  actions,
  stack,
  field,
  muted,
  empty,
  badge,
  icon,
  code,
} from "./ui.js";
import { patch, poll } from "./live-dom.js";
import { beginRead, loadingTable, readRegion } from "./loading.js";
import { accountStorage } from "../modules/account-storage.js";
import { createNodeOrderSync, orderNodesBySavedOrder } from "../modules/node-order.js";
import { redactDiagnostic } from "../modules/errors.js";
import { nodeName } from "./node-region.js";
import { requestID } from "./request-id.js";
import { downloadMeasurementImage, measurementTime } from "./network-tools-export.js";

import { measurementNodeName, measurementText, validMeasurementIP } from './network-tools-privacy.js';

const exportingImages = new Set();
const canceledRead = error => error?.intentionalCancellation || error?.name === "AbortError";

const labels = {
  preparing:'准备中', running:'测量中', ready:'服务端准备中', stopping:'停止中',
  cleanup_pending:'等待回收', succeeded:'已完成', failed:'测试失败', canceled:'已停止',
};
const terminal = state => ['succeeded','failed','canceled'].includes(state);

export function diagnosticStatus(session) {
  const server = session.results?.[session.id+'-server'];
  if (server && !server.cleaned && (server.state === 'failed' || server.error && terminal(session.state))) return '回收失败';
  if (session.state === 'cleanup_pending' || (server && !server.cleaned && terminal(session.state))) return '等待回收';
  if (measurementUnreached(session)) return '未到达';
  if (terminal(session.state)) return labels[session.state];
  if (measurementRunState(session) === 'stopping') return labels.stopping;
  if (Object.values(session.results || {}).some(r=>r.stage === 'installing' && !terminal(r.state))) return '安装中';
  if (session.state === 'preparing' && session.request.parameters.tool === 'iperf3' && session.request.target_mode !== 'ip') return '服务端准备中';
  return labels[session.state] || session.state;
}

const providers = [
  ["disable-geoip", "不查询"],
  ["NextTrace-API", "NextTrace-API"],
  ["IP.SB", "IP.SB"],
  ["IPInfo", "IPInfo"],
  ["IPInsight", "IPInsight"],
  ["IPAPI.com", "IP-API.com"],
  ["IPInfoLocal", "IPInfoLocal"],
  ["ipdb.one", "ipdb.one"],
  ["chunzhen", "纯真"],
  ["DN42", "DN42"],
];

export function networkToolsPage(ctx) {
  let renderManagementOrder = () => {};
  let restoringTool = false, toolTouched = false, advancedTouched = false, maskTouched = false, maskAddresses = true;
  const preferences = new Map(), touched = new Set();
  let family = "", dismissHistoryError, dismissNodeError;
  function reportError(error) {
    if (!canceledRead(error) && !form.hidden) showFeedback(networkDiagnosticError(error));
  }
  const active = new Map();
  let checkingPeers = false;
  function showFeedback(message, tone = "error") {
    if (message && ctx.current()) return ctx.announce(measurementText(message, maskAddresses), tone);
  }
  let denied = false, accessEpoch = 0;
  function remember(name, value) {
    touched.add(name);
    preferences.set(name, value);
    ctx.preferences?.patch("network-tools", {[name]: value});
  }
  const recordViews = new Map(), touchedRecordFields = new Set();
  const ordering = createNodeOrderSync(ctx.api, accountStorage, ctx.current, false);
  const orderRead = readRegion(ctx, "节点排序", () => ordering.load(), () => { renderNodes(); renderManagementOrder(); });
  let regionAgents = [], regionError = "", readingRegions = false, readingNodes = false;
  let nodes,
    nodesSnapshot,
    resultsSeq = 0,
    resultsController,
    creating = false,
    snapshot,
    pending,
    grantEpoch = 0;
  const results = node('article',{className:'a-tools-results-body mr-report'});
  const capability = node('div',{className:'a-tools-readiness',id:'diagnostic-validation'});
  const requestedID = new URLSearchParams(
    location.hash.split("?")[1] || "",
  ).get("measurement");
  let history = [],
    historyTool = "", historyError = "", nodeReadError = "",
    pinned,
    readingPinned = false;
  const controls = new Map(), recordChoices = new Map();
  let recordOptions = "", pinnedOpened = false;
  function saveRecordField(kind, tool, id) {
    const key = kind + "_" + tool;
    touchedRecordFields.add(key);
    if (kind === "record") {
      if (id) recordChoices.set(tool,id); else recordChoices.delete(tool);
    } else recordViews.set(key,id);
    ctx.preferences?.patch("network-tools", {[key]:id});
  }
  const narrow = matchMedia('(max-width:700px)');
  const landscape = matchMedia('(min-width:700px) and (max-width:980px) and (max-height:520px)');
  const mask = field('隐藏 IP','export-sensitive',maskAddresses,{type:'checkbox',role:'switch'});
  const recent = button('',null,{className:'a-tools-recent','aria-label':'近期记录',hidden:true});
  const search = node('input',{type:'search','aria-label':'搜索近期记录',placeholder:'搜索节点、地址或时间'});
  const rows = node('div',{className:'a-tools-recent-rows'});
  const picker = measurementMenu(recent,node('div',{className:'mr-pop mr-rows a-tools-picker'},search,rows),ctx.signal,true);
  const resetSearch = () => { search.value = ''; filterRecords(); };
  function filterRecords() {
    const query = search.value.trim().toLowerCase();
    for (const row of rows.children) row.hidden = !row.dataset.search.includes(query);
  }
  search.addEventListener('input',filterRecords);
  search.addEventListener('keydown',event => {
    const first = rows.querySelector('button:not([hidden])');
    if (event.key === 'Enter') first?.click();
    if (event.key === 'ArrowDown') first?.focus();
  });
  picker.addEventListener('beforetoggle',event => { if (event.newState === 'closed') resetSearch(); });
  const defaults = new Map();
  function f(label, name, value, attrs = {}, makeField = field) {
    defaults.set(name, value);
    const el = makeField(label, name, value, attrs);
    controls.set(name, el.querySelector("input,select"));
    return el;
  }
  const tool = f("工具", "tool", "ping", {
    options: [
      ["ping", "Ping"],
      ["traceroute", "NextTrace 路由追踪"],
      ["mtr", "NextTrace MTR"],
      ["iperf3", "iperf3"],
    ],
  });
  const toolSegments = segmentedField(tool, "诊断工具");
  const protocol = f("协议", "protocol", "icmp", {
    options: [["icmp", "ICMP"]],
  });
  const n1 = f("来源", "node1", "", { options: [["", "未选择"]] }, resourceField),
    n2 = f("目标", "node2", "", { options: [["", "未选择"]] }, resourceField);
  const addressOptions = { options:[["", "自动"]], disabled:true, searchLabel:"搜索地址", "data-resource-kind":"address" };
  const a1 = f("来源地址", "address1", "", addressOptions, resourceField),
    a2 = f("目标地址", "address2", "", addressOptions, resourceField);
  const targetMode = f("目标类型", "target_mode", "", {
    options: [
      ["", "节点"],
      ["ip", "自定义 IP"],
    ],
  });
  let protocolSegments;
  const targetSegments = segmentedField(targetMode, "目标类型");
  const customIP = f("目标 IP", "target_ip", "", {
    placeholder: "IPv4 或 IPv6",
    maxlength: 45,
  });
  const externalHint = muted("连接已有 iperf3 服务端；面板仅停止本次客户端。");

  const provider = f("IP 查询", "provider", "NextTrace-API", {
    options: providers,
  });
  const count = f("次数 / 轮数", "count", 5, {
    type: "number",
    min: 1,
    max: 100,
  });
  const interval = f("间隔（ms）", "interval_ms", 1000, {
    type: "number",
    min: 200,
    max: 5000,
  });
  const timeout = f("单次超时（ms）", "timeout_ms", 1000, {
    type: "number",
    min: 100,
    max: 5000,
  });
  const hops = f("最大跳数", "max_hops", 30, {
    type: "number",
    min: 1,
    max: 64,
  });
  const size = f("ICMP 负载（字节）", "size", 64, {
    type: "number",
    min: 0,
    max: 1400,
  });
  const port = f("端口", "port", 5201, {
    type: "number",
    min: 1,
    max: 65535,
  });
  const duration = f("时长 (s)", "duration", 10, {
    type: "number",
    min: 1,
    max: 60,
  });
  const streams = f("并发流", "streams", 1, { type: "number", min: 1, max: 4 });
  const bandwidth = f("带宽（bit/s）", "bandwidth", 0, {type:"number", min:0, max:100000000});
  const reverseTest = f("反向测速", "reverse", false, {type:"checkbox", role:"switch"});
  const forward = button("开始测试", () => void submit(false), {
      disabled: true,
      tone: "primary",
    }),
    both = button("双向", () => void submit(true), { disabled: true });
  const swap = button(
    null,
    () => {
      const previous = [value("address1"), value("address2")];
      const a = value("node1");
      controls.get("node1").value = value("node2");
      controls.get("node2").value = a;
      for (const i of [1, 2]) {
        addresses(i);
        const select = controls.get(`address${i}`), address = previous[2 - i];
        if ([...select.options].some(option => option.value === address) && address)
          select.value = address;
      }
      for (const name of ["node1","node2"]) remember(name, value(name));
      syncSelectedNodeLabels([controls.get("node1"), controls.get("node2")]);
      update();
    },
    { className:"a-tools-swap", "aria-label":"交换两端", title:"交换两端" },
  );
  const toolbar = node('div',{className:'a-tools-toolbar'},tool,protocol);
  const grant = ctx.can('agents.manage') && button('共享诊断授权',openGrants,{glyph:'shield','data-tools-grants':'','aria-label':'共享诊断授权'});
  const toolsRight = node('div',{className:'a-tools-right'},grant,mask);
  const targetHeading = node('div',{className:'a-tools-target'},'目标',targetMode);
  const source = node('div',{className:'a-tools-endpoint'},node('div',{},'来源'),node('div',{className:'a-tools-addresses'},n1,a1));
  const target = node('div',{className:'a-tools-endpoint'},targetHeading,node('div',{className:'a-tools-addresses'},n2,a2,customIP));
  const extra = node('div',{className:'a-tools-extra',id:'diagnostic-extra',hidden:true},hops,provider,interval,timeout,size,bandwidth,reverseTest);
  const advanced = button('',() => {
    advancedTouched = true;
    setAdvanced(extra.hidden);
    remember('advanced',!extra.hidden);
  },{'aria-expanded':'false','aria-controls':extra.id});
  function setAdvanced(open) {
    extra.hidden = !open;
    advanced.setAttribute('aria-expanded',String(open));
  }
  const ipError = node("span", {className:"a-field-error",id:"diagnostic-ip-error",hidden:true}, "请填写有效的 IPv4 或 IPv6 地址");
  customIP.append(ipError);
  target.append(externalHint);
  const addressesToggle = button('',() => {
    pair.classList.toggle('show-addresses');
    update();
  },{className:'a-tools-address-toggle','aria-expanded':'false'});
  const pair = node('div',{className:'a-tools-pair'},source,swap,target,addressesToggle);
  const startActions = actions(both,forward);
  const params = node('div',{className:'a-tools-parameters'},duration,streams,port,count,advanced,startActions);
  const consoleCard = node('section',{className:'a-tools-test','aria-label':'测试两端'},pair,capability,params,extra);
  const summary = button('',() => {
    consoleCard.hidden = !consoleCard.hidden;
    layoutConsole();
  },{className:'a-tools-summary'});
  const quick = node('div',{className:'a-tools-quick'});
  const form = node('form',{className:'a-tools-form',onsubmit:e=>e.preventDefault()},toolbar,summary,consoleCard);
  const resultCard = node('section',{className:'a-tools-results','aria-label':'测量结果'},results,picker);
  const head = node('header',{className:'mr-head a-tools-result-head'});
  const footer = node('div',{className:'mr-footer'});
  const exportImage = button('导出图片',async () => {
    const session = displayed;
    if (!session || exportingImages.has(session.id)) return;
    exportingImages.add(session.id);
    exportImage.disabled = true;
    const masked = maskAddresses;
    const current = () => ctx.current() && !form.hidden && displayed?.id === session.id && masked === maskAddresses;
    try {
      await downloadMeasurementImage(session,masked,current);
      if (current()) showFeedback('图片已导出','ok');
    } catch (e) { if (current()) reportError(e); }
    finally {
      exportingImages.delete(session.id);
      if (displayed?.id === session.id) exportImage.disabled = false;
    }
  });
  let displayed, view, details, serverInfo;
  const toggleParams = button(['参数明细',icon('chevron')],() => {
    details.hidden = !details.hidden;
    toggleParams.setAttribute('aria-expanded',String(!details.hidden));
    saveRecordField('parameters',displayed.request.parameters.tool,details.hidden ? '' : displayed.id);
  },{'aria-controls':'diagnostic-params'});
  function layoutConsole() {
    const wide = landscape.matches;
    summary.hidden = !wide;
    if (!wide) summary.replaceChildren();
    if (narrow.matches) pair.append(targetMode);
    else targetHeading.append(targetMode);
    if (!wide) consoleCard.hidden = false;
    summary.setAttribute('aria-expanded',String(!consoleCard.hidden));
    if (wide) {
      consoleCard.prepend(protocol);
      toolbar.append(quick,toolsRight);
      quick.append(recent);
      if (displayed) toolsRight.append(exportImage);
      toolsRight.append(forward);
    } else {
      tool.after(protocol);
      toolbar.append(toolsRight);
      quick.remove();
      if (displayed) {
        head.querySelector('time').before(recent);
        footer.append(exportImage);
      }
      startActions.append(forward);
    }
    if (grant) {
      if (wide || narrow.matches) extra.append(grant);
      else toolsRight.prepend(grant);
    }
    for (const item of tool.querySelectorAll('[data-choice]')) {
      const title = [...controls.get('tool').options].find(o=>o.value===item.dataset.choice).text;
      item.textContent = title.replace('NextTrace ','');
      item.title = title;
    }
    advanced.replaceChildren('高级参数',icon('chevron'));
    update();
  }
  function updateSummary(custom) {
    const left = value('address1'), right = custom ? value('target_ip').trim() : value('address2');
    const open = pair.classList.contains('show-addresses');
    addressesToggle.setAttribute('aria-expanded',String(open));
    const familyLabel = left && addressFamily(left);
    addressesToggle.replaceChildren(...[familyLabel && badge(familyLabel),
      open ? '收起 IP 与目标类型' : !left && (!right || custom) && !custom ? '自动匹配 IP' : node('span',{},measurementText(left,maskAddresses) || '来源 IP',' → ',
        custom ? '自定义 IP' : measurementText(right,maskAddresses) || '目标 IP'),icon('chevron')].filter(Boolean));
    if (!landscape.matches) return;
    const ep = i => selected(i) ? nodeLabel(selected(i)) : muted(i===1?'来源':'目标');
    const protocol = value('protocol');
    const values = [familyLabel,protocol.toUpperCase()];
    if (value('tool')==='iperf3') values.push(value('duration')+' s',value('streams')+' 流');
    else values.push(value('count')+(value('tool')==='mtr'?' 轮':' 次'));
    if (protocol!=='icmp') values.push('端口 ' + value('port'));
    summary.replaceChildren(muted('配置'),ep(1),controls.get('reverse').checked && value('tool')==='iperf3' ? '←' : '→',
      custom ? measurementText(right,maskAddresses) || '自定义 IP' : ep(2),muted(values.filter(Boolean).join(' · ')),
      node('span',{},consoleCard.hidden?'修改配置':'收起配置',icon('chevron')));
  }
  mask.addEventListener('change',() => changeMask(mask.firstChild.checked));
  function changeMask(checked) {
    maskTouched = true;
    maskAddresses = checked;
    mask.firstChild.checked = checked;
    remember('mask_export',checked);
    resetSearch();
    renderNodes();
    update();
    renderSnapshot();
  }
  function value(name) {
    return controls.get(name).value;
  }
  function selected(i) {
    return nodes?.find((n) => key(n) === value(`node${i}`));
  }
  function key(n) {
    return `${n.agent_id}/${n.instance_id || ""}`;
  }
  function options(select, items) {
    const old = new Map([...select.options].map(option => [option.value, option]));
    const desired = items.map(([v, t]) => {
      const fresh = node("option", { value: v }, t), existing = old.get(v);
      return existing ? patch(existing, fresh) : fresh;
    });
    if (select.hidden && select.dataset.resourceKind) select.querySelector("button")?.remove();
    else if (!select.querySelector("button")) select.prepend(node("button", { type: "button", tabindex: "-1" }, node("selectedcontent")));
    for (const option of [...select.options]) if (!desired.includes(option)) option.remove();
    desired.forEach((option, index) => { if (select.options[index] !== option) select.insertBefore(option, select.options[index] || null); });
  }
  function regionOf(id) {
    const agent = regionAgents.find(agent => agent.id === id);
    return agent?.labels?.region_code || agent?.region_code || "";
  }
  function nodeLabel(n) {
    const region = regionOf(n.agent_id);
    // The diagnostic identity remains agent_id/instance_id. Only the shared
    // name component receives the host ID used by the existing region API.
    const label = nodeName(ctx, { id: n.agent_id,
      name: `${measurementText(n.name, maskAddresses)}${n.instance_id ? " · 共享实例" : ""}`,
      region_code: region });
    if (typeof n.online === 'boolean') label.dataset.status = n.online ? 'online' : 'offline';
    label.dataset.diagnosticNode = key(n);
    label.dataset.regionCode = region;
    return label;
  }
  async function loadRegions() {
    if (readingRegions || denied) return;
    const epoch = accessEpoch;
    readingRegions = true;
    try {
      const agents = await ctx.api("/agents");
      if (!ctx.current() || epoch !== accessEpoch) return;
      regionError = "";
      const regions = list => list.map(n => `${n.id}/${n.labels?.region_code || n.region_code}`).join(",");
      const regionsChanged = regions(agents) !== regions(regionAgents);
      regionAgents = agents;
      renderManagementOrder();
      refreshRegionLabels();
      if (regionsChanged) archive.nodesChanged();
    } catch (error) {
      if (epoch !== accessEpoch || canceledRead(error)) return;
      if (ctx.current()) regionError = networkDiagnosticError(error);
      if (ctx.current() && [401, 403].includes(error.status)) {
        regionAgents = [];
        refreshRegionLabels();
      }
      if (ctx.current()) renderManagementOrder();
    } finally { readingRegions = false; }
  }
  function refreshRegionLabels() {
    for (const i of [1, 2]) {
      // Update option content in place: keep the open picker, focus, selected
      // value and address controls intact while region resolution completes.
      for (const label of controls.get(`node${i}`).querySelectorAll("option [data-diagnostic-node]")) {
        const n = nodes?.find(n => key(n) === label.dataset.diagnosticNode);
        if (!n) continue;
        const fresh = nodeLabel(n);
        if (label.dataset.regionCode !== fresh.dataset.regionCode) patch(label, fresh);
      }
    }
    syncSelectedNodeLabels();
    update();
    renderSnapshot();
  }
  function syncSelectedNodeLabels(changed = []) {
    for (const i of [1, 2]) {
      const n = selected(i), content = controls.get(`node${i}`).querySelector("selectedcontent");
      if (!n || !content) continue;
      const fresh = nodeLabel(n), old = content.querySelector("[data-diagnostic-node]");
      // Native selectedcontent clones on selection, but does not follow a
      // descendant's asynchronous region update in supported Chromium builds.
      if (changed.includes(controls.get(`node${i}`)) || old?.dataset.diagnosticNode !== fresh.dataset.diagnosticNode ||
          old?.dataset.regionCode !== fresh.dataset.regionCode || old?.textContent !== fresh.textContent)
        content.replaceChildren(fresh);
    }
  }
  const addressChoices = new Map();
  function addressText(address) {
    const text = measurementText(address, maskAddresses);
    // Prefer a break between IPv6 groups without changing the copied value.
    return node("code", { dir: "ltr" }, text.split(/(?<=:)(?!:)/).map((part, i) => i ? [node("wbr"), part] : part));
  }
  function addresses(i) {
    const n = selected(i);
    const select = controls.get(`address${i}`);
    const previous = addressChoices.get(i);
    const old = previous?.key === value(`node${i}`) && previous.choices.find(item => item.address === select.value);
    const choices = diagnosticAddresses(n, regionAgents.find(agent => agent.id === n?.agent_id));
    addressChoices.set(i, { key: value(`node${i}`), choices });
    const current = choices.find(item => old?.useNodeIP
      ? item.useNodeIP && item.address.includes(":") === old.address.includes(":")
      : item.address === old?.address);
    options(select, [
      ["", n && !choices.length ? "暂无地址" : "自动"],
      ...choices.map(({ address, manualOnly }) => [address, node("span", { className: "a-tools-ip" },
        badge(address.includes(":") ? "IPv6" : "IPv4"),
        addressText(address),
        manualOnly && muted("网卡"))]),
    ]);
    select.options[0].hidden = choices.length > 0;
    select.value = current?.address || choices.find(item => !item.manualOnly)?.address || "";
    select.disabled = !choices.length;
  }
  const addressFamily = address => address.includes(":") ? "IPv6" : "IPv4";
  function follow(address) {
    if (!validMeasurementIP(address)) return;
    family = addressFamily(address);
    if (preferences.get("family") !== family) remember("family", family);
  }
  function matchAddresses(preferred = "", explicit = false) {
    const side = i => ({ address: value(`address${i}`), choices: addressChoices.get(i)?.choices || [] });
    const custom = value("target_mode") === "ip";
    const target = value("target_ip").trim();
    if (explicit) follow(preferred);
    if (custom && validMeasurementIP(target) && !explicit) follow(target);
    if (family) {
      for (const i of custom ? [1] : [1, 2]) {
        const sideInfo = side(i);
        if (sideInfo.address && addressFamily(sideInfo.address) === family) continue;
        const candidate = sideInfo.choices.find(item => !item.manualOnly && addressFamily(item.address) === family);
        if (candidate) controls.get("address" + i).value = candidate.address;
      }
      return;
    }
    if (custom && !validMeasurementIP(target)) return;
    const right = custom ? { address: target, choices: [{ address: target }] } : side(2);
    const [a, b] = matchDiagnosticAddresses(side(1), right, preferred);
    if (a) controls.get("address1").value = a.address;
    if (b && !custom) controls.get("address2").value = b.address;
  }
  function syncAddressFamily(preferred, explicit = false) {
    matchAddresses(preferred, explicit);
    update();
    if (["traceroute", "mtr"].includes(value("tool"))) {
      controls.get("size").value = Math.max(Number(value("size")), Number(controls.get("size").min));
    }
  }
  function update(event) {
    toolSegments.sync();
    targetSegments.sync();
    syncSelectedNodeLabels(event?.target ? [event.target] : []);
    const custom = value("target_mode") === "ip";
    n2.hidden = a2.hidden = custom;
    customIP.hidden = !custom;

    syncTargetVisibility();
    externalHint.hidden = !custom || value("tool") !== "iperf3";
    swap.hidden = custom;
    const t = value("tool"),
      p = value("protocol"),
      trace = ["traceroute", "mtr"].includes(t);
    protocol.hidden = t === "ping";
    protocolSegments?.sync();
    count
      .querySelector(".a-field-label")
      ?.replaceChildren(
        t === "mtr" ? "轮数" : t === "traceroute" ? "每跳探测" : "次数",
      );
    if (t === "mtr") controls.get("count").removeAttribute("max");
    else controls.get("count").max = "100";
    provider.hidden = !trace;
    hops.hidden = !trace;
    port.hidden = p === "icmp";
    controls.get("port").min = t === "iperf3" ? 1024 : 1;
    duration.hidden = streams.hidden = t !== "iperf3";
    count.hidden = interval.hidden = timeout.hidden = t === "iperf3";
    size
      .querySelector(".a-field-label")
      ?.replaceChildren(
        t === "ping"
          ? "ICMP 负载（字节）"
          : trace
            ? "总包长（字节）"
            : p === "udp"
              ? "UDP 数据报（字节）"
              : "缓冲区（字节）",
      );
    controls.get("size").min =
      t === "ping"
        ? 0
        : trace
          ? (value("address1").includes(":") ? (p === "udp" ? 22 : 20) : 0) +
            (p === "tcp" ? 44 : 28)
          : p === "udp"
            ? 16
            : 1;
    controls.get("size").max =
      t === "ping" ? 1400 : trace ? 1500 : p === "udp" ? 1400 : 1048576;
    both.hidden = t === "iperf3" || custom;
    both.textContent = "双向";
    const pair = custom ? [selected(1)] : [selected(1), selected(2)];
    const sourceSupportsReverse = Boolean(pair[0]?.capabilities?.tools?.iperf3?.reverse);
    const reverse = controls.get("reverse");
    reverseTest.hidden = t !== "iperf3";
    reverse.disabled = !sourceSupportsReverse;
    if (!sourceSupportsReverse) reverse.checked = false;
    reverse.title = sourceSupportsReverse ? "" : "来源节点未上报反向测速能力";
    bandwidth.hidden = t !== "iperf3";
    controls.get("bandwidth").setCustomValidity(t === "iperf3" && Number(value("bandwidth")) > 0 && Number(value("bandwidth")) < 1000 ? "带宽为 0 或 1000–100000000 bit/s" : "");
    updateSummary(custom);
    const reports = new Map();
    let blocked = pair.some(n => !n);
    for (const n of pair.filter(Boolean)) {
      const reasons = reports.get(n.agent_id)?.reasons || new Set();
      reports.set(n.agent_id, {node:n,reasons});
      const toolName = trace ? "nexttrace" : t;
      const capability = n.capabilities?.tools?.[toolName];
      const errors = [];
      if (!n.online) errors.push("节点离线");
      if (!capability?.auto_install && (!capability?.version || capability.error))
        errors.push(capability?.error || "请升级 Agent 并准备诊断工具");
      if (trace) {
        const lookup = n.capabilities?.providers?.[value("provider")] ?? "未上报查询能力";
        if (lookup) errors.push(lookup);
      }
      if (errors.length) blocked = true;
      for (const error of errors) reasons.add(error);
      if (capability?.auto_install) reasons.add("开始后自动安装 " + (trace ? "NextTrace" : toolName));
    }
    const sameNode = !custom && pair[0] && pair[0].agent_id === pair[1]?.agent_id;
    const targetAddress = custom ? value("target_ip").trim() : value("address2");
    const invalidIP = custom && targetAddress !== "" && !validMeasurementIP(targetAddress);
    ipError.hidden = !invalidIP;
    const input = controls.get("target_ip");
    input.setCustomValidity(invalidIP ? ipError.textContent : "");
    input.setAttribute("aria-invalid", String(invalidIP));
    if (invalidIP) input.setAttribute("aria-describedby", ipError.id);
    else input.removeAttribute("aria-describedby");
    const sourceAddress = value("address1");
    const canonical = ip => ip.includes(":") ? new URL(`http://[${ip}]/`).hostname : ip;
    let addressIssue = "";
    if (!invalidIP && sourceAddress && targetAddress) {
      const missing = family && [sourceAddress, targetAddress].findIndex(ip => addressFamily(ip) !== family);
      if (custom && addressFamily(sourceAddress) !== addressFamily(targetAddress)) addressIssue = "来源节点与目标 IP 必须使用同一地址族";
      else if (family && missing >= 0) addressIssue = `${missing ? "目标" : "来源"}节点仅支持 ${addressFamily(missing ? targetAddress : sourceAddress)}`;
      else if (addressFamily(sourceAddress) !== addressFamily(targetAddress)) addressIssue = "两端必须使用同一地址族";
      else if (!sameNode && canonical(sourceAddress) === canonical(targetAddress)) addressIssue = "两端探测 IP 相同，请选择不同地址";
    }
    const notes = [...reports.values()].filter(item => item.reasons.size).map(({node:n,reasons}) =>
      node("div", {className:"a-tools-readiness-row"}, nodeName(ctx,{id:n.agent_id,name:measurementText(n.name,maskAddresses),region_code:regionOf(n.agent_id)}),
        node("span", {}, measurementText([...reasons].join("、"),maskAddresses))));
    if (sameNode || addressIssue) notes.push(node('span',{className:'a-field-error'},sameNode?'来源端与目标端相同':addressIssue));
    for (const i of [1,2]) {
      const control = controls.get((sameNode ? 'node' : 'address') + i);
      for (const field of [controls.get('node'+i),controls.get('address'+i)]) {
        const invalid = field === control && Boolean(sameNode || addressIssue) && (!custom || i===1);
        field.setAttribute('aria-invalid',String(invalid));
        if (invalid) field.setAttribute('aria-describedby',capability.id);
        else field.removeAttribute('aria-describedby');
      }
    }
    capability.replaceChildren(...notes);
    capability.hidden = !notes.length;
    const busy = [...active.values()].find(session => {
      const ids = [session.request.node1.agent_id,session.request.node2.agent_id,...(session.reserved_agents || [])];
      return pair.some(n => n && ids.includes(n.agent_id));
    });
    forward.textContent = !busy ? '开始测试' : measurementRunState(busy) === 'stopping' ? '停止中...' : '测量中...';
    forward.disabled = both.disabled = Boolean(busy) || denied || !nodes || creating || blocked || sameNode || !sourceAddress ||
      !targetAddress || invalidIP || Boolean(addressIssue) || !ctx.can("tasks.execute");
  }
  controls.get("tool").addEventListener("change", () => {
    const t = value("tool");
    if (!restoringTool && !requestedID) { toolTouched = true; ctx.preferences?.patch("network-tools", {tool:t}); }
    options(
      controls.get("protocol"),
      (t === "ping"
        ? ["icmp"]
        : t === "iperf3"
          ? ["tcp", "udp"]
          : ["icmp", "tcp", "udp"]
      ).map((p) => [p, p.toUpperCase()]),
    );
    const savedProtocol = preferences.get("protocol_"+t);
    if ([...controls.get("protocol").options].some(option => option.value === savedProtocol)) controls.get("protocol").value = savedProtocol;
    if (t === "ping") protocol.querySelector(".a-field-segments")?.replaceChildren();
    else if (protocolSegments) protocolSegments.rebuild();
    else protocolSegments = segmentedField(protocol, "诊断协议");
    if (picker.matches(':popover-open')) picker.hidePopover();
    controls.get("count").value = t === "traceroute" ? 3 : t === "mtr" ? 100 : 5;
    controls.get("size").value = t === "iperf3" ? 131072 : t === "traceroute" ? 28 : 64;
    controls.get("port").value = t === "iperf3" ? 5201 : 80;
    applyProtocol();
    dismissHistoryError?.();
    historyError = "";
    renderSnapshot();
    void loadResults();
  });
  function applyProtocol() {
    if (value("tool") === "iperf3")
      controls.get("size").value = value("protocol") === "udp" ? 1200 : 131072;
    if (value("tool") === "traceroute") {
      const ipv6 = value("address1").includes(":"), p = value("protocol");
      controls.get("size").value = (p === "tcp" ? 44 : 28) + (ipv6 ? p === "udp" ? 22 : 20 : 0);
      controls.get("port").value = p === "udp" ? 33494 : 80;
    }
    update();
  }
  controls.get("protocol").addEventListener("change", () => {
    remember("protocol_"+value("tool"),value("protocol"));
    applyProtocol();
  });
  for (const name of ["provider","target_mode","node1","node2"])
    controls.get(name).addEventListener("change", () => remember(name,value(name)));
  for (const i of [1, 2]) {
    controls.get(`node${i}`).addEventListener("change", () => {
      addresses(i);
      syncAddressFamily(value(`address${3 - i}`));
    });
    controls.get(`address${i}`).addEventListener("change", () => syncAddressFamily(value(`address${i}`), true));
  }
  controls.get("target_mode").addEventListener("change", () => syncAddressFamily(value("address1")));
  form.addEventListener("change", update);
  form.addEventListener('input',update);
  customIP.addEventListener("input", () => syncAddressFamily(value("target_ip").trim(), true));
  controls.get("target_ip").addEventListener("focus", () => { controls.get("target_ip").type = "text"; });
  function syncTargetVisibility() {
    const input = controls.get("target_ip");
    input.type = maskAddresses && document.activeElement !== input && validMeasurementIP(input.value.trim()) ? "password" : "text";
  }
  controls.get("target_ip").addEventListener("blur", syncTargetVisibility);
  function renderNodes() {
    if (!nodes) return;
    for (const i of [1, 2]) {
      const select = controls.get(`node${i}`),
        old = preferences.get("node"+i) ?? select.value;
      options(select, [
        ["", "未选择"],
        ...orderNodesBySavedOrder(nodes.map(n => ({ id: n.agent_id, diagnostic: n })), ordering.ids()).map(({ diagnostic: n }) => [
          key(n),
          nodeLabel(n),
        ]),
      ]);
      select.value = nodes.some(n => key(n) === old) ? old : "";
      if (old && !select.value) remember("node"+i, "");
      addresses(i);
    }
    syncAddressFamily();
  }
  async function loadNodes(background = false) {
    if (readingNodes || denied) return;
    const epoch = accessEpoch;
    readingNodes = true;
    try {
      const data = await ctx.api("/network-diagnostics/nodes");
      if (!ctx.current() || epoch !== accessEpoch) return;
      dismissNodeError?.();
      nodeReadError = "";
      const nextNodes = JSON.stringify(data);
      if (nextNodes === nodesSnapshot) return;
      nodesSnapshot = nextNodes;
      nodes = data;
      renderNodes();
      archive.nodesChanged(true);
    } catch (e) {
      if (ctx.current()) {
        if (epoch !== accessEpoch || canceledRead(e)) return;
        if (e.status === 401 || e.status === 403) {
          nodes = undefined;
          nodesSnapshot = undefined;
          historyError = networkDiagnosticError(e);
          denyResults(); renderSnapshot();

        }
        const message = networkDiagnosticError(e);
        if (!form.hidden && (!background || nodeReadError !== message)) dismissNodeError = showFeedback(message);
        nodeReadError = message;
        update();
      }
    } finally { readingNodes = false; }
  }
  async function submit(bidirectional) {
    if (creating || forward.disabled || (bidirectional && both.hidden)) return;
    const endpoint = (i) => ({
      agent_id: selected(i)?.agent_id,
      instance_id: selected(i)?.instance_id || "",
      name: selected(i)?.name,
      address: value(`address${i}`),
      ...(addressChoices.get(i)?.choices.some(item => item.useNodeIP && item.address === value(`address${i}`))
        ? { use_node_ip: true } : {}),
    });
    const parameters = Object.fromEntries(
      [
        "tool",
        "protocol",
        "provider",
        "count",
        "interval_ms",
        "timeout_ms",
        "max_hops",
        "size",
        "port",
        "duration",
        "streams",
      ].map(k => {
        // Keep drafts across tools, but do not validate or send a hidden
        // field's stale draft. A collapsed advanced section is still active.
        const inactive = controls.get(k).closest('.a-field')?.hidden;
        const current = inactive ? defaults.get(k) : value(k);
        return [k, ['tool','protocol','provider'].includes(k) ? current : Number(current)];
      }),
    );
    parameters.bandwidth = parameters.tool === "iperf3" ? Number(value("bandwidth")) : 0;
    if (parameters.tool === "iperf3" && controls.get("reverse").checked) parameters.reverse = true;
    const body = {
      target_mode: value("target_mode"),
      node1: endpoint(1),
      node2:
        value("target_mode") === "ip"
          ? {
              agent_id: "",
              instance_id: "",
              name: "",
              address: value("target_ip").trim(),
            }
          : endpoint(2),
      parameters,
      bidirectional,
    };
    const signature = JSON.stringify(body);
    if (!pending || pending.signature !== signature)
      pending = {
        signature,
        body: { ...body, request_id: requestID() },
      };
    const invalid = [...form.elements].find(control => control.willValidate && !control.closest(".a-field[hidden]") && !control.validity.valid);
    if (invalid) {
      if (consoleCard.hidden) { consoleCard.hidden = false; layoutConsole(); }
      if (extra.contains(invalid)) setAdvanced(true);
      invalid.reportValidity();
      return;
    }
    creating = true;
    update();
    try {
      const started = await ctx.api("/network-diagnostics", {
        method: "POST",
        body: pending.body,
      });
      if (started?.id && !terminal(started.state)) active.set(started.id,started);
      pending = null;
      if (!ctx.current()) return;
      showFeedback('测试已启动','ok');
      saveRecordField("record",body.parameters.tool,"");
      if (started?.id && started.request && value('tool') === body.parameters.tool) {
        history = [started,...history.filter(item=>item.id !== started.id)];
        renderSnapshot();
      }
      await loadResults();
    } catch (e) {
      if (ctx.current()) {
        reportError(e);
        await loadResults();
      }
    } finally {
      creating = false;
      if (ctx.current()) update();
    }
  }
  const pendingActions = new Set();
  function action(session) {
    const retry = ['failed','canceled'].includes(session.state);
    if (!retry && (terminal(session.state) || session.state === 'cleanup_pending')) return null;
    const id = encodeURIComponent(session.id);
    const stopping = measurementRunState(session) === 'stopping';
    return button(retry ? '重试' : '停止',async event => {
      const control = event.currentTarget;
      if (pendingActions.has(session.id)) return;
      pendingActions.add(session.id);
      control.disabled = true;
      try {
        if (retry) await ctx.api(`/tasks/${id}/retry`,{method:'POST',body:{}});
        else await ctx.api(`/network-diagnostics/${id}/stop`,{method:'POST'});
        if (!ctx.current()) return;
        if (retry) saveRecordField('record',session.request.parameters.tool,'');
        if (!form.hidden) showFeedback(retry ? '已提交重试' : '已请求停止测量','ok');
        await Promise.allSettled([retry && loadNodes(),loadResults(),loadPinned()]);
      } catch (error) { reportError(error); }
      finally {
        pendingActions.delete(session.id);
        if (displayed?.id === session.id && measurementRunState(displayed) !== 'stopping') {
          const current = head.querySelector('.a-tools-action');
          if (current) current.disabled = !ctx.can('tasks.execute');
        }
      }
    },{className:retry?'a-tools-action':'a-tools-action a-tools-stop',disabled:stopping || pendingActions.has(session.id) || !ctx.can('tasks.execute')});
  }
  const duplicates = new Set();
  function endpoints(session) {
    const req = session.request;
    const label = ep => {
      const address = measurementText(ep.address,maskAddresses);
      if (!ep.agent_id) return node('span',{},address || '自定义 IP');
      const name = measurementNodeName(ep,maskAddresses);
      const el = nodeName(ctx,{id:ep.agent_id,name,region_code:regionOf(ep.agent_id) || session.regions?.[ep.agent_id]});
      el.title = address;
      if (duplicates.has(name)) el.querySelector('strong').append(muted(` · ${address} · ${measurementText(key(ep),maskAddresses)}`));
      return el;
    };
    const [from,to] = req.parameters.reverse ? [req.node2,req.node1] : [req.node1,req.node2];
    return [label(from),muted(req.bidirectional ? '↔' : '→'),label(to)];
  }
  function render(session) {
    const changed = displayed?.id !== session?.id;
    displayed = session;
    if (!session) {
      exportImage.remove();
      head.replaceChildren();
      recent.hidden = true;
      if (picker.matches(':popover-open')) picker.hidePopover();
      results.removeAttribute('data-record');
      results.replaceChildren(historyError ? button('重新读取',refresh) : (historyTool === value('tool') ? empty('暂无测量记录') : loadingTable(['测量记录'],'测量记录')));
      return;
    }
    const req = session.request, p = req.parameters, tool = p.tool;
    const server = session.results?.[session.id+'-server'];
    if (changed) {
      view = {};
      serverInfo = node('details',{className:'a-query-options'},node('summary',{},'服务端诊断'));
    }
    view.reverse = recordViews.get('reverse_'+tool) === session.id;
    const stamp = measurementTime(session.created_at);
    const today = measurementTime(Date.now()).slice(0,10);
    const short = stamp.slice(0,10) === today ? stamp.slice(11) : stamp.slice(5,16);
    const title = tool === 'iperf3' ? `iperf3 ${p.protocol.toUpperCase()}` : controls.get('tool').selectedOptions[0].text;
    const status = diagnosticStatus(session);
    const state = status === '回收失败' ? 'failed' : status === '等待回收' ? 'cleanup_pending' : status === '未到达' ? 'unreached' : measurementRunState(session);
    const time = node('time',{datetime:session.created_at,title:stamp},short);
    const header = [node('h2',{},title,tool !== 'iperf3' && muted(p.protocol.toUpperCase())),
      node('div',{className:'mr-endpoints'},endpoints(session)),
      node('span',{className:'mr-family'},addressFamily(req.node1.address)),time,
      node('span',{className:'mr-status','data-state':state},status),action(session)];
    // Keep the trigger and its open top-layer panel mounted across polling.
    for (const el of [...head.children]) if (el !== recent) el.remove();
    head.prepend(...header.slice(0,3));
    head.append(...header.slice(3).filter(Boolean));
    recent.hidden = false;
    if (!landscape.matches && recent.parentElement !== head) time.before(recent);
    const report = measurementReport(session,{
      view, masked:()=>maskAddresses, preferences, remember,
      directionChanged:reverse=>saveRecordField('reverse',tool,reverse ? session.id : ''),
    });
    details = measurementParameters(req,maskAddresses,session.byte_limit);
    details.id = 'diagnostic-params';
    details.hidden = recordViews.get('parameters_'+tool) !== session.id;
    toggleParams.setAttribute('aria-expanded',String(!details.hidden));
    serverInfo.hidden = !server?.stderr;
    serverInfo.querySelector('pre')?.remove();
    if (server?.stderr) serverInfo.append(code(measurementText(redactDiagnostic(server.stderr),maskAddresses)));
    exportImage.disabled = exportingImages.has(session.id);
    if (changed) {
      results.dataset.record = session.id;
      footer.replaceChildren(toggleParams);
      results.replaceChildren(head,report,details,serverInfo,footer);
      if (landscape.matches) forward.before(exportImage);
      else footer.append(exportImage);
    } else {
      const previous = results.querySelector('.mr-body');
      const focused = previous.contains(document.activeElement) && [...previous.querySelectorAll('button,[tabindex]')].indexOf(document.activeElement);
      const scroll = previous.querySelector('.mr-scroll')?.scrollLeft;
      previous.replaceWith(report);
      results.querySelector('.mr-params').replaceWith(details);
      if (scroll && report.querySelector('.mr-scroll')) report.querySelector('.mr-scroll').scrollLeft = scroll;
      if (typeof focused === 'number') report.querySelectorAll('button,[tabindex]')[focused]?.focus({preventScroll:true});
    }
  }
  // The current tool's 30-row history cannot tell us whether another tool
  // already holds an endpoint (notably after a reload or in another tab).
  async function loadPeerActivity() {
    if (denied || checkingPeers) return;
    const epoch = accessEpoch;
    checkingPeers = true;
    try {
      const previous = [...active.values()];
      const sessions = await ctx.api('/network-diagnostics?exclude_topology_probes=true&view=activity');
      if (ctx.current() && !denied && epoch === accessEpoch) {
        const tool = value('tool');
        const peers = sessions.filter(session => session.request.parameters.tool !== tool && !terminal(session.state));
        const ids = new Set(peers.map(peer => peer.id));
        let released = false;
        for (const item of previous) {
          // Never release a newer reservation that arrived while this read was pending.
          if (item.request.parameters.tool !== tool && active.get(item.id) === item && !ids.has(item.id)) {
            active.delete(item.id);
            released = true;
          }
        }
        for (const peer of peers) active.set(peer.id,peer);
        update();
        if (released) void archive.refresh();
      }
    } catch (error) {
      if (ctx.current() && epoch === accessEpoch && !canceledRead(error) && [401,403].includes(error.status)) {
        historyError = networkDiagnosticError(error);
        denyResults();
        renderSnapshot();
        reportError(error);
      }
    } finally { checkingPeers = false; }
  }
  async function loadResults(background = false, selectionOnly = false) {
    // Polls yield to an active read, but navigation and writes always replace it.
    if (!ctx.current() || denied || (background && resultsController)) return;
    const epoch = accessEpoch;
    const seq = ++resultsSeq;
    resultsController?.abort();
    resultsController = new AbortController();
    const signal = AbortSignal.any([ctx.signal, resultsController.signal]);
    const requestedTool = value("tool");
    const current = () => !signal.aborted && ctx.current() && seq === resultsSeq && epoch === accessEpoch && requestedTool === value("tool");
    const finish = beginRead(ctx, '测量记录', results, {background, signal});
    try {
      const query = new URLSearchParams({tool:requestedTool, exclude_topology_probes:'true', view:'summary'});
      const known = new Map();
      if (background && historyTool === requestedTool) {
        for (const item of history) {
          if (terminal(item.state) && item.results && known.size < 30) known.set(item.id,item);
        }
        if (known.size) query.set('known_terminal_ids',[...known.keys()].join(','));
      }
      const data = selectionOnly ? history.slice() : await ctx.api(`/network-diagnostics?${query}`, {signal});
      if (!current()) return;
      // The returned list is authoritative for grants, retention and ordering.
      // Reuse only immutable results with the same owner, timestamp and projection.
      for (const item of data) {
        const prior = known.get(item.id);
        if (prior && prior.owner_id === item.owner_id && prior.state === item.state &&
            prior.created_at === item.created_at && !Object.keys(item.results || {}).length) {
          item.results = prior.results;
          item.summary_only = prior.summary_only;
        }
      }
      const finished = data.some(session => active.has(session.id) && terminal(session.state));
      for (const [id,session] of active) if (session.request.parameters.tool === requestedTool) active.delete(id);
      for (const session of data) if (!terminal(session.state)) active.set(session.id,session);
      update();
      if (finished) void archive.refresh();
      history = data;
      historyTool = requestedTool;
      // Active reports are already complete. Resolve just the selected
      // historical report; stale selections fall back to the latest row.
      const choice = recordChoices.get(requestedTool);
      const selected = data.find(item => item.id === choice) || data[0];
      if (selected?.summary_only && selected.id !== pinned?.id) {
        try {
          const detail = await ctx.api(`/network-diagnostics/${encodeURIComponent(selected.id)}`, {signal});
          if (!current()) return;
          if (detail.id !== selected.id || detail.owner_id !== selected.owner_id || detail.created_at !== selected.created_at ||
              detail.request.parameters.tool !== requestedTool || detail.state !== selected.state) return;
          data[data.indexOf(selected)] = detail;
        } catch (error) {
          if (!current()) return;
          if (error.status !== 404) throw error;
          data.splice(data.indexOf(selected),1);
        }
      }
      dismissHistoryError?.();
      historyError = "";
      renderSnapshot();
    } catch (e) {
      // An invalidation with no replacement is picked up by the next 2s poll.
      if (current() && !canceledRead(e)) {
        const message = networkDiagnosticError(e);
        if (!form.hidden && (!background || historyError !== message)) dismissHistoryError = showFeedback(message);
        historyError = message;
        if (e.status === 401 || e.status === 403) {
          denyResults();
        }
        renderSnapshot();
      }
    } finally {
      finish();
      if (seq === resultsSeq) resultsController = undefined;
    }
  }
  function denyResults() {
    archive.deny();
    active.clear();
    denied = true;
    accessEpoch++;
    nodes = undefined;
    nodesSnapshot = undefined;
    regionAgents = [];
    renderManagementOrder();
    for (const name of ["node1", "node2", "address1", "address2"])
      options(controls.get(name), [["", "请选择"]]);
    history = [];
    pinned = undefined;
    recordChoices.clear();
    rows.replaceChildren();
    recordOptions = '';
    snapshot = undefined;
    update();
  }
  function renderSnapshot() {
    const all = pinned ? [pinned,...history.filter(item=>item.id !== pinned.id)] : history;
    const t = value('tool');
    const data = all.filter(item=>item.request.parameters.tool === t)
      .sort((a,b)=>new Date(b.created_at)-new Date(a.created_at));
    const choice = recordChoices.get(t), selected = data.find(item=>item.id === choice) || data[0];
    if (historyTool === t && !historyError && choice && !data.some(item=>item.id === choice)) saveRecordField('record',t,'');
    const regions = item => [regionOf(item.request.node1.agent_id),regionOf(item.request.node2.agent_id)];
    const items = data.map(item => ({
      id:item.id,created_at:item.created_at,request:item.request,regions:regions(item),
      status:measurementUnreached(item) ? 'unreached' : measurementRunState(item), core:item.state === 'succeeded' ? recentMetric(item) : diagnosticStatus(item),
    }));
    const signature = JSON.stringify([t,maskAddresses,selected?.id,items]);
    if (signature !== recordOptions) {
      const names = new Map();
      duplicates.clear();
      for (const {request} of items) for (const ep of [request.node1,request.node2]) {
        if (!ep.agent_id) continue;
        const name = measurementNodeName(ep,maskAddresses);
        if (names.has(name) && names.get(name) !== key(ep)) duplicates.add(name);
        names.set(name,key(ep));
      }
      const list = items.map((entry,i) => {
        const {node1,node2,parameters} = entry.request;
        const stamp = measurementTime(entry.created_at);
        const row = measurementRow({...entry,tool:t,protocol:parameters.protocol},stamp.slice(5,16),endpoints(data[i]),entry.core,selected.id === entry.id,() => {
          if (picker.matches(':popover-open')) picker.hidePopover();
          saveRecordField('record',t,i === 0 ? '' : entry.id);
          if (data[i].summary_only) void loadResults(false,true);
          else {
            resultsController?.abort();
            renderSnapshot();
          }
        });
        row.dataset.refreshKey = entry.id;
        row.title = `${stamp} · ${parameters.protocol.toUpperCase()}`;
        const addresses = [node1,node2].map(ep=>measurementText(ep.address,maskAddresses));
        row.dataset.search = [row.textContent,row.title,...addresses].join(' ').toLowerCase();
        return row;
      });
      patch(rows,node('div',{className:rows.className},list));
      search.hidden = list.length <= 4 && !duplicates.size && !search.value;
      filterRecords();
      recent.replaceChildren(node('span',{},'近期',node('span',{},'记录')),String(data.length),icon('chevron'));
      recordOptions = signature;
    }
    if (selected?.summary_only) {
      // Never use a picker projection as a report or keep a removed report.
      if (!data.some(item => item.id === displayed?.id)) {
        snapshot = undefined;
        render(undefined);
      }
      return;
    }
    const next = JSON.stringify([t,maskAddresses,measurementTime(Date.now()).slice(0,10),selected,selected && regions(selected),[...duplicates],historyTool,historyError]);
    if (next !== snapshot) {
      snapshot = next;
      render(selected);
    }
  }
  async function loadPinned() {
    if (!requestedID || denied || readingPinned || (pinnedOpened && !pinned)) return;
    const epoch = accessEpoch;
    readingPinned = true;
    try {
      const data = await ctx.api(
        `/network-diagnostics/${encodeURIComponent(requestedID)}`,
      );
      if (ctx.current() && epoch === accessEpoch) {
        if (data.topology_probe) {
          location.replace("#topology");
          return;
        }
        pinned = data;
        if (!pinnedOpened) {
          pinnedOpened = true;
          controls.get("tool").value = data.request.parameters.tool;
          controls.get("tool").dispatchEvent(new Event("change", { bubbles: true }));
          recordChoices.set(data.request.parameters.tool, data.id);
        }
        renderSnapshot();
      }
    } catch (error) {
      if (ctx.current() && epoch === accessEpoch && !canceledRead(error)) {
        showFeedback(networkDiagnosticError(error));
        if ([401,403].includes(error.status)) { historyError = networkDiagnosticError(error); denyResults(); renderSnapshot(); }
        else if (error.status === 404) {
          pinned = undefined;
          history = history.filter(item => item.id !== requestedID);
          pinnedOpened = true;
          renderSnapshot();
        }
      }
    } finally {
      readingPinned = false;
    }
  }
  const archive = measurementArchive(ctx, {
    nodes: () => nodes, regionOf, remember, preferences, masked: () => maskAddresses,
    changeMask, error: networkDiagnosticError,
    layoutLive(records,tabs) {
      if (tabs && !records) tabs.append(mask);
      else if (mask.parentElement !== toolsRight) toolsRight.prepend(mask);
      mask.hidden = records;
      if (records && picker.matches(':popover-open')) picker.hidePopover();
    },
    live: [form, resultCard],
    reuse(session) {
      const request = session.request, params = request.parameters;
      if (request.nodes?.length > 2) throw new Error('多跳测量不能复用到两端测试');
      const endpoints = request.target_mode === "ip" ? [request.node1] : [request.node1, request.node2];
      const selectedNodes = endpoints.map(ep => nodes?.find(n => key(n) === key(ep)));
      if (selectedNodes.some(n => !n)) throw new Error("原节点或共享实例已不可用");
      if (params.reverse && !selectedNodes[0].capabilities?.tools?.iperf3?.reverse) throw new Error("来源节点不支持反向测速");
      if (landscape.matches && consoleCard.hidden) {
        consoleCard.hidden = false;
        layoutConsole();
      }
      controls.get("tool").value = params.tool;
      controls.get("tool").dispatchEvent(new Event("change"));
      remember("target_mode", request.target_mode || "");
      controls.get("target_mode").value = request.target_mode || "";
      controls.get("target_ip").value = request.target_mode === "ip" ? request.node2.address : "";
      follow(request.node1.address);
      endpoints.forEach((ep, index) => remember("node" + (index + 1), key(ep)));
      renderNodes();
      let changed = false;
      endpoints.forEach((ep, index) => {
        const select = controls.get("address" + (index + 1));
        if ([...select.options].some(o => o.value === ep.address)) select.value = ep.address;
        else changed = true;
      });
      for (const [name, val] of Object.entries(params)) {
        if (controls.has(name) && name !== "reverse") controls.get(name).value = val;
      }
      controls.get("reverse").checked = Boolean(params.reverse);
      remember("provider", params.provider);
      if (params.tool !== "ping") remember("protocol_" + params.tool, params.protocol);
      update();
      saveRecordField("record", params.tool, session.id);
      renderSnapshot();
      const title = params.tool === "iperf3" ? "iperf3 " + params.protocol.toUpperCase() : controls.get("tool").selectedOptions[0].textContent;
      showFeedback(changed ? "原地址已变化，请核对两端地址后再测试" : `已回填 ${title} 参数，请确认后开始测试`, changed ? "warn" : "ok");
    },
  });
  const refresh = () => {
    denied = false;
    return Promise.allSettled([loadNodes(), orderRead.load(), loadRegions(), loadResults(), loadPeerActivity(), loadPinned(), archive.refresh()]);
  };
  void ctx.preferences?.ready().then(() => {
    if (!ctx.current()) return;
    const saved = ctx.preferences.get("network-tools");
    if (!advancedTouched && typeof saved.advanced === "boolean") setAdvanced(saved.advanced);
    if (!maskTouched && typeof saved.mask_export === "boolean") {
      maskAddresses = saved.mask_export;
      mask.firstChild.checked = maskAddresses;
    }
    for (const [key,val] of Object.entries(saved)) if (!touched.has(key)) preferences.set(key,val);
    family = preferences.get("family") || family;
    archive.restore(preferences, requestedID);
    for (const key of ["target_mode","provider"]) if (preferences.has(key)) controls.get(key).value = preferences.get(key);
    renderNodes();
    const selector = controls.get("tool");
    for (const {value:tool} of selector.options) {
      for (const kind of ["record","reverse","parameters"]) {
        const key = kind+"_"+tool;
        if (!saved[key] || touchedRecordFields.has(key)) continue;
        if (kind === "record") {
          if (!requestedID) recordChoices.set(tool,saved[key]);
        } else recordViews.set(key,saved[key]);
      }
    }
    snapshot = undefined;
    renderSnapshot();
    if (!requestedID && !toolTouched && saved.tool !== selector.value && [...selector.options].some(o => o.value === saved.tool)) {
      restoringTool = true;
      selector.value = saved.tool;
      selector.dispatchEvent(new Event("change",{bubbles:true}));
      restoringTool = false;
    } else {
      const protocol = preferences.get("protocol_"+value("tool"));
      if ([...controls.get("protocol").options].some(o => o.value === protocol)) {
        controls.get("protocol").value = protocol; applyProtocol();
      }
      update();
    }
  });
  const changeLayout = () => {
    consoleCard.hidden = landscape.matches;
    layoutConsole();
  };
  for (const media of [landscape,narrow]) media.addEventListener('change',changeLayout,{signal:ctx.signal});
  changeLayout();
  ctx.onRefresh(refresh);
  void refresh();
  poll(ctx, () => {
    const peers = [...active.values()].some(item => item.request.parameters.tool !== value('tool'));
    return Promise.allSettled([loadResults(true), peers && loadPeerActivity()]);
  }, 2000);
  poll(ctx, () => !denied && Promise.allSettled([loadNodes(true), loadPeerActivity(), orderRead.load({background:true})]), 10000);
  poll(ctx, loadRegions, 10000);
  if (requestedID) poll(ctx, loadPinned, 2000);
  function openGrants() {
    const management = resourceField("节点", "grant_node", "", {options:[["","请选择"]]});
    const select = management.querySelector("select");
    const list = node("div", {className:"a-tools-grant-list","aria-live":"polite"});
    const box = ctx.dialog("共享诊断授权", stack(management, list,
      muted("允许使用宿主机网络；iperf3 测速流量计入对应额度。"),
      actions(button("完成", () => box.close(), {tone:"primary"}))), {surface:"a-tools-grants"});
    let dismissGrantError;
    const retry = button("重新读取", () => select.value ? select.dispatchEvent(new Event("change")) : void loadRegions());
    const updateNodes = () => {
      if (!box.open) return;
      const old = select.value;
      options(select, [["","请选择"], ...orderNodesBySavedOrder(regionAgents,ordering.ids())
        .filter(a => a.can_manage !== false && ctx.can("agents.manage",a))
        .map(a => { const label = nodeName(ctx,{...a,name:measurementText(a.name,maskAddresses)}); label.dataset.status = a.status || ""; return [a.id,label]; })]);
      if (old && select.value !== old) {
        select.value = old;
        if (!select.value) { grantEpoch++; list.replaceChildren(); }
      }
      if (!select.value && regionError) {
        dismissGrantError = showFeedback(regionError);
        list.replaceChildren(retry);
      } else if (!select.value) { dismissGrantError?.(); list.replaceChildren(); }
    };
    renderManagementOrder = updateNodes;
    updateNodes();
    void loadRegions();
    select.addEventListener("change", async () => {
      dismissGrantError?.();
      const id = select.value, epoch = ++grantEpoch;
      const current = () => ctx.current() && box.open && epoch === grantEpoch && select.value === id;
      list.replaceChildren();
      if (!id) return;
      list.append(muted("正在读取共享用户…"));
      const base = "/agents/" + encodeURIComponent(id);
      try {
        const [shares, grants] = await Promise.all([ctx.api(base+"/sharing"), ctx.api(base+"/diagnostic-grants")]);
        if (!current()) return;
        const users = shares.shares || [];
        list.replaceChildren(...users.map(user => {
          const row = field(user.display_name || user.username, "grant", Boolean(grants[user.id]?.enabled), {type:"checkbox",role:"switch"});
          const input = row.querySelector("input");
          input.addEventListener("change", async () => {
            const enabled = input.checked, revision = grants[user.id]?.revision || 0;
            input.disabled = true;
            retry.remove();
            try {
              await ctx.api(base + "/diagnostic-grants/" + encodeURIComponent(user.id), {method:"PUT",body:{enabled,revision}});
              grants[user.id] = {enabled,revision:revision + 1};
              if (current()) showFeedback('授权已保存','ok');
              if (ctx.current()) await loadNodes();
            } catch (e) {
              if (current()) {
                input.checked = !enabled;
                if (!canceledRead(e)) dismissGrantError = showFeedback(networkDiagnosticError(e));
                list.append(retry);
              }
            } finally { if (current()) input.disabled = false; }
          });
          return row;
        }));
        if (!users.length) list.append(empty("此节点暂无共享用户"));
      } catch (e) {
        if (!current()) return;
        if (canceledRead(e)) {
          list.replaceChildren(retry);
          return;
        }
        dismissGrantError = showFeedback(networkDiagnosticError(e));
        list.replaceChildren(retry);
      }
    });
    box.addEventListener("close", () => {
      dismissGrantError?.();
      if (renderManagementOrder === updateNodes) { grantEpoch++; renderManagementOrder = () => {}; }
    }, {once:true});
  }
  return node("div", {className:"a-stack a-tools-page"}, archive.tabs, archive.root, form, orderRead.element, resultCard);
}

// Keep actual API identifiers without repeating a wrapped copy of the summary.
export function networkDiagnosticError(error) {
  const text = redactDiagnostic(error?.message || "操作未完成");
  const marker = "\n诊断详情：\n", boundary = text.indexOf(marker);
  if (boundary < 0) return text;
  const summary = text.slice(0, boundary), suffix = error.requestID ? `（请求 ID：${error.requestID}）` : "";
  const details = text.slice(boundary + marker.length);
  const cause = suffix && details.endsWith(suffix) ? details.slice(0, -suffix.length) : details;
  const wrapped = cause.match(/^([a-z][a-z _-]{0,63}): ([\s\S]*)$/);
  if (!wrapped || wrapped[2] !== summary) return text;
  return `${summary}（${wrapped[1]}${error.requestID ? `；请求 ID：${error.requestID}` : ""}）`;
}
