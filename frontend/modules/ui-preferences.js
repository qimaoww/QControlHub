import { sameReadValue } from './read-coordinator.js';

// One account-bound queue, shared by all routes. Only changed fields are sent;
// a revision conflict rebases that patch onto the latest server document.
export function createUIPreferences({ request, isCurrent = () => true, report = () => {}, delay = 350 }) {
  let values = {}, revision = 0, loaded = false, disposed = false, pending, saving, timer, failureShown = false;
  const dirty = new Map(), listeners = new Set(), lifetime = new AbortController();
  const active = () => !disposed && isCurrent();
  const keyOf = (page, key) => `${page}/${key}`;
  const snapshot = page => {
    const result = { ...values[page] };
    for (const item of dirty.values()) if (item.page === page) result[item.key] = item.value;
    return result;
  };
  const failed = (error, reading = false) => {
    if (active() && error.name !== 'AbortError' && !failureShown) {
      failureShown = true;
      report(reading ? '界面偏好读取失败，当前选择仍可使用；刷新后重试。' : '界面偏好未确认保存，当前选择已保留；点击页面刷新重试。');
    }
  };
  async function call(options = {}) {
    const timeout = new AbortController();
    const stop = setTimeout(() => timeout.abort(), 8000);
    try { return await request('/preferences/ui', { ...options, signal: AbortSignal.any([lifetime.signal, timeout.signal]) }); }
    catch (error) {
      if (timeout.signal.aborted && !lifetime.signal.aborted) throw Object.assign(new Error('偏好请求超时'), { status: 408 });
      throw error;
    } finally { clearTimeout(stop); }
  }
  async function load(force = false) {
    if (!active()) return;
    if (pending) return pending;
    if (loaded && !force) return;
    pending = (async () => {
      const response = await call();
      if (!active()) return;
      if (response.revision >= revision) { values = response.values; revision = response.revision; }
      loaded = true; failureShown = false;
      listeners.forEach(listener => listener());
    })().finally(() => { pending = null; });
    return pending;
  }
  function patch(page, fields) {
    if (!active()) return;
    for (const [key, value] of Object.entries(fields)) {
      if (value === undefined) continue;
      const id = keyOf(page, key), existing = dirty.get(id);
      if (existing && sameReadValue(existing.value, value)) continue;
      dirty.set(id, { page, key, value });
    }
    clearTimeout(timer);
    if (dirty.size) timer = setTimeout(() => void flush(), delay);
  }
  function acknowledge(item) {
    const id = keyOf(item.page, item.key);
    if (dirty.get(id) === item) dirty.delete(id);
  }
  async function flush() {
    clearTimeout(timer);
    if (!active() || !dirty.size) return;
    if (saving) return saving;
    saving = (async () => {
      try {
        // When already loaded, start the keepalive write synchronously. A
        // pagehide handler must not yield until the request has been sent.
        if (!loaded) await load();
        // Only failed attempts consume the retry budget. A newer edit that
        // arrives during a successful save starts a fresh batch.
        let retries = 0;
        while (active() && dirty.size) {
          const baseRevision = revision;
          const batch = [...dirty.values()], patch = {};
          for (const item of batch) (patch[item.page] ||= {})[item.key] = item.value;
          try {
            const response = await call({ method: 'PATCH', body: { values: patch, revision: baseRevision }, keepalive: true });
            if (!active()) return;
            if (response.revision >= revision) { values = response.values; revision = response.revision; }
            failureShown = false;
            retries = 0;
            batch.forEach(acknowledge);
          } catch (error) {
            if (!active()) return;
            const conflict = error.status === 409;
            const uncertain = !error.status || error.status === 408 || error.status >= 500;
            if (!conflict && !uncertain) throw error;

            // Read back before replaying an interrupted request. Only retry
            // an uncertain write once, against the same unchanged revision.
            // A route refresh already in flight may predate the PATCH.
            if (pending) await pending;
            if (!active()) return;
            await load(true);
            if (!active()) return;
            let confirmed = true;
            for (const item of batch) {
              if (sameReadValue(values[item.page]?.[item.key], item.value)) acknowledge(item);
              else confirmed = false;
            }
            if (confirmed) {
              retries = 0;
              continue;
            }
            retries++;
            if (retries >= 4) throw error;
            if (uncertain && (retries > 1 || revision !== baseRevision)) throw error;
          }
        }
      } catch (error) { failed(error); }
    })().finally(() => { saving = null; });
    return saving;
  }
  return {
    get: snapshot, patch, flush,
    ready: async () => {
      try { await load(); return loaded; }
      catch (error) { failed(error, true); return false; }
    },
    refresh: () => load(true).catch(error => failed(error, true)),
    subscribe(callback) { listeners.add(callback); return () => listeners.delete(callback); },
    dispose() { disposed = true; clearTimeout(timer); lifetime.abort(); dirty.clear(); listeners.clear(); values = {}; },
  };
}
