import { requestCoreLogJSON } from "./core-log-read.js";
import { readCancellation } from "./errors.js";

// Owned by one authenticated session. Completed values stay with the existing
// domain caches: sharing an in-flight read never extends a snapshot's lifetime.
export function createReadCoordinator(transport, { capacity = 128, timeout = 15000 } = {}) {
  const pending = new Map(), active = new Set();
  const canceled = () => readCancellation();
  const remove = entry => {
    if (pending.get(entry.key) === entry) pending.delete(entry.key);
    active.delete(entry);
  };
  function invalidate(matches = () => true) {
    for (const entry of [...active]) if (matches(entry.key)) {
      remove(entry);
      entry.controller.abort();
    }
  }
  function read(path, options = {}) {
    const method = String(options.method || 'GET').toUpperCase();
    // Never share writes, conditional entities, response callbacks or domain
    // readers with independent preview, pagination and incremental contracts.
    const share = method === 'GET' && !options.conditional && !options.onResponse && !options.headers
      && options.body === undefined && !/^\/core-logs(?:[/?]|$)/.test(path)
      && Object.keys(options).every(key => ['signal', 'method', 'fresh'].includes(key));
    if (method !== 'GET') return transport(path, options);
    const signal = options.signal;
    if (signal?.aborted) return Promise.reject(readCancellation(signal));
    let entry = share && !options.fresh ? pending.get(path) : null;
    if (!entry) {
      if (active.size >= capacity) return Promise.reject(new Error("读取请求过多，请稍后重试。"));
      const controller = new AbortController();
      entry = { key: path, controller, readers: new Set() };
      active.add(entry);
      if (share) pending.set(path, entry);
      const owned = entry;
      const { fresh, ...request } = options;
      void requestCoreLogJSON(transport, path, { ...request, signal: controller.signal, timeout })
        .then(value => {
          remove(owned);
          if (controller.signal.aborted) throw canceled();
          // Make isolated values only on a real overlap, before resolving any
          // reader. A page's mutable node models must never affect another.
          const readers = [...owned.readers];
          const values = readers.length > 1 ? readers.map(() => structuredClone(value)) : [value];
          readers.forEach((reader, index) => reader.resolve(values[index]));
        })
        .catch(error => { remove(owned); owned.readers.forEach(reader => reader.reject(error)); })
        .finally(() => {
          remove(owned);
          owned.readers.forEach(reader => reader.dispose());
          owned.readers.clear();
        });
    }
    if (entry.readers.size >= capacity) return Promise.reject(new Error("读取请求过多，请稍后重试。"));
    return new Promise((resolve, reject) => {
      const reader = { resolve, reject, dispose: () => signal?.removeEventListener('abort', abort) };
      const abort = () => {
        reader.dispose(); entry.readers.delete(reader);
        reject(readCancellation(signal));
        if (!entry.readers.size) { remove(entry); entry.controller.abort(); }
      };
      entry.readers.add(reader);
      signal?.addEventListener('abort', abort, { once: true });
    });
  }
  return { read, invalidate, clear: () => invalidate(), size: () => active.size };
}

// Preference migration must not cancel unrelated first-page reads. Task
// creation likewise cannot invalidate the status of a different running task.
export function readsAffectedByWrite(path) {
  const resource = path.split('?')[0];
  if (resource.startsWith('/preferences/')) return key => key.split('?')[0] === resource;
  const grants = resource.match(/^(\/agents\/[^/]+\/diagnostic-grants)(?:\/|$)/);
  if (grants) return key => key.split('?')[0] === grants[1] || key.startsWith(grants[1] + '/')
    || /^\/network-diagnostics(?:[/?]|$)/.test(key) || /^\/dashboard\/probes(?:[/?]|$)/.test(key);
  // Diagnostic retries and cancellations also enter through the task API.
  const diagnostic = resource.match(/^\/(?:network-diagnostics|tasks)\/(ndg_[^/]+)/)?.[1];
  if (diagnostic || /^\/network-diagnostics(?:\/|$)/.test(resource)) {
    return key => /^\/network-diagnostics(?:[/?]|$)/.test(key) || /^\/tasks(?:\?|$)/.test(key)
      || Boolean(diagnostic && key.split('?')[0] === `/tasks/${diagnostic}`);
  }
  if (resource.startsWith('/tasks')) {
    const task = resource.match(/^\/tasks\/([^/]+)/)?.[1];
    return key => /^\/(agents|configs|deployments|client-access|traffic-policies|traffic-endpoints|overview|task-batches|port-forward-chains)(?:[/?]|$)/.test(key)
      || /^\/tasks(?:\?|$)/.test(key) || Boolean(task && key.split('?')[0] === `/tasks/${task}`);
  }
  if (resource.startsWith('/settings')) return key => /^\/(settings|overview|agents|measurement-records)(?:[/?]|$)/.test(key);
  return () => true;
}

// API responses are JSON trees. Compare all fields (including removals) without
// materializing large serialized copies. Array order is significant.
export function sameReadValue(left, right) {
  if (left === right) return true;
  if (!left || !right || typeof left !== 'object' || typeof right !== 'object') return false;
  if (Array.isArray(left)) {
    if (!Array.isArray(right) || left.length !== right.length) return false;
    for (let i = 0; i < left.length; i++) if (!sameReadValue(left[i], right[i])) return false;
    return true;
  }
  if (Array.isArray(right)) return false;
  for (const key in left) {
    if (!Object.hasOwn(right, key) || !sameReadValue(left[key], right[key])) return false;
  }
  for (const key in right) if (!Object.hasOwn(left, key)) return false;
  return true;
}

// Coalesce rapid history selections before dispatch. Aborting an HTTP request
// already on the wire cannot recover the database work it consumed.
export function settleHistorySelection(signal) {
  if (signal.aborted) return Promise.resolve(false);
  // Own the cancellation handler without replacing a caller's onabort.
  const pending = AbortSignal.any([signal]);
  return new Promise(resolve => {
    const timer = setTimeout(() => {
      pending.onabort = null;
      resolve(true);
    }, 150);
    pending.onabort = () => {
      clearTimeout(timer);
      resolve(false);
    };
  });
}
