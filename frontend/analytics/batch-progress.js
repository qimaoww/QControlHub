import { button } from './ui.js';

// Keep a contiguous dispatched prefix so a stop can distinguish unsent rows.
// Never abort an in-flight POST: that would lose its receipt, not cancel it.
export async function dispatchTargets(targets, send, active, progress, key = id => id) {
  const running = new Map();
  let completed = 0, issued = 0, failure;
  async function run(target, id) {
    try {
      await send(target);
    } catch (error) {
      // send normally records item errors. Drain the other workers even on
      // unexpected cancellation/teardown before releasing the form.
      failure = error;
    } finally {
      running.delete(id);
      completed++;
    }
  }
  for (const target of targets) {
    const id = key(target);
    if (running.size === 4) await Promise.race(running.values());
    if (running.has(id)) await running.get(id);
    if (failure || !active()) break;
    progress(completed, ++issued);
    running.set(id, run(target, id));
  }
  await Promise.all(running.values());
  if (failure) throw failure;
  return completed;
}

export function batchProgress(form, title) {
  let stopping = false;
  const stop = button('停止下发', () => {
    stopping = true;
    stop.disabled = true;
  }, {hidden:true, 'data-batch-stop':''});
  const submit = form.querySelector('[type=submit]');
  submit.before(stop);
  return async (box, targets, send, active, key) => {
    stopping = false;
    stop.disabled = false;
    stop.hidden = targets.length < 2;
    submit.hidden = !stop.hidden;
    const cancel = form.querySelector('.a-form-cancel');
    if (cancel) cancel.hidden = !stop.hidden;
    try {
      return await dispatchTargets(targets, send, () => active() && !stopping, (completed, issued) => {
        box.setHeading(`${title} · 已处理 ${completed} / ${targets.length}`);
        stop.disabled = issued === targets.length;
      }, key);
    } finally {
      stop.hidden = true;
      submit.hidden = false;
      if (cancel) cancel.hidden = false;
      if (active()) box.setHeading(title);
    }
  };
}
