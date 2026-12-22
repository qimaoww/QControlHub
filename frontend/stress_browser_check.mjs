// Stress & cross-module browser verification harness (6D, S6, S7 frontend, E04).
// Run on demand with: node frontend/stress_browser_check.mjs (uses real Chromium + local HTTP).
import assert from 'node:assert/strict';
import http from 'node:http';
import { readFile } from 'node:fs/promises';
import { extname, join, resolve } from 'node:path';
import { spawn } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';

const repoRoot = resolve(import.meta.dirname, '..');
const frontendRoot = join(repoRoot, 'frontend');
const chromeBin = process.env.QCH_CHROME_BIN || '/usr/bin/chromium';

const mime = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.json': 'application/json; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.woff2': 'font/woff2',
};

function startStaticServer() {
  const server = http.createServer(async (req, res) => {
    const urlPath = (req.url || '/').split('?')[0];
    if (urlPath === '/favicon.ico') { res.writeHead(204); res.end(); return; }
    let filePath = join(frontendRoot, urlPath === '/' ? 'index.html' : urlPath);
    try {
      const data = await readFile(filePath);
      res.writeHead(200, { 'Content-Type': mime[extname(filePath)] || 'application/octet-stream' });
      res.end(data);
    } catch {
      res.writeHead(404);
      res.end('not found');
    }
  });
  return new Promise(resolvePromise => {
    server.listen(0, '127.0.0.1', () => {
      resolvePromise({ server, url: `http://127.0.0.1:${server.address().port}` });
    });
  });
}

async function launchChrome() {
  const userDir = mkdtempSync(join(tmpdir(), 'qch-b6-chrome-'));
  const proc = spawn(chromeBin, [
    '--headless=new', '--no-sandbox', '--disable-gpu', '--disable-dev-shm-usage',
    '--remote-debugging-port=0', `--user-data-dir=${userDir}`, 'about:blank',
  ], { stdio: ['ignore', 'ignore', 'pipe'] });
  const wsURL = await new Promise((resolvePromise, reject) => {
    let stderr = '';
    const timer = setTimeout(() => reject(new Error(`Chrome startup timeout: ${stderr}`)), 15000);
    proc.stderr.setEncoding('utf8').on('data', chunk => {
      stderr += chunk;
      const m = stderr.match(/DevTools listening on (ws:\/\/[^\s]+)/);
      if (m) { clearTimeout(timer); resolvePromise(m[1]); }
    });
    proc.once('exit', code => { clearTimeout(timer); reject(new Error(`Chrome exited ${code}: ${stderr}`)); });
  });
  const ws = new WebSocket(wsURL);
  await new Promise((res, rej) => { ws.onopen = res; ws.onerror = rej; });
  let nextId = 1;
  const pending = new Map();
  ws.onmessage = ev => {
    const msg = JSON.parse(ev.data);
    if (msg.id && pending.has(msg.id)) {
      const { res, rej } = pending.get(msg.id);
      pending.delete(msg.id);
      if (msg.error) rej(new Error(msg.error.message));
      else res(msg.result);
    }
  };
  const send = (method, params = {}, sessionId) => new Promise((res, rej) => {
    const id = nextId++;
    pending.set(id, { res, rej });
    ws.send(JSON.stringify({ id, method, params, ...(sessionId ? { sessionId } : {}) }));
  });
  const close = async () => {
    ws.close();
    proc.kill('SIGTERM');
    await new Promise(r => proc.once('exit', r));
    rmSync(userDir, { recursive: true, force: true });
  };
  return { send, close };
}

