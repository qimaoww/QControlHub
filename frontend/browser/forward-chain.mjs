import { assert, createConfigFixture, pause, waitFor } from './config-fixture.mjs';

function chainFixture() {
  const nodes = [
    ['node','香港','HK','xray','hk-entry',21001],
    ['sg','新加坡','SG','sing-box','sg-relay',24443],
    ['la','洛杉矶','US','xray','la-relay',25443],
    ['jp','东京','JP','xray','jp-next',26443],
    ['de','法兰克福','DE','sing-box','de-next',27443],
    ['ny','纽约','US','xray','ny-next',28443],
    ['fr','巴黎','FR','xray','fr-next',29443],
    ['it','米兰','IT','xray','it-next',30443],
    ['au','悉尼','AU','xray','au-next',31443],
    ['gb','伦敦','GB','xray','gb-next',32443],
  ];
  const instances = nodes.map(([agent_id,agent_name,region_code,engine,tag,port], index) => ({
    agent_id, agent_name, region_code, engine, instance_id:index === 1 ? 'shared' : '',
    agent_status:'online', address:`${agent_id}.example.test`,version:index ? 0 : 1,
    listen_addresses:[
      {address:`198.35.26.${10 + index}`,family:'ipv4',source:'interface',interface:'eth0',public_address:`198.35.26.${10 + index}`},
    ],
    ports:[], allowed_ports:index === 1 ? [port] : undefined,
  }));
  const lookup = id => instances.find(peer => peer.agent_id === id);
  const listener = (id,protocol_name,transport,tag,port,listen = port) => {
    const {agent_name,region_code,engine,instance_id,address} = lookup(id);
    return {agent_name,region_code,agent_status:'online',protocol_name,transport,address,port,network:'tcp',
      target:{agent_id:id,config_id:`cfg-${id}`,engine,instance_id,tag,port:listen,protocol:protocol_name.toLowerCase()}};
  };
  const frankfurt = listener('de','Trojan','tls','de-tls',8443);
  const relay = listener('jp','port-forward','raw','jp-relay',28443);
  relay.next = frankfurt.target;
  const targets = [listener('jp','VMess','ws','ws',443,30443),frankfurt,listener('ny','VLESS','gRPC','grpc',9443),relay];
  const api = '/port-forward-chains';
  let receipt;
  const mock = {
    writes:[], retries:[], reads:0,
    plan(path) {
      const row = nodes.find(([id]) => path.startsWith(`/agents/${id}/`));
      return {protocol:'port-forward',tag:row[4],port:row[5],listen:'0.0.0.0',network:'tcp'};
    },
    request(path, body) {
      if (path === '/port-forward-instances?view=editor') return {instances,targets};
      if (path === `${api}/preview`) {
        if (mock.conflict) {
          mock.conflict = false;
          mock.stale = structuredClone(body);
          lookup('sg').version++;
          if (mock.offline) lookup('la').agent_status = 'offline';
          throw Object.assign(new Error('配置已更新'),{status:409});
        }
        const changes = body.nodes.map((node, index) => {
          const next = body.nodes[index+1];
          return {node, agent_name:lookup(node.agent_id).agent_name, target_address:next ? lookup(next.agent_id).address : body.target_address,
            target_port:next?.port || body.target_port};
        });
        const references = [];
        for (let t = body.target; t;) {
          const option = targets.find(item => item.target.tag === t.tag);
          references.push(option);
          t = option.next;
        }
        mock.preview = body;
        return {changes,references,plan_id:'c'.repeat(64)};
      }
      if (path === api) {
        mock.writes.push(body);
        const steps = body.draft.nodes.map((item,index) => ({...item,config_id:index ? `cfg-${index}` : 'cfg',
          config_version:item.expected_version+1,task_id:`task-${index}`,status:index === 2 ? 'succeeded' : index ? 'running' : 'pending'}));
        receipt = {steps,operation_id:body.operation_id};
        if (mock.lost) throw Object.assign(new Error('回执断开'),{status:503});
        return receipt;
      }
      if (path === `${api}/${receipt.operation_id}/retry`) {
        mock.retries.push(body);
        receipt.steps[0].task_id = 'retry-0';
        receipt.steps[1].task_id = 'retry-1';
        for (const step of receipt.steps) step.status = 'succeeded';
        return receipt;
      }
      assert(path === `${api}/${receipt.operation_id}`,'receipt lookup changed identity');
      mock.reads++;
      if (mock.rateLimited) {
        mock.rateLimited = false;
        throw Object.assign(new Error('请求过于频繁'), {status:429,headers:{'Retry-After':'180'}});
      }
      if (mock.interruptRead) {
        mock.interruptRead = false;
        throw Object.assign(new Error('进度读取中断'), {status:503});
      }
      if (mock.fail) {
        receipt.steps[0].status = 'canceled';
        receipt.steps[1].status = 'failed';
      }
      return receipt;
    },
  };
  return mock;
}

