import { node, button } from "./ui.js";

// Keep the native select as the form contract, including validation, submit and
// programmatic changes. Only the presentation depends on the available choices.
export function segmentedField(field, label) {
  const select = field.querySelector("select");
  const group = node("div", { className: "a-view-control a-field-segments", role: "group", "aria-label": label });
  function sync() {
    for (const control of group.children) {
      control.setAttribute("aria-pressed", String(control.dataset.choice === select.value));
      control.disabled = select.disabled;
    }
  }
  function rebuild() {
    group.replaceChildren(...Array.from(select.options, option => button(option.textContent, () => {
      if (select.value === option.value || select.disabled) return;
      select.value = option.value;
      select.dispatchEvent(new Event("change", { bubbles: true }));
    }, { "data-choice": option.value })));
    sync();
  }
  select.hidden = true;
  select.after(group);
  select.addEventListener("change", sync);
  rebuild();
  return { rebuild, sync };
}

const familyOrder = ["VLESS","VMess","Trojan","SS 2022","Shadowsocks","Snell","Hysteria 2","TUIC v5","AnyTLS","Mieru","Sudoku","WireGuard","WireGuard 端点","SOCKS5","端口转发"];

function familyName(protocol, protocols) {
  if (protocol.group && protocol.group !== "其他协议") return protocol.group;
  if (/^vless(?:-|$)/.test(protocol.key)) return "VLESS";
  if (/^snell(?:-|$)/.test(protocol.key)) return "Snell";
  if (protocol.key === "ss2022") return protocols.some(item => item.key === "shadowsocks") ? "Shadowsocks" : "SS 2022";
  if (protocol.key === "shadowsocks") return "Shadowsocks";
  return protocol.name;
}

export function inboundPresetPicker(select, protocols) {
  const byFamily = new Map();
  for (const protocol of protocols) {
    const family = familyName(protocol, protocols);
    if (!byFamily.has(family)) byFamily.set(family, []);
    byFamily.get(family).push(protocol);
  }
  const names = [...new Set([...familyOrder, ...byFamily.keys()])].filter(name => byFamily.has(name));
  const familyControls = node("div", { className: "a-protocol-families", role: "group", "aria-label": "前置协议" });
  const presetControls = node("div", { className: "a-protocol-presets", role: "group", "aria-label": "对应预设" });
  const title = node("h3");
  const presetSection = node("div", { className: "a-protocol-step" }, title, presetControls);
  const view = node("div", { className: "a-preset-picker" },
    node("div", { className: "a-protocol-step" }, node("h3", {}, "前置协议"), familyControls), presetSection);
  const lastSelection = new Map();
  const choose = key => {
    if (select.disabled || select.value === key) return;
    select.value = key;
    select.dispatchEvent(new Event("change", { bubbles: true }));
  };
  function moveFocus(event) {
    if (!['ArrowRight','ArrowLeft','ArrowDown','ArrowUp','Home','End'].includes(event.key)) return;
    const controls = [...event.currentTarget.children], i = controls.indexOf(document.activeElement);
    if (i < 0) return;
    event.preventDefault();
    const next = event.key === 'Home' ? 0 : event.key === 'End' ? controls.length-1 : i + (['ArrowRight','ArrowDown'].includes(event.key)?1:-1);
    controls[(next+controls.length)%controls.length].focus();
  }
  familyControls.addEventListener('keydown',moveFocus);
  presetControls.addEventListener('keydown',moveFocus);
  let shown;
  function sync() {
    const selected = protocols.find(protocol => protocol.key === select.value);
    const family = selected && familyName(selected, protocols);
    if (selected) lastSelection.set(family, selected.key);
    for (const control of familyControls.children) control.setAttribute("aria-pressed", String(control.dataset.family === family));
    const presets = byFamily.get(family) || [];
    presetSection.hidden = presets.length < 2;
    if (family !== shown) {
      title.textContent = family + " 预设（" + presets.length + "）";
      presetControls.replaceChildren(...presets.map(protocol => button([
        node("strong", {}, protocol.name), node("small", {}, protocol.badge || protocol.key),
      ], () => choose(protocol.key), { "data-preset": protocol.key, title: protocol.description })));
      shown = family;
    }
    for (const control of presetControls.children) control.setAttribute("aria-pressed", String(control.dataset.preset === select.value));
  }
  for (const family of names) {
    const presets = byFamily.get(family);
    familyControls.append(button([family, presets.length > 1 && node("small", {}, presets.length)],
      () => choose(lastSelection.get(family) || presets[0].key), { "data-family": family, 'aria-label':presets.length > 1 ? family+'（'+presets.length+' 个预设）' : family }));
  }
  sync();
  return { view, sync };
}
