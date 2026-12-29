import { diagnosticAddresses, matchDiagnosticAddresses } from "../modules/agent-address-model.js";
import {
  deduplicateProbeGroupName,
  formatDefaultProbeGroupName,
  isProbeRunning,
  isValidProbeIPAddress,
  shortProbeNodeName,
} from "../modules/dashboard-model.js";
import { orderNodesBySavedOrder } from "../modules/node-order.js";
import { nodeName } from "./node-region.js";
import { segmentedField } from "./preset-picker.js";
import { badge, button, field, list, muted, node, pathID } from "./ui.js";

const nodeKey = (endpoint) => `${endpoint?.agent_id || ""}/${endpoint?.instance_id || ""}`;
const isIPv6 = (addr) => String(addr || "").includes(":");
function addressLabel({ address, unavailable, manualOnly }) {
  const suffix = unavailable ? " · 首选暂不可用" : manualOnly ? " · 网卡" : "";
  return `${isIPv6(address) ? "IPv6" : "IPv4"} · ${address}${suffix}`;
}

const intInRange = (value, min, max, fallback) => {
  const num = Number(value);
  return Number.isInteger(num) && num >= min && num <= max ? num : fallback;
};

function parseOptionalPort(raw) {
  const trimmed = String(raw ?? "").trim();
  if (!trimmed) return { valid: true, port: 0 };
  if (!/^\d+$/.test(trimmed)) return { valid: false, port: 0 };
  const num = Number(trimmed);
  if (!Number.isInteger(num) || num < 1 || num > 65535) return { valid: false, port: 0 };
  return { valid: true, port: num };
}

function readSavedTopologyDefaults(ctx) {
  const saved = ctx.preferences?.get?.("topology") || {};
  return {
    protocol: saved.default_protocol === "tcp" ? "tcp" : "icmp",
    count: intInRange(saved.default_count, 1, 100, 5),
    interval_ms: intInRange(saved.default_interval_ms, 200, 5000, 1000),
    timeout_ms: intInRange(saved.default_timeout_ms, 100, 5000, 1500),
    size: intInRange(saved.default_size, 0, 1400, 56),
    port: intInRange(saved.default_port, 1, 65535, 443),
    auto_enabled: typeof saved.default_auto_enabled === "boolean" ? saved.default_auto_enabled : true,
    auto_interval_seconds: intInRange(saved.default_auto_interval_seconds, 15, 3600, 60),
    bidirectional: typeof saved.default_bidirectional === "boolean" ? saved.default_bidirectional : true,
    capture_route_on_anomaly: typeof saved.default_capture_route_on_anomaly === "boolean" ? saved.default_capture_route_on_anomaly : true,
  };
}

