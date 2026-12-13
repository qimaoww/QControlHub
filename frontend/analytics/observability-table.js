import { patch } from "./live-dom.js";
import { node, empty, button, skeletonRowsFor } from "./ui.js";

// Retain the scroll region, rows and unchanged cells across observations.
export function observationTable(columns, label, rowAttribute = '', { keepHeader = false, onOpen } = {}) {
  const body = node("tbody"), placeholder = empty();
  const scroll = node("div", { className: "a-table-scroll", tabindex: "0", role: "region", "aria-label": label },
    node("table", {}, node("thead", {}, node("tr", {}, columns.map(title => node("th", { scope: "col", "data-column": title }, title)))), body));
  const root = node("div", {}, scroll, placeholder);
  const rows = new Map();
  const recordFor = new WeakMap();
  if (onOpen) {
    let lastTap;
    function open(row) {
      const record = recordFor.get(row);
      if (!record || !body.contains(row)) return;
      row.focus({preventScroll:true});
      onOpen(record);
    }
    body.addEventListener("dblclick", event => {
      if (event.button === 0) open(event.target.closest("tr"));
    });
    body.addEventListener("keydown", event => {
      if (event.key !== "Enter" || event.repeat || event.isComposing) return;
      event.preventDefault();
      open(event.target.closest("tr"));
    });
    // Touch browsers do not all synthesize dblclick. Native click excludes
    // scrolling gestures; two nearby taps must also belong to the same row.
    body.addEventListener("click", event => {
      if (event.pointerType !== "touch") { lastTap = null; return; }
      const row = event.target.closest("tr");
      if (lastTap?.row === row && event.timeStamp - lastTap.at <= 400 &&
          Math.hypot(event.clientX - lastTap.x, event.clientY - lastTap.y) < 24) {
        lastTap = null;
        open(row);
      } else {
        lastTap = {row, at:event.timeStamp, x:event.clientX, y:event.clientY};
      }
    });
    body.addEventListener("pointercancel", () => { lastTap = null; });
  }
  return {
    root,
    update(records, project, emptyText = "暂无记录", key = record => record.id, signatureFor, preserveScroll = false, loading = false) {
      if (loading && !records.length && root.hasAttribute('data-reading-table')) return;
      if (root.hasAttribute('data-reading-table')) {
        delete root.dataset.readingTable;
        body.replaceChildren();
      }
      const order = records.map(record => String(key(record)));
      const ids = new Set(order);
      let readingRow, readingTop;
      if (preserveScroll && body.isConnected && body.rows.length &&
          (order.length !== body.rows.length || order.some((id, index) => body.rows[index] !== rows.get(id)))) {
        const scrollTop = scroll.getBoundingClientRect().top + scroll.clientTop;
        for (const row of body.rows) {
          if (!ids.has(row.getAttribute(rowAttribute))) continue;
          const bounds = row.getBoundingClientRect();
          if (bounds.bottom <= scrollTop) continue;
          readingRow = row;
          readingTop = bounds.top;
          break;
        }
      }
      for (const [id, row] of rows) if (!ids.has(id)) { row.remove(); rows.delete(id); }
      const selection = globalThis.getSelection?.();
      const reading = selection && !selection.isCollapsed ? selection : null;
      const insertion = rows.size ? body : document.createDocumentFragment();
      let previous = null;
      for (const [index, record] of records.entries()) {
        const id = order[index];
        let row = rows.get(id);
        if (!row) {
          row = node("tr", rowAttribute ? {[rowAttribute]:id} : {}, columns.map(title => node("td", { "data-column": title })));
          if (onOpen) {
            row.tabIndex = 0;
            row.setAttribute("aria-haspopup", "dialog");
            row.setAttribute("aria-keyshortcuts", "Enter");
            row.setAttribute("aria-description", "双击或按 Enter 查看详情");
          }
          rows.set(id, row);
        }
        if (onOpen) recordFor.set(row, record);
        const following = previous ? previous.nextSibling : insertion.firstChild;
        if (following !== row) {
          if (insertion === body && row.parentNode === body && body.isConnected && body.moveBefore) body.moveBefore(row, following);
          else insertion.insertBefore(row, following);
        }
        previous = row;
        const version = signatureFor?.(record);
        if (version !== undefined && row.observationVersion === version) continue;
        row.observationVersion = reading ? undefined : version;
        const values = project(record);
        values.forEach((value, index) => {
          const cell = row.children[index];
          const signature = typeof value === 'string' ? value : [value?.textContent || '—', value?.querySelector?.('[data-region-code]')?.dataset.regionCode || ''].join('\0');
          if (cell.observationValue === signature && !(value instanceof HTMLButtonElement)) return;
          // A text selection belongs to the reader until they release it.
          if (reading && (cell.contains(reading.anchorNode) || cell.contains(reading.focusNode))) return;
          const content = value instanceof Node ? value : document.createTextNode(String(value ?? "—"));
          if (cell.firstChild) patch(cell.firstChild, content);
          else cell.append(content);
          cell.observationValue = signature;
        });

      }
      if (insertion !== body) body.append(insertion);
      if (readingRow) {
        const distance = readingRow.getBoundingClientRect().top - readingTop;
        if (distance) scroll.scrollTop += distance;
      }
      // The connection and source lists keep their column headers in empty states.
      if (loading && !records.length) {
        root.dataset.readingTable = '';
        body.append(...skeletonRowsFor(columns));
      }
      scroll.toggleAttribute("hidden", !loading && !records.length && !keepHeader);
      placeholder.toggleAttribute("hidden", loading || Boolean(records.length));
      if (placeholder.textContent !== emptyText) placeholder.textContent = emptyText;
    },
  };
}

// The history window keeps its rows and the selected message across polls.
export function observationStream(label, onOpen) {
  return observationTable(['时间','级别','节点','内核 / 实例','日志正文'], label, 'data-log-entry', { keepHeader: true, onOpen });
}


// Keep the same live form controls available to the desktop and mobile layouts.
export function observationFilters(id, fields, count) {
  const group = node("div", { id, className: "a-observation-filter-fields" }, fields);
  const toggle = button("筛选", () => setExpanded(toggle.getAttribute("aria-expanded") !== "true"), {
    className: "a-observation-filter-toggle",
    "aria-controls": id,
    "aria-expanded": "false",
  });
  function setExpanded(expanded) {
    toggle.setAttribute("aria-expanded", String(expanded));
  }
  group.addEventListener("keydown", event => {
    if (event.key !== "Escape" || event.defaultPrevented || !toggle.getClientRects().length) return;
    event.preventDefault();
    setExpanded(false);
    toggle.focus();
  });
  return {
    group, toggle,
    update() {
      const selected = count();
      toggle.textContent = selected ? `筛选 (${selected})` : "筛选";
    },
  };
}