export async function testForwardChain(scene) {
  const mock = chainFixture();
  const test = await createConfigFixture('xray',{
    forwardChain:mock,agentName:'香港',emptyInbounds:true,
    listenAddresses:[
      {address:'198.35.26.10',family:'ipv4',source:'interface',interface:'eth0',public_address:'198.35.26.10'},
      {address:'10.0.0.5',family:'ipv4',source:'interface',interface:'ens3',public_address:'93.184.216.34'},
      {address:'2001:4860:4860::8888',family:'ipv6',source:'interface',interface:'eth0',public_address:'2001:4860:4860::8888'},
    ],
  });
  const compact = matchMedia('(max-width:699px),(max-height:540px) and (orientation:landscape)').matches;
  const find = selector => test.topDialog()?.querySelector(selector);
  const click = selector => {
    const control = find(selector);
    assert(control && !control.disabled,`missing forward action ${selector}`);
    control.click();
  };
  const wait = async selector => {
    await waitFor(() => find(selector) && !test.root.hasAttribute('aria-busy'), `forward view missing: ${selector}`);
    const box = test.topDialog();
    if (box.hasAttribute('data-forward-view')) {
      const drawer = matchMedia('(max-width:767px) and (orientation:portrait)').matches;
      assert(box.offsetWidth === (drawer ? innerWidth : Math.min(880, innerWidth - 32)), `chain changed width at ${selector}`);
      assert(!find('.a-footer-more'), 'forward actions must stay directly accessible');
    }
  };
  const primary = '.a-dialog-footer .primary';
  const point = i => `[data-index="${i}"] .a-forward-point`;
  async function add(id, index) {
    click('.a-dialog-head .a-forward-action');
    click(`[data-agent="${id}"]`);
    await wait(point(index));
  }
  async function extend(from,to) {
    if (compact) click(point(from));
    click('[data-choice=relay]');
    click('.a-forward-option');
    await wait(`[data-agent="${to}"]`);
    click(`[data-agent="${to}"]`);
  }
  try {
    test.click('add');
    await wait('form[data-config-ready=true] [name=tag]');
    assert(!test.topDialog().hasAttribute('data-forward-view') && find('[name=tag]').getClientRects().length &&
      find('button[type=submit]').getClientRects().length, 'new inbound must open the original editable form before choosing a forward');
    if (scene === 'inbound') return;
    click('[data-family="端口转发"]');
    await wait(point(1));
    assert(find(primary).disabled,'empty chain can deploy');
    if (!scene) {
      const addRelay = find('.a-dialog-head > .a-forward-action');
      assert(addRelay.textContent === '添加中转' && addRelay.querySelector('svg'), 'relay action lacks a single icon and label');
      for (const tool of [addRelay, find('.a-dialog-head > .a-core-docs')]) {
        const style = getComputedStyle(tool);
        assert(style.borderTopWidth === '1px' && style.borderTopStyle === 'solid' && style.backgroundColor === 'rgb(255, 255, 255)',
          'forward header action lost its outline');
      }
      addRelay.click();
      const filter = find('.a-forward-picker input[type=search]');
      const picker = find('.a-forward-picker');
      const listHeight = picker.offsetHeight;
      filter.value = 'no-such-instance';
      filter.dispatchEvent(new Event('input'));
      assert(find('.a-forward-options > .a-muted:only-child')?.textContent === '没有匹配项' &&
        picker.offsetHeight < listHeight && picker.offsetHeight < 200, 'empty relay picker retained a full list gutter');
      click('.a-dialog-footer button');
      if (!compact) {
        const path = find('.a-forward-path'), entry = find(point(0)), end = find(point(1));
        const port = find('[name=port]'), tag = find('[name=tag]');
        const change = (field, value) => {
          field.value = value;
          field.dispatchEvent(new Event('input', {bubbles:true}));
        };
        port.focus();
        change(port, '21002');
        assert(find('.a-forward-path') === path && find(point(0)) === entry && find(point(1)) === end && document.activeElement === port,
          'changing a port rebuilt the path or lost focus');
        assert(entry.textContent.includes('21002') && entry.getAttribute('aria-label').includes('21002'), 'port not reflected in the current point');
        change(port, '21001');
        change(tag, '');
        assert(!entry.querySelector('.a-forward-note'), 'empty tag retained the previous label');
        change(tag, 'hk-entry');
        const listenSelect = find('[data-listen-preset]');
        const listenInput = find('[name=listen]');
        assert(listenInput.value === '0.0.0.0' && listenInput.hidden && listenSelect?.value === '0.0.0.0' && !listenSelect.hidden, 'forward entry did not default to single wildcard listen dropdown');
        listenSelect.value = '198.35.26.10';
        listenSelect.dispatchEvent(new Event('change', {bubbles:true}));
        assert(listenInput.value === '198.35.26.10' && listenInput.hidden, 'forward entry did not reuse selected Agent IP');
        listenSelect.value = 'custom';
        listenSelect.dispatchEvent(new Event('change', {bubbles:true}));
        assert(!listenInput.hidden, 'forward entry custom mode did not reveal listen input');
        listenSelect.value = '0.0.0.0';
        listenSelect.dispatchEvent(new Event('change', {bubbles:true}));
        assert(listenInput.value === '0.0.0.0' && listenInput.hidden, 'forward entry did not switch back to wildcard listen');
        assert(entry.querySelector('.a-forward-note')?.textContent === 'hk-entry', 'tag not restored');
      }
      click(point(1));
      click('[data-choice=manual]');
      find('[name=target_address]').value = 'manual.example.test';
      find('[name=target_port]').value = '8080';
      click(primary);
      assert(find(point(1)).textContent.includes('8080') && !find('[name=forward_agent]'),'manual target presented as a managed listener');
      click(point(1));
      click('[data-choice=relay]');
      const search = find('[type=search]');
      search.value = 'no-such-relay';
      search.dispatchEvent(new Event('input'));
      assert(!find('.a-forward-option'), 'unmatched relay was still visible');
      search.value = 'jp-relay';
      search.dispatchEvent(new Event('input'));
      click('[data-agent="jp"]');
      assert(find(point(1)).textContent.includes('引用') && find(point(2)).textContent.includes('8443'),'referenced relay lost its downstream listener');
      click(primary);
      await wait('.a-forward-change');
      assert(mock.preview.nodes.length === 1 && find('.a-forward-changes').children.length === 4,'references treated as writes');
      click('.a-dialog-footer button:first-child');
    }
    await add('sg',2);
    await add('la',3);
    click(point(3));
    click('[data-agent="jp"]');
    assert(!find(primary).disabled && find(point(3)).textContent.includes('443'),'terminal not selected');
    if (scene === 'chain') return;
    if (scene === 'relay') { click(point(2)); return; }
    if (scene === 'extend' || scene === 'long' || !scene) {
      if (scene === 'extend') {
        if (compact) click(point(3));
        click('[data-choice=relay]');
        return;
      }
      await extend(3,'de');
      await extend(4,'ny');
      if (scene) return;
      assert(find(point(5)).textContent.includes('9443'),'second extension lost target');
      if (!compact) {
        const rect = i => find(`${point(i)} .a-forward-ring`).getBoundingClientRect();
        assert(Math.abs(rect(3).x-rect(4).x) < 1 && rect(4).top > rect(3).bottom && rect(5).right < rect(4).left,'snake order incorrect');
      }
      const op = (index, action) => {
        if (!compact) click(point(index));
        click(`${compact ? `[data-index="${index}"]` : '.a-forward-panel'} .a-forward-ops button:nth-child(${action})`);
      };
      for (const [i,id] of ['fr','it','au','gb'].entries()) await add(id,6+i);
      const path = find('.a-forward-path');
      assert(path.scrollHeight > path.clientHeight,'long path must scroll separately');
      if (!compact) {
        const rect = i => find(`${point(i)} .a-forward-ring`).getBoundingClientRect();
        assert(Math.abs(rect(7).x-rect(8).x) < 1 && rect(8).top > rect(7).bottom && rect(9).left > rect(8).right,'third row did not turn right');
      }
      for (let i=8; i>=3; i--) op(i,3);
      op(2,1);
      assert(find(point(1)).textContent.includes('洛杉矶'),'reorder lost identity');
      op(1,2);
      click(point(3));
      if (!find('[data-agent="jp"]')) click('[data-choice=node]');
      click('[data-agent="jp"]');
      assert(!mock.writes.length,'draft edits changed a workspace');
      mock.conflict = true;
      click(primary);
      await waitFor(() => mock.stale && !test.root.hasAttribute('aria-busy') && !find(primary)?.disabled, '冲突后未返回草稿');
      assert(!mock.writes.length && find(point(3)).textContent.includes('443'),'冲突后自动保存或丢失目标');
      mock.lost = true;
    }
    click(primary);
    await wait('.a-forward-change');
    assert(mock.preview.nodes.length === 3 && mock.preview.nodes[1].instance_id === 'shared' && mock.preview.target_port === 443 &&
      mock.preview.target.port === 30443 && !mock.writes.length,'preview confused a reference with a write');
    if (mock.stale) {
      mock.stale.nodes[1].expected_version++;
      assert(JSON.stringify(mock.preview) === JSON.stringify(mock.stale),'冲突后未更新版本或丢失节点输入');
    }
    if (scene === 'preview') return;
    if (!scene || scene === 'replacement') {
      click('.a-dialog-footer button:first-child');
      mock.offline = mock.conflict = true;
      click(primary);
      await waitFor(() => !mock.conflict && !test.root.hasAttribute('aria-busy') && find(point(2)), '离线冲突未返回草稿');
      assert(find(primary).disabled, '离线中转仍可预览');
      if (compact) click(point(2));
      const select = find('[name=forward_agent]');
      select.value = 'de';
      select.dispatchEvent(new Event('change',{bubbles:true}));
      if (compact) click(primary);
      assert(find(point(2))?.textContent.includes('法兰克福') && !find(primary).disabled, '重选可用中转后仍不能预览');
      if (scene === 'replacement') return;
      click(primary);
      await wait('.a-forward-change');
      const replacement = mock.preview.nodes[2];
      assert(replacement.agent_id === 'de' && replacement.tag === mock.stale.nodes[2].tag &&
        replacement.port === mock.stale.nodes[2].port && !mock.writes.length, '替换中转丢失输入或提前提交');
    }
    click(primary);
    await waitFor(() => test.topDialog()?.dataset.forwardView === 'waiting' && !test.root.hasAttribute('aria-busy'),'chain was not accepted');
    if (scene === 'waiting') return;
    if (!scene || scene === 'delay') {
      mock.rateLimited = true;
      const check = '.a-dialog-footer button:last-child';
      click(check);
      await waitFor(() => !mock.rateLimited && !find(check).disabled, '未读取限速响应');
      const reads = mock.reads;
      for (const toast of document.querySelectorAll('.a-toast.warn')) toast.querySelector('button')?.click();
      await waitFor(() => !document.querySelector('.a-toast.warn'), '等待提示未关闭');
      click(check);
      await waitFor(() => [...document.querySelectorAll('.a-toast.warn')].some(item => item.textContent.includes('秒后再试')), '手动查看进度未告知退避时间');
      assert(mock.reads === reads, '退避期内提前读取回执');
      if (scene === 'delay') return;
      const now = Date.now;
      try {
        Date.now = () => now()+181000;
        click(check);
        await waitFor(() => mock.reads === reads+1 && !find(check).disabled, '退避期结束后未恢复手动查询');
      } finally { Date.now = now; }
    }
    mock.fail = true;
    mock.interruptRead = !scene;
    click('.a-dialog-footer button:last-child');
    await waitFor(() => test.topDialog()?.dataset.forwardView === 'failed','failed step not reported');
    assert(!mock.interruptRead, 'transient read failure was not exercised');
    if (scene === 'failed') return;
    click(primary);
    await waitFor(() => test.topDialog()?.dataset.forwardView === 'finish','retry did not resolve');
    assert(mock.writes.length === 1 && mock.retries.length === 1 && mock.retries[0].failed_task_id === 'task-1','resubmitted instead of resuming failed step');
    if (!scene) {
      click(primary);
      await pause();
      assert(!test.topDialog() && test.row('hk-entry'), 'receipt did not return to the saved entry');
    }
  } finally {
    if (!scene) test.dispose();
  }
}
