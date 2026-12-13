import { diagnosticAddresses, matchDiagnosticAddresses } from "../modules/agent-address-model.js";
import { panelClockTime } from "./appearance.js";
import { resourceField } from './resource-picker.js';
import { segmentedField } from './preset-picker.js';
import {
  node,
  button,
  actions,
  stack,
  field,
  muted,
  badge,
  notice,
  code,
  table,
} from "./ui.js";
import { patch, poll } from "./live-dom.js";
import { beginRead, loadingTable, readRegion } from "./loading.js";
import { accountStorage } from "../modules/account-storage.js";
import { createNodeOrderSync, orderNodesBySavedOrder } from "../modules/node-order.js";
import { redactDiagnostic } from "../modules/errors.js";
import { nodeName } from "./node-region.js";
import { requestID } from "./request-id.js";
import { networkName, networkKind } from "./nexttrace-format.js";
import { downloadMeasurementImage } from "./network-tools-export.js";

import { measurementNodeName, measurementText, validMeasurementIP } from './network-tools-privacy.js';

const exportingImages = new Set();

const labels = {
  preparing: "准备中",
  running: "执行中",
  ready: "服务端就绪",
  stopping: "停止中",
  cleanup_pending: "等待确认资源回收",
  succeeded: "测量结束",
  failed: "失败",
  canceled: "已停止",
};
const terminal = (state) => ["succeeded", "failed", "canceled"].includes(state);
const number = (value) =>
  value != null && value !== "" && Number.isFinite(Number(value))
    ? Number(value).toLocaleString("zh-CN", { maximumFractionDigits: 3 })
    : "—";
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
  let feedbackMessage = "";
  function showFeedback(message) {
    feedbackMessage = message;
    feedback.textContent = measurementText(message, maskAddresses);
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
    reading = false,
    creating = false,
    snapshot,
    pending,
    grantEpoch = 0;
  const recordStateClass = "a-actions a-tools-record-state";
  const feedback = notice(""),
    results = node("div", { className: "a-tools-results-body" }),
    recordState = node("div", {className:recordStateClass}), recordActions = actions(),
    capability = node("div", {className:"a-tools-readiness", role:"status"});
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
  const recordPicker = resourceField("测量记录", "measurement", "", {
    options: [], searchLabel: "搜索测量记录", "data-resource-kind": "measurement",
  }),
    recordSelect = recordPicker.querySelector("select");
  const recordCurrent = recordPicker.querySelector(".a-resource-current");
  function updateRecordDivider() {
    const record = recordCurrent.querySelector(".a-tools-record");
    if (!record) return;
    const [route, meta] = record.children;
    const routeBox = route.getBoundingClientRect(), metaBox = meta.getBoundingClientRect();
    record.classList.toggle("is-inline", routeBox.height > 0 &&
      routeBox.top < metaBox.bottom && metaBox.top < routeBox.bottom);
  }
  // Content and available width can both change without replacing the picker.
  const recordResize = new ResizeObserver(updateRecordDivider);
  const recordContent = new MutationObserver(updateRecordDivider);
  recordResize.observe(recordCurrent);
  recordContent.observe(recordCurrent, {childList:true,subtree:true});
  ctx.signal.addEventListener("abort", () => {
    recordResize.disconnect();
    recordContent.disconnect();
  }, {once:true});
  recordSelect.addEventListener("change", () => {
    saveRecordField("record", value("tool"), recordSelect.selectedIndex === 0 ? "" : recordSelect.value);
    snapshot = undefined;
    renderSnapshot();
  });
  function f(label, name, value, attrs = {}, makeField = field) {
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
  const n1 = f("来源节点", "node1", "", { options: [["", "选择来源节点"]] }, resourceField),
    n2 = f("目标节点", "node2", "", { options: [["", "选择目标节点"]] }, resourceField);
  const addressOptions = { options:[["", "选择地址"]], disabled:true, searchLabel:"搜索地址", "data-resource-kind":"address" };
  const a1 = f("来源地址", "address1", "", addressOptions, resourceField),
    a2 = f("目标地址", "address2", "", addressOptions, resourceField);
  const targetMode = f("目标类型", "target_mode", "", {
    options: [
      ["", "面板节点"],
      ["ip", "自定义 IP"],
    ],
  });
  const protocolSegments = segmentedField(protocol, "诊断协议");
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
  const duration = f("时长（s）", "duration", 10, {
    type: "number",
    min: 1,
    max: 60,
  });
  const streams = f("并发流", "streams", 1, { type: "number", min: 1, max: 4 });
  const reverseTest = f("反向测速", "reverse", false, {type:"checkbox", role:"switch"});
  const forward = button("开始测试", () => void submit(false), {
      disabled: true,
      tone: "primary",
    }),
    both = button("双向追踪", () => void submit(true), { disabled: true });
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
  const toolbar = node("div", {className:"a-tools-toolbar"}, tool, protocol, targetMode);
  const endpoint = (label, ...fields) => node("div", {className:"a-tools-endpoint"},
    node("h3", {}, label), node("div", {className:"a-tools-addresses"}, fields));
  const extra = node("div", {className:"a-tools-extra",id:"diagnostic-extra",hidden:true}, interval, timeout, size, reverseTest);
  const advanced = button("高级参数", () => {
    advancedTouched = true;
    setAdvanced(extra.hidden);
    ctx.preferences?.patch("network-tools", {advanced:advanced.getAttribute("aria-expanded") === "true"});
  }, {"aria-expanded":"false","aria-controls":extra.id});
  function setAdvanced(open) {
    extra.hidden = !open;
    advanced.setAttribute("aria-expanded", String(open));
  }
  const target = endpoint("节点 2（目标端）", n2, a2, customIP);
  const ipError = node("span", {className:"a-field-error",id:"diagnostic-ip-error",hidden:true}, "请填写有效的 IPv4 或 IPv6 地址");
  customIP.append(ipError);
  target.append(externalHint);
  const form = node("form", {className:"a-tools-form", onsubmit:e => e.preventDefault()},
    toolbar,
    node("section", {className:"nm-list a-tools-test", "aria-label":"测试两端"},
      node("div", {className:"a-tools-pair"}, endpoint("节点 1（来源端）", n1, a1), swap, target),
      node("div", {className:"a-tools-parameters"}, duration, streams, port, count, hops, provider, advanced,
        actions(both, forward)), extra, capability, feedback));
  const resultTitle = node("h2", {}, "测量记录");
  const resultCard = node("section", {className:"nm-list a-tools-results","aria-label":"测量记录"},
    node("header", {className:"a-tools-result-head"}, resultTitle, recordPicker, recordState, recordActions), results);
  recordActions.addEventListener("change", event => {
    if (event.target.name === "export-sensitive") {
      maskTouched = true; maskAddresses = event.target.checked;
      ctx.preferences?.patch("network-tools", {mask_export:maskAddresses});
      renderNodes();
      showFeedback(feedbackMessage);
      update();
      renderSnapshot();
    }
  });
  recordPicker.hidden = true;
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
      regionAgents = agents;
      renderManagementOrder();
      refreshRegionLabels();
    } catch (error) {
      if (epoch !== accessEpoch) return;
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
    const text = measurementText(address, maskAddresses && !recordPicker.hidden);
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
      ["", n && !choices.length ? "暂无地址" : "选择地址"],
      ...choices.map(({ address, manualOnly }) => [address, node("span", { className: "a-tools-ip" },
        badge(address.includes(":") ? "IPv6" : "IPv4"),
        addressText(address),
        manualOnly && muted("网卡"))]),
    ]);
    select.options[0].hidden = choices.length > 0;
    select.value = current?.address || choices.find(item => !item.manualOnly)?.address || "";
    select.disabled = !choices.length;
  }
  function matchAddresses(preferred = "", explicit = false) {
    const side = i => ({ address: value(`address${i}`), choices: addressChoices.get(i)?.choices || [] });
    const custom = value("target_mode") === "ip";
    const target = value("target_ip").trim();
    if (custom && !validMeasurementIP(target)) return;
    const right = custom ? { address: target, choices: [{ address: target }] } : side(2);
    const [a, b] = matchDiagnosticAddresses(side(1), right, preferred);
    // Preserve an explicit choice when the other node cannot match it.
    // The readiness message explains the mismatch instead of undoing the click.
    if (explicit && preferred !== a?.address && preferred !== b?.address) return;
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
    target.querySelector('h3').textContent = custom ? "自定义目标" : "节点 2（目标端）";
    syncTargetVisibility();
    externalHint.hidden = !custom || value("tool") !== "iperf3";
    swap.hidden = custom;
    const t = value("tool"),
      p = value("protocol"),
      trace = ["traceroute", "mtr"].includes(t);
    protocolSegments.sync();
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
    both.hidden = !trace || custom;
    both.textContent = t === "mtr" ? "双向 MTR" : "双向追踪";
    const pair = custom ? [selected(1)] : [selected(1), selected(2)];
    const sourceSupportsReverse = Boolean(pair[0]?.capabilities?.tools?.iperf3?.reverse);
    const reverse = controls.get("reverse");
    reverseTest.hidden = t !== "iperf3";
    reverse.disabled = !sourceSupportsReverse;
    if (!sourceSupportsReverse) reverse.checked = false;
    reverse.title = sourceSupportsReverse ? "" : "来源节点未上报反向测速能力";
    size.hidden = t === "iperf3";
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
    const addressIssue = !invalidIP && sourceAddress && targetAddress &&
      (sourceAddress.includes(":") !== targetAddress.includes(":") ? "两端必须使用同一地址族" :
        !sameNode && sourceAddress === targetAddress ? "两端探测 IP 相同，请选择不同地址" : "");
    const notes = [...reports.values()].filter(item => item.reasons.size).map(({node:n,reasons}) =>
      node("div", {className:"a-tools-readiness-row"}, nodeName(ctx,{id:n.agent_id,name:measurementText(n.name,maskAddresses),region_code:regionOf(n.agent_id)}),
        node("span", {}, measurementText([...reasons].join("、"),maskAddresses))));
    if (sameNode) notes.push(badge("来源端与目标端相同"));
    if (addressIssue) notes.push(muted(addressIssue));
    if (nodeReadError) notes.unshift(notice(measurementText(nodeReadError,maskAddresses),"error"));
    capability.replaceChildren(...notes);
    capability.hidden = !notes.length;
    forward.disabled = both.disabled = denied || !nodes || creating || blocked || sameNode || !sourceAddress ||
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
    protocolSegments.rebuild();
    controls.get("count").value = t === "traceroute" ? 3 : t === "mtr" ? 100 : 5;
    controls.get("size").value = t === "iperf3" ? 131072 : t === "traceroute" ? 28 : 64;
    controls.get("port").value = t === "iperf3" ? 5201 : 80;
    applyProtocol();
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
  customIP.addEventListener("input", () => syncAddressFamily());
  controls.get("target_ip").addEventListener("focus", () => { controls.get("target_ip").type = "text"; });
  function syncTargetVisibility() {
    const input = controls.get("target_ip");
    input.type = maskAddresses && !recordPicker.hidden && document.activeElement !== input && validMeasurementIP(input.value.trim()) ? "password" : "text";
  }
  controls.get("target_ip").addEventListener("blur", syncTargetVisibility);
  function renderNodes() {
    if (!nodes) return;
    for (const i of [1, 2]) {
      const select = controls.get(`node${i}`),
        old = preferences.get("node"+i) ?? select.value;
      options(select, [
        ["", i === 1 ? "选择来源节点" : "选择目标节点"],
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
  async function loadNodes() {
    if (readingNodes || denied) return;
    const epoch = accessEpoch;
    readingNodes = true;
    try {
      const data = await ctx.api("/network-diagnostics/nodes");
      if (!ctx.current() || epoch !== accessEpoch) return;
      nodeReadError = "";
      const nextNodes = JSON.stringify(data);
      if (nextNodes === nodesSnapshot) return;
      nodesSnapshot = nextNodes;
      nodes = data;
      renderNodes();
    } catch (e) {
      if (ctx.current()) {
        if (epoch !== accessEpoch) return;
        nodes = undefined;
        nodesSnapshot = undefined;
        if (e.status === 401 || e.status === 403) {
          historyError = networkDiagnosticError(e);
          denyResults(); renderSnapshot();

        }
        nodeReadError = networkDiagnosticError(e);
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
      ].map((k) => [
        k,
        ["tool", "protocol", "provider"].includes(k)
          ? value(k)
          : Number(value(k)),
      ]),
    );
    parameters.bandwidth = 0;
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
      if (extra.contains(invalid)) setAdvanced(true);
      invalid.reportValidity();
      return;
    }
    creating = true;
    update();
    showFeedback("");
    try {
      await ctx.api("/network-diagnostics", {
        method: "POST",
        body: pending.body,
      });
      pending = null;
      saveRecordField("record",body.parameters.tool,"");
      await loadResults();
    } catch (e) {
      if (ctx.current()) {
        showFeedback(networkDiagnosticError(e));
        await loadResults();
      }
    } finally {
      creating = false;
      if (ctx.current()) update();
    }
  }
  function render(d) {
    resultTitle.hidden = Boolean(d);
    const historyNotice = historyError && actions(notice(measurementText(historyError,maskAddresses),"error"), button("重新读取",refresh));
    if (!d) {
      recordState.replaceChildren();
      recordActions.replaceChildren();
      results.replaceChildren(historyNotice || (historyTool === value("tool") ? muted("暂无测量记录") : loadingTable(["测量记录"], "测量记录")));
      return;
    }
    const req = d.request, params = req.parameters, tool = params.tool;
    const direction = recordViews.get("reverse_"+tool) === d.id ? "reverse" : "forward";
    const showParameters = recordViews.get("parameters_"+tool) === d.id;
    const measurements = Object.values(d.results || {}).filter(r => !r.id.endsWith("-server"));
    const server = d.results?.[d.id + "-server"];
    const reversing = direction === "reverse" && req.bidirectional;
    const selectedResult = measurements.find(r => r.id.endsWith("-reverse") === reversing);
    const stateLabel = labels[d.state] || d.state;
    const serverLabel = server?.cleaned ? "服务端已回收" : server?.state === "ready" ? "服务端就绪" :
      terminal(d.state) || d.state === "cleanup_pending" ? "等待确认资源回收" : "服务端准备中";
    patch(recordState, node("div", {className:recordStateClass},
      badge(stateLabel, stateTone(d.state)),
      req.bidirectional && badge("双向"), params.reverse && badge("反向测速"),
      server && serverLabel !== stateLabel && badge(serverLabel,server.cleaned ? "ok" : "warn"),
      server?.stage === "installing" && selectedResult?.stage !== "installing" && badge("正在安装诊断工具"),
      ...measurementStatus(tool,selectedResult,params)));
    const directions = req.bidirectional && node("div", {className:"a-view-control",role:"group","aria-label":"测量方向"},
      [["forward","去程"],["reverse","回程"]].map(([key,label]) => button(label, () => {
        saveRecordField("reverse",tool,key === "reverse" ? d.id : "");
        renderSnapshot();
      }, {"aria-pressed":String(direction === key)})));
    const stop = !terminal(d.state) && d.state !== "cleanup_pending" && button(d.state === "stopping" ? "停止中" : "停止测量", async event => {
      const control = event.currentTarget;
      control.disabled = true;
      try {
        await ctx.api(`/network-diagnostics/${encodeURIComponent(d.id)}/stop`, {method:"POST"});
        await loadResults();
      } catch (e) { showFeedback(networkDiagnosticError(e)); if (control.isConnected) control.disabled = false; }
    }, {disabled:d.state === "stopping" || !ctx.can("tasks.execute")});
    const retry = ["failed","canceled"].includes(d.state) && button("重试", async event => {
      const control = event.currentTarget;
      control.disabled = true;
      try {
        await ctx.api(`/tasks/${encodeURIComponent(d.id)}/retry`, {method:"POST",body:{}});
        showFeedback("");
        saveRecordField("record",tool,"");
        await Promise.allSettled([loadNodes(), loadResults()]);
      } catch (e) { showFeedback(networkDiagnosticError(e)); }
      finally { if (control.isConnected) control.disabled = false; }
    }, {disabled:!ctx.can("tasks.execute")});
    patch(recordActions, actions(directions,
      field("隐藏 IP", "export-sensitive", maskAddresses, {type:"checkbox",role:"switch"}),
      button("导出图片", async event => {
        const control = event.currentTarget;
        if (exportingImages.has(d.id)) return;
        exportingImages.add(d.id);
        control.disabled = true;
        try {
          await downloadMeasurementImage(d, results, recordActions.querySelector('[name="export-sensitive"]').checked, ctx.current);
        } catch (e) { showFeedback(networkDiagnosticError(e)); }
        finally { exportingImages.delete(d.id); if (control.isConnected) control.disabled = false; }
      }, {disabled:exportingImages.has(d.id)}),
      button("参数", () => { saveRecordField("parameters",tool,showParameters ? "" : d.id); render(d); },
        {"aria-expanded":String(showParameters),"aria-controls":"diagnostic-params"}),
      stop, retry));
    const parameters = showParameters && node("div", {id:"diagnostic-params"},
      table(["参数","设置"], [
        ...(tool === "iperf3" ? [["时长", `${params.duration} s`], ["并发流",params.streams]] :
          [[tool === "mtr" ? "轮数" : "探测次数",params.count], ["间隔",`${params.interval_ms} ms`], ["单次超时",`${params.timeout_ms} ms`]]),
        ...(params.protocol !== "icmp" ? [["目标端口",params.port]] : []),
        ["数据长度",`${params.size} 字节`],
        ...(["traceroute","mtr"].includes(tool) ? [["最大跳数",params.max_hops],["IP 查询",params.provider]] : []),
        ...(d.byte_limit > 0 ? [["共享流量预算",`${number(d.byte_limit / 1048576)} MiB`]] : []),
      ], {paginate:false}));
    const views = measurements.map(r => {
      const reverse = r.id.endsWith("-reverse");
      const lookup = ["traceroute","mtr"].includes(tool) && params.provider !== "disable-geoip" && r.output;
      return node("section", {className:"a-tools-measurement",hidden:reverse !== reversing,"data-refresh-key":r.id,"data-measurement-result":r.id},
        d.state !== "canceled" && (r.error || r.output?.error) && r.error !== "测量已停止" && notice(measurementText(redactDiagnostic(r.error || r.output.error), maskAddresses),"error"),
        node("div", {"data-export-output":"","data-tool":tool,"data-path-status":measurementStatus(tool,r,params).map(tag=>tag.textContent).join(" · ")}, renderOutput(tool,r.output,r.state,params.protocol,maskAddresses)),
        lookup && node("footer", {className:"a-tools-foot"}, muted(querySummary(tool,r.output,params.provider))));
    });
    patch(results, node("div", {className:"a-tools-results-body"}, node("div", {"data-refresh-key":d.id},
      historyNotice, parameters, d.state !== "canceled" && server?.error && server.error !== "测量已停止" && notice(measurementText(redactDiagnostic(server.error), maskAddresses),"error"),
      server?.stderr && node("details", {className:"a-query-options"}, node("summary", {}, "服务端诊断"), code(measurementText(redactDiagnostic(server.stderr), maskAddresses))),
      tool === "iperf3" && req.target_mode !== "ip" && d.state === "failed" && !measurements.length &&
        !server?.error && notice("接收端已结束，客户端未完成连接。","error"), views,
      !selectedResult && stack(muted(terminal(d.state) ? "未产生探测结果" : "等待 Agent 执行")))));
  }
  async function loadResults(background = false) {
    if (denied || reading) return;
    const epoch = accessEpoch;
    reading = true;
    const requestedTool = value("tool");
    const finish = beginRead(ctx, '测量记录', results, {background});
    try {
      const data = await ctx.api(`/network-diagnostics?tool=${encodeURIComponent(requestedTool)}&exclude_topology_probes=true`);
      if (!ctx.current() || epoch !== accessEpoch || requestedTool !== value("tool")) return;
      history = data;
      historyTool = requestedTool;
      historyError = "";
      renderSnapshot();
    } catch (e) {
      if (ctx.current() && epoch === accessEpoch && requestedTool === value("tool")) {
        historyError = networkDiagnosticError(e);
        if (e.status === 401 || e.status === 403) {
          denyResults();
        }
        renderSnapshot();
      }
    } finally {
      finish();
      reading = false;
      if (ctx.current() && requestedTool !== value("tool")) void loadResults();
    }
  }
  function denyResults() {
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
    options(recordSelect, []);
    recordOptions = "";
    snapshot = undefined;
    update();
  }
  function renderSnapshot() {
    const all = pinned
      ? [pinned, ...history.filter((item) => item.id !== pinned.id)]
      : history;
    const t = value("tool"), data = all
      .filter(item => item.request.parameters.tool === t)
      .sort((a, b) => new Date(b.created_at) - new Date(a.created_at));
    const choice = recordChoices.get(t), selected = data.find(item => item.id === choice) || data[0];
    if (historyTool === t && !historyError && choice && !data.some(item => item.id === choice)) saveRecordField("record",t,"");
    const regions = item => [regionOf(item.request.node1.agent_id), regionOf(item.request.node2.agent_id)];
    const reverseID = recordViews.get("reverse_"+t);
    const signature = JSON.stringify([t, maskAddresses, reverseID, data.map(item => [item.id, item.created_at, item.request, regions(item)])]);
    if (signature !== recordOptions) {
      const choices = data.map(item => [item.id, recordLabel(item)]);
      options(recordSelect, choices);
      recordSelect.dispatchEvent(new Event("resource-reset"));
      recordOptions = signature;
    }
    if (recordPicker.hidden !== !data.length) {
      recordPicker.hidden = !data.length;
      for (const i of [1,2]) addresses(i);
      update();
    }
    if (recordSelect.value !== (selected?.id || "")) recordSelect.value = selected?.id || "";
    const next = JSON.stringify([t, maskAddresses, reverseID, selected, selected && regions(selected), historyTool, historyError]);
    if (next !== snapshot) {
      snapshot = next;
      render(selected);
    }
  }
  function recordLabel(item) {
    const req = item.request, p = req.parameters;
    const reverse = req.bidirectional && recordViews.get("reverse_"+p.tool) === item.id || p.reverse;
    const [from,to] = reverse ? [req.node2,req.node1] : [req.node1,req.node2];
    const endpoint = ep => ep.agent_id ? nodeName(ctx,{id:ep.agent_id,name:measurementNodeName(ep,maskAddresses),region_code:regionOf(ep.agent_id)}) : node("span", {}, "自定义 IP");
    const address = ep => node("code", {dir:"ltr"}, measurementText(ep.address,maskAddresses)?.split(":")
      .flatMap((part,index) => index ? [":", node("wbr"), part] : [part]));
    return node("span", {className:"a-tools-record"},
      node("span", {className:"a-tools-record-route","data-record-endpoints":""}, endpoint(from),
        node("span", {className:"a-tools-record-target"}, node("span", {className:"a-tools-record-direction"},req.bidirectional ? "↔" : "→"), endpoint(to))),
      node("small", {className:"a-tools-record-meta"},
        node("span", {className:"a-tools-record-stamp"}, p.protocol.toUpperCase(), " · ",
          node("time", {datetime:item.created_at}, panelClockTime(item.created_at))),
        node("span", {className:"a-tools-record-addresses"}, address(from),
          node("span", {className:"a-tools-record-target"}, "→", address(to)))));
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
      if (ctx.current() && epoch === accessEpoch) {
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
  const refresh = () => {
    denied = false;
    return Promise.allSettled([loadNodes(), orderRead.load(), loadRegions(), loadResults(), loadPinned()]);
  };
  void ctx.preferences?.ready().then(() => {
    if (!ctx.current()) return;
    const saved = ctx.preferences.get("network-tools");
    if (!advancedTouched && typeof saved.advanced === "boolean") setAdvanced(saved.advanced);
    if (!maskTouched && typeof saved.mask_export === "boolean") {
      maskAddresses = saved.mask_export;
      showFeedback(feedbackMessage);
      const check = recordActions.querySelector('[name="export-sensitive"]');
      if (check) check.checked = maskAddresses;
    }
    for (const [key,val] of Object.entries(saved)) if (!touched.has(key)) preferences.set(key,val);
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
  ctx.onRefresh(refresh);
  void refresh();
  poll(ctx, () => loadResults(true), 2000);
  poll(ctx, () => !denied && Promise.allSettled([loadNodes(), orderRead.load({background:true})]), 10000);
  poll(ctx, loadRegions, 10000);
  if (requestedID) poll(ctx, loadPinned, 2000);
  function openGrants() {
    const management = resourceField("授权节点", "grant_node", "", {options:[["","请选择"]]});
    const select = management.querySelector("select");
    const list = node("div", {className:"a-tools-grant-list","aria-live":"polite"});
    const error = notice("", "error");
    const box = ctx.dialog("共享诊断授权", stack(management, list, error,
      muted("授权使用宿主机网络；iperf3 测速流量上限计入共享额度。"),
      actions(button("完成", () => box.close(), {tone:"primary"}))), {surface:"ns-dialog a-tools-grants"});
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
      if (!select.value) error.replaceChildren(...(regionError ? [measurementText(regionError,maskAddresses), retry] : []));
    };
    renderManagementOrder = updateNodes;
    updateNodes();
    void loadRegions();
    select.addEventListener("change", async () => {
      const id = select.value, epoch = ++grantEpoch;
      const current = () => ctx.current() && box.open && epoch === grantEpoch && select.value === id;
      error.textContent = "";
      list.replaceChildren();
      if (!id) return;
      list.append(muted("正在读取共享用户…"));
      const base = "/agents/" + encodeURIComponent(id);
      try {
        const [shares, grants] = await Promise.all([ctx.api(base+"/sharing"), ctx.api(base+"/diagnostic-grants")]);
        if (!current()) return;
        const users = shares.shares || [];
        list.replaceChildren(...users.map(user => {
          const row = field((user.display_name || user.username) + " · 节点网络诊断", "grant", Boolean(grants[user.id]?.enabled), {type:"checkbox",role:"switch"});
          const input = row.querySelector("input");
          input.addEventListener("change", async () => {
            const enabled = input.checked, revision = grants[user.id]?.revision || 0;
            input.disabled = true;
            error.textContent = "";
            try {
              await ctx.api(base + "/diagnostic-grants/" + encodeURIComponent(user.id), {method:"PUT",body:{enabled,revision}});
              grants[user.id] = {enabled,revision:revision + 1};
              if (ctx.current()) await loadNodes();
            } catch (e) {
              if (current()) {
                input.checked = !enabled;
                error.replaceChildren(measurementText(networkDiagnosticError(e),maskAddresses), retry);
              }
            } finally { if (current()) input.disabled = false; }
          });
          return row;
        }));
        if (!users.length) list.append(muted("此节点暂无共享用户"));
      } catch (e) {
        if (current()) { list.replaceChildren(); error.replaceChildren(measurementText(networkDiagnosticError(e),maskAddresses), retry); }
      }
    });
    box.addEventListener("close", () => {
      if (renderManagementOrder === updateNodes) { grantEpoch++; renderManagementOrder = () => {}; }
    }, {once:true});
  }
  if (ctx.can("agents.manage")) toolbar.append(button("共享诊断授权", openGrants, {glyph:"shield","data-tools-grants":""}));
  return node("div", {className:"a-stack a-tools-page"}, form, orderRead.element, resultCard);
}

function measurementStatus(tool, result, params) {
  const out = result?.output;
  const path = tool === "traceroute" ? out?.StopReason : out?.path_end;
  return [
    result?.stage === "installing" && badge("正在安装诊断工具"),
    path && traceEnd(path.reason, result.state === "running"),
    tool === "ping" && out?.reached && badge("目标已响应", "ok"),
    tool === "mtr" && Number.isInteger(out?.iteration) && badge(`轮次 ${out.iteration} / ${params.count}`),
  ].filter(Boolean);
}
function stateTone(state) {
  return state === "succeeded" ? "ok" : state === "failed" ? "bad" : terminal(state) ? "" : "warn";
}
function metricStrip(label, items) {
  return node("dl", {className:"a-tools-metrics a-panel-stats", "aria-label":label},
    ...items.map(([name,value,unit]) => node("div", {className:"nm-stat"}, node("dt",{className:"a-muted"},name),
      node("dd",{},node("span",{className:"a-tools-metric-value"},value),
        node("span",{className:"a-tools-metric-unit"},unit)))));
}

function renderOutput(tool, out, state, protocol, masked) {
  const running = state === "running";
  if (!out) return muted("尚无结果");
  if (tool === "ping")
    return stack(
      metricStrip("Ping 统计", [
        ["发送", number(out.sent), "包"],
        ["接收", number(out.received), "包"],
        ["丢包", number(out.loss_percent), "%"],
        ["平均延迟", out.received > 0 ? number(out.avg_ms) : "—", "ms"],
      ]),
      table(["最小延迟（ms）", "最大延迟（ms）", "标准差（ms）", "目标响应"], [[
        ...[out.min_ms, out.max_ms, out.stdev_ms].map(v => out.received > 0 ? number(v) : "—"),
        out.reached ? "已收到响应" : "未收到目标响应",
      ]], {paginate:false, label:"Ping 延迟统计"}),
    );
  if (tool === "mtr")
    return stack(
      table(
        ["跳数", "响应主机", "ASN", "网络", "丢包", "发送 / 接收", "最近（ms）", "平均（ms）", "最佳（ms）", "最差（ms）", "标准差（ms）"],
        (out.stats || []).filter(Boolean).map((h) => [
          traceValue("hop", h.ttl),
          stack(
            traceValue(h.ip ? "ip" : "timeout", measurementText(h.ip,masked) || "*"),
            h.host && h.host !== h.ip && muted(measurementText(h.host, masked)),
            h.geo && traceValue("geo", locationName(h.geo,masked)),
          ),
          traceValue(networkKind(h.geo, h.ip), asnName(h.geo)),
          traceValue(networkName(h.geo) === "—" ? "timeout" : networkKind(h.geo, h.ip), measurementText(networkName(h.geo), masked)),
          `${number(h.loss_percent)}%`,
          `${number(h.snt)} / ${number(h.received)}`,
          ...[h.last_ms, h.avg_ms, h.best_ms, h.wrst_ms, h.stdev_ms].map(value =>
            traceValue(h.received > 0 ? "latency" : "timeout", h.received > 0 ? number(value) : "—")),
        ]),
        { paginate: false, label: "MTR 跳点", columnWidths: ["4%", "28%", "7%", "12%", "6%", "8%", "7%", "7%", "7%", "7%", "7%"] },
      ),
    );
  if (tool === "traceroute") {
    const hops = new Map();
    for (const h of traceHops(out)) {
      if (!h?.TTL) continue;
      const ip = h.Success ? (typeof h.Address === "string" ? h.Address : h.Address?.IP) || "*" : "*";
      const key = `${h.TTL}/${ip}`;
      if (!hops.has(key)) hops.set(key, { ttl: h.TTL, ip, samples: [], geo: h.Geo, hostname: h.Hostname });
      const hop = hops.get(key);
      hop.samples.push(h.Success ? number(h.RTT / 1000000) : "*");
      if (!hop.geo && h.Geo) hop.geo = h.Geo;
    }
    return stack(
      table(
        ["跳数", "响应地址", "ASN", "网络", "归属", "延迟（ms）"],
        [...hops.values()].map(h => [
          traceValue("hop", h.ttl),
          stack(traceValue(h.ip === "*" ? "timeout" : "ip", measurementText(h.ip,masked)), h.hostname && h.hostname !== h.ip && muted(measurementText(h.hostname, masked))),
          traceValue(networkKind(h.geo, h.ip), asnName(h.geo)),
          traceValue(networkName(h.geo) === "—" ? "timeout" : networkKind(h.geo, h.ip), measurementText(networkName(h.geo), masked)),
          traceValue("geo", locationName(h.geo,masked)),
          traceValue(h.ip === "*" ? "timeout" : "latency", h.samples.join(" / ")),
        ]),
        { paginate: false, label: "路由跳点", columnWidths:["5%", "16%", "9%", "14%", "34%", "22%"] },
      ),
    );
  }
  const end = out.end || {};
  const summaries = [["发送端", end.sum_sent], ["接收端", end.sum_received], ["UDP 统计", end.sum]].filter(([, sample]) => sample);
  const intervals = (out.intervals || []).filter(item => item?.sum).map(item => item.sum);
  const samples = intervals.concat(summaries.map(([, sample]) => sample));
  const loss = protocol === "udp";
  const optional = [
    ["重传", "retransmits", !loss],
    ["抖动（ms）", "jitter_ms", loss],
    ["丢包", "lost_percent", loss],
  ].filter(([, key, expected]) => expected || samples.some(sample => sample[key] != null));
  const columns = ["吞吐", "传输量", ...optional.map(([label]) => label)];
  const values = sample => [
    `${number(sample.bits_per_second / 1e6)} Mbit/s`, `${number(sample.bytes / 1048576)} MiB`,
    ...optional.map(([, key]) => sample[key] == null ? "—" : number(sample[key]) + (key === "lost_percent" ? "%" : "")),
  ];
  const current = intervals.at(-1);
  const aggregate = end.sum_received || end.sum_sent || end.sum;
  const bytes = intervals.length ? intervals.reduce((total,item) => total + item.bytes,0) : aggregate?.bytes;
  const seconds = current?.end ?? aggregate?.seconds;
  const mean = current && seconds > 0 ? bytes * 8 / seconds : aggregate?.bits_per_second;
  return stack(
    metricStrip("测速概况", [
      [running ? "当前吞吐" : "末秒吞吐", number(current?.bits_per_second / 1e6), "Mbit/s"],
      ["平均吞吐", number(mean / 1e6), "Mbit/s"],
      ["累计传输", number(bytes / 1048576), "MiB"],
      ["已测时长", number(seconds), "s"],
    ]),
    intervals.length>0 && stack(
      node("h3",{},"测速过程"),
      table(["时间段（s）", ...columns], intervals.map(item => [
        `${number(item.start)}–${number(item.end)}`, ...values(item),
      ]), {paginate:false,label:"iperf3 每秒统计"}),
    ),
    summaries.length
      ? stack(node("h3",{},"汇总"), table(["统计端", "实际时长（s）", ...columns], summaries.map(([label, sample]) => [
        label, number(sample.seconds), ...values(sample),
      ]), {paginate:false,label:"iperf3 汇总"}))
      : !intervals.length && muted(running ? "正在建立测速连接…" : "未产生有效吞吐统计"),
  );
}
function asnName(g) {
  const asn = g?.asnumber || g?.asn;
  return asn ? `AS${String(asn).replace(/^AS/i, "")}` : "—";
}
function locationName(g,masked) {
  const location = [...new Set([g?.country || (/^(RFC|DOD)/.test(g?.whois || "") ? g.whois : ""), g?.prov, g?.city, g?.district, g?.owner, g?.domain, g?.isp].filter(Boolean))].join(" · ");
  return measurementText(location, masked) || "—";
}
function traceValue(kind, value) {
  return node("span", { className: `a-trace-${value === "—" || value === "*" ? "timeout" : kind}` }, value);
}
function traceHops(out) {
  return (Array.isArray(out?.Hops) ? out.Hops : []).flat().filter((hop) => hop && typeof hop === "object" && hop.TTL > 0);
}
function traceEnd(reason, running) {
  if (running) return badge("正在探测");
  return badge(pathReason(reason), reason === "destination_reached" ? "ok" : "");
}
function pathReason(reason) {
  return (
    {
      destination_reached: "目标已响应",
      unreachable: "路径返回不可达",
      max_hops: "已达最大跳数，未确认目标可达",
    }[reason] || "测量结束原因未确认目标可达"
  );
}
function geo(g) {
  return g
    ? [
        g.asnumber || g.asn,
        g.country,
        g.prov,
        g.city,
        g.owner,
        g.Source || g.source,
      ]
        .filter(Boolean)
        .join(" · ") || "—"
    : "—";
}

function querySummary(tool, out, provider) {
  const hops = tool === "mtr" ? (out.stats || []).filter(Boolean) : traceHops(out);
  const observed = hops.filter((h) => (tool === "mtr" ? h.ip : h.Success));
  const failedLookup = (g) => g && (["timeout", "error"].includes(g.source) || g.country === "网络故障");
  const failed = observed.filter((h) => failedLookup(h.geo || h.Geo));
  const enriched = observed.filter((h) => !failedLookup(h.geo || h.Geo) && geo(h.geo || h.Geo) !== "—");
  const status = failed.length ? "部分地址查询失败" : !enriched.length
    ? "未返回归属信息"
    : enriched.length < observed.length
      ? "部分地址未返回归属信息"
      : "已返回归属信息";
  return `IP 查询：${provider} · ${status}`;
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
