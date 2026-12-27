const fail = (message) => {
  throw new Error(message);
};
export const assert = {
  ok(value, message = "expected a truthy value") {
    if (!value) fail(message);
  },
  equal(actual, expected, message = "values are not equal") {
    if (!Object.is(actual, expected))
      fail(`${message}: actual=${String(actual)} expected=${String(expected)}`);
  },
  notEqual(actual, expected, message = "values unexpectedly match") {
    if (Object.is(actual, expected))
      fail(`${message}: actual=${String(actual)}`);
  },
  match(actual, pattern, message = "value does not match") {
    if (!pattern.test(String(actual))) fail(`${message}: ${String(actual)}`);
  },
  fail,
};

export const delay = (milliseconds = 0) =>
  new Promise((resolve) => setTimeout(resolve, milliseconds));
export async function waitFor(predicate, message) {
  for (let attempt = 0; attempt < 400; attempt += 1) {
    const value = predicate();
    if (value) return value;
    await delay(10);
  }
  assert.fail(message);
}

export async function resizeViewport(width, height) {
  window.__resizeSmokeViewport(JSON.stringify({width, height, deviceScaleFactor:devicePixelRatio}));
  await waitFor(() => innerWidth === width && innerHeight === height, `viewport did not resize to ${width}×${height}`);
  await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
}

export async function assertDialogFooter(dialog, labels) {
  const footer = await waitFor(() => dialog.querySelector('.a-dialog-footer'), 'missing dialog footer');
  await Promise.all(dialog.getAnimations().map(animation => animation.finished.catch(() => {})));
  const frame = dialog.getBoundingClientRect(), box = footer.getBoundingClientRect();
  const controls = [...footer.querySelectorAll(':scope > .a-button')];
  assert.equal(controls.map(control => control.textContent).join('|'), labels.join('|'), 'dialog action order');
  assert.equal(getComputedStyle(footer).borderTopWidth, '1px', 'missing footer separator');
  assert.ok(Math.abs(box.left - frame.left - dialog.clientLeft) < 1 && Math.abs(box.right - frame.right + dialog.clientLeft) < 1,
    'footer separator does not span dialog');
  const end = controls.at(-1).getBoundingClientRect();
  assert.ok(Math.abs(box.right - parseFloat(getComputedStyle(footer).paddingRight) - end.right) < 1, 'last action is not right-aligned');
  assert.ok(box.bottom <= innerHeight + 1 && footer.scrollWidth <= footer.clientWidth + 1, 'dialog footer clipped');
  for (const control of controls) {
    if (control.textContent === '关闭') assert.ok(!control.classList.contains('primary'), 'close is a primary action');
    const rect = control.getBoundingClientRect();
    assert.ok(control.contains(document.elementFromPoint(rect.left + rect.width / 2, rect.top + rect.height / 2)), 'dialog action covered');
  }
  return footer;
}

export function assertNeutralError(element) {
  const style = getComputedStyle(element);
  assert.equal(style.borderTopColor, 'rgb(228, 228, 231)', 'error border must use the neutral theme border');
  assert.equal(style.backgroundColor, 'rgb(255, 255, 255)', 'error surface must use paper');
  assert.equal(style.color, 'rgb(220, 38, 38)', 'error text must retain danger semantics');
}

export function centerHit(control) {
  const {left, top, width, height} = control.getBoundingClientRect();
  assert.equal(document.elementFromPoint(left + width / 2, top + height / 2)?.closest('button'), control,
    `${control.getAttribute('aria-label') || control.textContent} hit target at ${innerWidth}×${innerHeight}`);
}

export function assertNoPersistentEnrollment() {
  assert.equal(document.querySelector(".enrollment-sheet"), null);
  assert.equal(document.querySelector("#enrollment"), null);
}

export function responsiveDialogRuleExists() {
  const visit = (rules) => {
    for (const rule of rules) {
      if (rule instanceof CSSMediaRule) {
        if (
          rule.conditionText.includes("max-width: 620px") &&
          rule.conditionText.includes("pointer: coarse") &&
          [...rule.cssRules].some(
            (child) =>
              child.selectorText === ".modal-backdrop" &&
              child.style.alignItems === "end" &&
              child.style.padding === "0px",
          )
        )
          return true;
        if (visit(rule.cssRules)) return true;
      }
    }
    return false;
  };
  return [...document.styleSheets].some((sheet) => visit(sheet.cssRules));
}

// Locate actions through the same row and popover that a keyboard or pointer user opens.
export function rowAction(row, name) {
  const anchor = row?.querySelector('[aria-haspopup="menu"]');
  if (!anchor) return;
  document.querySelector('.a-action-menu:popover-open')?.hidePopover();
  anchor.click();
  const menu = document.querySelector('.a-action-menu:popover-open');
  return [...(menu?.querySelectorAll('[role=menuitem]') || [])].find(item => item.textContent === name);
}

export function toast(message, tone = 'error') {
  return [...document.querySelectorAll(`.a-toast-region > .a-toast.${tone}`)].find(card =>
    card.checkVisibility() && card.dataset.message.includes(message) && getComputedStyle(card.parentElement).position === 'fixed');
}

// Standalone page fixtures use the same top layer and timers as the shell.
export async function testNotifications(signal) {
  const {createNotifications} = await import('../analytics/notifications.js');
  const notifications = createNotifications({
    current: () => !signal.aborted,
    own: cleanup => signal.addEventListener('abort', cleanup, {once:true}),
    timer: (fn, delay) => setTimeout(fn, delay),
    clearTimer: timer => clearTimeout(timer),
  });
  return (message, tone) => {
    const card = notifications.show(message, tone);
    return () => notifications.dismiss(card);
  };
}
