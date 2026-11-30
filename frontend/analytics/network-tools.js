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
import { readRegion } from "./loading.js";
import { accountStorage } from "../modules/account-storage.js";
import { createNodeOrderSync, orderNodesBySavedOrder } from "../modules/node-order.js";
import { redactDiagnostic } from "../modules/errors.js";
import { nodeName } from "./node-region.js";
import { requestID } from "./request-id.js";
import { networkName, networkKind } from "./nexttrace-format.js";
import { downloadMeasurementImage } from "./network-tools-export.js";

const exportingImages = new Set();

const labels = {
  preparing: "准备中",
  running: "执行中",
  ready: "服务端已就绪",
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
  let restoringTool = false, toolTouched = false, advancedTouched = false, maskTouched = false, maskExport = true;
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
  const feedback = notice(""),
    results = node("div", { className: "a-tools-results-body" }),
    recordState = actions(), recordActions = actions(),
    capability = muted("正在读取节点能力…");
  const requestedID = new URLSearchParams(
    location.hash.split("?")[1] || "",
  ).get("measurement");
  let history = [],
    historyTool = "", historyError = "",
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
  segmentedField(targetMode, "目标类型");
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
  const forward = button("开始测试", () => void submit(false), {
      disabled: true,
      tone: "primary",
    }),
    both = button("双向追踪", () => void submit(true), { disabled: true });
  const swap = button(
    "⇄",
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
      syncSelectedNodeLabels([controls.get("node1"), controls.get("node2")]);
      update();
    },
    { className:"a-tools-swap", "aria-label":"交换两端", title:"交换两端" },
  );
  const toolbar = node("div", {className:"a-tools-toolbar"}, tool, protocol, targetMode);
  const endpoint = (label, ...fields) => node("div", {className:"a-tools-endpoint"},
    node("h3", {}, label), node("div", {className:"a-tools-addresses"}, fields));
  const extra = node("div", {className:"a-tools-extra",id:"diagnostic-extra",hidden:true}, interval, timeout, size);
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
      maskTouched = true; maskExport = event.target.checked;
      ctx.preferences?.patch("network-tools", {mask_export:maskExport});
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
    if (!select.querySelector("button")) select.prepend(node("button", { type: "button", tabindex: "-1" }, node("selectedcontent")));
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
      name: `${n.name}${n.instance_id ? " · 共享实例" : ""}${n.online ? "" : " · 离线"}`,
      region_code: region });
    if (typeof n.online === 'boolean') label.dataset.status = n.online ? 'online' : 'offline';
    label.dataset.diagnosticNode = key(n);
    label.dataset.regionCode = region;
    return label;
  }
  async function loadRegions() {
    if (readingRegions) return;
    readingRegions = true;
    try {
      const agents = await ctx.api("/agents");
      if (!ctx.current()) return;
      regionError = "";
      regionAgents = agents;
      renderManagementOrder();
      refreshRegionLabels();
    } catch (error) {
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
  function addresses(i) {
    const n = selected(i),
      select = controls.get(`address${i}`),
      old = select.value,
      ips = n?.capabilities?.addresses || [];
    options(select, [
      ["", n && !ips.length ? "暂无地址" : "选择地址"],
      ...ips.map(ip => [ip, node("span", {className:"a-tools-ip"}, badge(ip.includes(":") ? "IPv6" : "IPv4"), node("code", {}, ip))]),
    ]);
    select.value = old && ips.includes(old)
      ? old
      : ips.find((ip) => !ip.includes(":")) || ips[0] || "";
    select.disabled = !ips.length;
  }
  function update(event) {
    toolSegments.sync();
    syncSelectedNodeLabels(event?.target ? [event.target] : []);
    const custom = value("target_mode") === "ip";
    n2.hidden = a2.hidden = custom;
    customIP.hidden = !custom;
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
    const pair = [selected(1), selected(2)],
      reasons = [], preparation = [];
    for (let i = 0; i < (custom ? 1 : 2); i++) {
      const n = pair[i];
      if (!n) {
        reasons.push(`请选择节点${i + 1}`);
        continue;
      }
      const labeled = text => node('span', {}, nodeName(ctx, {id:n.agent_id, name:n.name, region_code:regionOf(n.agent_id)}), ' · ', text);
      if (!n.online) reasons.push(labeled('离线'));
      const name = trace ? "nexttrace" : t,
        tool = n.capabilities?.tools?.[name];
      if (tool?.auto_install) preparation.push(labeled(`开始后自动安装 ${name === "nexttrace" ? "NextTrace" : name}`));
      if (!tool?.auto_install && (!tool?.version || tool.error))
        reasons.push(
          labeled(tool?.error || "请升级 Agent 并准备诊断工具"),
        );
      if (trace) {
        const all = n.capabilities?.providers || {},
          reason = Object.hasOwn(all, value("provider"))
            ? all[value("provider")]
            : "未上报查询能力";
        if (reason) reasons.push(labeled(reason));
      }
    }
    if (!custom && pair[0] && pair[1] && pair[0].agent_id === pair[1].agent_id)
      reasons.push("请选择两个不同节点");
    const targetAddress = custom
      ? value("target_ip").trim()
      : value("address2");
    if (custom && targetAddress && !/^[0-9a-fA-F:.]+$/.test(targetAddress))
      reasons.push("请填写 IPv4 或 IPv6 地址");
    if (!value("address1") || !targetAddress)
      reasons.push("请选择两端实际地址");
    if (
      value("address1") &&
      targetAddress &&
      value("address1").includes(":") !== targetAddress.includes(":")
    )
      reasons.push("两端必须使用同一地址族");
    const visibleReasons = reasons.filter(reason => typeof reason !== 'string' || !reason.startsWith('请选择'));
    const notes = visibleReasons.length ? visibleReasons : preparation;
    if (!nodes) capability.textContent = '正在读取节点能力…';
    else if (notes.length) capability.replaceChildren(...notes.flatMap((note,index) => index ? ['；', note] : [note]));
    else capability.textContent = (custom ? [pair[0]] : pair).every(Boolean) && pair.some(n => n?.instance_id)
      ? `使用宿主机网络${t === "iperf3" ? "；测速按流量上限预留共享额度" : ""}。` : '';
    capability.hidden = !capability.textContent;
    forward.disabled = both.disabled =
      !nodes || creating || reasons.length > 0 || !ctx.can("tasks.execute");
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
    protocolSegments.rebuild();
    controls.get("count").value = t === "traceroute" ? 3 : t === "mtr" ? 100 : 5;
    controls.get("size").value = t === "iperf3" ? 131072 : t === "traceroute" ? 28 : 64;
    controls.get("port").value = t === "iperf3" ? 5201 : 80;
    update();
    renderSnapshot();
    void loadResults();
  });
  controls.get("protocol").addEventListener("change", () => {
    if (value("tool") === "iperf3")
      controls.get("size").value = value("protocol") === "udp" ? 1200 : 131072;
    if (value("tool") === "traceroute") {
      const ipv6 = value("address1").includes(":"), p = value("protocol");
      controls.get("size").value = (p === "tcp" ? 44 : 28) + (ipv6 ? p === "udp" ? 22 : 20 : 0);
      controls.get("port").value = p === "udp" ? 33494 : 80;
    }
    update();
  });
  for (const i of [1, 2])
    controls.get(`node${i}`).addEventListener("change", () => {
      addresses(i);
      update();
      if (value("tool") === "traceroute")
        controls.get("size").value = Math.max(Number(value("size")), Number(controls.get("size").min));
    });
  controls.get("address1").addEventListener("change", () => {
    update();
    if (value("tool") === "traceroute")
      controls.get("size").value = Math.max(Number(value("size")), Number(controls.get("size").min));
  });
  form.addEventListener("change", update);
  customIP.addEventListener("input", update);
  function renderNodes() {
    if (!nodes) return;
    for (const i of [1, 2]) {
      const select = controls.get(`node${i}`),
        old = select.value;
      options(select, [
        ["", i === 1 ? "选择来源节点" : "选择目标节点"],
        ...orderNodesBySavedOrder(nodes.map(n => ({ id: n.agent_id, diagnostic: n })), ordering.ids()).map(({ diagnostic: n }) => [
          key(n),
          nodeLabel(n),
        ]),
      ]);
      if (select.value !== old) select.value = old;
      addresses(i);
    }
    update();
  }
  async function loadNodes() {
    if (readingNodes) return;
    readingNodes = true;
    try {
      const data = await ctx.api("/network-diagnostics/nodes");
      if (!ctx.current()) return;
      const nextNodes = JSON.stringify(data);
      if (nextNodes === nodesSnapshot) return;
      nodesSnapshot = nextNodes;
      nodes = data;
      renderNodes();
    } catch (e) {
      if (ctx.current()) {
        nodes = undefined;
        nodesSnapshot = undefined;
        if (e.status === 401 || e.status === 403)
          for (const name of ["node1", "node2", "address1", "address2"])
            options(controls.get(name), [["", "请选择"]]);
        capability.textContent = networkDiagnosticError(e);
        capability.hidden = false;
        forward.disabled = both.disabled = true;
      }
    } finally { readingNodes = false; }
  }
  async function submit(bidirectional) {
    if (creating) return;
    const endpoint = (i) => ({
      agent_id: selected(i)?.agent_id,
      instance_id: selected(i)?.instance_id || "",
      name: selected(i)?.name,
      address: value(`address${i}`),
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
    feedback.textContent = "";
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
        feedback.textContent = networkDiagnosticError(e);
        await loadResults();
      }
    } finally {
      creating = false;
      if (ctx.current()) update();
    }
  }
  function render(d) {
    resultTitle.hidden = Boolean(d);
    if (!d) {
      recordState.replaceChildren();
      recordActions.replaceChildren();
      results.replaceChildren(historyError ? notice(historyError, "error") : muted(historyTool === value("tool") ? "暂无测量记录" : "正在读取测量记录…"));
      return;
    }
    const req = d.request, params = req.parameters, tool = params.tool;
    const direction = recordViews.get("reverse_"+tool) === d.id ? "reverse" : "forward";
    const showParameters = recordViews.get("parameters_"+tool) === d.id;
    const measurements = Object.values(d.results || {}).filter(r => !r.id.endsWith("-server"));
    const server = d.results?.[d.id + "-server"];
    patch(recordState, actions(
      badge(labels[d.state] || d.state, stateTone(d.state)),
      req.bidirectional && badge("双向"),
      server && badge(server.cleaned ? "服务端已回收" : server.state === "ready" ? "服务端就绪" :
        terminal(d.state) || d.state === "cleanup_pending" ? "等待确认资源回收" : "服务端准备中", server.cleaned ? "ok" : "")));
    const directions = req.bidirectional && node("div", {className:"a-view-control",role:"group","aria-label":"测量方向"},
      [["forward","去程"],["reverse","回程"]].map(([key,label]) => button(label, () => {
        saveRecordField("reverse",tool,key === "reverse" ? d.id : "");
        render(d);
      }, {"aria-pressed":String(direction === key)})));
    const stop = !terminal(d.state) && button("停止测试", async () => {
      try {
        await ctx.api(`/network-diagnostics/${encodeURIComponent(d.id)}/stop`, {method:"POST"});
        await loadResults();
      } catch (e) { feedback.textContent = networkDiagnosticError(e); }
    }, {disabled:d.state === "stopping" || !ctx.can("tasks.execute")});
    const retry = ["failed","canceled"].includes(d.state) && button("重试", async event => {
      const control = event.currentTarget;
      control.disabled = true;
      try {
        await ctx.api(`/tasks/${encodeURIComponent(d.id)}/retry`, {method:"POST",body:{}});
        feedback.textContent = "";
        saveRecordField("record",tool,"");
        await Promise.allSettled([loadNodes(), loadResults()]);
      } catch (e) { feedback.textContent = networkDiagnosticError(e); }
      finally { if (control.isConnected) control.disabled = false; }
    }, {disabled:!ctx.can("tasks.execute")});
    patch(recordActions, actions(directions,
      field("隐藏敏感信息", "export-sensitive", maskExport, {type:"checkbox",role:"switch",title:"导出时保留节点名，隐藏 IP、主机名及诊断原文"}),
      button("导出图片", async event => {
        const control = event.currentTarget;
        if (exportingImages.has(d.id)) return;
        exportingImages.add(d.id);
        control.disabled = true;
        try {
          await downloadMeasurementImage(d, results, recordActions.querySelector('[name="export-sensitive"]').checked, ctx.current);
        } catch (e) { feedback.textContent = networkDiagnosticError(e); }
        finally { exportingImages.delete(d.id); if (control.isConnected) control.disabled = false; }
      }, {disabled:exportingImages.has(d.id)}),
      button("参数", () => { saveRecordField("parameters",tool,showParameters ? "" : d.id); render(d); },
        {"aria-expanded":String(showParameters),"aria-controls":"diagnostic-params"}),
      stop, retry));
    const reversing = direction === "reverse" && req.bidirectional;
    const selectedResult = measurements.find(r => r.id.endsWith("-reverse") === reversing);
    const parameters = showParameters && node("div", {id:"diagnostic-params"},
      table(["参数","设置"], [
        ...(tool === "iperf3" ? [["时长", `${params.duration} s`], ["并发流",params.streams]] :
          [[tool === "mtr" ? "轮数" : "探测次数",params.count], ["间隔",`${params.interval_ms} ms`], ["单次超时",`${params.timeout_ms} ms`]]),
        ...(params.protocol !== "icmp" ? [["目标端口",params.port]] : []),
        ["数据长度",`${params.size} 字节`],
        ...(["traceroute","mtr"].includes(tool) ? [["最大跳数",params.max_hops],["IP 查询",params.provider]] : []),
        ...(d.byte_limit > 0 ? [["共享流量预算",`${number(d.byte_limit / 1048576)} MiB`]] : []),
      ], {paginate:false}));
    function summaryLine(reverse, r) {
      const out = r?.output;
      const path = tool === "traceroute" ? out?.StopReason : tool === "mtr" ? out?.path_end : null;
      const tags = node("div", {className:"a-tools-path-status"},
        r?.stage === "installing" && badge("正在安装诊断工具"),
        path && traceEnd(path.reason, r.state === "running"),
        tool === "ping" && out?.reached && badge("目标已响应","ok"),
        tool === "mtr" && Number.isInteger(out?.iteration) && badge(`轮次 ${out.iteration} / ${params.count}`));
      return node("div", {className:"a-tools-route"}, node("dl", {className:"a-tools-endpoints"},
        endpointView(ctx,"来源",reverse ? req.node2 : req.node1,regionAgents),
        endpointView(ctx,"目标",reverse ? req.node1 : req.node2,regionAgents)), tags);
    }
    const views = measurements.map(r => {
      const reverse = r.id.endsWith("-reverse");
      const diagnostic = r.stderr && node("details", {className:"a-query-options"}, node("summary", {}, "工具诊断"), code(r.stderr));
      const lookup = ["traceroute","mtr"].includes(tool) && params.provider !== "disable-geoip" && r.output;
      return node("section", {className:"a-tools-measurement",hidden:reverse !== reversing,"data-refresh-key":r.id,"data-measurement-result":r.id},
        summaryLine(reverse,r),
        (r.error || r.output?.error) && r.error !== "测量已停止" && notice(r.error || r.output.error,"error"),
        node("div", {"data-export-output":"","data-tool":tool}, renderOutput(tool,r.output,r.state,params.protocol)),
        (lookup || diagnostic) && node("footer", {className:"a-tools-foot"}, lookup && muted(querySummary(tool,r.output,params.provider)), diagnostic));
    });
    patch(results, node("div", {className:"a-tools-results-body"}, node("div", {"data-refresh-key":d.id},
      parameters, server?.error && server.error !== "测量已停止" && notice(server.error,"error"),
      server?.stderr && node("details", {className:"a-query-options"}, node("summary", {}, "服务端诊断"), code(server.stderr)),
      tool === "iperf3" && req.target_mode !== "ip" && d.state === "failed" && !measurements.length &&
        !server?.error && notice("接收端已结束，客户端未完成连接。","error"), views,
      !selectedResult && stack(summaryLine(reversing), muted(terminal(d.state) ? "未产生探测结果" : "等待 Agent 执行")))));
  }
  async function loadResults() {
    if (reading) return;
    reading = true;
    const requestedTool = value("tool");
    try {
      const data = await ctx.api(`/network-diagnostics?tool=${encodeURIComponent(requestedTool)}`);
      if (!ctx.current() || requestedTool !== value("tool")) return;
      history = data;
      historyTool = requestedTool;
      historyError = "";
      renderSnapshot();
    } catch (e) {
      if (ctx.current() && requestedTool === value("tool")) {
        feedback.textContent = networkDiagnosticError(e);
        historyError = networkDiagnosticError(e);
        if (e.status === 401 || e.status === 403) {
          history = [];
          pinned = undefined;
          recordChoices.clear();
          recordPicker.hidden = true;
          options(recordSelect, []);
          recordOptions = "";
          results.replaceChildren();
          snapshot = undefined;
        }
        renderSnapshot();
      }
    } finally {
      reading = false;
      if (ctx.current() && requestedTool !== value("tool")) void loadResults();
    }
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
    const signature = JSON.stringify([t, data.map(item => [item.id, item.created_at, item.request, regions(item)])]);
    if (signature !== recordOptions) {
      const choices = data.map(item => [item.id, recordLabel(item)]);
      options(recordSelect, choices);
      recordOptions = signature;
    }
    recordPicker.hidden = !data.length;
    if (recordSelect.value !== (selected?.id || "")) recordSelect.value = selected?.id || "";
    const next = JSON.stringify([t, selected, selected && regions(selected), historyTool, historyError]);
    if (next !== snapshot) {
      snapshot = next;
      render(selected);
    }
  }
  function recordLabel(item) {
    const endpoint = ep => ep.agent_id ? nodeName(ctx, {
      id:ep.agent_id, name:ep.name || ep.address,
      region_code:regionOf(ep.agent_id),
    }) : node("code", {}, ep.address);
    return node("span", {className:"a-tools-record","data-record-endpoints":""},
      endpoint(item.request.node1), node("span", {className:"a-tools-record-direction"}, item.request.bidirectional ? "↔" : "→"), endpoint(item.request.node2),
      node("small", {className:"a-tools-record-meta"}, item.request.parameters.protocol.toUpperCase(), " · ",
        node("time", {datetime:item.created_at}, new Date(item.created_at).toLocaleTimeString("zh-CN", {hour12:false}))));
  }
  async function loadPinned() {
    if (!requestedID || readingPinned) return;
    readingPinned = true;
    try {
      const data = await ctx.api(
        `/network-diagnostics/${encodeURIComponent(requestedID)}`,
      );
      if (ctx.current()) {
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
      if (ctx.current()) {
        feedback.textContent = networkDiagnosticError(error);
        if ([401, 403, 404].includes(error.status)) {
          pinned = undefined;
          history =
            error.status === 401
              ? []
              : history.filter((item) => item.id !== requestedID);
          renderSnapshot();
        }
      }
    } finally {
      readingPinned = false;
    }
  }
  const refresh = () =>
    Promise.allSettled([loadNodes(), orderRead.load(), loadRegions(), loadResults(), loadPinned()]);
  void ctx.preferences?.ready().then(() => {
    if (!ctx.current()) return;
    const saved = ctx.preferences.get("network-tools");
    if (!advancedTouched && typeof saved.advanced === "boolean") setAdvanced(saved.advanced);
    if (!maskTouched && typeof saved.mask_export === "boolean") {
      maskExport = saved.mask_export;
      const check = recordActions.querySelector('[name="export-sensitive"]');
      if (check) check.checked = maskExport;
    }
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
    }
  });
  ctx.onRefresh(refresh);
  void refresh();
  poll(ctx, loadResults, 2000);
  poll(ctx, () => Promise.allSettled([loadNodes(), orderRead.load()]), 10000);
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
    const updateNodes = () => {
      if (!box.open) return;
      const old = select.value;
      options(select, [["","请选择"], ...orderNodesBySavedOrder(regionAgents,ordering.ids())
        .filter(a => a.can_manage !== false && ctx.can("agents.manage",a))
        .map(a => { const label = nodeName(ctx,a); label.dataset.status = a.status || ""; return [a.id,label]; })]);
      if (old && select.value !== old) {
        select.value = old;
        if (!select.value) { grantEpoch++; list.replaceChildren(); }
      }
      if (!select.value) error.textContent = regionError;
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
                error.textContent = networkDiagnosticError(e);
              }
            } finally { if (current()) input.disabled = false; }
          });
          return row;
        }));
        if (!users.length) list.append(muted("此节点暂无共享用户"));
      } catch (e) {
        if (current()) { list.replaceChildren(); error.textContent = networkDiagnosticError(e); }
      }
    });
    box.addEventListener("close", () => {
      if (renderManagementOrder === updateNodes) { grantEpoch++; renderManagementOrder = () => {}; }
    }, {once:true});
  }
  if (ctx.can("agents.manage")) toolbar.append(button("共享诊断授权", openGrants, {glyph:"shield","data-tools-grants":""}));
  return node("div", {className:"a-stack a-tools-page"}, form, orderRead.element, resultCard);
}

