import { actionMenu } from "./action-menu.js";
import { listen, patch } from "./live-dom.js";
import { currentTheme } from "../modules/theme-lifecycle.js";
let fieldID = 0;
export function bindSelectionSurface(root, { selector, active = () => true, preserveControls = false, signal }) {
  const toggle = event => {
    if (!active()) return;
    const surface = event.target.closest(selector);
    if (!surface || !root.contains(surface)) return;
    const input = surface.querySelector('input[type=checkbox]');
    if (!input || input.matches(':disabled')) return;
    if (event.type === 'keydown') {
      if (event.target !== surface || ![' ', 'Enter'].includes(event.key) || event.repeat) return;
    } else {
      if (event.target === input || event.target.closest('label')?.contains(input)) return;
      if (preserveControls && event.target.closest('input,select,textarea,button,a,label,summary')) return;
    }
    event.preventDefault(); event.stopPropagation();
    input.click();
  };
  root.addEventListener('click', toggle, { capture: true, signal });
  root.addEventListener('keydown', toggle, { capture: true, signal });
}
const icons = {
  'circle-check': '<circle cx="12" cy="12" r="9"/><path d="m8 12 3 3 5-6"/>',
  'circle-minus': '<circle cx="12" cy="12" r="9"/><path d="M8 12h8"/>',
  'circle-help': '<circle cx="12" cy="12" r="9"/><path d="M9.5 9a2.5 2.5 0 1 1 4 2c-1 .7-1.5 1-1.5 2.5M12 17h.01"/>',
  "config-live": '<path d="M4 4h16v16H4zM8 8h8M8 12h3m3 0h2M8 16h8"/><circle cx="13" cy="12" r="2"/>',
  "config-archive": '<path d="M3 4h18v5H3zM5 9v12h14V9M9 13h6M9 17h6"/>',
  "plug": '<path d="M8 3v5m8-5v5M6 8h12v3a6 6 0 0 1-12 0zM12 17v4"/>',
  "sync": '<path d="M4 8h15l-4-4M20 16H5l4 4M4 8v5m16-5v8"/>',
  "clipboard": '<path d="M9 4H5v17h14V4h-4M8 11l2 2 5-5M8 17h8"/><rect x="9" y="2" width="6" height="4" rx="1"/>',
  "terminal": '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="m7 9 3 3-3 3m6 1h4"/>',
  "connections": '<rect x="2" y="8" width="6" height="8" rx="1"/><rect x="16" y="8" width="6" height="8" rx="1"/><path d="M8 12h8m-5-3 3 3-3 3"/>',
  "chart": '<path d="M4 3v17h17M8 16v-4m5 4V7m5 9V4"/>',
  "bell": '<path d="M5 17h14l-2-3V9a5 5 0 0 0-10 0v5zM10 21h4M12 2v2"/>',
  "tcp": '<path d="M3 7h18M3 17h18M8 4v6m8 4v6"/><circle cx="8" cy="7" r="2"/><circle cx="16" cy="17" r="2"/>',
  "globe-check": '<circle cx="11" cy="11" r="8"/><path d="M3 11h16M11 3a15 15 0 0 0 0 16m0-16a15 15 0 0 1 3 9m1 6 2 2 4-5"/>',
  "braces": '<path d="m8 5-6 7 6 7m8-14 6 7-6 7m-3-16-2 20"/>',
  "cog": '<path d="m9 3-1 3-3 1-2 4 2 2v4l4 2 3-1 3 1 4-2v-4l2-2-2-4-3-1-1-3z"/><circle cx="12" cy="11" r="3"/>',
  "user-shield": '<circle cx="9" cy="7" r="3"/><path d="M2 20v-3a5 5 0 0 1 5-5h4m6-1 5 2v4l-5 5-5-5v-4z"/>',
  "quota": '<path d="M4 4h16v16H4zM4 10h16M10 10v10M7 7h.01M13 14h4m-4 3h2"/>',
  "tools": '<path d="m14 5 5 5m-4-7a6 6 0 0 0-7 7l-5 7a3 3 0 0 0 4 4l7-7a6 6 0 0 0 7-7l-4 4-4-4z"/>',

  network: '<rect x="9" y="2" width="6" height="6" rx="1"/><rect x="2" y="16" width="6" height="6" rx="1"/><rect x="16" y="16" width="6" height="6" rx="1"/><path d="M12 8v4M5 16v-4h14v4"/>',
  book: '<path d="M3 4h5c2 0 3.4.7 4 2 1-1.3 2.5-2 4.5-2H21v14h-4.5c-2 0-3.5.6-4.5 2-1-1.4-2.5-2-4.5-2H3zM12 6v14"/>',
  checklist: '<path d="m3 6 2 2 3-4m3 3h10M3 15l2 2 3-4m3 3h10"/>',
  brand: '<path d="M3 12h4l3-7 4 14 3-7h4"/>',
  search: '<circle cx="10.5" cy="10.5" r="6.5"/><path d="m16 16 5 5"/>',
  chevron: '<path d="m9 5 7 7-7 7"/>',
  check: '<path d="m5 12 4 4L19 6"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  cpu: '<rect x="5" y="5" width="14" height="14" rx="2"/><path d="M9 2v3m6-3v3M9 19v3m6-3v3M2 9h3m-3 6h3m14-6h3m-3 6h3"/>',
  more: '<circle cx="5" cy="12" r="1"/><circle cx="12" cy="12" r="1"/><circle cx="19" cy="12" r="1"/>',
  grid: '<rect x="3" y="3" width="7" height="7" rx="1"/><rect x="14" y="3" width="7" height="7" rx="1"/><rect x="3" y="14" width="7" height="7" rx="1"/><rect x="14" y="14" width="7" height="7" rx="1"/>',
  server: '<rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01"/>',
  file: '<path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8zm0 0v6h6M8 13h8m-8 4h8"/>',
  link: '<path d="M10 13a5 5 0 0 0 7 0l3-3a5 5 0 0 0-7-7l-2 2m3 6a5 5 0 0 0-7 0l-3 3a5 5 0 0 0 7 7l2-2"/>',
  shield: '<path d="M12 22s8-4 8-11V5l-8-3-8 3v6c0 7 8 11 8 11zM9 12l2 2 4-4"/>',
  activity: '<path d="M3 17h3l3-10 4 13 3-8h5"/>',
  list: '<path d="M9 6h12M9 12h12M9 18h12M3 6h.01M3 12h.01M3 18h.01"/>',
  grip: '<path d="M9 6h.01M9 12h.01M9 18h.01M15 6h.01M15 12h.01M15 18h.01"/>',
  users: '<circle cx="9" cy="8" r="3"/><path d="M2 20v-2a4 4 0 0 1 4-4h6a4 4 0 0 1 4 4v2m4 0v-2a4 4 0 0 0-3-4m-2-9a3 3 0 0 1 0 6"/>',
  settings: '<path d="M4 6h16M4 12h16M4 18h16"/><path d="M9 4v4m6 2v4m-6 2v4"/>',
  palette: '<path d="M12 3a9 9 0 1 0 0 18h1.5a1.5 1.5 0 0 0 1.1-2.5 1.5 1.5 0 0 1 1.1-2.5H18a3 3 0 0 0 3-3 10 10 0 0 0-9-10zM7.5 12h.01M10 7.5h.01M15 7.5h.01M17.5 12h.01"/>',
  menu: '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9 4v16"/>',
  close: '<path d="m6 6 12 12M18 6 6 18"/>',
  eye: '<path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12Z"/><circle cx="12" cy="12" r="3"/>',
  "eye-off": '<path d="m3 3 18 18M10.6 5.1 12 5c6.5 0 10 7 10 7a19 19 0 0 1-3.1 3.9M6 6.5A20 20 0 0 0 2 12s3.5 7 10 7a12 12 0 0 0 5.5-1.5M10 10a3 3 0 0 0 4 4"/>',
  globe: '<circle cx="12" cy="12" r="9"/><ellipse cx="12" cy="12" rx="4" ry="9"/><path d="M3 12h18"/>',
  copy: '<rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15H4a1 1 0 0 1-1-1V4a1 1 0 0 1 1-1h10a1 1 0 0 1 1 1v1"/>',
  qr: '<rect x="3" y="3" width="6" height="6"/><rect x="15" y="3" width="6" height="6"/><rect x="3" y="15" width="6" height="6"/><path d="M15 15h3v3h3v3h-6zm6 0h.01M12 3h.01M3 12h.01M12 12h.01"/>',
  refresh: '<path d="M20 7v5h-5M4 17v-5h5m11 0a8 8 0 0 0-14-5m-2 5a8 8 0 0 0 14 5"/>',
  logout: '<path d="M10 4H5v16h5m-1-8h12m-4-4 4 4-4 4"/>',
};

