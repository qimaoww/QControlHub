import { observationFilters } from "./observability-table.js";
import { resourceField } from "./resource-picker.js";
import { actionMenu } from "./action-menu.js";
import { bindPreferenceFields } from "./preferences.js";
import { readRegion } from "./loading.js";
import {
  groupClientAccessEntries,
  clientAccessAddressChoices,
  clientAccessExport,
  clientAccessBatchExport,
  clientAccessSelectionExport,
  clientAccessProtocolCategory,
  clientAccessCategories,
  clientAccessRecordKey,
  sharedClientAccessEntries,
  filterClientAccessEntries,
  normalizeClientAccessFilters,
} from "../modules/client-access-model.js";
import { createNodeOrderSync, orderNodesBySavedOrder } from "../modules/node-order.js";
import { accountStorage } from "../modules/account-storage.js";
import { sameReadValue } from "../modules/read-coordinator.js";
import { segmentedField } from './preset-picker.js';
import { nodeDialogContext, nodeName } from './node-region.js';
import { listen, patch } from './live-dom.js';
import {
  copyText,
  node,
  icon,
  button,
  actions,
  stack,
  badge,
  statusBadge,
  field,
  muted,
  list,
  notice,
  pathID,
  filterReset,
} from "./ui.js";

const formats = [
  ["url", "分享链接"],
  ["mihomo", "Mihomo"],
  ["sing-box", "sing-box"],
  ["xray", "Xray"],
];
const groupModes = [
  ["flat", "平铺"],
  ["node", "按节点"],
  ["protocol", "按协议"],
];
const PAGE_SIZE = 25;

