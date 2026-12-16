import { button } from './ui.js';

// Only stop dispatching work. Aborting the in-flight POST would lose its
// receipt without guaranteeing that the server did not enqueue it.
export function batchProgress(form, title) {
  let stopping = false;
  const stop = button('停止下发', () => {
    stopping = true;
    stop.disabled = true;
  }, {hidden:true, 'data-batch-stop':''});
  const submit = form.querySelector('[type=submit]');
  submit.before(stop);
  return async (box, targets, send, active) => {
    stopping = false;
    stop.disabled = false;
    stop.hidden = targets.length < 2;
    submit.hidden = !stop.hidden;
    const cancel = form.querySelector('.a-form-cancel');
    if (cancel) cancel.hidden = !stop.hidden;
    let completed = 0;
    try {
      for (const target of targets) {
        if (!active() || stopping) break;
        box.setHeading(`${title} · 已处理 ${completed} / ${targets.length}`);
        stop.disabled = completed + 1 === targets.length;
        await send(target);
        completed++;
      }
      return completed;
    } finally {
      stop.hidden = true;
      submit.hidden = false;
      if (cancel) cancel.hidden = false;
      if (active()) box.setHeading(title);
    }
  };
}
