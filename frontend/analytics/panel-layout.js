import { button, node } from './ui.js';

export function panelNavigation(label, choices, change) {
  const controls = choices.map(([id, text]) =>
    button(text, () => change(id), { 'data-panel-tab': id, 'aria-pressed': 'false' }));
  return {
    element: node('nav', { className: 'ns-nav a-panel-nav', 'aria-label': label }, controls),
    select(id) {
      for (const control of controls) control.setAttribute('aria-pressed', String(control.dataset.panelTab === id));
    },
  };
}