export async function clientAccessPage(ctx) {
  const ordering = createNodeOrderSync(
    (path, options = {}) => ctx.api(path, { ...options, body: options.body ? JSON.parse(options.body) : undefined }),
    accountStorage,
    ctx.current,
  );
  let entries = [];
  let agents = [];
  let loaded = false;
  let activeCategory = "";
  let activeKey = "";
  let currentRecords = [];
  let currentRecordsByKey = new Map();
  let previewOpen = true;
  let previewDismissed = false;
  let previewSeq = 0;
  let pageIndex = 0;
  let lastRenderSig = "";
  const selectedKeys = new Set();
  const collapsedGroups = new Set();

  const target = Object.fromEntries(new URLSearchParams(location.hash.split("?")[1]));
  let linked = ["agent", "instance", "engine", "inbound", "port"].every((name) => target[name]);
  const linkedEntries = (records) => (linked ? sharedClientAccessEntries(records, target) : records);

  const search = field('搜索接入配置', 'search', '', { type: 'search', placeholder: '节点、协议、入站或端口' });
  const groupAgent = (group) =>
    agents.find((agent) => agent.id === group.agent_id) || {
      id: group.agent_id,
      name: group.entries[0]?.agent_name || group.agent_id,
      region_code: group.entries[0]?.region_code || "",
    };
  const agentOptions = () => [
    ["", "全部节点"],
    ...groupClientAccessEntries(entries, agents).map((group) => {
      const agent = groupAgent(group);
      const label = nodeName(ctx, agent);
      if (agent.status) label.dataset.status = agent.status;
      return [group.agent_id, label];
    }),
  ];
  const agentFilter = resourceField('节点', 'agent', '', { options: agentOptions() });
  const format = field("导出格式", "format", "url", { options: formats });
  const formatSegments = segmentedField(format, "导出格式");
  format.classList.add("a-access-format-control");
  const formatSelect = format.querySelector("select");

  const groupField = field("分类方式", "group_by", "flat", { options: groupModes });
  const groupSegments = segmentedField(groupField, "分类方式");
  groupField.classList.add("a-access-group-control");
  const groupSelect = groupField.querySelector("select");

  const agentFor = (entry) => groupAgent({ agent_id: entry.agent_id, entries: [entry] });
  const dialogFor = (entry) => nodeDialogContext(ctx, agentFor(entry)).dialog;
  const selectedFormat = () => formatSelect.value;
  const current = () => ctx.current() && !ctx.signal.aborted;
  const page = stack();
  page.classList.add("a-access-page");
  const isWidePreview = () => page.getBoundingClientRect().width >= 64 * parseFloat(getComputedStyle(document.documentElement).fontSize);

  const scopes = new Map();
  let readSequence = 0;
  const urls = new Set();
  const timers = new Set();
  ctx.signal.addEventListener('abort', () => {
      urls.forEach((url) => URL.revokeObjectURL(url));
      timers.forEach(clearTimeout);
      urls.clear();
      timers.clear();
    }, { once: true });

  function download(value, name, type = "text/plain;charset=utf-8") {
    const url = URL.createObjectURL(new Blob([value], { type }));
    urls.add(url);
    const anchor = node("a", { href: url, download: name });
    document.body.append(anchor);
    anchor.click();
    anchor.remove();
    const timer = setTimeout(() => {
      URL.revokeObjectURL(url);
      urls.delete(url);
      timers.delete(timer);
    }, 1000);
    timers.add(timer);
  }

  function updateOptions(control, options) {
    const picker = control.querySelector("select");
    const selected = picker.value;
    const identity = (value) =>
      typeof value === "string"
        ? [value, ""]
        : [value.textContent, value.querySelector("[data-region-code]")?.dataset.regionCode || "", value.dataset.status || ""];
    const signature = JSON.stringify(options.map(([value, label]) => [value, ...identity(label)]));
    if (picker.dataset.options !== signature && !picker.matches(":open")) {
      picker.replaceChildren(picker.querySelector("button"), ...options.map(([value, label]) => node("option", { value }, label)));
      picker.dataset.options = signature;
    }
    picker.value = options.some(([value]) => value === selected) ? selected : "";
  }

  async function authorizedEntries(signal) {
    const received = list(await ctx.api("/client-access", { signal }).catch(error => {
      if (current() && !signal?.aborted && [401, 403, 404].includes(error.status)) clearEntries();
      throw error;
    }));
    if (!current() || signal?.aborted) throw Object.assign(new DOMException("接入范围已关闭", "AbortError"), { intentionalCancellation: true });
    return received;
  }

  function matching(received, entry, item) {
    const resource = received.find((candidate) => clientAccessRecordKey(candidate) === clientAccessRecordKey(entry));
    const profile = resource?.profiles?.find((candidate) => clientAccessRecordKey(resource, candidate) === clientAccessRecordKey(entry, item));
    return resource?.config_version === entry.config_version && JSON.stringify(profile) === JSON.stringify(item) ? profile : null;
  }

  async function validate(entry, item, scope) {
    const received = await authorizedEntries(scope?.controller.signal);
    if (loaded && matching(received, entry, item) && matching(entries, entry, item)) return;
    if (scope) invalidate(scope, received.some((candidate) => clientAccessRecordKey(candidate) === clientAccessRecordKey(entry)));
    throw new Error("接入配置已变更，请刷新后重试");
  }

  function track(box, entry, item, content, editor = false) {
    const controller = new AbortController();
    const scope = { box, entry, item, content, editor, controller };
    scopes.set(box, scope);
    box.addEventListener(
      "close",
      () => {
        controller.abort();
        scopes.delete(box);
      },
      { once: true },
    );
    return scope;
  }

  function invalidate(scope, stillAuthorized) {
    const { box, editor, content, controller } = scope;
    if (!stillAuthorized) {
      if (editor) ctx.setDirty(false);
      controller.abort();
      box.close();
      return;
    }
    if (controller.signal.aborted) return;
    controller.abort();
    ctx.announce("接入配置已变更，请关闭后重新打开", "warn");
    if (editor) {
      box.querySelectorAll(".a-dialog-body :is(input,select,button), .a-dialog-footer button[type=submit]").forEach((control) => {
        control.disabled = true;
        if (control.hasAttribute("aria-busy")) control.addEventListener("mutationend", () => { control.disabled = true; }, { once: true });
      });
    } else {
      content.replaceChildren();
      box.close();
    }
  }

  function flashCopied(control) {
    if (!control || !control.isConnected || !control.classList.contains("a-access-copy-btn")) return;
    const prev = control.dataset.origLabel || control.textContent;
    control.dataset.origLabel = prev;
    control.textContent = "已复制";
    control.dataset.copied = "true";
    const timer = setTimeout(() => {
      timers.delete(timer);
      if (control.isConnected) {
        control.textContent = control.dataset.origLabel || "复制";
        delete control.dataset.copied;
      }
    }, 1400);
    timers.add(timer);
  }

  function copy(value, control, check, error = "", active = current) {
    return ctx.mutate(control, async () => {
      await check();
      await copyText(String(value), active);
      if (active()) {
        flashCopied(control);
        ctx.announce(error ? `已复制可用方案；未输出：${error}` : "已复制", error ? "error" : undefined);
      }
    });
  }

  function copyBatch(agentID, control) {
    return ctx.mutate(control, async () => {
      const requestedFormat = selectedFormat();
      const received = await authorizedEntries();
      const groups = groupClientAccessEntries(linkedEntries(received), agents).filter((group) => !agentID || group.agent_id === agentID);
      const exported = clientAccessBatchExport(groups, requestedFormat);
      if (!exported.value) throw new Error(exported.errors.join("；") || "暂无可复制的接入配置");
      await copyText(exported.value, current);
      if (!current()) return;
      ctx.announce(
        exported.errors.length
          ? `已复制 ${exported.outputs.length} 个方案；未输出：${exported.errors.join("；")}`
          : `已复制 ${exported.outputs.length} 个方案`,
        exported.errors.length ? "error" : undefined,
      );
    });
  }

  function copyOrDownloadRecords(records, control, mode = "copy") {
    return ctx.mutate(control, async () => {
      const requestedFormat = selectedFormat();
      const received = await authorizedEntries();
      const fresh = [];
      for (const rec of records) {
        const key = clientAccessRecordKey(rec.entry, rec.item);
        for (const entry of linkedEntries(received)) {
          const matched = list(entry.profiles).find((item) => clientAccessRecordKey(entry, item) === key);
          if (matched) {
            fresh.push({ entry, item: matched });
            break;
          }
        }
      }
      const exported = clientAccessSelectionExport(fresh, requestedFormat);
      if (!exported.value) throw new Error(exported.errors.join("；") || "暂无可导出的接入配置");
      if (mode === "download") {
        const ext = requestedFormat === "mihomo" ? "yaml" : requestedFormat === "sing-box" || requestedFormat === "xray" ? "json" : "txt";
        const mime = ext === "json" ? "application/json;charset=utf-8" : ext === "yaml" ? "application/yaml;charset=utf-8" : "text/plain;charset=utf-8";
        download(exported.value, `client-access-${requestedFormat}.${ext}`, mime);
        if (current()) ctx.announce(`已下载 ${exported.outputs.length} 个方案`);
      } else {
        await copyText(exported.value, current);
        if (!current()) return;
        ctx.announce(
          exported.errors.length
            ? `已复制 ${exported.outputs.length} 个方案；未输出：${exported.errors.join("；")}`
            : `已复制 ${exported.outputs.length} 个方案`,
          exported.errors.length ? "error" : undefined,
        );
      }
    });
  }

  function secret(label, value, multiline, check, active, output) {
    const content = field(
      label,
      'export',
      String(value ?? ''),
      multiline ? { multiline: 8, readonly: true, spellcheck: false } : { type: 'password', readonly: true, autocomplete: 'off' },
    );
    const input = content.querySelector('input,textarea');
    const usable = () => active() && input.isConnected;
    let revealed = false;
    if (multiline) input.value = '••••••••';
    const toggle = button(
      "显示",
      (event) => {
        const control = event.currentTarget;
        void ctx.mutate(control, async () => {
          if (!revealed) await check();
          if (!usable()) return;
          revealed = !revealed;
          if (multiline) input.value = revealed ? String(value ?? "") : "••••••••";
          else input.type = revealed ? "text" : "password";
          control.textContent = revealed ? "隐藏" : "显示";
          control.setAttribute("aria-pressed", String(revealed));
        });
      },
      { "aria-pressed": "false" },
    );
    return stack(
      content,
      actions(
        toggle,
        button("复制", (event) => void copy(String(value ?? ""), event.currentTarget, check, "", usable)),
        output &&
          button("下载", (event) =>
            void ctx.mutate(event.currentTarget, async () => {
              await check();
              if (usable()) download(value, `client-config.${output.extension}`, output.mime);
            }),
          ),
      ),
    );
  }

  function details(entry, item) {
    const profile = item.profile || {};
    const chooser = field("导出格式", "detail_format", selectedFormat(), { options: formats });
    const choice = chooser.querySelector("select");
    segmentedField(chooser, "导出格式");
    const outputs = stack();
    const check = () => validate(entry, item, scope);
    const active = () => current() && scope.box.open && !scope.controller.signal.aborted;
    const content = stack(
      actions(muted(item.tag), muted(`端口 ${item.port}`)),
      ...list(profile.fields).map((part) => (part.secret ? secret(part.label, part.value, false, check, active) : field(part.label, "parameter", part.value, { readonly: true }))),
      chooser,
      outputs,
    );
    content.dataset.sensitive = "";
    const scope = track(dialogFor(entry)(`${item.protocol || entry.engine} · 参数详情`, content, { surface: "a-access-detail-dialog" }), entry, item, content);
    function renderOutputs() {
      const exported = clientAccessExport(item, choice.value);
      outputs.replaceChildren(...exported.outputs.map(output => secret([output.name, output.format].filter(Boolean).join(' · '), output.value, !output.isURL, check, active, output)));
      if (exported.error) ctx.announce(`接入参数不可用：${exported.error}`, 'error');
    }
    choice.addEventListener("change", () => {
      formatSelect.value = choice.value;
      formatSelect.dispatchEvent(new Event("change", { bubbles: true }));
      renderOutputs();
    });
    renderOutputs();
  }

  function drawQrCanvas(qr, label) {
    const canvas = node("canvas", {
      width: qr.size * 4,
      height: qr.size * 4,
      className: "a-access-qr",
      role: "img",
      "aria-label": label || "接入二维码",
    });
    const context = canvas.getContext("2d");
    context.fillStyle = "#fff";
    context.fillRect(0, 0, canvas.width, canvas.height);
    context.fillStyle = "#18181b";
    qr.data.forEach((row, y) => row.forEach((dark, x) => { if (dark) context.fillRect(x * 4, y * 4, 4, 4); }));
    return canvas;
  }

  async function qrCodes(entry, item, control) {
    await ctx.mutate(control, async () => {
      const [{ encode }] = await Promise.all([import("./qr-encoder.js"), validate(entry, item)]);
      if (!current()) return;
      const outputs = clientAccessExport(item, "url").outputs.filter((output) => output.isURL);
      const check = () => validate(entry, item, scope);
      const active = () => current() && scope.box.open && !scope.controller.signal.aborted;
      const codes = outputs.map((output) => {
        let qr;
        try {
          qr = encode(output.value, { border: 4 });
        } catch {
          return stack(
            notice("此链接超过二维码容量，请复制链接。"),
            actions(button("复制链接", (event) => void copy(output.value, event.currentTarget, check, "", active))),
          );
        }
        return stack(output.name && node("strong", {}, output.name), drawQrCanvas(qr, output.name || "接入二维码"));
      });
      const content = stack(...codes);
      const box = dialogFor(entry)("接入二维码", content, {size:"sm"});
      box.dataset.clientQr = "";
      const scope = track(box, entry, item, content);
    });
  }

  function display(entry, item) {
    let changed = false;
    const selector = { engine: entry.engine, config_id: entry.config_id, config_version: entry.config_version, tag: item.tag, port: Number(item.port) };
    const originalAddress = item.address_overridden ? item.address || "" : "";
    const choices = clientAccessAddressChoices(entry);
    const form = ctx.form(
      [
        muted(`${item.tag} · ${entry.engine} · 端口 ${item.port}`),
        field("客户端节点名称", "name", item.client_name || "", { maxlength: 100, placeholder: "留空使用入站标签" }),
        field("客户端连接地址", "address", originalAddress, {
          maxlength: 253,
          placeholder: "留空使用自动识别地址",
          hint: originalAddress ? null : `自动识别 · ${item.address || "未识别"}`,
        }),
        Boolean(choices.length) &&
          field("客户端地址协议栈", "address_mode", item.address_mode || "auto", {
            options: choices.map((choice) => [choice.value, choice.label]),
            disabled: Boolean(item.address_overridden),
          }),
      ],
      "保存参数",
      async (values) => {
        const body = { profile: selector, name: values.name.trim() };
        if (values.address.trim() !== originalAddress) body.address = values.address.trim();
        if (values.address_mode && values.address_mode !== (item.address_mode || "auto")) body.address_mode = values.address_mode;
        await validate(entry, item, scope);
        if (scope.controller.signal.aborted || !box.open) return;
        await ctx.api(`/agents/${pathID(entry.agent_id)}/client-address`, { method: "PUT", body });
        if (!ctx.current()) return;
        ctx.setDirty(false);
        box.close();
        await reload();
        ctx.announce("客户端显示参数已保存");
      },
    );
    for (const event of ["input", "change"]) form.addEventListener(event, () => { changed = true; ctx.setDirty(true); });
    if (item.address_overridden) {
      const resetAddress = button(
        "恢复自动识别",
        async (event) => {
          const control = event.currentTarget;
          if (
            !(await ctx.confirm(changed ? "清除手动连接地址并放弃未保存的修改？" : "清除当前端口的手动连接地址？", "恢复自动识别")) ||
            !ctx.current() ||
            !box.open
          )
            return;
          await ctx.mutate(control, async () => {
            await validate(entry, item, scope);
            if (scope.controller.signal.aborted || !box.open) return;
            await ctx.api(`/agents/${pathID(entry.agent_id)}/client-address`, { method: 'PUT', body: { address: '', profile: selector } });
            ctx.setDirty(false);
            box.close();
            await reload();
            ctx.announce("已恢复自动识别");
          });
        },
        { className: "a-dialog-footer-lead" },
      );
      form.querySelector(":scope > .a-actions").prepend(resetAddress);
    }
    const box = dialogFor(entry)('修改显示参数', form, { fixedFooter: true });
    const scope = track(box, entry, item, form, true);
    box.onRequestClose = async () => {
      if ((changed && !(await ctx.confirm("关闭显示参数？尚未保存的修改将丢弃。", "关闭"))) || !ctx.current()) return;
      ctx.setDirty(false);
      box.close();
    };
  }

  function copyableNodes(records) {
    return new Set(records.filter((entry) => entry.profiles?.length).map((entry) => entry.agent_id));
  }

  const formatInlineHost = node("div", { className: "a-access-format-inline", hidden: true });
  const linkedBanner = node("div", { className: "a-access-linked-bar", hidden: true });
  const categoryBar = node("div", { className: "a-access-categories", role: "group", "aria-label": "协议分类", hidden: true });
  const tableCard = node("section", { className: "a-card a-access-table-card" });
  const previewPanel = node("aside", { className: "a-card a-access-preview", "aria-label": "接入预览", hidden: true });
  const workbench = node("div", { className: "a-access-workbench" }, tableCard, previewPanel);
  const batchBar = node("div", { className: "a-access-batch-bar", "data-refresh-key": "access-batch", hidden: true });

  const emptyResult = (message) => node("p", { className: "a-empty a-access-empty", role: "status" }, message);

  const columns = [
    ["check", "选择"], ["node", "节点"], ["name", "入站名称"],
    ["port", "端口"], ["proto", "协议"], ["actions", "操作"],
  ];
  function tableHead(showNodeCol, checkbox) {
    return node("thead", {}, node("tr", {}, columns.map(([key, label]) => {
      if (key === "node" && !showNodeCol) return null;
      const title = key === "proto" ? "协议 / 内核" : label;
      return node("th", { "data-column": label, className: "a-access-col-" + key }, key === "check" ? checkbox : title);
    })));
  }

  function renderLoadingState() {
    workbench.hidden = false;
    categoryBar.replaceChildren(...Array.from({length:3}, () => node("i", {className:"a-skeleton", "aria-hidden":"true"})));
    categoryBar.hidden = false;
    const showNodeCol = groupSelect.value !== "node";
    const rows = Array.from({ length: 6 }, () => node("tr", { className: "a-skeleton-row", "aria-hidden": "true" },
      columns.map(([key, label]) => {
        if (key === "node" && !showNodeCol) return null;
        return node("td", { className: "a-access-col-" + key, "data-column": label }, node("i", { className: "a-skeleton" }));
      })));
    if (groupSelect.value !== "flat") {
      const heading = node("div", {className:"a-access-group-head"}, node("i", {className:"a-skeleton"}));
      rows.unshift(node("tr", {className:"a-access-group-row"}, node("td", {colSpan:rows[0].cells.length}, heading)));
    }
    tableCard.replaceChildren(node("div", { className: "a-access-records", "data-read-placeholder": "", "aria-hidden": "true", inert: true },
      node("div", { className: "a-table-scroll" }, node("table", { className: "a-access-table" },
        tableHead(showNodeCol), node("tbody", {}, rows)))));
    workbench.classList.toggle("a-access-has-preview", previewOpen && isWidePreview());
    previewPanel.hidden = true;
    batchBar.hidden = true;
  }

  function renderPreview(record) {
    previewSeq++;
    const seq = previewSeq;
    if (!loaded || !currentRecords.includes(record) || !previewOpen || !isWidePreview()) {
      previewPanel.replaceChildren();
      delete previewPanel.dataset.previewKey;
      previewPanel.hidden = true;
      workbench.classList.remove("a-access-has-preview");
      return;
    }
    const { entry, item, agent, key } = record;
    const name = item.client_name || entry.client_name || item.tag || "—";
    const exported = clientAccessExport(item, selectedFormat());
    const urlOutputs = clientAccessExport(item, "url").outputs.filter((output) => output.isURL);
    const canManage = ctx.can('agents.manage') && (entry.config_id || ctx.can('agents.manage', agent));
    const check = () => validate(entry, item);
    const active = () => current() && previewSeq === seq && activeKey === key && !previewPanel.hidden;

    const previewFlag = nodeName(ctx, agent).querySelector('.a-probe-flag');
    const head = node(
      "div",
      { className: "a-access-preview-head" },
      node("div", { className: "a-access-preview-title" }, previewFlag, node("strong", { title: name }, name)),
      button(
        "",
        () => {
          previewOpen = false;
          previewDismissed = true;
          renderPreview(null);
          tableCard.querySelectorAll("tr[aria-selected=true]").forEach((tr) => tr.setAttribute("aria-selected", "false"));
        },
        { glyph: "close", className: "a-icon-button", "aria-label": "关闭预览", title: "关闭预览" },
      ),
    );

    const metaStrip = node(
      "div",
      { className: "a-access-preview-meta" },
      node("span", { className: "a-access-preview-node", title: agent.name }, agent.name),
      node("span", { className: "a-access-preview-sep", "aria-hidden": "true" }),
      node("span", {}, entry.engine),
      node("span", { className: "a-access-preview-sep", "aria-hidden": "true" }),
      node("span", { className: "a-access-port" }, `端口 ${item.port}`),
    );

    const qrSlot = node("div", { className: "a-access-preview-qr" });
    if (urlOutputs.length) {
      qrSlot.append(node("div", { className: "a-access-qr-loading" }, muted("正在生成二维码…")));
      void import("./qr-encoder.js").then(({ encode }) => {
        if (!active()) return;
        const first = urlOutputs[0];
        try {
          const qr = encode(first.value, { border: 4 });
          qrSlot.replaceChildren(
            node("div", { className: "a-access-qr-frame" }, drawQrCanvas(qr, first.name || name)),
            muted(urlOutputs.length > 1 ? `扫码导入（${first.name || "方案 1"}）· ↑↓ 切换` : "扫码直接导入 · ↑↓ 切换条目"),
          );
        } catch {
          qrSlot.replaceChildren(notice("此链接超过二维码容量，请直接复制。"));
        }
      });
    } else {
      qrSlot.append(node("div", { className: "a-access-qr-native" }, muted("当前协议为原生配置，请直接复制或下载")));
    }

    // Masked export snippet
    let revealed = false;
    const maskedVal = "••••••••••••••••••••••••";
    const previewCode = node("code", { className: "a-access-preview-code" }, exported.value ? maskedVal : "当前格式不可用");
    const revealBtn = button(
      "显示",
      (event) => {
        const control = event.currentTarget;
        void ctx.mutate(control, async () => {
          if (!revealed) await check();
          if (!active()) return;
          revealed = !revealed;
          previewCode.textContent = revealed ? exported.value : maskedVal;
          previewCode.classList.toggle("is-revealed", revealed);
          control.textContent = revealed ? "隐藏" : "显示";
          control.setAttribute("aria-pressed", String(revealed));
        });
      },
      { disabled: !exported.value, "aria-pressed": "false", className: "a-access-preview-toggle" },
    );
    const exportSection = node(
      "div",
      { className: "a-access-preview-block" },
      node(
        "div",
        { className: "a-access-preview-label" },
        node("span", {}, `导出预览 · ${exported.format || selectedFormat()}`),
        revealBtn,
      ),
      previewCode,
      exported.error && muted(exported.error),
    );

    // Key-value parameters (top 4 concise fields so footer always stays above the fold on 900px screens)
    const rawFields = list(item.profile?.fields).slice(0, 4);
    const kvList = rawFields.length
      ? node(
          "div",
          { className: "a-access-preview-block" },
          node("div", { className: "a-access-preview-label" }, node("span", {}, "连接参数"), button("全部参数", () => details(entry, item), { className: "a-access-preview-link" })),
          node(
            "dl",
            { className: "a-access-kv" },
            ...rawFields.map((part) =>
              node(
                "div",
                {},
                node("dt", {}, part.label),
                node("dd", { className: part.secret ? "is-secret" : "" }, part.secret ? "••••••••" : String(part.value ?? "—")),
              ),
            ),
          ),
        )
      : null;

    const firstOut = exported.outputs[0];
    const foot = node(
      "div",
      { className: "a-access-preview-foot" },
      button(
        selectedFormat() === "url" && urlOutputs.length ? "复制链接" : "复制配置",
        (event) => void copy(exported.value, event.currentTarget, check, exported.error, active),
        { tone: "primary", disabled: !exported.value },
      ),
      button(
        "下载",
        (event) =>
          void ctx.mutate(event.currentTarget, async () => {
            await check();
            if (!active() || !exported.value) return;
            const ext = firstOut?.extension || "txt";
            const mime = firstOut?.mime || "text/plain;charset=utf-8";
            download(exported.value, `${item.tag || "client-config"}.${ext}`, mime);
            ctx.announce("已下载配置文件");
          }),
        { disabled: !exported.value },
      ),
      canManage && button("修改", () => display(entry, item)),
    );

    const body = node("div", { className: "a-access-preview-body" }, metaStrip, qrSlot, exportSection, kvList);
    previewPanel.replaceChildren(head, body, foot);
    previewPanel.dataset.previewKey = key;
    previewPanel.hidden = false;
    workbench.classList.add("a-access-has-preview");
  }

  function syncSelection() {
    // patch() preserves native input state. Selection here belongs to the
    // current list, so reconcile the live controls, including reused headers.
    const rows = tableCard.querySelectorAll("tr.a-access-row");
    let checked = 0;
    for (const row of rows) {
      const selected = selectedKeys.has(row.dataset.accessKey);
      row.querySelector(".a-access-check").checked = selected;
      row.classList.toggle("is-checked", selected);
      if (selected) checked++;
    }
    const header = tableCard.querySelector(".a-access-check-all");
    if (header) {
      header.checked = checked > 0 && checked === rows.length;
      header.indeterminate = checked > 0 && checked < rows.length;
    }
    const selectedRecords = currentRecords.filter((rec) => selectedKeys.has(rec.key));
    if (!selectedRecords.length) {
      batchBar.hidden = true;
      batchBar.replaceChildren();
      return;
    }
    batchBar.hidden = false;
    batchBar.replaceChildren(
      node("span", { className: "a-access-batch-count" }, `已选 ${selectedRecords.length} 条`),
      actions(
        button("复制所选", (event) => void copyOrDownloadRecords(selectedRecords, event.currentTarget, "copy"), { className: "a-access-batch-primary" }),
        button("下载", (event) => void copyOrDownloadRecords(selectedRecords, event.currentTarget, "download"), { className: "a-access-batch-secondary" }),
        button(
          "清空",
          () => {
            selectedKeys.clear();
            draw();
          },
          { className: "a-access-batch-clear" },
        ),
      ),
    );
  }

  function openRecord(record, qrControl) {
    if (!record || !loaded) return;
    if (!isWidePreview()) {
      if (qrControl) void qrCodes(record.entry, record.item, qrControl);
      else details(record.entry, record.item);
      return;
    }
    activeKey = record.key;
    previewOpen = true;
    previewDismissed = false;
    highlightActiveRow();
    renderPreview(record);
  }

  function renderRow(record, showNodeCol) {
    const { entry, item, agent, available, key } = record;
    const exported = clientAccessExport(item, selectedFormat());
    const name = item.client_name || entry.client_name || item.tag || "—";
    const protocol = [item.protocol, entry.engine].filter(Boolean).join(" · ");
    const hasQR = clientAccessExport(item, "url").outputs.some((output) => output.isURL);
    const canManage = ctx.can('agents.manage') && (entry.config_id || ctx.can('agents.manage', agent));
    const isSelected = selectedKeys.has(key);
    const isActive = previewOpen && activeKey === key && isWidePreview();

    const checkbox = node("input", {
      type: "checkbox",
      className: "a-access-check",
      checked: isSelected,
      "aria-label": `选择 ${name}`,
    });
    listen(checkbox, "change", (event) => {
      if (event.currentTarget.checked) selectedKeys.add(key);
      else selectedKeys.delete(key);
      syncSelection();
    });

    const nodeCellContent = node("div", { className: "a-access-node-cell" }, nodeName(ctx, agent, available));
    const entryDiv = node(
      "div",
      {
        className: "a-record-line a-access-entry",
        title: [name, item.tag !== name && item.tag, item.address || entry.address, exported.format, exported.error].filter(Boolean).join(" · "),
      },
      node("strong", {}, name),
    );
    const portCell = node("span", { className: "a-access-port" }, item.port ? String(item.port) : "—");
    const protoCell = node(
      "span",
      { className: "a-access-protocols" },
      protocol && badge(protocol),
      !exported.value && statusBadge("不可用", "warn"),
    );

    // A row or an already open action menu can outlive the response that
    // created it. Resolve its stable key at the instant of the action.
    const withRecord = action => event => {
      const latest = currentRecordsByKey.get(key);
      if (latest) action(latest, event.currentTarget);
    };
    const copyBtn = button(
      '复制',
      withRecord(({ entry, item }, control) => {
        const output = clientAccessExport(item, selectedFormat());
        void copy(output.value, control, () => validate(entry, item), output.error);
      }),
      { title: '复制', 'aria-label': '复制', disabled:!exported.value, className: 'a-access-copy-btn' },
    );
    const qrBtn = hasQR && button("", withRecord(openRecord),
      { glyph: "qr", title: "二维码", "aria-label": "二维码", className: "a-access-icon" });
    const menuItems = [
      button('参数详情', withRecord(({ entry, item }) => details(entry, item))),
      hasQR && isWidePreview() && button('独立弹窗扫码', withRecord(({ entry, item }, control) => void qrCodes(entry, item, control))),
      canManage && button('修改显示参数', withRecord(({ entry, item }) => display(entry, item))),
    ];
    const moreBtn = actionMenu("接入操作", menuItems);

    const tr = node(
      "tr",
      {
        className: `a-access-row${isSelected ? " is-checked" : ""}${isActive ? " is-active" : ""}`,
        "aria-selected": String(isActive),
      },
      node("td", { "data-column": "选择", className: "a-access-col-check" }, checkbox),
      showNodeCol && node("td", { "data-column": "节点", className: "a-access-col-node" }, nodeCellContent),
      node("td", { "data-column": "入站名称", className: "a-access-col-name" }, entryDiv),
      node("td", { "data-column": "端口", className: "a-access-col-port" }, portCell),
      node("td", { "data-column": "协议", className: "a-access-col-proto" }, protoCell),
      node("td", { "data-column": "操作", className: "a-access-col-actions" }, actions(copyBtn, qrBtn, moreBtn)),
    );
    tr.dataset.clientAgent = entry.agent_id;
    tr.dataset.accessKey = key;
    tr.dataset.refreshKey = key;
    listen(tr, "click", (event) => {
      if (event.target.closest("button,input,label,a,.a-action-menu")) return;
      openRecord(currentRecordsByKey.get(key));
    });
    return tr;
  }

  function highlightActiveRow() {
    const visible = previewOpen && isWidePreview();
    tableCard.querySelectorAll("tr.a-access-row").forEach((tr) => {
      const hit = visible && tr.dataset.accessKey === activeKey;
      tr.classList.toggle("is-active", hit);
      tr.setAttribute("aria-selected", String(hit));
    });
  }

  function draw() {
    accessFilters.update();
    if (!loaded) return;
    const scoped = linkedEntries(entries);
    const copyable = copyableNodes(scoped);
    batchCopy.disabled = !copyable.size || batchCopy.hasAttribute("aria-busy");
    updateOptions(agentFilter, agentOptions());

    if (linked) {
      linkedBanner.hidden = false;
      linkedBanner.replaceChildren(
        muted(`当前仅展示指定入站 · ${target.inbound}（端口 ${target.port}）`),
        button("查看全部", () => {
          leaveLinked();
          search.querySelector("input").value = "";
          agentFilter.querySelector("select").value = "";
          draw();
        }),
      );
      search.querySelector("input").value = target.inbound;
      agentFilter.querySelector("select").value = target.agent;
    } else {
      linkedBanner.hidden = true;
      linkedBanner.replaceChildren();
    }

    const available = groupClientAccessEntries(entries, agents).map(groupAgent);
    const filters = normalizeClientAccessFilters(entries, available, {
      query: search.querySelector('input').value,
      agent: agentFilter.querySelector('select').value,
      category: activeCategory,
    });
    agentFilter.querySelector('select').value = filters.agent;
    activeCategory = filters.category;

    // Categories are computed on node-filtered + query-filtered-less-category scope so users can switch categories cleanly
    const agentScoped = filterClientAccessEntries(scoped, { agent: filters.agent, query: filters.query });
    const cats = clientAccessCategories(agentScoped);
    const totalProfilesInScope = cats.reduce((sum, cat) => sum + cat.count, 0);
    if (cats.length > 0) {
      categoryBar.hidden = false;
      const pills = [
        { key: "", label: "全部分类", count: totalProfilesInScope },
        ...cats,
      ].map((cat) => {
        const isCurrent = activeCategory === cat.key;
        const btn = button(
          "",
          () => {
            leaveLinked();
            activeCategory = cat.key;
            pageIndex = 0;
            draw();
          },
          {
            className: `a-access-cat-pill${isCurrent ? " is-active" : ""}`,
            "aria-pressed": String(isCurrent),
          },
        );
        btn.dataset.category = cat.key;
        btn.append(node("span", {}, cat.label), node("span", { className: "a-access-cat-count" }, String(cat.count)));
        return btn;
      });
      categoryBar.replaceChildren(...pills);
    } else {
      categoryBar.hidden = true;
      categoryBar.replaceChildren();
    }

    const filteredEntries = filterClientAccessEntries(scoped, filters);
    const groups = groupClientAccessEntries(filteredEntries, agents);

    // Flatten all visible records in canonical node order
    const allRecords = [];
    const diagnostics = [];
    for (const group of groups) {
      const agent = groupAgent(group);
      const groupRows = [];
      for (const entry of group.entries) {
        for (const item of list(entry.profiles)) {
          const rec = {
            entry,
            item,
            agent,
            available,
            key: clientAccessRecordKey(entry, item),
            category: clientAccessProtocolCategory(item.protocol, entry.engine),
          };
          allRecords.push(rec);
          groupRows.push(rec);
        }
      }
      const groupDiags = [
        ...new Set(
          group.entries
            .filter((entry) => !entry.profiles?.length && (entry.error || entry.address_required))
            .map((entry) => entry.error || "暂无接入地址"),
        ),
      ];
      if (!groupRows.length && groupDiags.length) {
        diagnostics.push({ agent, group, messages: groupDiags });
      }
    }

    currentRecords = allRecords;
    currentRecordsByKey = new Map(allRecords.map(rec => [rec.key, rec]));
    for (const k of [...selectedKeys]) {
      if (!currentRecordsByKey.has(k)) selectedKeys.delete(k);
    }

    // Keep or pick active preview record
    if (!allRecords.length) {
      activeKey = "";
    } else if (!currentRecordsByKey.has(activeKey)) {
      activeKey = allRecords[0].key;
      if (!previewDismissed) previewOpen = true;
    }

    const mode = groupSelect.value || "flat";
    const showNodeCol = mode !== "node";
    const colCount = showNodeCol ? 6 : 5;

    const renderSig = JSON.stringify([
      mode,
      isWidePreview(),
      selectedFormat(),
      filters,
      pageIndex,
      [...collapsedGroups].sort(),
      allRecords.map((rec) => [rec.key, rec.agent.name, rec.agent.region_code, rec.entry.config_version, rec.item.client_name, rec.item.port, rec.item.protocol, rec.item.error, rec.item.mihomo_error, rec.item.mihomo_yaml?.length || 0]),
      diagnostics.map((d) => [d.group.agent_id, d.agent.name, d.agent.region_code, d.messages]),
    ]);
    if (renderSig === lastRenderSig && tableCard.children.length) {
      highlightActiveRow();
      syncSelection();
      const activeRecord = currentRecordsByKey.get(activeKey);
      if (previewPanel.dataset.previewKey !== activeKey || previewPanel.hidden === (previewOpen && isWidePreview() && Boolean(activeRecord))) {
        renderPreview(activeRecord);
      }
      return;
    }
    lastRenderSig = renderSig;

    if (!allRecords.length && !diagnostics.length) {
      tableCard.replaceChildren(emptyResult(copyable.size ? "没有符合条件的接入配置" : "暂无数据"));
      renderPreview(null);
      syncSelection();
      return;
    }

    let visibleRecords = allRecords;
    let totalPages = 1;
    if (mode === "flat" && allRecords.length > PAGE_SIZE) {
      totalPages = Math.ceil(allRecords.length / PAGE_SIZE);
      if (pageIndex >= totalPages) pageIndex = totalPages - 1;
      if (pageIndex < 0) pageIndex = 0;
      visibleRecords = allRecords.slice(pageIndex * PAGE_SIZE, (pageIndex + 1) * PAGE_SIZE);
    } else {
      pageIndex = 0;
    }

    const selectAllChk = node("input", {
      type: "checkbox",
      className: "a-access-check a-access-check-all",
      "aria-label": "全选当前列表",
    });
    listen(selectAllChk, "change", (event) => {
      for (const row of tableCard.querySelectorAll("tr.a-access-row")) {
        if (event.currentTarget.checked) selectedKeys.add(row.dataset.accessKey);
        else selectedKeys.delete(row.dataset.accessKey);
      }
      syncSelection();
    });

    const thead = tableHead(showNodeCol, selectAllChk);
    const tbody = node("tbody", {});
    if (mode === "flat") {
      for (const rec of visibleRecords) tbody.append(renderRow(rec, true));
    } else if (mode === "node") {
      const byNode = new Map();
      for (const rec of allRecords) {
        const id = rec.entry.agent_id;
        if (!byNode.has(id)) byNode.set(id, { agent: rec.agent, available: rec.available, records: [] });
        byNode.get(id).records.push(rec);
      }
      for (const [id, bucket] of byNode) {
        const gKey = `node:${id}`;
        const collapsed = collapsedGroups.has(gKey);
        const toggleBtn = button(
          "",
          () => {
            if (collapsedGroups.has(gKey)) collapsedGroups.delete(gKey);
            else collapsedGroups.add(gKey);
            draw();
          },
          { className: "a-access-group-toggle", "aria-expanded": String(!collapsed) },
        );
        toggleBtn.append(
          node("span", { className: "a-access-caret", "aria-hidden": "true" }, icon("chevron")),
          nodeName(ctx, bucket.agent, bucket.available),
          node("span", { className: "a-access-group-count" }, `${bucket.records.length} 条`),
        );
        const gHead = node(
          "tr",
          { className: "a-access-group-row" },
          node(
            "td",
            { colSpan: colCount },
            node(
              "div",
              { className: "a-access-group-head" },
              toggleBtn,
              bucket.records.length >= 2 &&
                button("复制本组", (event) => void copyOrDownloadRecords(bucket.records, event.currentTarget, "copy"), {
                  className: "a-access-group-copy",
                }),
            ),
          ),
        );
        gHead.dataset.clientAgent = id;
        tbody.append(gHead);
        if (!collapsed) {
          for (const rec of bucket.records) tbody.append(renderRow(rec, false));
        }
      }
    } else if (mode === "protocol") {
      const byProto = new Map();
      for (const rec of allRecords) {
        if (!byProto.has(rec.category)) byProto.set(rec.category, []);
        byProto.get(rec.category).push(rec);
      }
      for (const [cat, recs] of byProto) {
        const gKey = `proto:${cat}`;
        const collapsed = collapsedGroups.has(gKey);
        const toggleBtn = button(
          "",
          () => {
            if (collapsedGroups.has(gKey)) collapsedGroups.delete(gKey);
            else collapsedGroups.add(gKey);
            draw();
          },
          { className: "a-access-group-toggle", "aria-expanded": String(!collapsed) },
        );
        toggleBtn.append(
          node("span", { className: "a-access-caret", "aria-hidden": "true" }, icon("chevron")),
          node("strong", {}, cat),
          node("span", { className: "a-access-group-count" }, `${recs.length} 条`),
        );
        const gHead = node(
          "tr",
          { className: "a-access-group-row" },
          node(
            "td",
            { colSpan: colCount },
            node(
              "div",
              { className: "a-access-group-head" },
              toggleBtn,
              recs.length >= 2 &&
                button("复制本组", (event) => void copyOrDownloadRecords(recs, event.currentTarget, "copy"), {
                  className: "a-access-group-copy",
                }),
            ),
          ),
        );
        tbody.append(gHead);
        if (!collapsed) {
          for (const rec of recs) tbody.append(renderRow(rec, true));
        }
      }
    }

    const tableWrap = allRecords.length
      ? node(
          "div",
          { className: "a-access-records" },
          node("div", { className: "a-table-scroll" }, node("table", { className: "a-access-table", "aria-label": "客户端接入" }, thead, tbody)),
        )
      : null;

    const pager =
      totalPages > 1
        ? node(
            "div",
            { className: "a-access-pager" },
            muted(`共 ${allRecords.length} 条 · 第 ${pageIndex + 1} / ${totalPages} 页`),
            actions(
              button("上一页", () => { pageIndex = Math.max(0, pageIndex - 1); draw(); }, { disabled: pageIndex === 0 }),
              button("下一页", () => { pageIndex = Math.min(totalPages - 1, pageIndex + 1); draw(); }, { disabled: pageIndex >= totalPages - 1 }),
            ),
          )
        : null;

    const diagNodes = diagnostics.length
      ? node(
          "div",
          { className: "a-access-diagnostics" },
          ...diagnostics.map(({ agent, group, messages }) => {
            const box = node(
              "div",
              { className: "a-access-diag-item" },
              node("div", { className: "a-access-diag-node" }, nodeName(ctx, agent, available)),
              ...messages.map((message) => notice(message)),
            );
            box.dataset.clientAgent = group.agent_id;
            return box;
          }),
        )
      : null;

    patch(tableCard, node('section', { className: 'a-card a-access-table-card' }, ...[tableWrap, pager, diagNodes, batchBar].filter(Boolean)));
    syncSelection();

    const activeRecord = currentRecordsByKey.get(activeKey);
    renderPreview(activeRecord);
  }

  function leaveLinked() {
    if (!linked) return;
    linked = false;
    history.replaceState(null, "", "#client-access");
  }

  async function reload(signal) {
    const sequence = ++readSequence;
    const received = signal ? await ctx.api("/client-access", { signal }) : await authorizedEntries();
    if (!ctx.current() || signal?.aborted || sequence !== readSequence) return;
    // Refresh the preview even for same-length edits under the same key.
    const nextEntries = list(received);
    if (!sameReadValue(entries, nextEntries)) lastRenderSig = "";
    entries = nextEntries;
    loaded = true;
    workbench.hidden = false;
    updateOptions(agentFilter, agentOptions());
    const authorized = new Set(entries.map((entry) => clientAccessRecordKey(entry)));
    for (const scope of scopes.values()) {
      if (!matching(entries, scope.entry, scope.item)) invalidate(scope, authorized.has(clientAccessRecordKey(scope.entry)));
    }
    draw();
  }

  search.querySelector("input").addEventListener("input", () => {
    leaveLinked();
    pageIndex = 0;
    draw();
  });
  agentFilter.querySelector("select").addEventListener("change", () => {
    leaveLinked();
    pageIndex = 0;
    draw();
  });
  formatSelect.addEventListener("change", () => {
    draw();
  });
  function refreshLayout() {
    if (loaded) draw();
    else if (tableCard.querySelector("[data-read-placeholder]")) renderLoadingState();
  }
  groupSelect.addEventListener("change", () => {
    pageIndex = 0;
    refreshLayout();
  });

  bindPreferenceFields(ctx, "client-access", [search, agentFilter, format, groupField], {
    explicit: linked ? ["search", "agent"] : [],
    restore: () => {
      formatSegments.sync();
      groupSegments.sync();
      refreshLayout();
    },
  });

  // Keyboard navigation: ArrowUp / ArrowDown step through rows, Escape clears batch selection
  const onKeyDown = (event) => {
    if (!current() || !loaded || document.querySelector("dialog[open]")) return;
    if (event.key === "Escape" && selectedKeys.size) {
      selectedKeys.clear();
      draw();
      return;
    }
    if ((event.key === "ArrowDown" || event.key === "ArrowUp") && isWidePreview() && currentRecords.length) {
      if (event.target.closest("input,textarea,select,button")) return;
      event.preventDefault();
      const idx = currentRecords.findIndex((rec) => rec.key === activeKey);
      const nextIdx = event.key === "ArrowDown" ? Math.min(currentRecords.length - 1, idx + 1) : Math.max(0, idx - 1);
      const next = currentRecords[nextIdx];
      if (currentRecords.includes(next)) {
        openRecord(next);
        tableCard.querySelector(`tr[data-access-key="${CSS.escape(next.key)}"]`)?.scrollIntoView({ block: "nearest" });
      }
    }
  };
  window.addEventListener("keydown", onKeyDown, { signal: ctx.signal });

  // Sync format switcher between topbar (desktop) and inline bar (compact/mobile)
  const compactTop = matchMedia("(max-width: 960px)");
  let widePreview = isWidePreview();
  let layoutFrame;
  const previewSize = new ResizeObserver(() => {
    const wide = isWidePreview();
    if (wide === widePreview) return;
    widePreview = wide;
    // Reflowing the list changes the observed page height. Do it outside
    // the observer delivery cycle, coalescing intermediate rail widths.
    cancelAnimationFrame(layoutFrame);
    layoutFrame = requestAnimationFrame(refreshLayout);
  });
  const syncFormatHost = () => {
    if (compactTop.matches || !ctx.pageHeadingExtras) {
      ctx.pageHeadingExtras?.();
      formatInlineHost.replaceChildren(format);
      formatInlineHost.hidden = false;
    } else {
      ctx.pageHeadingExtras(format);
      formatInlineHost.replaceChildren();
      formatInlineHost.hidden = true;
    }
  };
  compactTop.addEventListener("change", syncFormatHost, { signal: ctx.signal });
  previewSize.observe(page);
  ctx.signal.addEventListener("abort", () => {
    previewSize.disconnect();
    cancelAnimationFrame(layoutFrame);
  }, { once: true });

  const batchCopy = button('复制全部节点', (event) => void copyBatch('', event.currentTarget), { tone: 'primary', disabled: true });
  batchCopy.addEventListener('mutationend', () => {
    batchCopy.disabled = !copyableNodes(linkedEntries(entries)).size;
  });
  ctx.pageActions?.(batchCopy);

  function hideUnavailable() {
    categoryBar.hidden = true;
    categoryBar.replaceChildren();
    tableCard.replaceChildren();
    workbench.hidden = true;
  }
  function clearEntries() {
    readSequence++;
    loaded = false;
    entries = [];
    currentRecords = [];
    currentRecordsByKey.clear();
    activeKey = "";
    previewOpen = false;
    previewDismissed = false;
    renderPreview(null);
    lastRenderSig = "";
    batchCopy.disabled = true;
    selectedKeys.clear();
    syncSelection();
    linkedBanner.hidden = true;
    linkedBanner.replaceChildren();
    updateOptions(agentFilter, agentOptions());
    scopes.forEach((scope) => invalidate(scope, false));
    hideUnavailable();
  }
  workbench.setReadError = hideUnavailable;
  const entryRead = readRegion(ctx, "接入配置", reload, () => {}, {
    view: [workbench, categoryBar], clear: clearEntries, onRetry: renderLoadingState,
  });
  const nodeRead = readRegion(
    ctx,
    "节点名称",
    (signal) => ctx.api("/agents", { signal }),
    (value) => {
      agents = orderNodesBySavedOrder(list(value), ordering.ids());
      draw();
    },
    {
      clear() {
        agents = [];
        draw();
      },
    },
  );
  const orderRead = readRegion(
    ctx,
    "节点排序",
    () => ordering.load(),
    () => {
      agents = orderNodesBySavedOrder(agents, ordering.ids());
      draw();
    },
    { blocking: false },
  );

  const resetFields = node("div", {}, search, agentFilter, groupField);
  const reset = filterReset(resetFields);
  reset.addEventListener("click", () => {
    leaveLinked();
    activeCategory = "";
    pageIndex = 0;
    collapsedGroups.clear();
    selectedKeys.clear();
    if (formatSelect.value !== "url") {
      formatSelect.value = "url";
      formatSelect.dispatchEvent(new Event("change", { bubbles: true }));
    }
    draw();
  });

  const accessFilters = observationFilters(
    "access-secondary-filters",
    [agentFilter, groupField, actions(reset)],
    () => Number(Boolean(agentFilter.querySelector("select").value)) + Number(groupSelect.value !== "flat") + Number(Boolean(activeCategory)),
  );
  const toolbar = node("div", { className: "a-filterbar a-access-toolbar" }, search, accessFilters.toggle, accessFilters.group);
  accessFilters.update();
  syncFormatHost();

  renderLoadingState();
  page.append(
    ...(ctx.can("agents.read") ? [nodeRead.element] : []),
    orderRead.element,
    formatInlineHost,
    linkedBanner,
    toolbar,
    entryRead.element,
    categoryBar,
    workbench,
  );
  void entryRead.load();
  if (ctx.can("agents.read")) void nodeRead.load();
  void orderRead.load();
  ctx.onRefresh(() => Promise.all([entryRead.load(), ctx.can("agents.read") && nodeRead.load(), orderRead.load()]));
  return page;
}
