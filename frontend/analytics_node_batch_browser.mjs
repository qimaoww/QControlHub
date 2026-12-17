import assert from 'node:assert/strict';

export async function checkAnalyticsNodeBatch({ page, mode, fixture, evaluate, wait, screenshot, record }) {
  await evaluate(page, "location.hash='#node-settings'");
  await wait(page, "!!document.querySelector('.a-probe-toolbar') && !document.querySelector('[aria-busy=true]')");
  const click = (label, selector = '.a-main') => evaluate(page, `[...document.querySelectorAll(${JSON.stringify(selector + ' button')})].find(button=>button.textContent===${JSON.stringify(label)}).click()`);
  await click('批量操作');
  await wait(page, "!!document.querySelector('dialog[open] [name=action]')");
  assert.ok(await evaluate(page, "!document.querySelector('.a-main input[type=checkbox],.a-probe-batch') && document.querySelector('dialog[open] [type=submit]').disabled"));
  await evaluate(page, `document.querySelector('dialog[open] [name=${JSON.stringify('batch:' + fixture.analyticsAgent)}]').click()`);
  assert.deepEqual(await evaluate(page, "[...document.querySelector('dialog[open] [name=action]').options].map(option=>option.value)"), ['upgrade-agent', 'start', 'restart', 'stop', 'install']);
  assert.equal(await evaluate(page, "document.querySelector('dialog[open] [name=action]').value"), 'upgrade-agent', 'Agent update is the initial action');
  await evaluate(page, `
    window.__batchOriginalFetch = window.fetch;
    window.__batchBodies = [];
    window.__batchFailures = [429];
    window.fetch = (url, options) => {
      if (String(url).endsWith('/api/v1/tasks') && options?.method === 'POST') {
        window.__batchBodies.push(JSON.parse(options.body));
        const status = window.__batchFailures.shift();
        if (status) return Promise.resolve(new Response(JSON.stringify({error:'批量提交暂时失败'}), {
          status, headers:{'Content-Type':'application/json'},
        }));
      }
      return window.__batchOriginalFetch(url, options);
    };
  `);
  try {
    await evaluate(page, "document.querySelector('dialog[open] [name=action]').form.requestSubmit()");
    await wait(page, "document.querySelectorAll('dialog[open]').length===2");
    await click('执行批量操作', 'dialog[open]:last-of-type');
    await wait(page, "!document.querySelector('[aria-busy=true]') && [...document.querySelectorAll('dialog[open] button')].some(button=>button.textContent==='重试此项'&&!button.hidden)");
    assert.ok(await evaluate(page, "document.querySelector('dialog[open]').textContent.includes('批量提交暂时失败')"));
    await screenshot(page, 'analytics-node-batch-failure');
    await click('重试此项', 'dialog[open]');
    await wait(page, "!document.querySelector('[aria-busy=true]') && document.querySelector('dialog[open]').textContent.includes('已提交 1')");
    const bodies = await evaluate(page, 'window.__batchBodies');
    assert.equal(bodies.length, 2);
    assert.deepEqual(bodies[1], bodies[0], 'retry submits the original captured payload through the actual API');
    assert.equal(bodies[0].agent_id, fixture.analyticsAgent);
    assert.equal(bodies[0].action, 'upgrade-agent');
    await click('返回选择','dialog[open]');
    assert.ok(!('engine' in bodies[0]), 'Agent update does not target a core');
    await evaluate(page, `(() => {const form=document.querySelector('dialog[open] form');form.elements.action.value='install';form.elements.action.dispatchEvent(new Event('change',{bubbles:true}));form.elements.release_channel.value='development';form.elements.release_channel.dispatchEvent(new Event('change',{bubbles:true}));form.elements.core_source.value='mirror';window.__batchFailures=[429,503];form.requestSubmit()})()`);
    await wait(page, "document.querySelectorAll('dialog[open]').length===2");
    await click('执行批量操作', 'dialog[open]:last-of-type');
    await wait(page, "!document.querySelector('[aria-busy=true]') && window.__batchBodies.length===3");
    await evaluate(page, "document.querySelector('dialog[open] [name=release_channel]').value='stable'");
    await click('重试此项', 'dialog[open]');
    await wait(page, "!document.querySelector('[aria-busy=true]') && window.__batchBodies.length===4");
    assert.ok(await evaluate(page, `document.querySelector('dialog[open]').textContent.includes('待核实 1') &&
      ![...document.querySelectorAll('dialog[open] button')].some(button=>button.textContent==='重试此项'&&!button.hidden)`),
      'an ambiguous 503 must not offer replay of a possibly accepted install');
    const installs = await evaluate(page, 'window.__batchBodies.slice(2)');
    assert.deepEqual(installs[1], installs[0], 'retry retains the submitted channel/source after form changes');
    assert.equal(installs[0].core_version, 'development');
    assert.equal(installs[0].core_source, 'mirror');
    assert.ok(await evaluate(page, "document.documentElement.scrollWidth<=innerWidth+1"));
    record(`${mode}: node batch defaults to Agent update without status query; real Agent-update API submission, rejected-request retry, preserved install version/source and no replay after an ambiguous response`);
  } finally {
    await evaluate(page, "window.fetch=window.__batchOriginalFetch;document.querySelectorAll('dialog[open]').forEach(box=>box.close())");
  }
}
