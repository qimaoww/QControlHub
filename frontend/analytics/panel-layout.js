import { button, node } from './ui.js';

export function panelNavigation(label, choices, change) {
  const controls = choices.map(([id, text, glyph]) =>
    button(text, () => change(id), { glyph, 'data-panel-tab': id, 'aria-pressed': 'false' }));
  return {
    element: node('nav', { className: 'ns-nav a-panel-nav', 'aria-label': label }, controls),
    select(id) {
      for (const control of controls) control.setAttribute('aria-pressed', String(control.dataset.panelTab === id));
    },
  };
}

export function panelSections(ctx, scope, label, sections, onSelect = () => {}) {
  let current = sections[0][0], touched = false;
  const nav = panelNavigation(label, sections.map(([id, title]) => [id, title]), id => {
    touched = true;
    select(id);
    ctx.preferences?.patch(scope, { tab: id });
  });
  nav.element.className = 'a-view-control a-panel-segments';
  function select(id) {
    current = id;
    nav.select(id);
    for (const [key, , view] of sections) view.hidden = key !== id;
    onSelect(id);
  }
  select(current);
  void ctx.preferences?.ready().then(() => {
    const id = ctx.preferences.get(scope).tab;
    if (ctx.current() && !touched && id !== current && sections.some(([key]) => key === id)) select(id);
  });
  return nav.element;
}
