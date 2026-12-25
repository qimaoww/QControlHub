import { panelNavigation } from './panel-layout.js';
import { actionMenu } from './action-menu.js';
import { summaryStrip } from "./summary-strip.js";
import { apiDocsPage } from "./api-docs.js";
import { beginRead, loadingTable } from "./loading.js";
import { userPermissions } from "../modules/user-model.js";
import { node, icon, button, actions, stack, section, table, badge, statusBadge, field, filterbar, code, muted, list, pathID, notice, copyText, link } from "./ui.js";
import { formatDate as date, panelTimeZone } from "./appearance.js";
import { wallTime, wallTimeInstant } from "../modules/wall-time.js";
import { patch } from "./live-dom.js";

const keyColumns = ["名称", "前缀", "模式", "状态", "授权范围", "最近使用", "操作"];
const keyStatus = {
  active: ["有效", "ok"], expired: ["已过期", "warn"], disabled: ["已停用"], revoked: ["已撤销", "bad"],
};
const lastUsed = value => {
  const timestamp = date(value);
  const minute = timestamp.split(' · ', 1)[0].replace(/:\d{2}$/, '');
  return node('time', { datetime: value, title: timestamp, className: 'a-ellipsis' }, minute);
};

function apiKeysPanel(ctx) {
  let resource = { items: [], read_permissions: [], permissions: [] }, sequence = 0, scopeView = null;
  let statusFilter = "", touched = false;
  const search = field("搜索密钥", "key-search", "", { type: "search", placeholder: "密钥名称或前缀", maxlength: 200 });
  const query = search.querySelector("input");
  const stats = summaryStrip([["", "全部密钥"], ["active", "生效中", "ok"], ["expired", ...keyStatus.expired], ["revoked", ...keyStatus.revoked]], status => {
    touched = true; statusFilter = status;
    // Older control planes only accept the original account preference values.
    if (status !== "expired") ctx.preferences?.patch("api", { status });
    if (!create.disabled) draw(); else stats.update({}, statusFilter);
  });
  const results = node("div", {}, loadingTable(keyColumns, "API 密钥"));
  const create = button("创建密钥", () => edit(), { tone: "primary", disabled: true });
  const retry = button("重新读取", () => void load());
  let dismissReadError;
  const recovery = node("div", { className: "a-card-body a-stack" }, actions(retry)); recovery.hidden = true;
  const labels = { ...Object.fromEntries(userPermissions),
    'agents.grant': '节点转授权', 'certificates.read': '证书查看', 'certificates.manage': '证书管理',
    'certificates.grant': '证书转授权', 'preferences.read': '个人偏好查看', 'preferences.write': '个人偏好编辑',
    'agent-access.read': '共享授权查看', 'agent-access.write': '共享邀请回应', 'secrets.read': '敏感数据读取（含凭据）',
    'presets.read': '预设查看', 'archives.read': '档案查看', 'host-metrics.read': '主机指标', 'host-logs.read': '主机日志',
    'users.manage': '用户管理',
  };
  const dialogSection = (title, content) => node("div", { className: "a-dialog-section a-stack" },
    node("div", { className: "a-dialog-section-head" }, node("h3", {}, title)), content);
  const permissionBadges = items => node("div", { className: "a-actions a-api-perm-badges" },
    items.map(permission => badge(labels[permission] || permission)));
  async function load() {
    const request = ++sequence;
    recovery.hidden = true;
    results.hidden = false;
    if (create.disabled) {
      if (!results.firstChild) results.append(loadingTable(keyColumns, 'API 密钥'));
      results.firstChild.setLoading(true);
    }
    const finish = beginRead(ctx, 'API 密钥', results);
    try {
      const latest = await ctx.api("/settings/api-keys");
      if (!ctx.current() || request !== sequence) return;
      resource = latest; draw();
      dismissReadError?.(); recovery.hidden = true; create.disabled = false;
    } catch (error) {
      if (!ctx.current() || request !== sequence || error.name === "AbortError") return;
      dismissReadError = ctx.announce(`无法读取 API 密钥：${error.message}`, "error"); recovery.hidden = false;
      results.firstElementChild?.setReadError?.();
      if ([401, 403, 404].includes(error.status)) { scopeView?.box.close(); results.replaceChildren(); results.hidden = true; resource = { items: [], read_permissions: [], permissions: [] }; create.disabled = true; stats.update({}, statusFilter); }
    } finally { finish(); }
  }
  const body = key => ({ name: key.name, permissions: key.permissions, ip_allowlist: key.ip_allowlist,
    mode: key.mode || "read_only", expires_at: key.expires_at, revision: key.revision, disabled: key.disabled });
  function scopeContent(key) {
    return stack(node("p", {}, node("strong", {}, key.name)),
      node("dl", { className: "a-panel-facts" }, [
        ["创建时间", date(key.created_at)], ["到期时间", key.expires_at ? date(key.expires_at) : "永不过期"],
      ].map(([label, value]) => node("div", {}, node("dt", {}, label), node("dd", {}, value)))),
      dialogSection("业务权限",
        list(key.permissions).length ? permissionBadges(key.permissions) : muted("未授予业务权限")),
      dialogSection("来源 IP / CIDR", node("div", { className: "a-stack" },
        list(key.ip_allowlist).length ? key.ip_allowlist.map(address => muted(address)) : muted("不限制"))));
  }
  function showScope(id) {
    const key = list(resource.items).find(item => item.id === id);
    if (!ctx.current() || !key) return;
    const content = scopeContent(key), box = ctx.dialog("授权范围", content);
    scopeView = { id, content, box };
    box.addEventListener("close", () => { if (scopeView?.box === box) scopeView = null; }, { once: true });
  }
  function edit(key = null) {
    const available = list(resource.permissions?.length ? resource.permissions : resource.read_permissions);
    const controls = available.map(permission => field(labels[permission] || permission, `permission:${permission}`,
      key ? key.permissions.includes(permission) : false, { type: "checkbox" }));
    const timeZone = panelTimeZone();
    const localTime = key?.expires_at ? wallTime(key.expires_at, timeZone) : "";
    const form = ctx.form([
      node("div", { className: "a-api-key-fields" },
        field("名称", "name", key?.name || "", { required: true, maxlength: 100 }),
        field("模式", "mode", key?.mode || "read_only", { options: [["read_only", "只读"], ["read_write", "读写"]] }),
        field("到期时间", "expires_at", localTime, { type: "datetime-local", hint: "留空为永不过期" }),
        field("来源 IP / CIDR", "ip_allowlist", key?.ip_allowlist?.join("\n") || "", { multiline: 2, hint: "每行一个，留空不限制" })),
      dialogSection("业务权限", node("div", { className: "a-api-perm-grid" }, controls)),
    ], key ? "保存授权" : "创建密钥", async (values, element) => {
      let expiresAt = key?.expires_at || null;
      if (values.expires_at !== localTime) {
        const instant = values.expires_at ? wallTimeInstant(values.expires_at, timeZone) : null;
        if (instant && !Number.isFinite(+instant)) throw new Error("请选择面板时区内有效的到期时间");
        expiresAt = instant?.toISOString() ?? null;
      }
      const payload = { name: values.name, mode: values.mode, expires_at: expiresAt,
        ip_allowlist: values.ip_allowlist.split(/[\s,，]+/).filter(Boolean),
        permissions: available.filter(permission => { const control = element.elements.namedItem(`permission:${permission}`); return !control.disabled && control.checked; }),
        ...(key ? { revision: key.revision, disabled: key.disabled } : {}),
      };
      const saved = await ctx.api(key ? `/settings/api-keys/${pathID(key.id)}` : "/settings/api-keys", { method: key ? "PUT" : "POST", body: payload });
      if (!ctx.current() || !box.isConnected || !box.open) { saved.secret = ""; return; }
      box.close();
      if (!key && saved.secret) {
        const secret = code(saved.secret); saved.secret = "";
        secret.setAttribute("data-sensitive", "");
        const copy = button("复制密钥", event => void ctx.mutate(event.currentTarget, async () => {
          await copyText(secret.textContent, () => ctx.current() && revealed.open);
          if (ctx.current() && revealed.open) copy.replaceChildren(icon("check"), "已复制");
        }), {glyph:"copy","aria-live":"polite"});
        const revealed = ctx.dialog("API 密钥 已创建 · " + payload.name, stack(
          notice("密钥仅显示一次，关闭后无法再次查看。", "warn"),
          node("div", {className:"a-issued-key"}, secret, copy),
          node("dl", {className:"a-panel-facts"}, [
            ["授权模式", payload.mode === "read_only" ? "只读" : "读写"],
            ["业务权限", payload.permissions.length ? permissionBadges(payload.permissions) : "未授予业务权限"],
            ["来源 IP / CIDR", payload.ip_allowlist.join("、") || "不限制"],
          ].map(([name,value]) => node("div", {}, node("dt", {}, name), node("dd", {}, value)))),
          actions(button("我已保存", () => revealed.close(), {tone:"primary"}))));
        revealed.classList.add("a-api-key-receipt");
        revealed.addEventListener("close", () => { secret.textContent = ""; }, { once: true });
      }
      await load();
      if (key) ctx.announce("授权已保存");
    });
    function syncMode() {
      const readOnly = form.elements.mode.value === "read_only";
      for (const permission of available) {
        const control = form.elements.namedItem(`permission:${permission}`);
        control.disabled = readOnly && !list(resource.read_permissions).includes(permission);
      }
    }
    form.classList.add("a-api-key-form");
    form.elements.mode.addEventListener("change", syncMode); syncMode();
    const box = ctx.dialog(key ? "编辑 API 密钥" : "创建 API 密钥", form, { wide: true });
  }
  function draw() {
    results.hidden = false;
    const all = list(resource.items);
    const counts = { "": all.length, active: 0, expired: 0, revoked: 0 };
    for (const item of all) if (item.status && Object.hasOwn(counts, item.status)) counts[item.status]++;
    stats.update(counts, statusFilter);
    const term = query.value.trim().toLowerCase();
    const items = all.filter(item => (!statusFilter || item.status === statusFilter) &&
      [item.name, item.prefix].some(value => String(value || "").toLowerCase().includes(term)));
    const fresh = table(keyColumns, items.map(key => [
      node("span", { className: "a-api-key-name", title: key.name }, key.name),
      node("span", { className: "a-api-key-prefix", title: key.prefix }, `${key.prefix}…`),
      badge(key.mode === "read_write" ? "读写" : "只读"),
      statusBadge(...(keyStatus[key.status] || [key.status || "未知"])),
      node("span", { className: "a-api-scope" },
        button(`${list(key.permissions).length} 项权限 ↗`, () => showScope(key.id), { className: "a-api-scope-link", "aria-haspopup": "dialog" }),
        muted(list(key.ip_allowlist).length ? `${key.ip_allowlist.length} 个来源` : "不限 IP")),
      lastUsed(key.last_used_at),
      !key.revoked_at && actions(button("编辑授权", () => edit(key)),
        actionMenu(`${key.name} 的密钥操作`, [
        button(key.disabled ? "启用" : "停用", event => void ctx.mutate(event.currentTarget, async () => {
          await ctx.api(`/settings/api-keys/${pathID(key.id)}`, { method: "PUT", body: { ...body(key), disabled: !key.disabled } });
          await load();
        })),
        button("撤销", async event => {
          const control = event.currentTarget;
          if (!await ctx.confirm(`撤销后，使用“${key.name}”的请求将失去授权。`, "撤销 API 密钥", { tone: "danger", facts: [["名称", key.name], ["密钥前缀", key.prefix], ["授权模式", key.mode === "read_write" ? "读写" : "只读"]] }) || !ctx.current()) return;
          await ctx.mutate(control, async () => {
            await ctx.api(`/settings/api-keys/${pathID(key.id)}`, { method: "DELETE" });
            await load();
          });
        }, { tone: "danger" })])),
    ]), { label: "API 密钥", rowKey: (_, index) => items[index].id });
    if (!results.firstElementChild?.reconcileTable?.(fresh)) results.replaceChildren(fresh);
    if (scopeView) {
      const key = all.find(item => item.id === scopeView.id);
      if (key) patch(scopeView.content, scopeContent(key));
      else scopeView.box.close();
    }
  }
  void load();
  query.addEventListener("input", () => { if (!create.disabled) draw(); });
  ctx.onRefresh(load);
  void ctx.preferences?.ready().then(() => {
    if (!ctx.current() || touched) return;
    statusFilter = ctx.preferences.get("api").status || ""; if (!create.disabled) draw();
  });
  const skillDownload = link("下载管理 Skill", "/api/v1/management-skill");
  skillDownload.classList.add("a-api-skill-link");
  const panel = stack(filterbar(search, skillDownload, { summary: stats.element }), section(null, stack(recovery, results)));
  panel.classList.add('a-api-keys');
  panel.primaryAction = create;
  return panel;
}

