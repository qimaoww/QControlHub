import assert from 'node:assert/strict';
import { dispatchTargets } from '../analytics/batch-progress.js';
import { readBatch, receiptAddress, refreshTaskGroups, submitWithReceipt, uncertainWrite } from '../analytics/batch-receipts.js';
import { postTCPTask, readTCPBaseline } from '../analytics/tcp.js';
import { requestID } from '../analytics/request-id.js';
import { setStorageAccount } from '../modules/account-storage.js';

export async function run() {
  const batchID = requestID();
  const targets = Array.from({length:100}, (_, index) => `node-${index}`);
  const calls = [], active = new Set();
  let peak = 0;
  const ctx = {
    current: () => true, can: () => true, state:{data:{}}, signal:new AbortController().signal,
    async api(path, options) {
      calls.push(path);
      assert.ok(options.signal instanceof AbortSignal);
      if (!options.method) return [];
      assert.equal(path, '/tasks');
      assert.equal(options.method, 'POST');
      const {body} = options;
      assert.equal(body.batch_id, batchID);
      assert.equal(body.action, 'configure-tcp');
      assert.deepEqual(body.expected_tcp_parameters, {'net.core.default_qdisc':'fq_codel'});
      assert.ok(!active.has(body.agent_id));
      active.add(body.agent_id);
      peak = Math.max(peak, active.size);
      await new Promise(resolve => setImmediate(resolve));
      active.delete(body.agent_id);
      return {id:`task-${body.agent_id}`, agent_id:body.agent_id};
    },
  };
  const send = id => postTCPTask(ctx,id,'configure-tcp',{'net.core.default_qdisc':'fq'}, {'net.core.default_qdisc':'fq_codel'}, batchID);
  await readTCPBaseline(ctx);
  const count = await dispatchTargets(targets,send,ctx.current,()=>{});
  assert.equal(count,100);
  assert.equal(peak,4);
  assert.deepEqual(calls,['/agents?view=tcp','/system-tcp/tasks',...Array(100).fill('/tasks')]);
  console.log(`TCP mocked transport: ${count} targets, ${calls.length} requests (2 GET, 100 POST), peak ${peak}`);
  const writes = calls.length;
  let stopped = false;
  const dispatch = dispatchTargets(targets,send,()=>!stopped,()=>{});
  stopped = true;
  assert.equal(await dispatch,4);
  assert.equal(active.size,0);
  assert.equal(calls.length-writes,4);
  const repeated = ['a','b','a','b'].map(id => ({id}));
  assert.equal(await dispatchTargets(repeated,target=>send(target.id),ctx.current,()=>{},target=>target.id),4);
  let attemptedWrites = 0;
  ctx.api = async () => {
    attemptedWrites++;
    throw Object.assign(new Error('timed out'),{status:408});
  };
  await assert.rejects(send('timed-out'), {uncertain:true});
  assert.equal(attemptedWrites,1);
  ctx.api = async () => ({id:'wrong-node',agent_id:'other'});
  assert.equal(await send('expected'),null);
  for (const status of [0,201,408,500,503]) assert.ok(uncertainWrite({status}));
  assert.ok(!uncertainWrite({status:409}));

  const pending = Array.from({length:205}, (_,i) => ({result:{task:{id:`t${i}`}}}));
  const reads = [], received = [];
  ctx.api = async path => {
    const ids = new URL(path,'https://test.invalid').searchParams.get('task_ids').split(',');
    reads.push(ids.length);
    if (reads.length===2) throw Object.assign(new Error('transient'),{status:503});
    return ids.filter(id=>id!=='t1').reverse().map(id=>({id}));
  };
  await assert.rejects(refreshTaskGroups(ctx,pending,ctx.current,(row,task)=>received.push([row.result.task.id,task?.id])),/transient/);
  assert.deepEqual(reads,[100,100,5]);
  assert.equal(received.length,105);
  assert.deepEqual(received[1],['t1',undefined]);
  assert.deepEqual(received.at(-1),['t204','t204']);
  let authorized = true;
  ctx.api = async () => { authorized=false; return [{id:'t0'}]; };
  await refreshTaskGroups(ctx,pending,()=>authorized,()=>assert.fail('late response'));
  let denied = 0;
  ctx.api = async () => { denied++; throw Object.assign(new Error('revoked'),{status:403}); };
  await assert.rejects(refreshTaskGroups(ctx,pending,ctx.current,()=>assert.fail('revoked')),/revoked/);
  assert.equal(denied,1);
  let limited = 0;
  ctx.api = async () => {
    limited++;
    throw Object.assign(new Error('rate-limited'),{status:429,retryAt:Date.now()+60000});
  };
  await assert.rejects(refreshTaskGroups(ctx,pending,ctx.current,()=>assert.fail('rate-limited')),/rate-limited/);
  assert.equal(limited,1);
  ctx.api = async () => [{batch_id:batchID,agent_id:'a'}, {batch_id:requestID(),agent_id:'a'}, {batch_id:batchID,agent_id:'b'}];
  assert.deepEqual(await readBatch(ctx,batchID,'a'),[{batch_id:batchID,agent_id:'a'}]);

  const descriptor = Object.getOwnPropertyDescriptor(globalThis,'localStorage');
  const stored = new Map();
  Object.defineProperty(globalThis,'localStorage',{configurable:true,value:{
    getItem:key=>stored.get(key), setItem:(key,value)=>stored.set(key,value), removeItem:key=>stored.delete(key),
  }});
  try {
    setStorageAccount({user_id:'alice'});
    const key = 'certificate.create';
    const lost = new Error('connection lost');
    let operation, attempted = 0;
    const value = await submitWithReceipt(ctx,key,async id=>{
      attempted++; assert.ok([...stored.values()].includes(id)); throw lost;
    },async id=>({id}));
    assert.match(value.id,/^[a-f0-9]{32}$/);
    assert.equal(attempted,1);
    await assert.rejects(submitWithReceipt(ctx,key,async id=>{operation=id; throw lost;},async()=>null),/connection lost/);
    ctx.state.data = {};
    setStorageAccount({user_id:'bob'});
    await submitWithReceipt(ctx,key,async id=>{ assert.notEqual(id,operation); return {id}; },async()=>assert.fail('cross-account lookup'));
    setStorageAccount({user_id:'alice'});
    let checked = false;
    await submitWithReceipt(ctx,key,async id=>{assert.ok(checked); assert.equal(id,operation); return {id}; },async id=>{
      checked = true; assert.equal(id,operation); return null;
    });
    assert.equal(stored.size,0);
    const decoded = await submitWithReceipt(ctx,key,async () => null,async id=>({id}));
    assert.match(decoded.id,/^[a-f0-9]{32}$/);
    assert.equal(stored.size,0);
    await assert.rejects(submitWithReceipt(ctx,key,async id=>{operation=id; throw lost;},async()=>null),/connection lost/);
    await assert.rejects(submitWithReceipt(ctx,key,()=>assert.fail('write after denied lookup'),async()=>{
      throw Object.assign(new Error('denied'),{status:403});
    }),/denied/);
    assert.deepEqual([...stored.values()],[operation]);
    await assert.rejects(submitWithReceipt(ctx,key,async id=>{
      assert.equal(id,operation);
      throw Object.assign(new Error('conflict'),{status:409});
    },async id=>({id})),/conflict/);
    assert.equal(stored.size,0);
    const address = receiptAddress(ctx,key);
    const newer = requestID();
    address.write(requestID());
    await assert.rejects(submitWithReceipt(ctx,key,()=>assert.fail('superseded write'),async()=>{
      address.write(newer);
    }),{name:'AbortError'});
    assert.equal(address.read(),newer);
    address.write('');
    await assert.rejects(submitWithReceipt(ctx,key,async id=>{
      operation=id; setStorageAccount({user_id:'bob'}); return {id};
    },()=>assert.fail('late lookup')), {name:'AbortError'});
    assert.deepEqual([...stored.values()],[operation]);
  } finally {
    setStorageAccount(null);
    if (descriptor) Object.defineProperty(globalThis,'localStorage',descriptor);
    else delete globalThis.localStorage;
  }
}