export function createDashboardProbeController(ctx, { getAgents, getOrderIDs, getProbes, applyProbeReceipt, reloadProbes, onSaved, onDeleted }) {
  const canExecute = () => ctx.can("tasks.execute");
  const canView = () => ctx.can("agents.read") && ctx.can("tasks.read");
  const inFlightOps = new Set();
  let activeFormDialog = null;

  ctx.signal.addEventListener("abort", () => {
    activeFormDialog?.close();
    activeFormDialog = null;
  }, { once: true });

  function openProbeDialog(pair = null, opts = {}) {
    if (!canExecute()) return;
    const MAX_HOPS = 10;
    const isEdit = Boolean(pair?.id);
    const params = pair?.parameters || {};
    const defaults = readSavedTopologyDefaults(ctx);
    const initialMode = pair?.target_mode === "ip" ? "ip" : "node";
    const initialProtocol = isEdit
      ? (String(params.protocol || "icmp").trim().toLowerCase() === "tcp" ? "tcp" : "icmp")
      : defaults.protocol;
    const initialCount = isEdit ? intInRange(params.count, 1, 100, 5) : defaults.count;
    const initialInterval = isEdit ? intInRange(params.interval_ms, 200, 5000, 1000) : defaults.interval_ms;
    const initialTimeout = isEdit ? intInRange(params.timeout_ms, 100, 5000, 1500) : defaults.timeout_ms;
    const initialSize = isEdit ? intInRange(params.size, 0, 1400, 56) : defaults.size;
    const initialPort = isEdit ? intInRange(params.port, 1, 65535, 443) : defaults.port;
    const initialBidir = isEdit ? Boolean(pair.bidirectional) : defaults.bidirectional;
    const initialAuto = isEdit ? Boolean(pair.auto_enabled) : defaults.auto_enabled;
    const initialAutoSec = isEdit ? intInRange(pair.auto_interval_seconds, 15, 3600, 60) : defaults.auto_interval_seconds;
    const initialCaptureRoute = isEdit ? Boolean(pair.capture_route_on_anomaly) : defaults.capture_route_on_anomaly;

    const existingNodes = Array.isArray(pair?.nodes) && pair.nodes.length >= 2
      ? pair.nodes
      : pair
        ? [pair.node1, pair.node2].filter(Boolean)
        : [];
    const managedNodes = initialMode === "ip" ? existingNodes.slice(0, 1) : existingNodes;
    const hopsState = managedNodes.map(ep => ({
      key: ep?.agent_id ? nodeKey(ep) : "",
      name: ep?.name || "",
      address: ep?.address || "",
      port: Number(ep?.port) > 0 ? String(ep.port) : "",
      useNodeIP: Boolean(ep?.use_node_ip),
      next: ep?.next_address ? { address: ep.next_address, useNodeIP: Boolean(ep.next_use_node_ip) } : null,
    }));
    while (hopsState.length < 2) hopsState.push({ key: "", name: "", address: "", port: "" });

    const occupiedGroupNames = () => new Set(
      (getProbes()?.pairs || [])
        .filter((item) => item?.id && item.id !== pair?.id)
        .map((item) => String(item?.group_name || "").trim())
        .filter(Boolean),
    );

    const initialGroupInputValue = isEdit
      ? (pair?.group_name_auto ? "" : (pair?.group_name || ""))
      : (opts?.groupName || "");
    const groupInputWrap = field("名称", "group_name", initialGroupInputValue, {
      maxlength: 40,
      placeholder: "留空默认跟随节点名称",
    });
    const groupInput = groupInputWrap.querySelector("input");
    const groupErrorEl = node("p", {
      className: "a-validation",
      id: `${groupInput.id}-dup-err`,
      role: "alert",
      hidden: true,
    });
    groupInputWrap.append(groupErrorEl);

    let lastDefaultGroupName = "";
    const syncGroupInputTitle = () => {
      const val = String(groupInput.value || "").trim();
      groupInput.title = !val && lastDefaultGroupName ? `默认跟随节点名称：${lastDefaultGroupName}` : "";
    };
    const checkGroupUniqueness = () => {
      const val = String(groupInput.value || "").trim();
      syncGroupInputTitle();
      if (val && occupiedGroupNames().has(val)) {
        const msg = `监测分组“${val}”已存在，请使用其他名称`;
        groupInput.setCustomValidity(msg);
        groupInput.setAttribute("aria-errormessage", groupErrorEl.id);
        groupInput.setAttribute("aria-invalid", "true");
        groupErrorEl.textContent = msg;
        groupErrorEl.hidden = false;
        return false;
      }
      groupInput.setCustomValidity("");
      if (groupInput.getAttribute("aria-errormessage") === groupErrorEl.id) {
        groupInput.removeAttribute("aria-errormessage");
        groupInput.removeAttribute("aria-invalid");
      }
      groupErrorEl.textContent = "";
      groupErrorEl.hidden = true;
      return true;
    };
    groupInputWrap.addEventListener("input", checkGroupUniqueness);
    groupInputWrap.addEventListener("change", checkGroupUniqueness);
    if (groupInput.value) checkGroupUniqueness();

    const nameInput = field("备注", "name", pair?.name || "", {
      maxlength: 80,
      placeholder: "选填，如 主用低延迟路线",
    });
    const modeField = field("模式", "target_mode", initialMode, {
      options: [
        ["node", "托管节点"],
        ["ip", "自定义 IP"],
      ],
    });
    modeField.classList.add("a-probe-form-mode");
    segmentedField(modeField, "模式");

    const protocolField = field("协议", "protocol", initialProtocol, {
      options: [
        ["icmp", "ICMP"],
        ["tcp", "TCP"],
      ],
    });
    protocolField.classList.add("a-probe-form-protocol");
    segmentedField(protocolField, "协议");

    const ipSrcNodeField = field("源节点", "ip_src_key", hopsState[0]?.key || "", {
      options: hopsState[0]?.key ? [[hopsState[0].key, hopsState[0].name || hopsState[0].key]] : [["", "读取中…"]],
    });
    const ipSrcAddrField = field("源地址", "ip_src_addr", hopsState[0]?.address || "", {
      options: hopsState[0].address ? [[hopsState[0].address, addressLabel(hopsState[0])]] : [["", "请选择"]],
    });
    const customIPField = field("目标 IP", "node2_ip", pair && initialMode === "ip" ? pair?.node2?.address || "" : "", {
      placeholder: "IPv4 / IPv6 单播地址",
    });
    const customPortField = field("目标端口", "node2_port", pair && initialMode === "ip" && Number(pair?.node2?.port) > 0 ? String(pair.node2.port) : "", {
      type: "text",
      inputmode: "numeric",
      maxlength: 5,
      placeholder: String(initialPort),
    });
    customPortField.classList.add("a-probe-form-custom-port");
    const customPortInput = customPortField.querySelector("input");
    const validateOptionalPortInput = (input) => {
      const { valid } = parseOptionalPort(input.value);
      input.setCustomValidity(valid ? "" : "端口须为 1–65535 整数");
      input.toggleAttribute("aria-invalid", !valid);
      return valid;
    };
    customPortInput.addEventListener("input", () => validateOptionalPortInput(customPortInput));

    const bidirField = field("双向测量", "bidirectional", initialBidir, { type: "checkbox" });
    const captureRouteField = field("异常时抓拍路由", "capture_route_on_anomaly", initialCaptureRoute, { type: "checkbox" });

    const countField = field("次数", "count", initialCount, { type: "number", min: 1, max: 100, required: true });
    const intervalField = field("间隔 (ms)", "interval_ms", initialInterval, { type: "number", min: 200, max: 5000, required: true });
    const timeoutField = field("超时 (ms)", "timeout_ms", initialTimeout, { type: "number", min: 100, max: 5000, required: true });
    const sizeField = field("负载 (B)", "size", initialSize, { type: "number", min: 0, max: 1400, required: initialProtocol !== "tcp" });
    const portField = field("默认端口", "port", initialPort, { type: "number", min: 1, max: 65535, required: initialProtocol === "tcp" });
    const autoEnabledField = field("自动执行", "auto_enabled", initialAuto, { type: "checkbox" });
    const autoSecField = field("每", "auto_interval_seconds", initialAutoSec, {
      type: "number",
      min: 15,
      max: 3600,
      required: true,
      "aria-label": "自动执行周期（秒）",
    });
    autoSecField.classList.add("a-probe-form-interval-field");
    autoSecField.append(node("span", { className: "a-probe-form-unit", "aria-hidden": "true" }, "秒"));

    const saveDefaultField = field("设为新建默认", "save_as_default", false, { type: "checkbox" });
    saveDefaultField.classList.add("a-probe-save-default");

    const readHint = muted("读取诊断节点列表中…");

    const modeSelect = modeField.querySelector("select");
    const protocolSelect = protocolField.querySelector("select");
    const sizeInput = sizeField.querySelector("input");
    const portInput = portField.querySelector("input");
    const ipSrcNodeSelect = ipSrcNodeField.querySelector("select");
    const ipSrcAddrSelect = ipSrcAddrField.querySelector("select");
    const ipInput = customIPField.querySelector("input");
    const bidirInput = bidirField.querySelector("input");
    const captureRouteInput = captureRouteField.querySelector("input");

    const isTCP = () => protocolSelect.value === "tcp";
    const currentDefaultPortText = () => {
      const parsed = parseOptionalPort(portInput.value);
      return String(parsed.valid && parsed.port > 0 ? parsed.port : 443);
    };

    const chainCountBadge = badge("");
    const hopListHost = node("div", { className: "a-dash-probe-hop-list" });
    const chainPreview = node("p", { className: "a-muted a-dash-probe-chain-preview" });
    let addHopBtn;
    const chainBuilder = node("div", { className: "a-dash-probe-chain-builder" },
      node("div", { className: "a-dash-probe-chain-head" },
        node("div", { className: "a-dash-probe-chain-title" },
          node("strong", {}, "节点顺序"),
          chainCountBadge,
        ),
        addHopBtn = button("添加", () => {
          if (addHopBtn.disabled) return;
          const usedAgents = new Set(hopsState.map((h) => nodeByKey.get(h.key)?.agent_id || String(h.key || "").split("/")[0]).filter(Boolean));
          const candidate = orderedNodes.find((item) => !usedAgents.has(item.agent_id)) || null;
          hopsState.push({
            key: candidate ? nodeKey(candidate) : "",
            name: candidate?.name || "",
            address: "",
            port: "",
          });
          renderChainRows();
        }, { glyph: "plus", "data-refresh-key": "add-hop" }),
      ),
      hopListHost,
    );
    const customIPGrid = node("div", { className: "a-form-grid a-probe-form-custom" },
      ipSrcNodeField,
      ipSrcAddrField,
      customIPField,
      customPortField,
    );

    let orderedNodes = [];
    let nodesLoaded = false;
    const nodeByKey = new Map();

    const syncOptions = (selectEl, items, preferred) => {
      const btn = selectEl.querySelector("button");
      const optsList = items.map(([val, label, disabled = false, status]) =>
        node("option", { value: val, disabled, "data-status": status }, label));
      selectEl.replaceChildren(...(btn ? [btn] : []), ...optsList);
      if (items.some(([val, , dis]) => val === preferred && !dis)) selectEl.value = preferred;
      else selectEl.value = items.find(([, , dis]) => !dis)?.[0] || "";
    };

    const diagnosticNodeLabel = (item) => {
      const agent = getAgents().find(({ id }) => id === item.agent_id);
      return nodeName(ctx, {
        id: item.agent_id,
        name: item.name,
        labels: agent?.labels,
        region_code: item.region_code || agent?.region_code || "",
      });
    };

    const nodeOptionItems = (excludeAgentIDs, currentHop) => {
      const items = orderedNodes
        .filter((item) => !excludeAgentIDs.has(item.agent_id))
        .map((item) => {
          const label = diagnosticNodeLabel(item);
          if (item.instance_id && item.instance_id !== "main") {
            const context = item.context || item.instance_id;
            label.append(node("small", { className: "a-probe-id", title: context }, context));
          }
          return [nodeKey(item), label, false, item.online ? "online" : "offline"];
        });
      if (currentHop?.key && !items.some(([val]) => val === currentHop.key)) {
        const label = currentHop.name
          ? `${currentHop.name}（${nodesLoaded ? "当前不可访问/未授权" : "读取中"}）`
          : currentHop.key;
        items.unshift([currentHop.key, label, false]);
      }
      return items;
    };

    const addressChoices = item => diagnosticAddresses(item, getAgents().find(agent => agent.id === item?.agent_id));
    const setAddress = (side, choice) => {
      side.address = choice?.address || "";
      side.useNodeIP = Boolean(choice?.useNodeIP);
    };
    const restoreAddress = (side, choices) => {
      side.choices = choices;
      if (!side.address) return;
      // A fixed interface can also be the current public IP. Editing the
      // group must not silently opt it into following future IP changes.
      const current = choices.find(item => side.useNodeIP
        ? item.useNodeIP && isIPv6(item.address) === isIPv6(side.address)
        : item.address === side.address);
      if (current) {
        side.address = current.address;
        if (!side.useNodeIP && current.useNodeIP) {
          side.choices = choices.map(item => item === current ? { ...item, useNodeIP: false } : item);
        }
        return;
      }
      // A temporary fallback must not overwrite the saved preference.
      if (isEdit) {
        const saved = { address: side.address, useNodeIP: side.useNodeIP, unavailable: true };
        side.choices = [saved, ...choices.filter(item => item.address !== side.address)];
      }
    };
    const outgoing = index => index === 0 ? hopsState[index] : hopsState[index].next;
    const prepareChain = (changed) => {
      const used = new Set(hopsState.map(hop => hop.key.split("/")[0]));
      for (const [idx, hop] of hopsState.entries()) {
        if (!hop.key) {
          const candidate = orderedNodes.find(item => !used.has(item.agent_id));
          if (candidate) {
            hop.key = nodeKey(candidate);
            hop.name = candidate.name;
            used.add(candidate.agent_id);
          }
        }
        if (idx > 0 && idx < hopsState.length - 1) {
          hop.next ??= { address: hop.address, useNodeIP: hop.useNodeIP };
        } else {
          hop.next = null;
        }
        const choices = addressChoices(nodeByKey.get(hop.key));
        restoreAddress(hop, choices);
        if (hop.next) restoreAddress(hop.next, choices);
      }
      for (let i = 1; i < hopsState.length; i++) {
        const left = outgoing(i - 1), right = hopsState[i];
        const preferred = changed === right ? right.address : left.address || right.address;
        const [a, b] = matchDiagnosticAddresses(left, right, preferred);
        setAddress(left, a);
        setAddress(right, b);
      }
    };

    const updatePreviewText = () => {
      const custom = modeSelect.value === "ip";
      let previewText = "";
      let previewTitle = "";
      let defaultName = "";
      if (custom) {
        const srcNode = nodeByKey.get(ipSrcNodeSelect.value);
        const srcName = srcNode?.name || (hopsState[0]?.key === ipSrcNodeSelect.value ? hopsState[0]?.name : "") || "";
        const targetIP = String(ipInput.value || "").trim();
        if (srcName && targetIP) {
          previewText = `${shortProbeNodeName(srcName)} → ${targetIP}`;
          previewTitle = `${srcName} → ${targetIP}`;
          const base = formatDefaultProbeGroupName([srcName, targetIP], { targetMode: "ip", bidirectional: false });
          defaultName = deduplicateProbeGroupName(base, occupiedGroupNames());
        }
      } else {
        const names = hopsState.map((hop) => nodeByKey.get(hop.key)?.name || hop.name);
        if (names.length >= 2 && names.every(Boolean)) {
          const arrow = bidirInput.checked ? " ⇄ " : " → ";
          previewText = names.map(shortProbeNodeName).join(arrow);
          previewTitle = names.join(arrow);
          const base = formatDefaultProbeGroupName(names, { targetMode: "", bidirectional: bidirInput.checked });
          defaultName = deduplicateProbeGroupName(base, occupiedGroupNames());
        }
      }
      chainPreview.textContent = previewText;
      chainPreview.title = previewTitle;
      chainPreview.hidden = !previewText;
      lastDefaultGroupName = defaultName;
      groupInput.placeholder = defaultName ? `默认：${defaultName}` : "留空默认跟随节点名称";
      syncGroupInputTitle();
      chainCountBadge.textContent = `${hopsState.length} / ${MAX_HOPS}`;
      const distinctAgentCount = new Set(orderedNodes.map((item) => item.agent_id).filter(Boolean)).size;
      const limitReached = hopsState.length >= Math.min(MAX_HOPS, distinctAgentCount);
      addHopBtn.disabled = !nodesLoaded || limitReached;
      addHopBtn.title = !nodesLoaded ? "诊断节点读取中" : limitReached ? "已达到可用节点数或 10 节点上限" : "";
    };

    const renderChainRows = (focusRow, focusControl, changed) => {
      if (nodesLoaded) prepareChain(changed);
      const tcpMode = isTCP();
      const defaultPortPlaceholder = currentDefaultPortText();
      const rows = hopsState.map((hop, idx) => {
        const otherAgents = new Set(
          hopsState
            .filter((_, i) => i !== idx)
            .map((h) => nodeByKey.get(h.key)?.agent_id || String(h.key || "").split("/")[0])
            .filter(Boolean),
        );
        const availableItems = nodeOptionItems(otherAgents, hop);
        const roleLabel = idx === 0 ? "起点" : idx === hopsState.length - 1 ? "终点" : `中继 ${idx}`;
        const nodeSelect = node("select", {
          id: `a-probe-hop-node-${idx}`, name: `hop_node_${idx}`, "data-hop-index": idx, "aria-label": `${roleLabel}节点`,
          required: modeSelect.value !== "ip", disabled: !nodesLoaded,
        });
        nodeSelect.prepend(node("button", { type: "button", tabindex: "-1" }, node("selectedcontent")));
        syncOptions(
          nodeSelect,
          availableItems.length ? availableItems : [["", nodesLoaded ? "无可用节点" : "读取中…", true]],
          hop.key,
        );
        if (nodeSelect.value && nodeByKey.has(nodeSelect.value)) {
          hop.key = nodeSelect.value;
          hop.name = nodeByKey.get(nodeSelect.value)?.name || hop.name;
        }

        const relay = idx > 0 && idx < hopsState.length - 1 && (hop.choices?.length > 1 || hop.next?.address !== hop.address);
        const addressSelect = (side, next) => {
          const part = next ? "next" : "addr";
          const peerIndex = next || !idx ? idx + 1 : idx - 1;
          const neighbor = peerIndex > idx ? hopsState[peerIndex] : outgoing(peerIndex);
          const label = relay ? `${roleLabel}连接第 ${peerIndex + 1} 个节点的探测地址` : `${roleLabel}探测地址`;
          const select = node("select", {
            id: `a-probe-hop-${part}-${idx}`, name: `hop_${part}_${idx}`, "aria-label": label,
            required: modeSelect.value !== "ip", disabled: !nodesLoaded,
          });
          select.prepend(node("button", { type: "button", tabindex: "-1" }, node("selectedcontent")));
          const items = (side.choices || []).map(choice => {
            const { address } = choice;
            const incompatible = neighbor?.choices?.length && !neighbor.choices.some(item => isIPv6(item.address) === isIPv6(address));
            return [address, addressLabel(choice), incompatible && address !== side.address];
          });
          if (!side.address || !items.length) items.unshift([side.address, side.address ? addressLabel(side) :
            !nodesLoaded ? "读取中…" : items.length ? "请选择探测地址" : "节点无可用地址", false]);
          syncOptions(select, items, side.address);
          select.addEventListener("change", () => {
            setAddress(side, side.choices.find(item => item.address === select.value));
            if (!relay && hop.next) setAddress(hop.next, side);
            renderChainRows(idx, `#${select.id}`, side);
          });
          return select;
        };
        nodeSelect.addEventListener("change", () => {
          hop.key = nodeSelect.value;
          hop.name = nodeByKey.get(hop.key)?.name || "";
          setAddress(hop, null);
          hop.next = null;
          renderChainRows(idx, "[data-hop-index]");
        });

        let portFieldWrap = null;
        if (tcpMode) {
          const hopPortInput = node("input", {
            id: `a-probe-hop-port-${idx}`,
            name: `hop_port_${idx}`,
            type: "text",
            inputmode: "numeric",
            maxlength: "5",
            value: hop.port || "",
            placeholder: defaultPortPlaceholder,
            "aria-label": `${roleLabel}端口`,
            "data-hop-port": String(idx),
          });
          validateOptionalPortInput(hopPortInput);
          hopPortInput.addEventListener("input", () => {
            hop.port = hopPortInput.value.trim();
            validateOptionalPortInput(hopPortInput);
          });
          portFieldWrap = node("div", { className: "a-field a-probe-hop-port" },
            node("span", { className: "a-probe-hop-port-label", "aria-hidden": "true" }, "端口"),
            hopPortInput,
          );
        }

        return node("div", { className: `a-dash-probe-hop-row${tcpMode ? " is-tcp" : ""}`, "data-hop-row": String(idx) },
          node("div", { className: `a-dash-probe-hop-fields${tcpMode ? " is-tcp" : ""}` },
            node("div", { className: "a-field" }, nodeSelect),
            node("div", { className: "a-field a-probe-hop-address" }, addressSelect(hop, false), relay && addressSelect(hop.next || hop, true)),
            portFieldWrap,
          ),
          node("div", { className: "a-actions a-dash-probe-hop-ops" },
            button("↑", () => {
              if (idx <= 0) return;
              [hopsState[idx - 1], hopsState[idx]] = [hopsState[idx], hopsState[idx - 1]];
              renderChainRows(idx - 1, '[data-hop-action="up"]');
            }, { disabled: idx === 0, title: "上移节点", "aria-label": `上移${roleLabel}`, "data-hop-action": "up" }),
            button("↓", () => {
              if (idx >= hopsState.length - 1) return;
              [hopsState[idx], hopsState[idx + 1]] = [hopsState[idx + 1], hopsState[idx]];
              renderChainRows(idx + 1, '[data-hop-action="down"]');
            }, { disabled: idx === hopsState.length - 1, title: "下移节点", "aria-label": `下移${roleLabel}`, "data-hop-action": "down" }),
            button("移除", () => {
              if (hopsState.length <= 2) return;
              hopsState.splice(idx, 1);
              renderChainRows(Math.min(idx, hopsState.length - 1), '[data-hop-action="remove"]');
            }, { tone: "danger", disabled: hopsState.length <= 2, "aria-label": `移除${roleLabel}`, "data-hop-action": "remove" }),
          ),
        );
      });
      hopListHost.replaceChildren(...rows);
      if (rows[focusRow]) {
        const control = rows[focusRow].querySelector(focusControl);
        (control?.disabled ? rows[focusRow].querySelector("[data-hop-index]") : control)?.focus();
      }
      updatePreviewText();
    };

    let customChoices = [];
    const syncCustomIPSrcAddrs = (preferredAddress = ipSrcAddrSelect.value) => {
      if (!nodesLoaded) return;
      const items = customChoices.map(choice => [choice.address, addressLabel(choice)]);
      const target = ipInput.value.trim();
      const validTarget = isValidProbeIPAddress(target);
      const matches = item => !validTarget || isIPv6(item.address) === isIPv6(target);
      const preferred = customChoices.find(item => item.address === preferredAddress);
      const selected = preferred && matches(preferred) ? preferred
        : customChoices.find(item => !item.manualOnly && matches(item)) || preferred;
      if (!items.length) items.push(["", "节点无可用地址", true]);
      else if (!selected) items.unshift(["", "请选择探测地址"]);
      syncOptions(ipSrcAddrSelect, items, selected?.address || "");
    };
    const loadCustomSource = () => {
      const source = existingNodes[0];
      const saved = source && nodeKey(source) === ipSrcNodeSelect.value
        ? { address: source.address, useNodeIP: Boolean(source.use_node_ip) } : {};
      restoreAddress(saved, addressChoices(nodeByKey.get(ipSrcNodeSelect.value)));
      customChoices = saved.choices;
      syncCustomIPSrcAddrs(saved.address || "");
      updatePreviewText();
    };
    ipSrcNodeSelect.addEventListener("change", loadCustomSource);
    ipInput.addEventListener("input", () => {
      syncCustomIPSrcAddrs();
      updatePreviewText();
    });

    const syncProtocol = () => {
      const tcpMode = isTCP();
      sizeField.hidden = tcpMode;
      sizeInput.required = !tcpMode;
      portField.hidden = !tcpMode;
      portInput.required = tcpMode;
      customPortField.hidden = !tcpMode;
      customIPGrid.classList.toggle("is-tcp", tcpMode);
      const defaultPlaceholder = currentDefaultPortText();
      customPortInput.placeholder = defaultPlaceholder;
      if (!tcpMode) {
        customPortInput.setCustomValidity("");
      } else {
        validateOptionalPortInput(customPortInput);
      }
      renderChainRows();
    };

    portInput.addEventListener("input", () => {
      const placeholder = currentDefaultPortText();
      customPortInput.placeholder = placeholder;
      hopListHost.querySelectorAll("[data-hop-port]").forEach((el) => {
        el.placeholder = placeholder;
      });
    });

    let savedBidir = initialBidir;
    const syncMode = (isToggle = false) => {
      const custom = modeSelect.value === "ip";
      chainBuilder.hidden = custom;
      customIPGrid.hidden = !custom;
      ipSrcNodeSelect.required = custom;
      ipSrcAddrSelect.required = custom;
      ipInput.required = custom;
      bidirField.hidden = custom;
      if (custom) {
        if (isToggle && !bidirInput.disabled) savedBidir = bidirInput.checked;
        bidirInput.checked = false;
        bidirInput.disabled = true;
      } else {
        bidirInput.disabled = false;
        if (isToggle) bidirInput.checked = savedBidir;
      }
      renderChainRows();
    };

    bidirInput.addEventListener("change", () => {
      if (!bidirInput.disabled) savedBidir = bidirInput.checked;
      updatePreviewText();
    });
    modeSelect.addEventListener("change", () => syncMode(true));
    protocolSelect.addEventListener("change", () => syncProtocol());
    syncMode(false);
    syncProtocol();

    let box;
    const form = ctx.form([
      readHint,
      node("div", { className: "a-probe-form-basics" }, groupInputWrap, nameInput),
      node("div", { className: "a-probe-form-mode-row" }, modeField, protocolField),
      chainBuilder,
      customIPGrid,
      node("div", { className: "a-probe-form-options" },
        bidirField,
        node("div", { className: "a-probe-form-schedule" }, autoEnabledField, autoSecField),
        captureRouteField,
        chainPreview,
      ),
      node("div", { className: "a-probe-form-parameters" },
        countField,
        intervalField,
        timeoutField,
        sizeField,
        portField,
      ),
    ], isEdit ? "保存" : "创建", async (values, formEl) => {
      if (!nodesLoaded) return;
      const groupName = String(values.group_name || "").trim();
      const groupNameAuto = !groupName;
      if (!groupNameAuto && occupiedGroupNames().has(groupName)) {
        throw Object.assign(new Error(`监测分组“${groupName}”已存在链路，每个分组仅允许配置一条链路。`), { field: "group_name" });
      }

      const protocol = protocolSelect.value === "tcp" ? "tcp" : "icmp";
      const parsedDefaultPort = parseOptionalPort(portInput.value);
      if (protocol === "tcp" && (!parsedDefaultPort.valid || parsedDefaultPort.port <= 0)) {
        throw Object.assign(new Error("默认端口须为 1–65535 整数。"), { field: "port" });
      }

      const custom = values.target_mode === "ip";
      let payload;
      if (custom) {
        const n1 = nodeByKey.get(values.ip_src_key);
        if (!n1) throw Object.assign(new Error("请选择有效的可用源节点。"), { field: "ip_src_key" });
        if (!values.ip_src_addr) throw Object.assign(new Error("请选择源节点的探测地址。"), { field: "ip_src_addr" });
        const ip = String(values.node2_ip || "").trim();
        if (!isValidProbeIPAddress(ip)) throw Object.assign(new Error("请输入有效的 IPv4 或 IPv6 单播目标地址。"), { field: "node2_ip" });
        if (isIPv6(ip) !== isIPv6(values.ip_src_addr)) throw Object.assign(new Error("目标 IP 须与源地址使用相同 IP 地址族。"), { field: "node2_ip" });
        const customPort = parseOptionalPort(customPortInput.value);
        if (protocol === "tcp" && !customPort.valid) {
          throw Object.assign(new Error("目标端口须为 1–65535 整数。"), { field: "node2_port" });
        }
        payload = {
          name: String(values.name || "").trim(),
          group_name: groupNameAuto ? "" : groupName,
          group_name_auto: groupNameAuto,
          target_mode: "ip",
          node1: {
            agent_id: n1.agent_id,
            instance_id: n1.instance_id || "",
            name: n1.name,
            address: values.ip_src_addr,
            ...(customChoices.some(item => item.address === values.ip_src_addr && item.useNodeIP) ? { use_node_ip: true } : {}),
          },
          node2: {
            address: ip,
            name: ip,
            ...(protocol === "tcp" && customPort.port > 0 ? { port: customPort.port } : {}),
          },
          bidirectional: false,
        };
      } else {
        if (hopsState.length < 2) throw new Error("链路至少需要 2 个节点。");
        if (hopsState.length > MAX_HOPS) throw new Error(`单条链路最多支持 ${MAX_HOPS} 个节点。`);
        const seenAgents = new Set();
        const endpoints = hopsState.map((hop, idx) => {
          const item = nodeByKey.get(hop.key);
          if (!item) throw Object.assign(new Error(`第 ${idx + 1} 跳节点无效或当前无权限访问，请重新选择。`), { field: `hop_node_${idx}` });
          if (seenAgents.has(item.agent_id)) throw Object.assign(new Error("同一条链路中不能重复选择相同节点。"), { field: `hop_node_${idx}` });
          seenAgents.add(item.agent_id);
          if (!hop.address) throw Object.assign(new Error(`第 ${idx + 1} 跳节点缺少匹配协议族的可用探测地址。`), { field: `hop_addr_${idx}` });
          const hopPort = parseOptionalPort(hop.port);
          if (protocol === "tcp" && !hopPort.valid) {
            throw Object.assign(new Error(`第 ${idx + 1} 个节点端口须为 1–65535 整数。`), { field: `hop_port_${idx}` });
          }
          if (idx) {
            const left = outgoing(idx - 1);
            if (!left.address || isIPv6(left.address) !== isIPv6(hop.address)) {
              throw Object.assign(new Error(`第 ${idx} 段两端没有匹配的 IPv4 或 IPv6 地址。`), { field: `hop_addr_${idx}` });
            }
            if (left.address === hop.address) {
              throw Object.assign(new Error(`第 ${idx} 段两端探测 IP 相同，请选择不同地址。`), { field: `hop_addr_${idx}` });
            }
          }
          const separate = hop.next && (hop.next.address !== hop.address || hop.next.useNodeIP !== hop.useNodeIP);
          return {
            agent_id: item.agent_id,
            instance_id: item.instance_id || "",
            name: item.name,
            address: hop.address,
            ...(protocol === "tcp" && hopPort.port > 0 ? { port: hopPort.port } : {}),
            ...(hop.useNodeIP ? { use_node_ip: true } : {}),
            ...(separate ? { next_address: hop.next.address, next_use_node_ip: hop.next.useNodeIP } : {}),
          };
        });
        payload = {
          name: String(values.name || "").trim(),
          group_name: groupNameAuto ? "" : groupName,
          group_name_auto: groupNameAuto,
          target_mode: "",
          node1: endpoints[0],
          node2: endpoints[endpoints.length - 1],
          nodes: endpoints,
          bidirectional: Boolean(formEl.elements.bidirectional.checked),
        };
      }

      payload.parameters = {
        tool: "ping",
        protocol,
        count: Number(values.count),
        interval_ms: Number(values.interval_ms),
        timeout_ms: Number(values.timeout_ms),
        ...(protocol === "tcp"
          ? { port: parsedDefaultPort.port }
          : { size: Number(sizeInput.value) }),
      };
      payload.auto_enabled = Boolean(formEl.elements.auto_enabled.checked);
      payload.auto_interval_seconds = Number(values.auto_interval_seconds);
      payload.capture_route_on_anomaly = Boolean(captureRouteInput.checked);
      if (isEdit) payload.revision = Number(pair.revision || 0);

      let saved;
      try {
        saved = await ctx.api(isEdit ? `/dashboard/probes/${pathID(pair.id)}` : "/dashboard/probes", {
          method: isEdit ? "PUT" : "POST",
          body: payload,
        });
      } catch (error) {
        if (error?.status === 409) {
          void reloadProbes?.();
          if (String(error.message || "").includes("监测分组")) {
            error.field = "group_name";
          }
        }
        throw error;
      }
      if (!ctx.current() || !box?.open) return;

      const saveAsDefault = Boolean(formEl.elements.save_as_default?.checked);
      if (saveAsDefault) {
        ctx.preferences?.patch?.("topology", {
          default_protocol: protocol,
          default_count: intInRange(values.count, 1, 100, defaults.count),
          default_interval_ms: intInRange(values.interval_ms, 200, 5000, defaults.interval_ms),
          default_timeout_ms: intInRange(values.timeout_ms, 100, 5000, defaults.timeout_ms),
          default_port: parsedDefaultPort.valid && parsedDefaultPort.port > 0 ? parsedDefaultPort.port : defaults.port,
          default_size: intInRange(sizeInput.value, 0, 1400, defaults.size),
          default_auto_enabled: payload.auto_enabled,
          default_auto_interval_seconds: intInRange(values.auto_interval_seconds, 15, 3600, defaults.auto_interval_seconds),
          default_bidirectional: custom ? savedBidir : payload.bidirectional,
          default_capture_route_on_anomaly: payload.capture_route_on_anomaly,
        });
      }

      box.close();
      await onSaved?.(saved, { isEdit, previousGroupName: pair?.group_name || "" });
      await reloadProbes();
      const baseMsg = isEdit ? "监测分组已更新" : "监测分组已创建";
      ctx.announce(saveAsDefault ? `${baseMsg}，并已更新新建默认` : baseMsg);
    });

    const fields = form.querySelector(".a-form-fields");
    const fieldsScroll = node("div", { className: "a-probe-form-scroll" });
    fields.before(fieldsScroll);
    fieldsScroll.append(fields);
    const submit = form.querySelector('button[type="submit"]');
    submit.disabled = true;
    box = ctx.dialog(isEdit ? `编辑监测分组 · ${pair.group_name || pair.name}` : "新建监测分组", form, { size: "lg", surface: "a-probe-group-dialog" });
    const footer = form.querySelector(":scope > .a-dialog-footer");
    footer?.prepend(saveDefaultField);
    activeFormDialog = box;
    box.addEventListener("close", () => {
      if (activeFormDialog === box) activeFormDialog = null;
    }, { once: true });

    const populateNodes = (nodes) => {
      if (!ctx.current() || !box.open) return;
      nodesLoaded = true;
      const orderIDs = getOrderIDs();
      orderedNodes = orderNodesBySavedOrder(
        list(nodes).map((item) => ({ ...item, id: item.agent_id })),
        orderIDs,
      );
      nodeByKey.clear();
      orderedNodes.forEach((item) => nodeByKey.set(nodeKey(item), item));
      const srcItems = nodeOptionItems(new Set(), hopsState[0]);
      syncOptions(ipSrcNodeSelect, srcItems.length ? srcItems : [["", "暂无可用诊断节点", true]], hopsState[0]?.key || "");
      loadCustomSource();
      renderChainRows();
      readHint.hidden = true;
      submit.disabled = false;
    };

    void ctx.api("/network-diagnostics/nodes", { signal: ctx.signal })
      .then((nodes) => populateNodes(nodes))
      .catch((error) => {
        if (!ctx.current() || !box.open || error.name === "AbortError") return;
        readHint.hidden = true;
        ctx.announce(`诊断节点读取失败：${error.message}`, "error");
      });
  }

  async function mutatePair(pair, btn, action) {
    if (!canExecute() || !pair?.id || inFlightOps.has(pair.id)) return;
    const label = pair.group_name || pair.name || pair.id;
    if (action === "delete") {
      if (!await ctx.confirm(`确认删除监测分组“${label}”及其全部历史采样记录？`, "删除监测分组", { tone: "danger", facts: [["监测分组", label]] })) return;
    }
    inFlightOps.add(pair.id);
    try {
      await ctx.mutate(btn, async () => {
        try {
          if (action === "run") {
            const updated = await ctx.api(`/dashboard/probes/${pathID(pair.id)}/run`, { method: "POST" });
            if (!ctx.current()) return;
            applyProbeReceipt(updated);
            ctx.announce(isProbeRunning(updated) ? `已启动“${label}”测量` : `“${label}”测量已结束`);
          } else if (action === "stop") {
            const updated = await ctx.api(`/dashboard/probes/${pathID(pair.id)}/stop`, { method: "POST" });
            if (!ctx.current()) return;
            applyProbeReceipt(updated);
            ctx.announce(isProbeRunning(updated) ? `已发送“${label}”停止指令` : `“${label}”测量已结束`);
          } else if (action === "toggle") {
            const updated = await ctx.api(`/dashboard/probes/${pathID(pair.id)}`, {
              method: "PUT",
              body: {
                name: pair.name || "",
                group_name: pair.group_name_auto ? "" : (pair.group_name || ""),
                group_name_auto: Boolean(pair.group_name_auto),
                target_mode: pair.target_mode || "",
                node1: pair.node1,
                node2: pair.node2,
                ...(pair.target_mode !== "ip" && Array.isArray(pair.nodes) && pair.nodes.length >= 2 ? { nodes: pair.nodes } : {}),
                bidirectional: Boolean(pair.bidirectional),
                parameters: pair.parameters,
                auto_enabled: !pair.auto_enabled,
                auto_interval_seconds: pair.auto_interval_seconds || 60,
                capture_route_on_anomaly: Boolean(pair.capture_route_on_anomaly),
                revision: Number(pair.revision || 0),
              },
            });
            if (!ctx.current()) return;
            applyProbeReceipt(updated);
            ctx.announce(updated.auto_enabled ? `已启用“${label}”自动探测` : `已暂停“${label}”自动探测`);
          } else if (action === "delete") {
            await ctx.api(`/dashboard/probes/${pathID(pair.id)}`, { method: "DELETE" });
            await onDeleted?.(pair);
            ctx.announce(`监测分组“${label}”已删除`);
          }
          void reloadProbes();
        } catch (error) {
          if (error?.status === 409) {
            void reloadProbes?.();
          }
          throw error;
        }
      });
    } finally {
      inFlightOps.delete(pair.id);
    }
  }

  return {
    canView: canView(),
    canExecute: canExecute(),
    openCreate: (options = {}) => openProbeDialog(null, options),
    openEdit: (pair) => openProbeDialog(pair),
    mutatePair,
    open(targetProbeID = "", options = {}) {
      if (options?.edit && targetProbeID) {
        const target = (getProbes()?.pairs || []).find((item) => item.id === targetProbeID);
        if (target) {
          openProbeDialog(target);
          return;
        }
      }
      openProbeDialog(null, options);
    },
  };
}