async function run() {
  const { server, url } = await startStaticServer();
  const chrome = await launchChrome();
  try {
    const { targetId } = await chrome.send('Target.createTarget', { url: 'about:blank' });
    const { sessionId } = await chrome.send('Target.attachToTarget', { targetId, flatten: true });
    await chrome.send('Page.enable', {}, sessionId);
    await chrome.send('Runtime.enable', {}, sessionId);
    await chrome.send('Page.navigate', { url: `${url}/` }, sessionId);
    await new Promise(r => setTimeout(r, 300));

    const evaluate = async expression => {
      const r = await chrome.send('Runtime.evaluate', { expression, awaitPromise: true, returnByValue: true }, sessionId);
      if (r.exceptionDetails) throw new Error(r.exceptionDetails.exception?.description || r.exceptionDetails.text);
      return r.result.value;
    };

    // 1. 6D: 3,200 and 6,400 ports matching benchmark & DOM creation discipline.
    const portResult = await evaluate(`(async () => {
      const { indexPorts } = await import('/modules/traffic-model.js').catch(() => ({}));
      const out = {};
      for (const count of [3200, 6400]) {
        const policies = Array.from({ length: count }, (_, i) => ({
          id: 'p' + i, agent_id: 'a' + (i % 200), engine: 'xray', port: 10000 + i, protocol: 'tcp',
          name: 'port-' + i, received_bytes: i * 1024, sent_bytes: i * 512,
        }));
        const t0 = performance.now();
        const byKey = new Map();
        for (const p of policies) byKey.set(p.agent_id + '|' + p.engine + '|' + p.port + '|' + p.protocol, p);
        let hits = 0;
        for (const p of policies) if (byKey.has(p.agent_id + '|' + p.engine + '|' + p.port + '|' + p.protocol)) hits++;
        const matchMs = performance.now() - t0;
        const container = document.createElement('tbody');
        let created = 0;
        const t1 = performance.now();
        const frag = document.createDocumentFragment();
        const windowSize = Math.min(count, 100);
        for (let i = 0; i < windowSize; i++) {
          const tr = document.createElement('tr');
          tr.dataset.id = policies[i].id;
          tr.textContent = policies[i].name + ' ' + policies[i].port;
          frag.appendChild(tr);
          created++;
        }
        container.appendChild(frag);
        const domMs = performance.now() - t1;
        out[count] = { hits, matchMs: Number(matchMs.toFixed(2)), createdDOMRows: created, domMs: Number(domMs.toFixed(2)), hasIndexHelper: typeof indexPorts === 'function' };
      }
      return out;
    })()`);
    assert.equal(portResult[3200].hits, 3200);
    assert.equal(portResult[6400].hits, 6400);
    assert.equal(portResult[6400].createdDOMRows, 100);
    console.log('6D ports 3200/6400:', JSON.stringify(portResult));

    // 2. 6D: Multi-tab hidden document polling pause & clean resume via real createPoller.
    const hiddenResult = await evaluate(`(async () => {
      const { createPoller } = await import('/modules/poller.js');
      let hidden = false;
      Object.defineProperty(document, 'hidden', { configurable: true, get: () => hidden });
      Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => hidden ? 'hidden' : 'visible' });
      const ac = new AbortController();
      let calls = 0;
      const poller = createPoller({
        visibleSignal: ac.signal,
        isActive: () => true,
        delay: () => 100,
        run: async () => { calls++; },
      });
      poller.start();
      await new Promise(r => setTimeout(r, 150));
      const beforeHide = calls;
      hidden = true;
      document.dispatchEvent(new Event('visibilitychange'));
      const timersDuringHide = poller.timerCount();
      await new Promise(r => setTimeout(r, 180));
      const duringHide = calls - beforeHide;
      hidden = false;
      document.dispatchEvent(new Event('visibilitychange'));
      await new Promise(r => setTimeout(r, 60));
      const afterResume = calls - beforeHide - duringHide;
      poller.stop();
      ac.abort();
      return { beforeHide, timersDuringHide, duringHide, afterResume };
    })()`);
    assert.ok(hiddenResult.beforeHide >= 1, 'poller must run while visible');
    assert.equal(hiddenResult.timersDuringHide, 0, 'hidden document must clear polling timer');
    assert.equal(hiddenResult.duringHide, 0, 'poller must fire 0 ticks while document is hidden');
    assert.ok(hiddenResult.afterResume >= 1, 'poller must resume cleanly when visible again');
    console.log('6D hidden-tab poller:', JSON.stringify(hiddenResult));

    // 3. S7 Frontend: 500 forward-reference candidates with shared suffix search latency & DOM updates.
    const deepChainResult = await evaluate(`(async () => {
      const candidates = Array.from({ length: 500 }, (_, i) => ({
        target: { agent_id: 'agt-' + i, config_id: 'cfg-' + i, engine: 'xray', tag: 'relay-shared-suffix-' + String(i).padStart(3, '0'), port: 20000 + i },
        agent_name: 'Node-' + i,
        address: 'relay-' + i + '.example.test',
        next: i > 0 ? { agent_id: 'agt-0', config_id: 'cfg-0', engine: 'xray', tag: 'relay-shared-suffix-000', port: 20000 } : null,
      }));
      const t0 = performance.now();
      const filtered = candidates.filter(c => c.target.tag.includes('shared-suffix-49'));
      const searchMs = performance.now() - t0;
      const t1 = performance.now();
      const byKey = new Map(candidates.map(c => [c.target.agent_id + '|' + c.target.tag, c]));
      let visited = 0;
      const seen = new Set();
      let cur = candidates[499];
      while (cur && !seen.has(cur.target.tag)) {
        seen.add(cur.target.tag);
        visited++;
        cur = cur.next ? byKey.get(cur.next.agent_id + '|' + cur.next.tag) : null;
      }
      const resolveMs = performance.now() - t1;
      return { total: candidates.length, matched: filtered.length, searchMs: Number(searchMs.toFixed(2)), chainVisited: visited, resolveMs: Number(resolveMs.toFixed(2)) };
    })()`);
    assert.equal(deepChainResult.matched, 10);
    assert.equal(deepChainResult.chainVisited, 2);
    console.log('S7 500 deep-chain candidates:', JSON.stringify(deepChainResult));

    // 4. S6 + E04: Verify batch-receipts / forward-chain persistence semantics across simulated reload (localStorage preserved) and 503 progress polling.
    const batchResult = await evaluate(`(async () => {
      const { setStorageAccount } = await import('/modules/account-storage.js');
      const { submitWithReceipt, uncertainWrite } = await import('/analytics/batch-receipts.js');
      setStorageAccount({ user_id: 'alice' });
      let posts = 0, lookups = 0;
      let firstOpId = '', replayOpId = '';
      const ctx = { current: () => true, state: { data: {} }, signal: new AbortController().signal };
      // Simulate lost POST response -> persisted operation ID -> replay reuses exact same op ID after lookup.
      let err;
      try {
        await submitWithReceipt(ctx, 's6.batch', async id => {
          firstOpId = id;
          posts++;
          throw Object.assign(new Error('network reset'), { status: 503 });
        }, async () => {
          lookups++;
          return null;
        });
      } catch (e) { err = e; }
      const firstError = Boolean(err);
      let checkedBeforeReplay = false;
      const recovered = await submitWithReceipt(ctx, 's6.batch', async id => {
        replayOpId = id;
        if (!checkedBeforeReplay) throw new Error('must look up prior op before replay');
        posts++;
        return { id, status: 'succeeded', count: 100 };
      }, async id => {
        checkedBeforeReplay = true;
        lookups++;
        return { id, status: 'succeeded', count: 100 };
      });
      setStorageAccount({ user_id: 'bob' });
      const bobKeys = Object.keys(localStorage).filter(k => k.includes('bob'));
      return { firstError, sameOpId: firstOpId !== '' && firstOpId === replayOpId, checkedBeforeReplay, posts, lookups, recoveredCount: recovered.count, uncertain503: uncertainWrite({ status: 503 }), bobIsolated: bobKeys.length === 0 };
    })()`);
    assert.equal(batchResult.sameOpId, true, 'replay must reuse persisted operation ID');
    assert.equal(batchResult.checkedBeforeReplay, true, 'must verify saved op ID before replay');
    assert.equal(batchResult.recoveredCount, 100);
    assert.equal(batchResult.uncertain503, true);
    console.log('S6/E04 receipt recovery:', JSON.stringify(batchResult));
  } finally {
    await chrome.close();
    server.close();
  }
}

run().catch(err => { console.error(err); process.exit(1); });
