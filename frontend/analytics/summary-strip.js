import { button, muted, node } from './ui.js';

// Keep controls mounted so changing filters or refreshing counts preserves focus.
export function summaryStrip(choices, change) {
  const controls = choices.map(([id, label, tone]) => {
    const value = node('strong', {}, '—');
    const control = change
      ? button('', () => change(id), { className: 'nm-stat', 'aria-pressed': String(id === choices[0][0]) })
      : node('div', { className: 'nm-stat' });
    if (tone) control.dataset.tone = tone;
    control.append(muted(label), " ", value);
    return { id, control, value };
  });
  return {
    element: node('div', { className: 'a-panel-stats a-summary-strip', role: change ? 'group' : undefined }, controls.map(item => item.control)),
    update(values, active) {
      for (const { id, control, value } of controls) {
        const text = String(values[id] ?? '—');
        if (value.textContent !== text) value.textContent = text;
        const pressed = String(id === active);
        if (change && control.getAttribute('aria-pressed') !== pressed) control.setAttribute('aria-pressed', pressed);
      }
    },
  };
}
