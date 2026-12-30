import { allEngines as engineIDs, panelSettingOptions } from "../modules/runtime-defaults.js";
import { readRegion, loadingTable } from "./loading.js";
import { panelNavigation } from "./panel-layout.js";
import { settingsProxyPanel } from "./proxy-ingresses.js";
import { node, button, actions, stack, grid, section, table, statusBadge, field, code, muted, list, pathID, copyText, link } from "./ui.js";
import { formatDate as date } from "./appearance.js";
import { siteBrandingSettings } from "./site-branding.js";

const numericFields = [
  ["task_page_size", "任务每页条数", panelSettingOptions.task_page_size],
  ["task_poll_interval_ms", "任务刷新间隔（毫秒）", panelSettingOptions.task_poll_interval_ms],
  ["agent_heartbeat_interval_seconds", "节点心跳间隔（秒）", panelSettingOptions.agent_heartbeat_interval_seconds],
  ["agent_metrics_interval_seconds", "指标上报间隔（秒）", panelSettingOptions.agent_metrics_interval_seconds],
  ["agent_offline_threshold_seconds", "离线阈值（秒）", panelSettingOptions.agent_offline_threshold_seconds],
  ["task_stale_timeout_seconds", "任务超时（秒）", panelSettingOptions.task_stale_timeout_seconds],
  ["install_task_stale_timeout_seconds", "安装任务超时（秒）", panelSettingOptions.install_task_stale_timeout_seconds],
  ["task_max_attempts", "最大尝试次数", panelSettingOptions.task_max_attempts],
  ["public_ip_probe_interval_seconds", "公网地址探测间隔（秒）", panelSettingOptions.public_ip_probe_interval_seconds],
  ["core_log_retention_days", "内核日志保留天数", panelSettingOptions.core_log_retention_days],
  ["agent_core_log_max_mib", "节点单个日志上限（MiB）", panelSettingOptions.agent_core_log_max_mib],
  ["agent_core_log_rotate_count", "节点日志轮转份数", panelSettingOptions.agent_core_log_rotate_count],
  ["metric_retention_days", "指标保留天数", panelSettingOptions.metric_retention_days],
  ["audit_retention_days", "审计保留天数", panelSettingOptions.audit_retention_days.map(value => value === 0 ? [0, "不清理"] : value)],
  ["task_retention_days", "任务保留天数", panelSettingOptions.task_retention_days.map(value => value === 0 ? [0, "不清理"] : value)],
  ["config_revision_retention", "配置历史保留份数", panelSettingOptions.config_revision_retention.map(value => value === 0 ? [0, "不清理"] : value)],
  ...[["ip_quality_retention_days", "IP 质量监测记录保留天数"], ["tool_record_retention_days", "工具测量记录保留天数"]]
    .map(([key, label]) => [key, label, panelSettingOptions[key].map(days => days || [0, "不清理"])]),
];

// This policy applies before login, independently of personal settings and
// their unsaved form values. Never let a late refresh undo a committed write.
function webAccessSettings(ctx) {
  const path = '/settings/web-access';
  // No form name: this site-wide choice must not enter the account snapshot or PUT.
  const element = field('面板与 API 访问（立即生效）', null, '', {
    id: 'panel-web-access', disabled: true, options: [['all', '不限 IP'], ['nodes', '仅限已有节点 IP']],
  });
  const select = element.querySelector('select');
  let saved;
  function apply(value) {
    if (saved && value && value.revision < saved.revision) return;
    saved = value;
    select.value = saved ? (saved.node_ip_only ? 'nodes' : 'all') : '';
    select.disabled = !saved || select.hasAttribute('aria-busy');
  }
  const read = readRegion(ctx, '面板访问限制', signal => ctx.api(path, { signal }), apply,
    { view: element, clear: () => apply(null) });
  select.addEventListener('change', async () => {
    const body = { node_ip_only: select.value === 'nodes', revision: saved.revision };
    apply(saved);
    await ctx.mutate(select, async () => {
      read.stop();
      try {
        const result = await ctx.api(path, { method: 'PUT', body });
        if (!ctx.current()) return;
        apply(result);
        ctx.announce(result.node_ip_only ? '已限制面板访问' : '已解除面板访问限制');
      } catch (error) {
        if (ctx.current()) {
          read.stop();
          if (error.status === 401 || error.status === 403) apply(null);
          await read.load();
        }
        throw error;
      }
    });
    if (ctx.current()) apply(saved);
  });
  void read.load();
  return { element, retry: read.element, refresh: read.load };
}