export function node(tag, attrs = {}, ...children) {
  const element = document.createElement(tag);
  for (const [key, value] of Object.entries(attrs)) {
    if (value === false || value == null) continue;
    if (key.startsWith("on")) listen(element, key.slice(2), value);
    else if (key === "className") element.className = value;
    else element.setAttribute(key, value === true ? "" : String(value));
  }
  for (const child of children.flat(Infinity)) {
    if (child == null || child === false) continue;
    element.append(child instanceof Node ? child : String(child));
  }
  return element;
}

export function icon(name) {
  const span = node("span", { className: "a-icon", "aria-hidden": "true" });
  span.innerHTML = `<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.65" stroke-linecap="round" stroke-linejoin="round">${icons[name] || icons.list}</svg>`;
  return span;
}

export const button = (label, onclick, { tone = "", disabled = false, glyph, title, className = "", ...attrs } = {}) =>
  node("button", { className: `a-button ${tone} ${className}`, type: "button", onclick, disabled, title, ...attrs }, glyph && icon(glyph), label);
export function dragHandle(id, label, disabled = false) {
  const handle = node("button", { type: "button", className: "a-icon", "data-node-drag": id,
    "aria-label": `拖动调整 ${label} 的顺序`, "aria-pressed": "false", title: "拖动调整顺序；方向键移动，Esc 取消", disabled }, icon("grip"));
  handle.querySelector("svg").setAttribute("stroke-width", "2.6");
  return handle;
}
export const link = (label, href, tone = "") => node("a", { className: `a-button ${tone}`, href }, label);
export const badge = (value, tone = "") => node("span", { className: `a-badge ${tone}` }, value);
export const statusBadge = (value, tone = "") => node("span", { className: `a-badge a-status-badge ${tone}` }, value);
export const actions = (...items) => node("div", { className: "a-actions" }, items);
export const stack = (...items) => node("div", { className: "a-stack" }, items);
export const grid = (...items) => node("div", { className: "a-grid" }, items);
export const empty = (message = "暂无记录") => node("p", { className: "a-empty" }, message);
export const muted = (message) => node("span", { className: "a-muted" }, message);
export const code = (message) => node("pre", { className: "a-code", tabindex: "0" }, message);
export const section = (title, content, tools, subtitle) => node("section", { className: "a-card" },
  (title || subtitle || tools) && node("div", { className: title ? "a-card-head" : "a-card-tools" },
    (title || subtitle) && node("div", {}, title && node("h2", {}, title), subtitle && node("p", {}, subtitle)), tools), content);
