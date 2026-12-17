import { node, button, actions, muted } from './ui.js';
import { recordPages } from './page-size.js';
import { patch } from './live-dom.js';

// Live samples update cells without rebuilding focused controls or pagination.
export function trafficTable(columns, { describe, view = 'cards', onViewChange = () => {}, canSwitch = () => true }) {
  const body = node('tbody');
  const scroll = node('div', { className: 'a-table-scroll a-traffic-list', tabindex: '0', role: 'region', 'aria-label': '端口流量' },
    node('table', {}, node('thead', {}, node('tr', {}, columns.map(name => node('th', { scope: 'col' }, name)))), body));
  const cards = node('div', { className: 'a-probe-grid' });
  const listSection = node('section', { className: 'a-card' }, scroll);
  const records = muted('');
  const cardButton = button('卡片', () => setView('cards'), { 'aria-pressed': String(view === 'cards') });
  const listButton = button('列表', () => setView('list'), { 'aria-pressed': String(view === 'list') });
  const tools = node('div',{className:'a-view-control',role:'group','aria-label':'流量展示方式'},cardButton,listButton);
  let viewTouched = false;
  function setView(next, restoring = false) {
    if (!canSwitch()) return;
    if (!restoring) viewTouched = true;
    if (next === view) { if (!restoring) onViewChange(view, false); return; }
    view = next; cardButton.setAttribute('aria-pressed', String(view === 'cards')); listButton.setAttribute('aria-pressed', String(view === 'list'));
    onViewChange(view, restoring); rows.clear(); body.replaceChildren(); cards.replaceChildren(); paint();
  }
  const empty = node('p', { className: 'a-empty', role:'status' });
  const count = muted('');
  let items = [];
  const paging = recordPages(() => paint());
  const rows = new Map();
  const previous = button('上一页', () => { paging.setPage(paging.page - 1); });
  const next = button('下一页', () => { paging.setPage(paging.page + 1); });
  const pages = node('div', { className: 'a-pagination' }, count, actions(previous, next));
  const root = node('div', { className: 'a-stack a-traffic-results' }, records, listSection, cards, empty, pages);
  function updateCard(card, content) {
    const fresh = content.card();
    if (card) patch(card, fresh);
    return card || fresh;
  }
  function updateRow(row, key, content) {
    row ||= node('tr', { 'data-traffic-key': key });
    content.cells().forEach((value, column) => {
      const next = node('td', { 'data-column': columns[column] }, value);
      const old = row.children[column];
      if (!old) row.append(next);
      else patch(old, next);
    });
    return row;
  }
  function paint() {
    const paged = paging.slice(items);
    const visible = view === 'cards' ? items : paged;
    const keys = new Set(visible.map(item => item.key));
    for (const [key, { row }] of rows) if (!keys.has(key)) { row.remove(); rows.delete(key); }
    const container = view === 'cards' ? cards : body;
    visible.forEach((item, index) => {
      const previous = rows.get(item.key);
      let row = previous?.row;
      // A failed flag replaces its image with text. Keep the normal retry path.
      const retryFlag = row?.querySelector('.a-probe-flag[data-region-code]')?.childElementCount === 0;
      const content = describe(item, retryFlag ? null : previous?.snapshot);
      if (content) {
        row = view === 'cards' ? updateCard(row, content) : updateRow(row, item.key, content);
        rows.set(item.key, { row, snapshot: content.snapshot });
      }
      if (container.children[index] !== row) {
        if (container.moveBefore && row.parentNode === container) container.moveBefore(row, container.children[index] || null);
        else container.insertBefore(row, container.children[index] || null);
      }
    });
    listSection.hidden = view !== 'list' || !items.length; cards.hidden = view !== 'cards' || !items.length;
    const summary = `${items.length} 个端口 · 当前周期`;
    if (records.textContent !== summary) records.textContent = summary;
    scroll.hidden = !items.length; empty.hidden = !!items.length; pages.hidden = view === 'cards' || paging.last <= 1;
    const pageSummary = paging.summary();
    if (count.textContent !== pageSummary) count.textContent = pageSummary;
    previous.disabled = paging.page <= 1; next.disabled = paging.page >= paging.last;
  }
  return {
    root, tools,
    restoreView(value) { if (!viewTouched) setView(value, true); },
    setPageSize: value => paging.setSize(value),
    update(values, reset, emptyText) {
      items = values;
      if (empty.textContent !== emptyText) empty.textContent = emptyText;
      if (reset) paging.setPage(1);
      else paint();
    },
  };
}
