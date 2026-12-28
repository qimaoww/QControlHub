import { createReadCoordinator, readsAffectedByWrite } from "../modules/read-coordinator.js";
import { requestCoreLogJSON as boundedRead } from "../modules/core-log-read.js";
import { mountTheme } from "../modules/theme-lifecycle.js";
import { beginRead, refreshReadHeader, skeletonBlock } from "./loading.js";
import { createAnalyticsMotion } from "./motion.js";
import { applyAppearance } from "./appearance.js";
import { bindSiteLogo, refreshSiteBranding } from "./site-brand.js";
import { createUIPreferences } from "../modules/ui-preferences.js";
import { setStorageAccount } from "../modules/account-storage.js";
import { clearConnectionStorage } from "../modules/client-connection-cache.js";
import { accountRequest, accountFailureRecorder } from "../modules/account-request.js";
import { errorDiagnostic, errorMessage } from "../modules/errors.js";
import { effectiveTheme } from "../modules/theme-registry.js";
import { createPermissionChecker } from "../modules/permissions.js";
import { canonicalRouteHash, routeForHash } from "../modules/routes.js";
import { createSessionWatch } from "../modules/session-watch.js";
import { node, icon, button, actions, stack, section, notice, field, formData, openDialog, code, copyText } from "./ui.js";
import { bindResourcePickers } from "./resource-picker.js";
import { createNotifications } from "./notifications.js";
import { createRouteModuleLoader } from "../modules/route-loader.js";
import { createRouteWarmup } from "../modules/route-warmup.js";

const destinations = [
  ["概览", [
    ["dashboard", "仪表盘", "grid", "overview.read"],
    ["topology", "网络拓扑", "activity", ["agents.read", "traffic.read"]],
  ]],
  ["节点与配置", [
    ["node-settings", "节点", "server", "agents.read"],
    ["live-config", "实时配置", "config-live", "agent-config.read"],
    ["archive-config", "配置档案", "config-archive", "configs.read"],
    ["client-access", "客户端接入", "plug", "client-access.read"],
    ["substore-sync", "订阅同步", "sync", "client-access.read"],
    ["certificates", "证书", "shield", "certificates.read"],
  ]],
  ["运维", [
    ["tasks", "任务", "clipboard", "tasks.read"], ["core-logs", "日志", "terminal", "core-logs.read"],
    ["client-connections", "客户端连接", "connections", "core-logs.read"],
    ["traffic", "流量", "chart", "traffic.read"],
    ["notifications", "通知", "bell", "settings.read"],
    ["system-bbr", "TCP 调优", "tcp", "system-bbr.read"], ["ip-quality", "IP 质量", "globe-check", "agents.read"], ["network-tools", "工具", "tools", "tasks.execute"],
  ]],
  ["面板", [
    ["api", "API", "braces", "agent-access.read"],
    ["settings", "面板设置", "cog", "settings.read"], ["users", "用户管理", "user-shield", "users.manage"],
    ["my-quota", "共享与额度", "quota", "agent-access.read"], ["themes", "主题", "palette", "agent-access.read"],
  ]],
];
const pageModules = {
 'network-tools': ['network-tools','networkToolsPage'],
  dashboard: ['dashboard', 'dashboardPage'], topology: ['dashboard', 'topologyPage'], 'node-settings': ['agents', 'nodesPage'], tasks: ['tasks', 'tasksPage'],
  'my-quota': ['quota', 'quotaPage'], 'archive-config': ['archives', 'archivePage'], themes: ['themes', 'themePage'],
  certificates: ['certificates', 'certificatesPage'], 'ip-quality': ['ip-quality', 'ipQualityPage'], users: ['users', 'usersPage'],
  notifications: ['notifications', 'notificationsPage'], api: ['api-management', 'apiPage'],
  traffic: ['traffic', 'trafficPage'], settings: ['settings', 'settingsPage'], 'substore-sync': ['substore-sync', 'substorePage'],
  'live-config': ['configs', 'liveConfigPage'], 'system-bbr': ['system-bbr', 'tcpPage'],
  'core-logs': ['core-logs', 'logsPage'], 'client-connections': ['client-connections', 'connectionsPage'], 'client-access': ['client-access', 'clientAccessPage'],
};
const pageModuleName = route => pageModules[route]?.[0] || 'dashboard';
const routeModules = createRouteModuleLoader({
 'network-tools': () => import('./network-tools.js'),
  dashboard: () => import('./operations.js'), tasks: () => import('./operations.js'), quota: () => import('./operations.js'),
  agents: () => import('./nodes.js'), archives: () => import('./configs.js'), themes: () => import('./themes.js'),
  certificates: () => import('./certificates.js'), 'ip-quality': () => import('./ip-quality.js'), users: () => import('./users.js'),
  notifications: () => import('./notification-settings.js'), 'api-management': () => import('./api-management.js'),
  traffic: () => import('./traffic.js'), settings: () => import('./settings.js'), 'substore-sync': () => import('./substore.js'),
  configs: () => import('./live-config.js'), 'system-bbr': () => import('./tcp.js'),
  'core-logs': () => import('./observability.js'), 'client-connections': () => import('./observability.js'), 'client-access': () => import('./client-access.js'),
});