export function apiPage(ctx) {
  const canManage = ctx.can("settings.manage");
  const requestedDocs = location.hash === "#api-docs" || new URLSearchParams(location.hash.split("?")[1]).get("tab") === "docs";
  let selected = !canManage || requestedDocs ? "docs" : "keys";
  const content = node("div", {}), panels = new Map(), refreshes = new Map();
  const workspace = node("div", { className: "a-api-workspace" }, content);
  const choices = [canManage && ["keys", "密钥"], ["docs", "接口规范"]].filter(Boolean);
  let tabTouched = false;
  const navigation = panelNavigation('API', choices, id => {
    tabTouched = true; ctx.preferences?.patch('api', {tab:id}); select(id);
  });
  navigation.element.classList.add('a-api-tabs');
  const compactHeader = window.matchMedia('(max-width: 768px)');
  function placeNavigation() {
    if (compactHeader.matches) workspace.prepend(navigation.element);
    else ctx.pageHeadingExtras(navigation.element);
  }
  placeNavigation();
  compactHeader.addEventListener('change', placeNavigation, { signal: ctx.signal });
  function select(id) {
    selected = id;
    navigation.select(id);
    if (!panels.has(id)) {
      const child = { ...ctx, onRefresh(read) { refreshes.set(id, read); }, pageActions() {} };
      const panel = id === "keys" ? apiKeysPanel(child) : apiDocsPage(child);
      panels.set(id, panel); content.append(panel);
    }
    for (const [name, panel] of panels) panel.hidden = name !== id;
    const panel = panels.get(id);
    if (id === "docs") {
      const download = link("下载 openapi.json", "/api/v1/openapi.json");
      download.download = "openapi.json";
      ctx.pageActions(download);
    } else {
      ctx.pageActions(...(panel?.primaryAction ? [panel.primaryAction] : []));
    }
    history.replaceState(null, "", id === "docs" ? "#api?tab=docs" : "#api");
  }
  content.addEventListener('input', () => { tabTouched = true; }, { signal: ctx.signal });
  ctx.onRefresh(() => refreshes.get(selected)?.());
  select(selected);
  const initialHash = location.hash;
  void ctx.preferences?.ready().then(() => {
    if (!ctx.current() || location.hash !== initialHash || tabTouched || requestedDocs) return;
    const saved = ctx.preferences.get('api').tab;
    if (choices.some(([id]) => id === saved)) select(saved);
  });
  return workspace;
}
