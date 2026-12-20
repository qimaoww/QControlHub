import { requestID } from './request-id.js';
import { accountStorage, storageAccount } from '../modules/account-storage.js';

export const uncertainWrite = error => error.outcomeUnknown || !error.status || error.status < 400 || error.status === 408 || error.status >= 500;

// Time out the wait, not the server-side operation. A timed-out write must
// still be reconciled with a fresh signal and its original identity.
export function receiptSignal(ctx, writing = false) {
  return AbortSignal.any([ctx.signal, AbortSignal.timeout(writing ? 45000 : 15000)]);
}

// Store addresses, not payloads, certificate material or task output. The
// server independently scopes every lookup to the authenticated submitter.
export function receiptAddress(ctx, key) {
  const account = storageAccount();
  const owner = ctx.state.data;
  const current = () => ctx.current() && owner === ctx.state.data && account.id === storageAccount().id;
  const addresses = owner.submissionAddresses ||= new Map();
  const name = `qch.receipt.${key}`;
  return {
    current,
    read() {
      if (!current()) return;
      let id = addresses.get(name);
      if (account.stable && !addresses.has(name)) {
        try { id = accountStorage.getItem(name); } catch { /* Storage unavailable. */ }
      }
      if (/^[0-9a-f]{32}$/.test(id)) return id;
    },
    write(id) {
      if (!current()) return;
      try {
        if (account.stable && globalThis.localStorage) {
          if (id) accountStorage.setItem(name, id);
          else accountStorage.removeItem(name);
          addresses.delete(name);
          return;
        }
      } catch { /* Keep the latest address (including a removal) in this session. */ }
      addresses.set(name, id);
    },
  };
}

// A subsequent explicit submission first checks the saved operation. Reuse
// its identity so only the server can decide whether the inputs are identical.
export async function submitWithReceipt(ctx, key, send, lookup) {
  const address = receiptAddress(ctx, key);
  const previous = address.read();
  const id = previous || requestID();
  const clear = () => { if (address.read() === id) address.write(''); };
  const superseded = () => Object.assign(new DOMException('Aborted', 'AbortError'), {intentionalCancellation:true});
  if (previous) {
    try { await lookup(id); }
    catch (error) { if (error.status !== 404) throw error; }
  }
  // A second tab can finish or replace this operation during the lookup.
  if (!address.current() || address.read() !== previous) throw superseded();
  if (!previous) address.write(id);
  try {
    const value = await send(id, receiptSignal(ctx, true));
    if (!address.current()) throw superseded();
    if (!value?.id) throw new Error('服务器响应不完整或格式无效，请刷新确认操作结果；若持续失败，请联系管理员检查后端和反向代理。');
    clear();
    return value;
  } catch (error) {
    if (error.intentionalCancellation) throw error;
    if (!uncertainWrite(error)) {
      if (!previous || [400,404,409].includes(error.status)) clear();
      throw error;
    }
    if (address.current()) {
      // An old ID may refer to a different form. Only a successful replay
      // (which checks the hash) can confirm that case, not a GET alone.
      const value = await lookup(id).catch(() => null);
      if (value?.id && !previous && address.current()) {
        clear();
        return value;
      }
    }
    throw error;
  }
}

export async function readBatch(ctx, id, agentID) {
  const query = agentID ? `?agent_id=${encodeURIComponent(agentID)}` : '';
  const items = await ctx.api(`/task-batches/${id}${query}`, {signal:receiptSignal(ctx)});
  if (!Array.isArray(items)) return [];
  const expected = id === 'latest-node' ? items[0]?.batch_id : id;
  if (!expected) return [];
  return items.filter(item => item?.batch_id === expected && (!agentID || item.agent_id === agentID));
}

// One failed chunk must not starve the other pages. Authorization failures
// invalidate the entire read, including previously terminal results.
export async function refreshTaskGroups(ctx, pending, valid, receive) {
  let failure;
  for (let start = 0; start < pending.length && valid(); start += 100) {
    const group = pending.slice(start, start + 100);
    const ids = group.map(row => row.result.task.id).join(',');
    try {
      const tasks = await ctx.api(`/tasks?view=status&task_ids=${encodeURIComponent(ids)}`, {signal:receiptSignal(ctx)});
      if (!valid()) return;
      const received = new Map(tasks.map(task => [task.id, task]));
      for (const row of group) receive(row, received.get(row.result.task.id));
    } catch (error) {
      if (!valid()) return;
      if ([401, 403].includes(error.status) || error.intentionalCancellation || error.retryAt > Date.now()) throw error;
      failure = error;
    }
  }
  if (failure) throw failure;
}