// The new runtime never imports the classic shell or its renderers. It owns
// its listeners, dialogs and pending requests for the whole document lifetime.
export function startAnalytics({ app, session }) {
  const presentation = mountTheme("analytics", createAnalyticsMotion);
  const motion = presentation.motion;
  const state = { session, data: {} };
  setStorageAccount(session);
  const can = createPermissionChecker(state);
  const canOpen = permission => Array.isArray(permission) ? permission.some(can) : can(permission);
  const lifetime = new AbortController();
  bindResourcePickers(lifetime.signal);
  let sessionAbort = new AbortController();
  const stopSessionRequests = () => { sessionAbort.abort(); sessionAbort = new AbortController(); };
  const warmup = createRouteWarmup(routeModules, { moduleName: pageModuleName, signal: lifetime.signal });
  warmup.bindNavigationPreload();
  let routeAbort = null, routeEpoch = 0, dirty = false, pending = 0, loggingOut = false;
  let currentHash = location.hash, route = "", dialogSequence = 0, navigation = 0;
  const layout = node("div", { className: "a-layout" });
  const main = node("main", { className: "a-main a-main-shell", id: "content", tabindex: "-1" });
  const notifications = createNotifications(presentation);
  const work = node("div", { className: "a-work" });
  let activeContext, preferences, preferenceSession;
  function accountPreferences() {
    if (!preferences || preferenceSession !== state.session) {
      preferences?.dispose();
      const bound = preferenceSession = state.session;
      preferences = createUIPreferences({
        request: (path, options) => accountRequest(path, { ...options, session: bound, isCurrent: () => state.session === bound && !lifetime.signal.aborted, onUnauthorized: message => login(message) }),
        isCurrent: () => state.session === bound && !lifetime.signal.aborted,
        report: message => announce(message, "error"),
      });
      const ownPreferences = preferences;
      ownPreferences.subscribe(() => presentation.setEnabled(ownPreferences.get("themes").motion !== false));
    }
    return preferences;
  }
  const shownFailures = new Map();
  let navigationTouched = false;
  const narrowNavigation = matchMedia("(max-width: 56rem)");
  narrowNavigation.addEventListener("change", () => {
    if (!narrowNavigation.matches && drawer?.open) drawer.close();
    syncNavigation();
  }, { signal: lifetime.signal });
  let drawer, shellTitle, pageHeadingExtras, navigationToggle, pageActions, refreshButton, pageRefresh;
  document.body.className = "analytics";
  app.replaceChildren(layout);
  applyAppearance(session || {});

  let readSession, reads;
  const sessionReads = bound => {
    if (!reads || readSession !== bound) {
      reads?.clear();
      readSession = bound;
      reads = createReadCoordinator((path, options) => accountRequest(path, {
        ...options, session: bound,
        isCurrent: () => state.session === bound && !lifetime.signal.aborted,
        onUnauthorized: message => login(message),
      }));
    }
    return reads;
  };
  const api = async (path, options = {}) => {
    const bound = state.session, data = state.data, reader = sessionReads(bound);
    const writing = !['GET', 'HEAD', 'OPTIONS'].includes(String(options.method || 'GET').toUpperCase());
    options = { ...options, signal: AbortSignal.any([lifetime.signal, sessionAbort.signal, ...(options.signal ? [options.signal] : [])]) };
    const invalidate = () => { reader.invalidate(readsAffectedByWrite(path)); delete data.analyticsTrafficSnapshot; };
    if (writing) invalidate();
    const result = await (writing ? accountRequest(path, {
      ...options, session: bound, signal: options.signal || lifetime.signal,
      isCurrent: () => state.session === bound && !lifetime.signal.aborted,
      onUnauthorized: message => login(message),
    }) : reader.read(path, { ...options, signal: options.signal || lifetime.signal }))
      .finally(() => { if (writing) invalidate(); });
    if (path === "/settings" && state.session === bound && !lifetime.signal.aborted) {
      state.data.settings = result;
      for (const name of document.querySelectorAll(".a-site-name")) name.textContent = result.panel_name || "QControlHub";
      if (bound && result.time_zone) bound.time_zone = result.time_zone;
      if (bound && result.time_display) bound.time_display = result.time_display;
      applyAppearance({ ...bound, ...result });
    }
    return result;
  };
  const watch = createSessionWatch({ api, state, onAccessChanged: () => {
    stopSessionRequests();
    preferences?.dispose(); preferences = null;
    routeAbort?.abort();
    reads?.clear();
    state.data.analyticsConnectionCache?.clear();
    clearConnectionStorage();
    document.querySelectorAll("dialog.a-dialog").forEach(box => box.close());
    setStorageAccount(state.session);
    state.data = {};
    applyAppearance(state.session || {});
    presentation.setEnabled(true);
    dirty = false;
    navigationTouched = false;
    layout.classList.remove("a-collapsed");
    shellTitle = null;
    void render();
  } });
  const recordFailure = (error,operation,stage) => {
    const bound=state.session;
    return accountFailureRecorder(bound,()=>state.session===bound && !lifetime.signal.aborted)(error,operation,stage);
  };
  const captureRuntimeFailure=event=> {
    const cause=event.reason ?? event.error;
    // Browsers report deferred resize deliveries and opaque third-party script
    // errors (e.g. extensions or analytics beacons) without a thrown value.
    // Keep the native diagnostic, but don't turn them into failed tasks.
    if (event.type === "error" && cause == null &&
        (event.message === "ResizeObserver loop completed with undelivered notifications." ||
         event.message === "ResizeObserver loop limit exceeded" ||
         event.message === "ResizeObserver loop limit exceeded." ||
         ((event.message === "Script error." || event.message === "Script error") &&
          !event.filename && !event.lineno && !event.colno))) return;
    const error=cause instanceof Error ? cause : new Error(typeof cause === "string" ? cause : event.message || "页面运行失败，浏览器未提供具体原因。", {cause});
    const failureSession = state.session;
    if (!error.intentionalCancellation) {
      void recordFailure(error,`页面 ${route}`,"browser_runtime").then(recorded => {
        if (state.session === failureSession && !lifetime.signal.aborted) showFailure(recorded || error);
      });
    }
  };
  window.addEventListener("unhandledrejection",captureRuntimeFailure,{signal:lifetime.signal});
  window.addEventListener("error",captureRuntimeFailure,{signal:lifetime.signal});
  const failureSummary=error=> {
    const first=errorMessage(error.message).split("\n")[0];
    return first.slice(0,300)+(first.length>300 ? "…" : "")+(error.failureSaved===false ? "\n未能保存到任务。" : "");
  };
  const openFailure=async error=> {
    if(error.failureTaskID && activeContext?.current() && can("tasks.read")) {
      const {taskDetail}=await routeModules.load("tasks");
      return taskDetail(activeContext,error.failureTaskID);
    }
    notifications.dismiss(shownFailures.get(error.failureTaskID || error.message));
    const detail = errorDiagnostic(error);
    const copy = button("复制诊断", event => void mutate(event.currentTarget, () => copyText(detail)));
    const summary = failureSummary(error);
    const body = stack(!detail.startsWith(summary) && node("p", {}, summary), code(detail));
    const box = dialog("失败详情", stack(body, actions(copy, button("关闭", () => box.close()))), { wide:true, fixedFooter:true });
  };
  const showFailure = error => {
    if (error.intentionalCancellation) return;
    const key = error.failureTaskID || error.message;
    if (shownFailures.get(key)?.isConnected) return shownFailures.get(key);
    shownFailures.set(key, notifications.show(failureSummary(error), "error", () => void openFailure(error).catch(cause => notifications.show(cause.message,"error"))));
    while (shownFailures.size>64) shownFailures.delete(shownFailures.keys().next().value);
    return shownFailures.get(key);
  };
  const announce = (message,tone) => {
    if (!message) return;
    const card = tone === "error" ? showFailure(new Error(message)) : notifications.show(message, tone);
    return () => notifications.dismiss(card);
  };
  function dialog(title, content, { wide = false, size = wide ? "xl" : "md", fixedFooter = false, footer, layout, closeWhilePending = false, subject, subjectName, showSubject = true, glyph, surface = "" } = {}) {
    const active = document.activeElement?.closest(".a-action-menu")?.returnFocus || document.activeElement;
    const closeButton = button("", () => {
      if (pending && !box.closeWhilePending) { announce("正在提交，请稍候。", "warn"); return; }
      if (box.onRequestClose) void box.onRequestClose();
      else box.close();
    }, { glyph: "close", className: "a-icon-button" });
    closeButton.setAttribute("aria-label", "关闭");
    const heading = node("h2", { id: `a-dialog-title-${++dialogSequence}` });
    const setHeading = value => {
      const prefix=subjectName && subjectName+" · ";
      heading.replaceChildren(typeof value==="string" && prefix && value.startsWith(prefix) ? value.slice(prefix.length) : value);
    };
    setHeading(title);
    const box = node("dialog", { className: `a-dialog ${wide ? "wide" : ""} ${surface}`.trim(), "aria-labelledby": heading.id, "data-dialog-size": size, "data-dialog-layout":layout },
      node("div", { className: "a-dialog-head" }, glyph && icon(glyph), showSubject && subject ? stack(heading,subject) : heading, closeButton),
      node("div", { className: "a-dialog-body" }, content), footer);
    if (fixedFooter) box.classList.add("a-fixed-footer");
    const workspace = !box.classList.contains("a-node-sheet") && !box.classList.contains("ns-dialog");
    function prepareActions(root) {
      if (!workspace || !root?.querySelector) return;
      const form = root.tagName === "FORM" ? root : root.querySelector(":scope > form:only-of-type");
      const footer = (form || root).querySelector(":scope > .a-actions:last-child");
      if (!footer) return;
      footer.classList.add("a-dialog-footer");
      if (form && ![...footer.querySelectorAll("button")].some(b => /^(取消|关闭|返回)$/.test(b.textContent.trim()))) {
        const cancel = button("取消", () => closeButton.click(), {className:"a-form-cancel"});
        footer.insertBefore(cancel, footer.querySelector(':scope > button[type="submit"]'));
      }
      // Keep the native form owner. A plain block is a reliable scrollport
      // even for fieldsets with an anonymous content box in Chromium.
      if (root === form && !box.matches('.a-tcp-editor,.a-probe-group-dialog')) {
        const fields = form.querySelector(':scope > .a-form-fields');
        if (fields) {
          const scroll = node('div', {className:'a-sheet-fields-scroll'});
          fields.before(scroll);
          scroll.append(fields);
        }
      }
      if (!form && root.matches('.a-stack') && !root.matches('.a-loading-form') &&
          !box.matches('.a-log-source-dialog,.a-log-detail-dialog,.a-fixed-footer')) {
        if (root.childElementCount > 2) {
          const body = stack(...[...root.children].filter(child => child !== footer));
          root.prepend(body);
        }
        box.classList.add('a-fixed-footer');
      }
    }
    if (workspace) box.classList.add("a-workspace-dialog");
    box.prepareActions = prepareActions;
    prepareActions(content);
    box.applyDialogOptions = options => {
      if (!options) return;
      if (options.surface) box.classList.add(...options.surface.split(/\s+/).filter(Boolean));
      if (options.subject !== undefined || options.glyph !== undefined) {
        subject = options.subject ?? subject;
        subjectName = options.subjectName ?? subjectName;
        glyph = options.glyph ?? glyph;
        box.querySelector(".a-dialog-head").replaceChildren(...[glyph && icon(glyph),showSubject && subject ? stack(heading,subject) : heading,closeButton].filter(Boolean));
      }
    };
    if (box.classList.contains('a-node-sheet')) {
      // Scroll a normal block. Chromium can position a fieldset's last control
      // under the footer when its anonymous content box is the scroll owner.
      for (const fields of box.querySelectorAll('form > .a-form-fields')) {
        const scroll = node('div', {className:'a-sheet-fields-scroll'});
        fields.before(scroll); scroll.append(fields);
      }
    }
    box.closeWhilePending = closeWhilePending;
    box.setHeading = setHeading;
    document.body.append(box);
    box.addEventListener("cancel", event => {
      if ((pending && !box.closeWhilePending) || box.onRequestClose) event.preventDefault();
      if ((!pending || box.closeWhilePending) && box.onRequestClose) void box.onRequestClose();
    });
    box.addEventListener("close", () => {
      const restore = document.activeElement === document.body || box.contains(document.activeElement);
      box.querySelectorAll("form").forEach(form => form.clearFailure?.());
      notifications.position(); box.remove();
      if (restore && active?.isConnected) active.focus({preventScroll:true});
    }, { once: true });
    openDialog(box);
    notifications.position();
    return box;
  }
  async function confirm(message, label = "确认", options) {
    return new Promise(resolve => {
      const danger = options?.tone === "danger";
      const facts = [...(options?.facts || [])];
      let mirror;
      if (options?.subject && !facts.some(([key]) => key === "目标节点" || key === "节点")) {
        const copy = options.subject.cloneNode(true);
        facts.unshift(["目标节点",copy]);
        mirror = new MutationObserver(() => copy.replaceChildren(...[...options.subject.childNodes].map(child => child.cloneNode(true))));
        mirror.observe(options.subject,{childList:true,subtree:true,attributes:true,characterData:true});
      }
      const body = message instanceof Node ? message : node("p", {}, message);
      const details = facts.length || danger
        ? node("dl", {className:facts.some(([key]) => key.length > 6) ? "a-confirm-facts a-long-labels" : "a-confirm-facts"}, [...facts, ["影响说明",body]].map(([key,value]) =>
          node("div", {}, node("dt", {}, key), node("dd", {}, value))))
        : body;
      const box = dialog(options?.title || label, stack(details, actions(
        button(options?.cancelLabel || "取消", () => box.close(), { autofocus: true }),
        button(label, () => { resolve(true); box.close(); }, { tone: danger ? "primary danger" : "primary" }),
      )), {size:"sm", ...options,
        glyph:danger ? "shield" : options?.glyph, surface:[options?.surface,"a-workspace-confirm",danger && "a-confirm-sheet a-danger-confirm"].filter(Boolean).join(" ")});
      if (mirror) box.addEventListener("close", () => mirror.disconnect(), { once:true });
      box.addEventListener("close", () => resolve(false), { once: true });
    });
  }
  async function mutate(control, run) {
    if (pending) { announce("正在提交，请稍候。", "warn"); return; }
    if (control?.disabled) return;
    const disabled = control?.disabled;
    const operationSession = state.session, operationEpoch = routeEpoch;
    if (control) { control.disabled = true; control.setAttribute("aria-busy", "true"); }
    pending++;
    // A write may replace its form or table cell before its readback finishes.
    // Keep pending state on the stable app root through the whole operation.
    app.setAttribute("aria-busy", "true");
    try { return await run(); }
    catch (error) {
      if (!error.intentionalCancellation && state.session === operationSession && routeEpoch === operationEpoch) { error = await recordFailure(error,control?.textContent || `页面 ${route}`,"panel_action"); showFailure(error); }
    } finally {
      pending--;
      if (!pending) app.removeAttribute("aria-busy");
      if (control?.isConnected) { control.disabled = disabled; control.removeAttribute("aria-busy"); control.dispatchEvent(new Event("mutationend")); }
    }
  }
  function showFieldError(control, message) {
    const field = control.closest?.(".a-field");
    if (!field || !control.id || control.hasAttribute("aria-errormessage") && !field.querySelector(".a-field-error")) return false;
    let error = field.querySelector(".a-field-error");
    if (!error) {
      error = node("span", {id:control.id+"-error", className:"a-field-error", role:"alert"});
      field.append(error);
      const clear = () => {
        error.remove(); control.removeAttribute("aria-invalid"); control.removeAttribute("aria-errormessage");
        control.removeEventListener("input",clear); control.removeEventListener("change",clear);
      };
      control.addEventListener("input",clear); control.addEventListener("change",clear);
    }
    control.setAttribute("aria-errormessage",error.id); control.setAttribute("aria-invalid","true");
    error.textContent = message;
    return true;
  }
  function form(fields, label, save) {
    const formSession = state.session, formEpoch = routeEpoch;
    const submit = node("button", { type: "submit", className: "a-button primary" }, label);
    const controls = node("fieldset", { className: "a-form-fields a-stack" }, fields);
    const element = node("form", { className: "a-stack" }, controls, actions(submit));
    element.addEventListener("invalid", event => {
      event.preventDefault();
      for (let parent = event.target.parentElement; parent && parent !== element; parent = parent.parentElement)
        if (parent.tagName === "DETAILS") parent.open = true;
      const first = [...element.elements].find(control => control.willValidate && !control.validity.valid);
      if (first === event.target) {
        void recordFailure(Object.assign(new Error(`${first.labels?.[0]?.textContent || first.name}：${first.validationMessage}`),{field:first.name}),label,"form_validation");
        first.focus();
        const inline = document.getElementById(first.getAttribute("aria-errormessage"));
        const message = first.validity.customError ? first.validationMessage : first.validity.valueMissing ? "请填写此项。" : "请检查此项的格式或取值范围。";
        if (!inline?.matches(".a-validation") && !showFieldError(first, message)) announce(message, "error");
      }
    }, true);
    let lastFailure;
    element.clearFailure = () => notifications.dismiss(lastFailure);
    element.addEventListener("input", element.clearFailure);
    element.addEventListener("change", element.clearFailure);
    element.addEventListener("submit", event => {
      event.preventDefault();
      if (pending || submit.disabled) return;
      element.clearFailure();
      const values = formData(element);
      const cancel = element.querySelector(".a-form-cancel");
      if (cancel) cancel.disabled = true;
      controls.disabled = true;
      element.setAttribute("aria-busy", "true");
      void mutate(submit, async () => {
        let invalid, validationMessage;
        try { await save(values, element); }
        catch (error) {
          if (error.intentionalCancellation || state.session !== formSession || routeEpoch !== formEpoch) return;
          error = await recordFailure(error,label,"form_submission");
          if (state.session !== formSession || routeEpoch !== formEpoch) return;
          lastFailure = showFailure(error);
          validationMessage = failureSummary(error);
          invalid = error.field && element.elements.namedItem(error.field);
        } finally {
          controls.disabled = false;
          if (cancel) cancel.disabled = false;
          element.removeAttribute("aria-busy");
          if (invalid && !invalid.disabled) {
            for (let parent = invalid.parentElement; parent && parent !== element; parent = parent.parentElement)
              if (parent.tagName === "DETAILS") parent.open = true;
            if (invalid.focus) { showFieldError(invalid, validationMessage); invalid.focus(); }
          }
        }
      });
    });
    return element;
  }
  function rail(mobile = false) {
    const role = state.session?.role === "admin" ? "管理员" : "普通用户";
    const username = state.session?.username || role;
    return node("aside", { className: "a-rail", id: mobile ? "a-drawer-rail" : "a-desktop-rail" },
      node("div", { className: "a-rail-head" },
        node("a", { className: "a-brand", href: "#dashboard", onclick: () => drawer?.close() },
          bindSiteLogo(node("span", { className: "a-mark" }, icon("brand"))),
          node("span", { className: "a-site-name" }, state.data.settings?.panel_name || "QControlHub")),
        mobile && button("", () => drawer.close(), { glyph: "close", title: "关闭导航", "aria-label": "关闭导航", className: "a-icon-button a-drawer-close" })),
      node("nav", { "aria-label": "主导航" }, destinations.map(([group, entries]) => {
        const allowed = entries.filter(([id, , , permission]) => id === "themes" || canOpen(permission) || id === "archive-config" && can("templates.read"));
        if (!allowed.length) return null;
        return node("div", { className: "a-nav-group" }, node("p", { className: "a-nav-label" }, group),
          allowed.map(([id, title, glyph]) => node("a", {
            className: "a-nav-link", href: id === "archive-config" && !can("configs.read") ? "#templates" : `#${id}`, "aria-current": route === id ? "page" : null,
            onclick: () => drawer?.close(),
          }, icon(glyph), title)));
      })),
      node("div", { className: "a-user-footer" }, node("div", { className: "a-user" }, node("span", { className: "a-avatar" }, Array.from(username).slice(0, 2).join("").toUpperCase()),
        node("div", {}, node("strong", { title: username }, username), node("span", { className: "a-muted" }, role)),
        button("", () => void logout(), { glyph: "logout", title: "退出登录", className: "a-icon-button" }))));
  }
  function syncNavigation() {
    if (!navigationToggle || !state.session) return;
    const mobile = narrowNavigation.matches;
    const expanded = mobile ? Boolean(drawer?.open) : !layout.classList.contains("a-collapsed");
    const inRail = !mobile && expanded;
    const host = layout.querySelector(inRail ? ".a-rail-head" : ".a-top-inner");
    if (host && host !== navigationToggle.parentNode) {
      const before = inRail ? null : host.firstChild;
      if (host.moveBefore && host.isConnected && navigationToggle.isConnected) host.moveBefore(navigationToggle, before);
      else host.insertBefore(navigationToggle, before);
    }
    const label = expanded ? "收起侧栏" : "展开侧栏";
    navigationToggle.title = label;
    navigationToggle.setAttribute("aria-label", label);
    navigationToggle.setAttribute("aria-expanded", String(expanded));
    if (mobile && !expanded) navigationToggle.removeAttribute("aria-controls");
    else navigationToggle.setAttribute("aria-controls", mobile ? "a-drawer-rail" : "a-desktop-rail");
  }
  function shell(title) {
    // Keep navigation and header nodes alive across routes and refreshes.
    // Scroll, keyboard focus and collapse state belong to this session's shell.
    if (!shellTitle) {
      navigationToggle = button("", () => {
        if (narrowNavigation.matches) {
          drawer = node("dialog", { className: "a-dialog a-drawer", "aria-label": "导航" }, rail(true));
          const opened = drawer;
          opened.addEventListener("close", () => {
            notifications.position();
            opened.remove();
            if (drawer === opened) {
              drawer = null;
              syncNavigation();
              if (document.activeElement === document.body) navigationToggle?.focus({ preventScroll: true });
            }
          }, { once: true });
          document.body.append(opened);
          navigationToggle.focus({ preventScroll: true });
          openDialog(opened);
          notifications.position();
          syncNavigation();
        } else {
          layout.classList.toggle("a-collapsed");
          navigationTouched = true; accountPreferences().patch("shell", { collapsed: layout.classList.contains("a-collapsed") });
          motion?.navigation(layout);
          syncNavigation();
          navigationToggle.focus({ preventScroll: true });
        }
      }, { glyph: "menu", className: "a-icon-button a-nav-toggle" });
      shellTitle = node("h1", { className: "a-top-title" }, title);
      pageHeadingExtras = node("div", { className: "a-top-title-extras" });
      const top = node("header", { className: "a-top" }, node("div", { className: "a-top-inner" },
        navigationToggle, shellTitle, pageHeadingExtras, actions(pageActions = actions(), refreshButton = button("刷新", () => void refresh(), { glyph: "refresh", className: "a-page-refresh", "aria-label": "刷新" }))));
      work.replaceChildren(top, main);
      layout.replaceChildren(node("a", {
        href: "#content", className: "a-button a-skip",
        onclick(event) { event.preventDefault(); main.focus(); main.scrollIntoView(); },
      }, "跳转至正文"), rail(), work);
      syncNavigation();
    }
    shellTitle.textContent = title;
    pageHeadingExtras.replaceChildren();
    layout.querySelectorAll('.a-nav-link').forEach(link => {
      if (routeForHash(link.hash) === route) link.setAttribute("aria-current", "page");
      else link.removeAttribute("aria-current");
    });
    pageActions.replaceChildren();
    main.replaceChildren();
  }
  async function leave() {
    if (pending) { announce("正在提交，请稍候。", "warn"); return false; }
    if (dirty && !await confirm("当前修改尚未保存，确定离开？", "放弃并离开", { title: "离开页面", cancelLabel: "继续编辑" })) return false;
    dirty = false;
    return true;
  }
  async function refresh() {
    void preferences?.flush(); void preferences?.ready();
    if (pageRefresh) {
      if (pending || refreshButton.disabled) return;
      const epoch = routeEpoch, read = pageRefresh;
      refreshButton.disabled = true;
      try { await read(); }
      catch (error) { if (epoch === routeEpoch && error.name !== 'AbortError') announce(error.message, 'error'); }
      finally { if (epoch === routeEpoch) refreshButton.disabled = false; }
      return;
    }
    if (!await leave()) return;
    await render();
  }
  window.addEventListener("pagehide", () => void preferences?.flush(), { signal: lifetime.signal });
  document.addEventListener("visibilitychange", () => { if (document.hidden) void preferences?.flush(); }, { signal: lifetime.signal });
  async function logout() {
    if (!await leave() || loggingOut) return;
    loggingOut = true;
    try {
      await preferences?.flush();
      await mutate(null, async () => {
        try { await api("/auth/logout", { method: "POST", body: {}, signal: AbortSignal.timeout(15000) }); }
        catch (error) { if (error.status !== 401) throw error; }
        login();
      });
    } finally { loggingOut = false; }
  }
  function login(message = "") {
    if (!state.session && app.querySelector('.a-login')) return;
    if (loggingOut) message = "";
    stopSessionRequests();
    void refreshSiteBranding();
    preferences?.dispose(); preferences = null;
    routeAbort?.abort();
    reads?.clear();
    state.data.analyticsConnectionCache?.clear();
    clearConnectionStorage();
    watch.stop();
    const loginURL = new URL(location.href);
    loginURL.searchParams.delete("theme");
    history.replaceState(null, "", loginURL);
    notifications.clear();
    state.session = null;
    document.body.dataset.page = "login";
    setStorageAccount(null);
    state.data = {};
    shellTitle = navigationToggle = null;
    layout.classList.remove("a-collapsed"); navigationTouched = false;
    applyAppearance();
    presentation.setEnabled(true);
    dirty = false;
    document.querySelectorAll("dialog.a-dialog").forEach(box => box.close());
    const loginForm = form([
      field("用户名", "username", "", { autocomplete: "username", required: true, maxlength: 64, pattern: "(?:[A-Za-z0-9._]|-)+", autocapitalize: "none", spellcheck: false }),
      field("密码 / 管理令牌", "token", "", { type: "password", autocomplete: "current-password", required: true }),
    ], "登录", async values => {
      const authenticated = await api("/auth/login", { method: "POST", body: values, signal: AbortSignal.timeout(15000) });
      stopSessionRequests();
      notifications.clear();
      state.session = authenticated;
      applyAppearance(authenticated);
      setStorageAccount(state.session);
      dirty = false;
      app.replaceChildren(layout);
      void render();
    });
    loginForm.setAttribute("aria-label", "登录控制台");
    app.replaceChildren(node("main", { className: "a-login" },
      node("section", { className: "a-login-card", "aria-labelledby": "a-login-heading" },
        node("div", { className: "a-login-brand" }, bindSiteLogo(node("span", { className: "a-mark" }, icon("brand"))), node("strong", {}, "QControlHub")),
        node("header", { className: "a-login-heading" }, node("h1", { id: "a-login-heading" }, "登录控制台")),
        loginForm)));
    if (message) announce(message, "error");
    document.title = "登录 · QControlHub";
    app.querySelector("input")?.focus();
    motion?.resetPage(app);
  }
  function focusTargetControl(name) {
    const select = main.querySelector(`.a-target-form select[name="${CSS.escape(name)}"]`);
    const choice = select?.closest(".a-field")?.querySelector('.a-resource-trigger,[data-choice][aria-pressed=true]');
    (choice || select)?.focus({preventScroll:true});
  }
  async function render({ targetControl = "" } = {}) {
    if (!state.session) { login(); return; }
    routeAbort?.abort();
    notifications.clear();
    routeAbort = new AbortController();
    const signal = routeAbort.signal, epoch = ++routeEpoch;
    pageRefresh = null;
    const entryTime = {start:performance.now()};
    const hash = canonicalRouteHash(location.hash);
    if (hash !== location.hash) {
      history.replaceState(history.state, '', hash);
      currentHash = hash;
    }
    route = routeForHash(hash);
    if (route === "dashboard" && !can("overview.read")) route = "my-quota";
    if (["agents", "agent-config"].includes(route)) route = "live-config";
    const instanceRoute = route === 'node-settings' && new URLSearchParams(location.hash.split('?')[1]).has('instance');
    document.body.dataset.page = instanceRoute ? 'shared-instance' : route;
    const entry = destinations.flatMap(([, entries]) => entries).find(([id]) => id === route);
    const title = entry?.[1] || "控制台";
    shell(title);
    if (instanceRoute) shellTitle.replaceChildren(node('a', {href:'#node-settings'},title), icon('chevron'), '本人共享实例');
    refreshButton.hidden = false; refreshButton.disabled = false;
    document.title = `${instanceRoute ? "本人共享实例" : title} · QControlHub`;
    const stage = stack();
    let finishImport;
    main.append(stage);
    let mounted = false;
    const context = {
      readHeader:shellTitle.closest(".a-top"), entry:entryTime,
      pageActions(...items) { if (!signal.aborted && epoch === routeEpoch) pageActions.replaceChildren(...items); },
      pageHeadingExtras(...items) { if (!signal.aborted && epoch === routeEpoch) pageHeadingExtras.replaceChildren(...items); },
      mount(content) {
        if (!signal.aborted && epoch === routeEpoch) {
          stage.replaceChildren(content);
          finishImport?.();
          refreshReadHeader(context.readHeader);
          mounted = true;
        }
        return content;
      },
      restoreTargetFocus() {
        if (!signal.aborted && epoch === routeEpoch && targetControl && [document.body, main].includes(document.activeElement))
          focusTargetControl(targetControl);
      },
      onRefresh(read, { local = false } = {}) { if (!signal.aborted && epoch === routeEpoch) { pageRefresh = read; refreshButton.hidden = local; } },
      preferences: accountPreferences(),
      api: (path, options = {}) => api(path, { ...options, signal: options.signal || signal }),
      can, session: state.session, signal, state, dialog, confirm, mutate, form, recordFailure,
      announce(message, tone) { if (context.current()) return announce(message, tone); },
      motion,
      refresh, visible: (...args) => motion ? motion.visible(...args) : (args[0].hidden = !args[1]), setDirty(value) { dirty = value; },
      async switchTheme(save) {
        if (pending || !await leave()) return false;
        pending++;
        try { await save(); }
        finally { pending--; }
        return true;
      },
      current: () => !signal.aborted && epoch === routeEpoch && Boolean(state.session),
    };
    activeContext=context;
    void context.preferences.refresh().then(() => {
      if (!context.current() || navigationTouched) return;
      const value = context.preferences.get('shell').collapsed;
      if (typeof value === 'boolean') {
        layout.classList.toggle('a-collapsed', value);
        syncNavigation();
      }
    });
    try {
      const permission = route === "archive-config" && location.hash.split("?")[0] === "#templates" ? "templates.read" : entry?.[3];
      if (entry && route !== "themes" && !canOpen(permission)) { stage.replaceChildren(notice("没有访问此页面的权限。")); return; }
      const descriptor = pageModules[route];
      if (!descriptor) {
        stage.replaceChildren(notice("页面不存在。"));
        return;
      }
      // Ordering is independent of the page module and appearance settings,
      // but must be known before the first connection query creates a cursor.
      if (route === "client-connections") {
        context.connectionNodeOrder = boundedRead(context.api, "/preferences/node-order", { signal: context.signal });
        void context.connectionNodeOrder.catch(() => {});
        context.connectionScope = boundedRead(context.api, "/client-connections?scope_only=true", { signal: context.signal });
        void context.connectionScope.catch(() => {});
      }
      let module = routeModules.peek(descriptor[0]);
      if (!module) {
        const placeholder = skeletonBlock();
        stage.append(placeholder);
        finishImport = beginRead(context, '页面', placeholder);
        module = await routeModules.load(descriptor[0]);
      }
      // The URL changes before hashchange dispatch. A late module must not
      // mount or normalize its tab URL over the user's next navigation.
      if (!context.current() || location.hash !== hash) return;
      if (route !== 'settings' && can('settings.read') && !state.data.settings)
        void context.api('/settings').catch(error => { if (context.current() && !error.intentionalCancellation) showFailure(error); });
      const page = module[descriptor[1]];
      const result = page(context);
      const content = result instanceof Node ? result : await result;
      if (context.current()) {
        if (stage.firstChild !== content) context.mount(content);
        warmup.scheduleRouteWarmup(route);
        motion?.resetPage(stage);
      }
    } catch (error) {
      if(context.current() && error.name!=="AbortError")await recordFailure(error,`页面 ${route}`,"page_loading");
      if (context.current() && error.name !== "AbortError") {
        showFailure(error);
        const failure = actions(button("重试", () => void refresh()));
        failure.classList.add("a-read-error");
        if (mounted) stage.append(failure); else stage.replaceChildren(failure);
      }
    } finally {
      delete entryTime.start;
      finishImport?.();
    }
    watch.start();
  }
  window.addEventListener("hashchange", async () => {
    const nextHash = location.hash;
    if (nextHash === currentHash) return;
    const attempt = ++navigation;
    const field = document.activeElement?.closest('.a-target-form .a-field');
    const targetControl = field?.querySelector('select[name]')?.name;
    const allowed = await leave();
    if (attempt !== navigation) return;
    if (!allowed) { history.replaceState(null, "", currentHash || "#dashboard"); return; }
    currentHash = nextHash;
    document.querySelectorAll("dialog.a-dialog").forEach(box => box.close());
    await render({ targetControl });
    if (attempt === navigation && targetControl) focusTargetControl(targetControl);
  }, { signal: lifetime.signal });
  window.addEventListener("beforeunload", event => {
    if (!state.session || (!dirty && !pending)) return;
    event.preventDefault();
    event.returnValue = "";
  }, { signal: lifetime.signal });
  window.addEventListener("pagehide", () => { state.data.analyticsConnectionCache?.flush(); reads?.clear(); lifetime.abort(); routeAbort?.abort(); watch.stop(); }, { once: true });
  window.addEventListener("pageshow", event => { if (event.persisted) location.reload(); });
  document.addEventListener("visibilitychange", () => document.hidden ? watch.stop() : void watch.trigger(), { signal: lifetime.signal });
  window.addEventListener("focus", () => void watch.trigger(), { signal: lifetime.signal });
  void render();
}