export async function settingsPage(ctx) {
  let settings = {}, ready = false;
  const writable = ctx.can("settings.manage");
  const manageSite = ctx.session.role === "admin" && writable;
  const webAccess = manageSite ? webAccessSettings(ctx) : null;
  let brandingDirty = false;
  const input = (name, label, attrs = {}) => field(label, name, settings[name] ?? "", { ...attrs, disabled: true });
  const numeric = numericFields.map(([name, label, options]) => {
    const title = ["ip_quality_retention_days", "tool_record_retention_days"].includes(name)
      ? [label.slice(0,-4), node("span", {className:"mr-retention-label"}, "保留天数")] : label;
    return input(name, title, { options });
  });
  const saveState = muted("正在读取设置…");
  saveState.setAttribute("role", "status");
  let baseline, phase = "idle";
  const prune = button("立即清理", async () => {
    const revision = settings.revision;
    if (!await ctx.confirm("清理已超过各自保留天数的 IP 质量和工具测量记录？此操作无法恢复。", "立即清理", {tone:"danger"}) || !ctx.current()) return;
    await ctx.mutate(prune, async () => {
      const result = await ctx.api("/settings/prune-measurements", {method:"POST", body:{revision}});
      if (ctx.current()) ctx.announce(`已清理 IP 质量记录 ${result.ip_quality} 条，工具测量记录 ${result.tools} 条`);
    });
    sync();
  }, {disabled:true});
  const description = input("panel_description", "面板说明", { maxlength: 120 });
  const content = [
    section("基础设置", node("div", { className: "a-card-body a-stack a-form-fields" },
      node("div", { className: "a-form-grid" },
        input("panel_name", "面板名称", { required: true, maxlength: 40 }), webAccess?.element ?? description),
      webAccess?.retry,
      webAccess && description,
      node("div", { className: "a-form-grid" },
        input("time_zone", "时间区域", { options: [["browser", "跟随浏览器"], ["Asia/Shanghai", "中国标准时间"], ["UTC", "UTC"]] }),
        input("time_display", "时间显示", { options: [["absolute-relative", "日期与相对时间"], ["absolute", "日期时间"]] }),
        input("ui_font_scale", "文字大小", { options: [[90, "较小"], [100, "标准"], [110, "较大"]] }),
        input("default_config_editor", "默认配置编辑器", { options: [["structured", "结构化编辑"], ["source", "源码编辑"]] })))),
    section("默认内核能力", node("div", { className: "a-card-body a-settings-engines" },
      engineIDs.map(engine => field(engine, `engine:${engine}`, settings.default_agent_engines?.includes(engine), { type: "checkbox", role:"switch", disabled: !ready || !writable })))),
    section("节点上报", node("div", { className: "a-card-body a-stack" },
      muted("仅影响当前账号及自有节点，借用节点不受影响。"),
      node("div", { className: "a-form-grid a-settings-metrics" }, [2, 3, 4, 8].map(index => numeric[index])))),
    section("任务", node("div", { className: "a-card-body a-form-grid a-settings-metrics" }, [0, 1, 5, 6, 7].map(index => numeric[index]))),
    section("日志", node("div", { className: "a-card-body a-form-grid a-settings-metrics" },
      numeric.slice(9, 12), input("core_log_minimum_level", "日志最低级别", { options: [["debug", "调试"], ["info", "信息"], ["warning", "警告"], ["error", "错误"], ["critical", "严重错误"], ["off", "关闭"]] }),
      input("client_connection_retention_days", "客户端连接保留天数", { type: "number", min: 0, max: 3650 }))),
    section("数据清理", node("div", { className: "a-card-body a-form-grid a-settings-metrics" }, numeric.slice(12)), writable && prune),
    section("证书与地址库", node("div", { className: "a-card-body a-form-grid" },
      input("acme_email", "ACME 邮箱", { type: "email" }),
      field("大陆 IPv4 数据源", "cnip_ipv4_url", settings.cnip_source?.ipv4_url || "", { type: "url", disabled: !ready || !writable }),
      field("大陆 IPv6 数据源", "cnip_ipv6_url", settings.cnip_source?.ipv6_url || "", { type: "url", disabled: !ready || !writable }))),
    saveState,
  ];
  const form = ctx.form(content, "保存设置", async (values, element) => {
    if (!writable || !ready) return;
    const submitted = snapshot();
    const body = { ...settings, ...values, revision: settings.revision,
      default_agent_engines: engineIDs.filter(engine => element.elements.namedItem(`engine:${engine}`).checked),
      cnip_source: { ipv4_url: values.cnip_ipv4_url, ipv6_url: values.cnip_ipv6_url, format: "auto" },
    };
    if (values.cnip_ipv4_url === (settings.cnip_source?.ipv4_url || "") &&
        values.cnip_ipv6_url === (settings.cnip_source?.ipv6_url || "")) body.cnip_source = settings.cnip_source;
    delete body.cnip_ipv4_url;
    delete body.cnip_ipv6_url;
    for (const engine of engineIDs) delete body[`engine:${engine}`];
    for (const name of [...numericFields.map(([key]) => key), "ui_font_scale", "client_connection_retention_days"]) body[name] = Number(body[name]);
    phase = "saving"; sync();
    try {
      const saved = await ctx.api("/settings", { method: "PUT", body });
      if (!ctx.current()) return;
      settings = saved;
      baseline = submitted;
      phase = "idle"; sync();
      ctx.announce("设置已保存");
    } catch (error) {
      if (ctx.current()) { phase = "failed"; sync(); }
      throw error;
    }
  });
  const submit = form.querySelector('button[type="submit"]');
  form.id = "panel-settings-form";
  const readonlyTabs = new Set(["proxies", "api"]);
  let selected = "basics", touched = false;
  const snapshot = () => JSON.stringify([...form.elements].filter(control => control.name)
    .map(control => [control.name, control.type === "checkbox" ? control.checked : control.value]));
  function sync() {
    if (!ctx.current()) return;
    form.classList.toggle('a-loading-form', !ready);
    const changed = ready && writable && snapshot() !== baseline;
    ctx.setDirty(changed || brandingDirty);
    prune.disabled = !ready || !writable || changed || phase === "saving" || prune.hasAttribute("aria-busy") ||
      !(settings.ip_quality_retention_days || settings.tool_record_retention_days);
    submit.disabled = !ready || !changed || phase === "saving" || form.getAttribute("aria-busy") === "true";
    submit.hidden = readonlyTabs.has(selected) && submit.disabled;
    saveState.textContent = ready && changed ? "有未保存更改" : "";
    saveState.hidden = !saveState.textContent;
    form.hidden = readonlyTabs.has(selected) && saveState.hidden;
    const heartbeat = form.elements.agent_heartbeat_interval_seconds, offline = form.elements.agent_offline_threshold_seconds;
    offline.setCustomValidity(Number(offline.value) < Number(heartbeat.value) * 3 ? "离线阈值不得少于心跳间隔的 3 倍。" : "");
  }
  baseline = snapshot();
  const changed = () => {
    if (phase !== "saving") phase = "idle";
    sync();
  };
  form.addEventListener("input", changed);
  form.addEventListener("change", changed);
  submit.addEventListener("mutationend", sync);
  let warnedRevision;
  const branding = manageSite ? siteBrandingSettings(ctx, changed => { brandingDirty = changed; sync(); }) : null;
  let refreshSequence = 0;
  const refreshSettings = async () => {
    const sequence = ++refreshSequence;
    const latest = await ctx.api('/settings');
    if (!ctx.current() || sequence !== refreshSequence) return;
    if (ready && (snapshot() !== baseline || phase === 'saving')) {
      if (latest.revision !== settings.revision && latest.revision !== warnedRevision) {
        warnedRevision = latest.revision;
        ctx.announce('设置已由其他会话修改，当前草稿已保留。', 'warn');
      }
      return;
    }
    settings = latest; ready = true;
    for (const control of [...form.elements].filter(control => control.name)) {
      const name = control.name;
      const value = name.startsWith('engine:') ? latest.default_agent_engines?.includes(name.slice(7))
        : name === 'cnip_ipv4_url' ? latest.cnip_source?.ipv4_url || ''
        : name === 'cnip_ipv6_url' ? latest.cnip_source?.ipv6_url || '' : latest[name];
      control.disabled = !writable;
      if (control.type === 'checkbox') control.checked = Boolean(value);
      else if (control.value !== String(value ?? '')) control.value = value ?? '';
    }
    baseline = snapshot(); phase = 'idle'; warnedRevision = undefined; sync();
  };
  sync();
  if (!writable) submit.remove();
  else {
    submit.setAttribute("form", form.id);
    // The existing sticky page header keeps the real form submit reachable.
    ctx.pageActions(submit);
  }
  const updateResult = muted("尚未检查更新");
  updateResult.setAttribute("role", "status");
  const check = button("检查更新", event => void ctx.mutate(event.currentTarget, async () => {
    try {
      const result = await ctx.api("/settings/check-update", { method: "POST" });
      if (ctx.current()) {
        const message = result.update_available ? `发现更新：${result.latest_version}` : result.comparable ? `已是最新发行版：${result.latest_version}` : `当前可用发行版：${result.latest_version}`;
        updateResult.replaceChildren(message, ...(result.release_url ? [link("查看发行版", result.release_url)] : []));
      }
    } catch (error) {
      if (ctx.current()) ctx.announce(`检查失败：${error.message}`, "error");
    }
  }));
  const deploymentTable = loadingTable(['项目', '状态'], '部署状态', {skeletonRows:6});
  const deploymentRead = readRegion(ctx, '部署状态', signal => ctx.api('/settings/deployment', { signal }), deployment => {
    const security = [['控制面安全传输', deployment.secure_transport], ['数据库 TLS 校验', deployment.database_tls_verified], ['配置加密', deployment.config_encryption_configured]];
    deploymentTable.updateRows([...security.map(([name, enabled]) => [name, statusBadge(enabled ? '已配置' : '未配置', enabled ? 'ok' : 'warn')]),
      ['可信代理', `${deployment.trusted_proxy_count ?? 0} 条网段`], ['控制面发行版本', deployment.control_plane_version || '尚未上报'], ['QAgent 安装包版本', deployment.agent_package_version || '尚未上报']]);
  }, { view:deploymentTable, clear: () => deploymentTable.updateRows([]) });
  const settingsRead = readRegion(ctx, '面板设置', refreshSettings, () => {}, { view:content, clear() {
    ready = false; settings = {}; baseline = undefined;
    for (const control of [...form.elements].filter(control => control.name)) { control.disabled = true; if (control.type === 'checkbox') control.checked = false; else control.value = ''; }
    sync();
  } });
  const deployment = section("部署状态", node('div', { className: 'a-card-body' }, stack(deploymentRead.element, deploymentTable, updateResult, actions(check))));
  const api = writable ? section("API", node("div", { className: "a-card-body" }, link("管理 API 密钥", "#api"))) : null;
  const proxy = ctx.can("agents.read") ? settingsProxyPanel(ctx) : null;
  const tabs = [
    ["basics", "基础设置", "settings"], ["engines", "默认内核能力", "cpu"], ["agents", "节点上报", "activity"],
    ["tasks", "任务", "clipboard"], ["retention", "日志", "terminal"], ["cleanup", "数据清理", "list"],
    ["certificates", "证书与地址库", "shield"], ["proxies", "部署状态", "server"],
  ];
  if (api) tabs.push(["api", "API", "terminal"]);
  const groups = {
    basics: [content[0], branding?.element].filter(Boolean), engines: [content[1]], agents: [content[2]],
    tasks: [content[3]], retention: [content[4]], cleanup: [content[5]], certificates: [content[6]],
    proxies: [deployment, proxy?.element].filter(Boolean), api: api ? [api] : [],
  };
  const nav = panelNavigation("设置分区", tabs, id => {
    touched = true; ctx.preferences?.patch("settings", { tab: id }); select(id);
  });
  function revealTab() {
    const rail = nav.element;
    if (rail.scrollWidth <= rail.clientWidth) return;
    const active = rail.querySelector('[aria-pressed=true]');
    if (!active) return;
    const tab = active.getBoundingClientRect();
    const bounds = rail.getBoundingClientRect();
    rail.scrollLeft += tab.left - bounds.left + (tab.width - bounds.width) / 2;
  }
  const navSize = new ResizeObserver(revealTab);
  navSize.observe(nav.element);
  ctx.signal.addEventListener('abort', () => navSize.disconnect(), {once:true});
  function select(id) {
    selected = id; nav.select(id);
    revealTab();
    for (const [group, parts] of Object.entries(groups))
      for (const part of parts) part.hidden = group !== id;
    sync();
    if (id === "proxies") void proxy?.load();
  }
  const workspace = node("div", { className: "a-panel-split a-settings-sections" }, nav.element,
    stack(settingsRead.element, form, branding?.element, deployment, api, proxy?.element));
  // Reveal invalid fields before the form's validator moves keyboard focus.
  workspace.addEventListener("invalid", event => {
    const target = Object.entries(groups).find(([,parts]) => parts.some(part => part.contains(event.target)));
    if (target) select(target[0]);
  }, true);
  select(selected);
  void ctx.preferences?.ready().then(() => {
    if (!ctx.current() || touched) return;
    const saved = ctx.preferences.get("settings").tab;
    if (saved && tabs.some(([id]) => id === saved)) select(saved);
  });
  ctx.onRefresh(() => Promise.all([settingsRead.load(), deploymentRead.load(), branding?.refresh(), webAccess?.refresh(), selected === "proxies" && proxy?.load()]));
  void settingsRead.load(); void deploymentRead.load();
  return workspace;
}