function endpointView(ctx, label, endpoint, agents) {
  const agent = agents.find(agent => agent.id === endpoint.agent_id) || { region_code: "" };
  return node("div", {}, node("dt", {}, label), node("dd", {},
    endpoint.agent_id ? nodeName(ctx, {...agent, id:endpoint.agent_id, name:endpoint.name || endpoint.address}) : node("strong", {}, endpoint.name || endpoint.address),
    endpoint.agent_id && endpoint.name && endpoint.name !== endpoint.address && node("code", {},endpoint.address),
  ));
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

function renderOutput(tool, out, state, protocol) {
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
            traceValue(h.ip ? "ip" : "timeout", h.ip || "*"),
            h.host && h.host !== h.ip && muted(h.host),
            h.geo && traceValue("geo", locationName(h.geo)),
          ),
          traceValue(networkKind(h.geo, h.ip), asnName(h.geo)),
          traceValue(networkName(h.geo) === "—" ? "timeout" : networkKind(h.geo, h.ip), networkName(h.geo)),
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
          stack(traceValue(h.ip === "*" ? "timeout" : "ip", h.ip), h.hostname && muted(h.hostname)),
          traceValue(networkKind(h.geo, h.ip), asnName(h.geo)),
          traceValue(networkName(h.geo) === "—" ? "timeout" : networkKind(h.geo, h.ip), networkName(h.geo)),
          traceValue("geo", [...new Set([h.geo?.country || (/^(RFC|DOD)/.test(h.geo?.whois || "") ? h.geo.whois : ""), h.geo?.prov, h.geo?.city, h.geo?.district, h.geo?.owner, h.geo?.domain, h.geo?.isp].filter(Boolean))].join(" · ") || "—"),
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
function locationName(g) {
  return [...new Set([g?.country || (/^(RFC|DOD)/.test(g?.whois || "") ? g.whois : ""), g?.prov, g?.city, g?.district, g?.owner, g?.domain, g?.isp].filter(Boolean))].join(" · ") || "—";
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