// Compact query controls are separate from full editing forms and card content.
export function filterbar(content, tools, { summary } = {}) {
  if (content.tagName === "FORM") content.classList.add("a-filter-form");
  return node("div", { className: summary ? "a-filterbar a-summary-toolbar" : "a-filterbar" }, summary, content,
    content.tagName !== "FORM" && content.querySelectorAll("input,select").length > 1 ? actions(filterReset(content), tools) : tools);
}
export function filterReset(content) {
  const fields = [...content.querySelectorAll("input,select,textarea")].filter(field => field.name !== "format");
  const defaults = fields.map(field => field.type === "checkbox" ? field.checked : field.value);
  return button("重置", () => {
    fields.forEach((field, index) => { if (field.type === "checkbox") field.checked = defaults[index]; else field.value = defaults[index]; });
    fields.forEach(field => field.dispatchEvent(new Event(field.tagName === "SELECT" || field.type === "checkbox" ? "change" : "input", { bubbles: true })));
  });
}
// Read-only queries stay editable while loading; only the newest query may paint.
export function autoFilter(ctx, fields, load, resetValues = {}) {
  const form = node("form", { className: "a-stack a-filter-form a-auto-filter" },
    node("fieldset", { className: "a-form-fields a-stack" }, fields));
  const controls = [...form.querySelectorAll("input,select,textarea")];
  const initial = controls.map(field => field.type === "checkbox" ? field.checked : field.value);
  form.append(actions(button("重置", () => form.reset())));
  let timer, controller, revision = 0;
  const cancel = () => { clearTimeout(timer); controller?.abort(); revision++; form.removeAttribute("aria-busy"); };
  ctx.signal.addEventListener("abort", cancel, { once: true });
  async function run(expected) {
    if (ctx.signal.aborted || expected !== revision || !form.checkValidity()) return;
    controller = new AbortController();
    const signal = controller.signal;
    const current = () => !signal.aborted && expected === revision && ctx.current();
    form.setAttribute("aria-busy", "true");
    try {
      await load(formData(form), form, {
        current, signal, api: (path, options = {}) => ctx.api(path, { ...options, signal }),
      });
    } catch (error) {
      if (current() && error.name !== "AbortError" && !error.intentionalCancellation) ctx.announce(error.message, "error");
    } finally { if (current()) form.removeAttribute("aria-busy"); }
  }
  function schedule(delay = 0) {
    cancel();
    const expected = revision;
    if (delay) timer = setTimeout(() => void run(expected), delay);
    else void run(expected);
  }
  form.addEventListener("submit", event => { event.preventDefault(); schedule(); });
  form.addEventListener("reset", event => {
    event.preventDefault();
    const values = typeof resetValues === 'function' ? resetValues() : resetValues;
    controls.forEach((field, index) => {
      const value = values[field.name] ?? initial[index];
      if (field.type === "checkbox") field.checked = value; else field.value = value;
    });
    schedule();
  });
  form.addEventListener("keydown", event => {
    if (event.key === "Enter" && !event.isComposing && event.target.matches("input")) {
      event.preventDefault(); schedule();
    }
  });
  form.addEventListener("input", event => {
    if (event.isComposing) return;
    if (event.target.matches('input:not([type=checkbox]),textarea')) schedule(250);
  });
  form.addEventListener("compositionend", () => schedule(250));
  form.addEventListener("change", () => schedule());
  return form;
}
export const notice = (message, tone = "error") => node("p", { className: `a-notice ${tone}`, role: tone === "error" ? "alert" : "status" }, message);

