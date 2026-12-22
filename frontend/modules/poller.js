export function createPoller({
  run,
  isActive,
  delay,
  coalesce = true,
  // Only view-owned reads opt in. Receipts and continuous subscriptions can
  // have their own deadlines and must not be suspended by the generic timer.
  visibleSignal,
  setTimer = (callback, timeout) => setTimeout(callback, timeout),
  clearTimer = (timer) => clearTimeout(timer),
}) {
  let timer = null, work = null, queued = false, generation = 0, enabled = false;
  let retryAt = 0, retryError;
  const active = () => !visibleSignal?.aborted && !(visibleSignal && document.hidden) && isActive();
  const cancelTimer = () => { clearTimer(timer); timer = null; };
  const waiting = () => retryAt > Date.now();
  const background = () => trigger().catch(() => {});
  const schedule = () => {
    cancelTimer();
    if (!enabled || work || !active()) return;
    // Long Retry-After values exceed the browser's signed timer range. Check
    // the absolute deadline again on wake, on visibility and on manual ticks.
    const interval = Math.max(100, Number(delay()) || 1000, retryAt - Date.now());
    timer = setTimer(background, Math.min(interval, 2147483647));
  };
  function defer(error) {
    if (!(error?.retryAt > Date.now()) || error.retryAt <= retryAt) return;
    retryAt = error.retryAt;
    retryError = error;
    queued = false;
    schedule();
  }
  function trigger() {
    cancelTimer();
    enabled = true;
    if (!active()) return Promise.resolve();
    if (waiting()) { schedule(); return Promise.resolve(); }
    if (work) {
      if (coalesce) queued = true;
      return coalesce ? work : Promise.resolve();
    }
    const epoch = generation;
    // Publish ownership before invoking a possibly synchronous failing run.
    work = (async () => {
      await Promise.resolve();
      try {
        if (!enabled || !active() || epoch !== generation || waiting()) return;
        queued = false;
        await run();
        // At most one immediate follow-up, even under continuous triggers.
        // Further activity waits for the normal delay instead of a hot loop.
        if (queued && active() && epoch === generation && !waiting()) { queued = false; await run(); }
      } catch (error) {
        defer(error);
        throw error;
      } finally {
        work = null; queued = false;
        schedule();
      }
    })();
    return work;
  }
  function stop() { enabled = false; generation++; cancelTimer(); queued = false; }
  if (visibleSignal) {
    document.addEventListener('visibilitychange', () => {
      if (document.hidden) { cancelTimer(); queued = false; }
      else if (enabled && !work) void background();
    }, { signal: visibleSignal });
    visibleSignal.addEventListener('abort', stop, { once: true });
  }
  return {
    start() { enabled = true; schedule(); },
    trigger, stop, defer, waiting,
    // Foreground reads use the same server deadline without turning a
    // previously failed read into a successful empty result.
    checkDeadline() { if (waiting()) throw retryError; },
    timerCount: () => (timer == null ? 0 : 1),
  };
}

// A list can still refresh while its optional directory or ordering endpoint
// is unavailable. Keep only failures for this view, never successful data.
export function createMetadataReader(api) {
  const blocked = new Map();
  const denied = error => error.status === 401 || error.status === 403;
  async function read(path, options) {
    const previous = blocked.get(path);
    if (previous && (denied(previous) || previous.retryAt > Date.now())) throw previous;
    blocked.delete(path);
    try {
      return await api(path, options);
    } catch (error) {
      if (denied(error) || error.retryAt > Date.now()) blocked.set(path, error);
      throw error;
    }
  }
  function retryDenied() {
    for (const [path, error] of blocked) {
      if (denied(error) && !(error.retryAt > Date.now())) blocked.delete(path);
    }
  }
  return { read, retryDenied };
}
