import { currentTheme } from "../modules/theme-lifecycle.js";
import { panelDefaults, panelSettingOptions } from "../modules/runtime-defaults.js";
import { readRegion } from "./loading.js";
import { themes, createThemePreference } from "../modules/theme-registry.js";
import { node, button, stack, section, actions, badge, field, notice } from "./ui.js";

export async function themePage(ctx) {
  const model = createThemePreference({ api: (path, options) => ctx.api(path, {
    method: options?.method, body: options?.body ? JSON.parse(options.body) : undefined,
  }), isCurrent: ctx.current });
  const status = notice("", "ok");
  const controls = [];
  const cards = themes.filter(theme => theme.available || theme.id === "analytics").map(theme => {
    const active = theme.id === "analytics";
    const preview = node("div", { className: `a-preview ${theme.id}`, "aria-hidden": "true" },
      node("span"), node("div", { className: "a-preview-main" }, [1, 2, 3, 4, 5].map(() => node("span"))));
    const select = button(active ? "正在使用" : "使用此主题", async () => {
      controls.forEach(control => { control.disabled = true; });
      status.className = "a-notice";
      status.textContent = "正在保存…";
      try {
        const saved = await ctx.switchTheme(() => model.save(theme.id));
        if (!ctx.current()) return;
        if (!saved) {
          status.textContent = "";
          controls.forEach(control => { control.disabled = control.dataset.themeID === "analytics"; });
          return;
        }
        status.textContent = "已保存";
        location.reload();
      } catch (error) {
        if (!ctx.current()) return;
        status.className = "a-notice error";
        status.textContent = error.message;
        if (error.status === 409) {
          try { await model.read(); } catch { /* Retry retains a valid baseline. */ }
        }
        controls.forEach(control => { control.disabled = control.dataset.themeID === "analytics"; });
      }
    }, { tone: active ? "" : "primary", disabled: active });
    select.dataset.themeID = theme.id;
    controls.push(select);
    return section("色彩主题", node("div", { className: "a-card-body" }, stack(preview,
      actions(badge(theme.name), !active && select))),
    active ? badge("当前主题") : null);
  });
  const scaleChoices = panelSettingOptions.ui_font_scale;
  const sizeControls = node("div", { className: "a-segments", role: "group", "aria-label": "界面字号缩放" });
  let settings = null, saving = false, authorized = ctx.can("settings.manage");
  const canRead = ctx.can("settings.read");
  function showSize() {
    for (const choice of sizeControls.children) {
      choice.setAttribute("aria-pressed", String(Number(choice.dataset.scale) === Number(settings?.ui_font_scale ?? panelDefaults.ui_font_scale)));
      choice.disabled = !authorized || !settings || saving;
    }
  }
  const sizeRead = canRead && readRegion(ctx, "界面字号", signal => ctx.api("/settings", { signal }), value => {
    if (!saving) { settings = value; showSize(); }
  }, { view:sizeControls, clear() { settings = null; showSize(); } });
  async function saveSize(value) {
    if (saving || !settings || !authorized || value === Number(settings.ui_font_scale)) return;
    saving = true; showSize();
    try {
      const result = await ctx.api("/settings", { method: "PUT", body: { ...settings, ui_font_scale: value } });
      if (ctx.current()) { settings = result; ctx.announce("字号已保存"); }
    } catch (error) {
      if (!ctx.current()) return;
      ctx.announce(error.message, "error");
      if (error.status === 403) authorized = false;
      if (error.status === 409) { saving = false; await sizeRead.load(); }
    } finally { saving = false; if (ctx.current()) showSize(); }
  }
  sizeControls.append(...scaleChoices.map((scale, index) => button(`${scale}% ${["紧凑","标准","舒适"][index] || ""}`, () => void saveSize(scale), { "data-scale": scale })));
  showSize();
  const sizeCard = section("界面字号缩放", node("div", { className: "a-card-body a-stack" }, sizeControls, sizeRead?.element));
  const toggle = field("开启平滑过渡动效", "motion", true, { type: "checkbox", role: "switch", disabled: true });
  const control = toggle.querySelector("input");
  control.classList.add("a-event-switch");
  const syncToggle = () => control.setAttribute("aria-checked", String(control.checked));
  let touched = false;
  const restore = () => {
    if (!ctx.current()) return;
    control.checked = ctx.preferences?.get("themes").motion !== false; control.disabled = !ctx.preferences; syncToggle();
  };
  control.addEventListener("change", () => {
    touched = true; syncToggle();
    ctx.preferences.patch("themes", { motion: control.checked });
    currentTheme("analytics")?.setEnabled(control.checked);
  });
  void ctx.preferences?.ready().then(() => { if (!touched) restore(); });
  const unsubscribe = ctx.preferences?.subscribe(restore);
  if (unsubscribe) ctx.signal.addEventListener("abort", unsubscribe, { once: true });
  const motionCard = section("过渡动效", node("div", { className: "a-card-body" }, toggle));
  const loading = readRegion(ctx, '主题偏好', () => model.read(), () => {}, {view:cards});
  ctx.onRefresh(() => Promise.all([loading.load(), sizeRead && sizeRead.load()]));
  void loading.load(); if (sizeRead) void sizeRead.load();
  return stack(node('div', { className: 'a-appearance-grid' }, cards, sizeCard, motionCard), loading.element, status);
}