// Presentation only: these rows never participate in pagination, keys or events.
export function skeletonRowsFor(columns, count = 5, portList = false) {
  return Array.from({length:count}, () => node('tr', {className:'a-skeleton-row', 'aria-hidden':'true'},
    columns.map(title => node('td', {'data-column':title, 'data-label':portList ? title : null},
      node('i', {className:'a-skeleton'})))));
}

export function table(columns, rows, { emptyText, paginate = 12, label = "记录", rowKey, afterRow, motion = true, columnWidths, loading = false, keepHeader = loading, skeletonRows = columns.length === 2 ? 3 : 5, portList = false, inlineActions = false } = {}) {
  const groupRole = portList ? "rowgroup" : undefined;
  const body = node("tbody", {role:groupRole});
  const scroll = node("div", { className: "a-table-scroll", tabindex: "0", role: "region", "aria-label": label },
    node("table", {role:portList && "table"}, columnWidths && node("colgroup", {}, columnWidths.map(width => node("col", { width }))),
      node("thead", {role:groupRole}, node("tr", {role:portList && "row"}, columns.map(title => node("th", { scope: "col", "data-column": title, role:portList && "columnheader" }, title)))), body));

  if (columns.length === 2) scroll.classList.add("a-table-pairs");
  const previous = button("上一页", () => show(page - 1));
  const next = button("下一页", () => show(page + 1));
  const count = node("span", { className: "a-muted", "aria-live": "polite" });
  let size = paginate || Math.max(1, rows.length);
  let last = Math.max(1, Math.ceil(rows.length / size));
  let page = 1;
  function show(value, animate = motion) {
    page = Math.max(1, Math.min(last, value));
    const start = (page - 1) * size;
    const rendered = rows.slice(start, page * size).flatMap((row, index) => {
      const cells = typeof row === "function" ? row() : row;
      const attrs = {role:portList && "row", "data-refresh-key":rowKey?.(row, start + index)};
      let column = 0;
      const record = node("tr", attrs, cells.map(cell => {
        const td = cell instanceof HTMLTableCellElement ? cell : node("td", {}, cell ?? "—");
        td.dataset.column = columns[column];
        const controls = td.firstElementChild;
        if (!inlineActions && columns[column] === "操作" && controls?.matches(".a-actions") && controls.children.length > 2 &&
            document.body.dataset.page !== "node-settings" && [...controls.children].every(el => el.matches("button,a")) &&
            !controls.querySelector(".a-row-more")) {
          const [primary, ...rest] = [...controls.children];
          controls.replaceChildren(primary, actionMenu(label+"操作", rest));
        }
        if (portList) { td.setAttribute("role","cell"); td.dataset.label = columns[column]; }
        column += td.colSpan;
        return td;
      }));
      return [record, afterRow?.(row)];
    });
    patch(body, node("tbody", {role:groupRole}, rendered));
    const summary = `共 ${rows.length} 条 · 第 ${page} / ${last} 页`;
    if (count.textContent !== summary) count.textContent = summary;
    previous.toggleAttribute('disabled', page === 1);
    next.toggleAttribute('disabled', page === last);
    if (animate) currentTheme("analytics")?.motion?.list(body);
  }
  const noRows = empty(emptyText);
  const pagination = node('div', { className:'a-pagination' }, count, actions(previous, next));
  const result = node('div', {className:portList ? 'a-port-list' : undefined}, scroll, noRows, pagination);
  const signature = JSON.stringify([columns, paginate, label, columnWidths, emptyText, portList, inlineActions]);
  const state = result.tableState = { signature, rows, rowKey, afterRow, loading, skeletonRows, keepHeader };
  function present(waiting, failed = false) {
    state.loading = waiting;
    state.failed = failed;
    result.toggleAttribute('data-read-failed', failed);
    const pending = waiting && !rows.length;
    result.toggleAttribute('data-reading-table', pending);
    if (pending && !body.firstChild) body.append(...skeletonRowsFor(columns, state.skeletonRows, portList));
    if (!pending && body.firstElementChild?.matches('.a-skeleton-row')) body.replaceChildren();
    const text = failed ? '尚未读取到数据' : emptyText || '暂无记录';
    if (noRows.textContent !== text) noRows.textContent = text;
    noRows.toggleAttribute('hidden', pending || rows.length > 0);
    scroll.toggleAttribute('hidden', !state.keepHeader && !failed && !rows.length && !pending);
    pagination.toggleAttribute('hidden', last <= 1);
  }
  result.setReadError = () => present(false, true);
  result.setLoading = value => present(value);
  result.updateRows = (value, waiting = false, failed = false) => {
    rows = state.rows = value;
    if (!paginate) size = Math.max(1, rows.length);
    last = Math.max(1, Math.ceil(rows.length / size));
    if (result.hasAttribute('data-reading-table')) body.replaceChildren();
    show(page, false);
    present(waiting, failed);
  };
  result.reconcileTable = fresh => {
    const next = fresh.tableState;
    if (state.signature !== next?.signature) return false;
    rowKey = state.rowKey = next.rowKey;
    afterRow = state.afterRow = next.afterRow;
    state.keepHeader ||= next.keepHeader;
    state.skeletonRows = next.skeletonRows;
    result.updateRows(next.rows, next.loading, next.failed);
    return true;
  };
  show(1, false);
  present(loading);
  return result;
}

