import { patch } from "./live-dom.js";
import { node, empty } from "./ui.js";

// Retain the scroll region, rows and unchanged cells across observations.
export function observationTable(columns, label, rowAttribute = '', { keepHeader = false } = {}) {
  const body = node("tbody"), placeholder = empty();
  const scroll = node("div", { className: "a-table-scroll", tabindex: "0", role: "region", "aria-label": label },
    node("table", {}, node("thead", {}, node("tr", {}, columns.map(title => node("th", { scope: "col", "data-column": title }, title)))), body));
  const root = node("div", {}, scroll, placeholder);
  const rows = new Map();
  return {
    root,
    update(records, project, emptyText = "暂无记录", key = record => record.id, signatureFor) {
      const ids = new Set(records.map(record => String(key(record))));
      for (const [id, row] of rows) if (!ids.has(id)) { row.remove(); rows.delete(id); }
      const selection = globalThis.getSelection?.();
      const reading = selection && !selection.isCollapsed ? selection : null;
      const insertion = rows.size ? body : document.createDocumentFragment();
      let previous = null;
      for (const record of records) {
        const id = String(key(record));
        let row = rows.get(id);
        if (!row) { row = node("tr", rowAttribute ? {[rowAttribute]:id} : {}, columns.map(title => node("td", { "data-column": title }))); rows.set(id, row); }
        const following = previous ? previous.nextSibling : insertion.firstChild;
        if (following !== row) insertion.insertBefore(row, following);
        previous = row;
        const version = signatureFor?.(record);
        if (version !== undefined && row.observationVersion === version) continue;
        row.observationVersion = reading ? undefined : version;
        const values = project(record);
        values.forEach((value, index) => {
          const cell = row.children[index];
          const signature = typeof value === 'string' ? value : [value?.textContent || '—', value?.querySelector?.('[data-region-code]')?.dataset.regionCode || ''].join('\0');
          if (cell.dataset.value === signature && !(value instanceof HTMLButtonElement)) return;
          // A text selection belongs to the reader until they release it.
          if (reading && (cell.contains(reading.anchorNode) || cell.contains(reading.focusNode))) return;
          if (cell.firstChild && value instanceof Node) patch(cell.firstChild,value);
          else cell.replaceChildren(value instanceof Node ? value : String(value ?? "—"));
          cell.dataset.value = signature;
        });

      }
      if (insertion !== body) body.append(insertion);
      // The connection and source lists keep their column headers in empty states.
      scroll.hidden = !records.length && !keepHeader;
      placeholder.hidden = Boolean(records.length);
      placeholder.textContent = emptyText;
    },
  };
}

// The history window keeps its rows and the selected message across polls.
export function observationStream(label) {
  return observationTable(['时间','级别','节点','内核 / 实例','日志正文','详情'], label, 'data-log-entry', { keepHeader: true });
}