export function field(label, name, value = "", attrs = {}) {
  const { options, multiline, hint, suggestions, ...attributes } = attrs;
  let input;
  if (options) {
    input = node("select", { name, ...attributes }, options.map(item => {
      const [id, text] = Array.isArray(item) ? item : [item, item];
      return node("option", { value: id }, text);
    }));
    input.prepend(node("button", { type: "button", tabindex: "-1" }, node("selectedcontent")));
    input.value = value;
    input.addEventListener('keydown', event => {
      const option = document.activeElement;
      if (event.key !== 'Tab' || !input.matches(':open') || option?.tagName !== 'OPTION' || !input.contains(option) || option.matches(':disabled')) return;
      if (input.value !== option.value) {
        input.value = option.value;
        input.dispatchEvent(new Event('input', { bubbles: true }));
        input.dispatchEvent(new Event('change', { bubbles: true }));
      }
    });
  } else if (multiline) {
    input = node("textarea", { name, rows: multiline, ...attributes });
    input.defaultValue = input.value = value ?? "";
  } else if (attributes.type === "checkbox") {
    input = node("input", { ...attributes, name, checked: Boolean(value) });
    return node("label", { className: "a-check" }, input, node("span", {}, label), hint && muted(hint));
  } else {
    input = node("input", { name, value: value ?? "", ...attributes });
  }
  if (!input.id) input.id = `a-field-${++fieldID}`;
  const choices = suggestions?.length ? node('datalist', { id: `${input.id}-choices` },
    suggestions.map(value => node('option', { value }, value))) : null;
  if (choices) input.setAttribute('list', choices.id);
  const helper = hint && node("span", { className: "a-field-hint", id: `${input.id}-hint` }, hint);
  if (helper) input.setAttribute("aria-describedby", helper.id);
  return node("div", { className: "a-field" }, node("label", { className: "a-field-label", for: input.id }, label), input, helper, choices);
}

export function setSelectOptions(select, items) {
  const button = select.querySelector(":scope > button");
  const options = items.map(item => {
    const [id, text] = Array.isArray(item) ? item : [item, item];
    return node("option", { value: id }, text);
  });
  select.replaceChildren(...(button ? [button] : []), ...options);
}

export const formData = form => Object.fromEntries(new FormData(form));
export const pathID = value => encodeURIComponent(value);
export function query(path, params) {
  const values = new URLSearchParams();
  Object.entries(params).forEach(([key, value]) => {
    if (value != null && value !== "") values.set(key, value);
  });
  return values.size ? `${path}?${values}` : path;
}
export const list = value => Array.isArray(value) ? value : [];

export async function copyText(value, isCurrent = () => true) {
  const check = () => { if (!isCurrent()) throw Object.assign(new DOMException('复制目标已变化', 'AbortError'), {intentionalCancellation:true}); };
  check();
  if (navigator.clipboard?.writeText) {
    try { await navigator.clipboard.writeText(String(value)); return; }
    catch { /* HTTP previews and browser restrictions use native selection. */ }
  }
  check();
  const active = document.activeElement;
  const selection = document.getSelection();
  const ranges = selection ? Array.from({ length: selection.rangeCount }, (_, index) => selection.getRangeAt(index).cloneRange()) : [];
  const controlSelection = active && typeof active.selectionStart === 'number' ? [active.selectionStart, active.selectionEnd, active.selectionDirection] : null;
  const source = node("textarea", { className: "a-clipboard", readonly: true });
  source.value = String(value);
  (document.querySelector('dialog:modal') || document.body).append(source);
  source.focus({ preventScroll: true }); source.select();
  try { if (!document.execCommand('copy')) throw new Error('浏览器拒绝了剪贴板操作'); }
  finally {
    source.remove();
    if (isCurrent()) {
      active?.focus?.({ preventScroll: true });
      if (selection && ranges.length) { selection.removeAllRanges(); for (const range of ranges) selection.addRange(range); }
      if (controlSelection) active.setSelectionRange(...controlSelection);
    }
  }
}

// Pick the initial focus target before the native modal enters the top layer.
export function openDialog(box) {
  const focusScope = new AbortController();
  const outside = event => {
    const rect = box.getBoundingClientRect();
    return event.target === box && (event.clientX < rect.left || event.clientX > rect.right || event.clientY < rect.top || event.clientY > rect.bottom);
  };
  let backdropPress = false;
  box.addEventListener('pointerdown', event => { backdropPress = outside(event); }, { signal: focusScope.signal });
  box.addEventListener('click', event => {
    const dismiss = backdropPress && outside(event); backdropPress = false;
    if (dismiss && box.dispatchEvent(new Event('cancel', { cancelable: true }))) box.close();
  }, { signal: focusScope.signal });
  box.addEventListener('keydown', event => {
    if (event.key !== 'Tab') return;
    const controls = [...box.querySelectorAll('a[href],button,input,select,textarea,summary,[tabindex]')]
      .filter(control => control.tabIndex >= 0 && !control.matches(':disabled,[inert]') && control.getClientRects().length && getComputedStyle(control).visibility !== 'hidden');
    const first = controls[0], last = controls.at(-1);
    if (first && document.activeElement === box.querySelector('.a-dialog-head h2')) {
      event.preventDefault();
      (event.shiftKey ? last : first).focus();
    } else if (first && event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
    else if (last && !event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
  }, { signal: focusScope.signal });
  box.addEventListener('close', () => focusScope.abort(), { once: true });
  const heading = box.querySelector('.a-dialog-head h2');
  const initial = box.querySelector('[autofocus]:not(:disabled, [hidden], [hidden] *, [inert], [inert] *, [type=hidden])');
  if (!initial && heading) {
    heading.tabIndex = -1;
    heading.autofocus = true;
  }
  box.showModal();
  if (!initial && heading) {
    heading.autofocus = false;
    if (document.activeElement !== heading) heading.focus({preventScroll:true});
  }
}
