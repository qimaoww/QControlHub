import { testSettingsAPIKeysRuntime } from './settings-api-keys.mjs';
import { assert, delay, waitFor, toast } from './assertions.mjs';

export async function testCapabilitySettingsRuntime({ mode, testAPI }) {
  const styles = document.createElement('link'); styles.rel = 'stylesheet'; styles.href = '/assets/analytics/theme.css';
  const styled = new Promise((resolve, reject) => { styles.onload = resolve; styles.onerror = reject; }); document.head.append(styles); await styled;
  const session = await (await fetch('/api/v1/auth/session')).json();
  (await import('../analytics/app.js')).startAnalytics({ app: document.querySelector('#app'), session });
  const form = await waitFor(() => document.querySelector('#panel-settings-form'), '面板设置未加载');
  if (new URLSearchParams(location.search).has('preview')) return;
  if (!mode.endsWith("-readonly")) await testSiteBranding(testAPI);
  const inputs = [...form.querySelectorAll('[name^="engine:"]')];
  const save = document.querySelector('.a-top [form="panel-settings-form"]');
  const status = () => form.querySelector('[role=status]').textContent;
  const changed = (name, value) => {
    const input = form.elements.namedItem(name);
    if (input.closest('[hidden]')) {
      const group = ['agent_heartbeat_interval_seconds','agent_metrics_interval_seconds','agent_offline_threshold_seconds'].includes(name) ? 'agents'
        : name === 'client_connection_retention_days' ? 'retention' : name === 'acme_email' || name.startsWith('cnip_') ? 'certificates' : 'basics';
      document.querySelector(`[data-panel-tab="${group}"]`).click();
    }
    input.value = value; input.dispatchEvent(new Event('input', { bubbles: true }));
  };
  const settled = async () => { await waitFor(() => !document.querySelector('#app[aria-busy=true]'), '设置提交未结束'); await delay(30); };
  const writes = () => testAPI.calls.filter(call => call.path === '/settings' && call.method === 'PUT').length;
  assert.equal(inputs.length, 4, '缺少默认内核能力'); assert.ok(inputs[0].checked && !inputs[1].checked, '默认内核状态错误');
  assert.equal(form.querySelectorAll('[role=status]').length, 1, '重复保存状态');
  for (const key of ['ip_quality_retention_days','tool_record_retention_days']) {
    const select = form.elements[key];
    assert.equal([...select.options].map(o => o.value).join(','),'0,7,14,30,90,180,365');
    assert.equal(select.value,'0');
    assert.equal(select.disabled,mode.endsWith('-readonly'));
  }
  const acme = form.elements.acme_email;
  assert.ok(acme && acme.type === 'email' && !acme.required, '缺少可选证书邮箱');
  assert.equal(form.querySelector('[name*="komari"]'), null, '仍保留 Komari 字段');
  assert.ok(!document.querySelector('.a-main').textContent.includes('修订'), '设置泄露内部修订标识');
  const page = document.querySelector('.a-main');
  assert.match(page.textContent, /控制面发行版本/); assert.match(page.textContent, /QAgent 安装包版本/); assert.match(page.textContent, /可信代理/);
  assert.ok(!/Webhook|通知渠道|通知规则|通知模板|投递记录/.test(page.textContent), '面板设置仍包含通知配置或状态');
  if (mode.endsWith('-readonly')) {
    assert.equal(document.querySelector('#panel-web-access'), null, '普通账号出现全站访问限制');
    assert.ok(!testAPI.calls.some(call => call.path === '/settings/web-access'));
    assert.equal(document.querySelector('#site-branding-form'), null, '普通账号出现站点品牌入口');
    assert.ok(inputs.every(input => input.disabled), '只读用户可改内核'); assert.ok(acme.disabled, '只读用户可改邮箱'); assert.equal(save, null, '只读用户出现保存入口');
    form.requestSubmit(); await delay(40); assert.equal(writes(), 0, '只读表单提交触发写入'); return;
  }
  assert.ok(save && save.form === form && !form.contains(save), '顶部保存按钮未关联完整表单');
  assert.equal(document.querySelectorAll('button[form="panel-settings-form"]').length, 1, '同一设置重复保存入口');
  assert.ok(save.disabled, '未修改时仍要求保存'); assert.equal(status(), ''); assert.ok(form.querySelector('[role=status]').hidden);
  document.querySelector('[data-panel-tab=basics]').click();
  const access = await waitFor(() => form.querySelector('select#panel-web-access:enabled'), '访问限制未就绪');
  assert.equal(access.value, 'all');
  assert.ok(!access.name && !new FormData(form).has('node_ip_only'), '全站访问范围混入个人设置');
  const chooseAccess = value => {
    access.value = value;
    access.dispatchEvent(new Event('change', { bubbles: true }));
  };
  const name = form.elements.panel_name.getBoundingClientRect();
  const range = access.getBoundingClientRect();
  const label = access.labels[0].getBoundingClientRect();
  assert.ok(label.bottom <= range.top && range.bottom <= form.elements.panel_description.getBoundingClientRect().top, '访问选项与相邻文字重叠');
  if (name.right <= range.left) {
    assert.ok(Math.abs(name.top - range.top) <= 1 && Math.abs(name.bottom - range.bottom) <= 1, '访问范围未与面板名称等高对齐');
  } else {
    assert.ok(name.bottom <= label.top && Math.abs(name.left - range.left) <= 1, '窄屏访问范围与面板名称错位');
  }
  changed('panel_name', '暂存名称');
  testAPI.webAccessDenied = true;
  chooseAccess('nodes');
  await waitFor(() => !access.disabled && toast('请先通过已有节点'), '未提示来源限制');
  assert.ok(access.value === 'all' && testAPI.webAccess.revision === 1);
  testAPI.webAccessDenied = false;
  chooseAccess('nodes');
  await waitFor(() => !access.disabled && access.value === 'nodes' && testAPI.webAccess.node_ip_only, '未开启访问限制');
  assert.equal(form.elements.panel_name.value, '暂存名称');
  assert.equal(writes(), 0, '选择访问范围意外提交个人设置');
  chooseAccess('all');
  await waitFor(() => !access.disabled && access.value === 'all' && testAPI.webAccess.revision === 3, '未解除访问限制');
  changed('panel_name', testAPI.settings.panel_name);
  for (const ratio of [0, 0.5, 1]) {
    window.scrollTo(0, (document.documentElement.scrollHeight - innerHeight) * ratio); await delay(70);
    const rect = save.getBoundingClientRect();
    assert.ok(rect.top >= 0 && rect.bottom <= innerHeight && rect.left >= 0 && rect.right <= innerWidth + 1, '滚动后保存不可达');
    assert.ok(document.documentElement.scrollWidth <= innerWidth + 1, '设置布局横向溢出');
  }
  window.scrollTo(0, 0);
  const ipv4 = form.elements.cnip_ipv4_url, ipv6 = form.elements.cnip_ipv6_url;
  assert.ok(ipv4 && ipv6 && !form.querySelector('[name=cnip_format]'), '地址库未保留双栈与自动格式');
  changed('panel_name', '暂存名称'); assert.ok(!save.disabled); changed('panel_name', testAPI.settings.panel_name); assert.ok(save.disabled, '改回原值后仍要求保存');
  changed('acme_email', 'not-an-email'); assert.ok(!acme.checkValidity(), '邮箱格式未验证');
  const beforeInvalid = writes(); form.requestSubmit(); await delay(50); assert.equal(writes(), beforeInvalid, '非法邮箱进入 API'); assert.equal(document.activeElement, acme, '邮箱校验未聚焦字段');
  document.querySelector('[data-panel-tab=cleanup]').click();
  changed('ip_quality_retention_days','7');
  changed('tool_record_retention_days','365');
  if (innerWidth <= 980) assert.ok(form.elements.tool_record_retention_days.getBoundingClientRect().height >= 44);
  changed('acme_email', 'certs@example.test'); changed('cnip_ipv4_url', 'https://example.com/cn.mmdb'); changed('cnip_ipv6_url', 'https://example.com/cn6.srs'); changed('client_connection_retention_days', '45');
  changed('agent_heartbeat_interval_seconds', '30');
  assert.ok(!form.elements.agent_offline_threshold_seconds.checkValidity(), '缺少心跳与离线阈值联动校验');
  form.requestSubmit(); await delay(40); assert.equal(writes(), beforeInvalid, '无效节点上报策略进入 API'); changed('agent_heartbeat_interval_seconds', '15');
  inputs[1].click(); assert.ok(!save.disabled, '切换未标记待保存');
  testAPI.settingsFailure = true; form.requestSubmit();
  await waitFor(() => toast('数据已发生变化或存在冲突'), '失败未显示中文错误'); await settled();
  assert.ok(!save.disabled && inputs[1].checked, '失败丢失草稿或锁死按钮'); assert.match(status(), /有未保存更改/); assert.ok(!form.querySelector(':scope > .a-notice'));
  testAPI.settingsFailure = false; for (const input of inputs) if (input.checked) input.click();
  form.requestSubmit(); await waitFor(() => testAPI.settings.revision === 2, '默认能力未保存'); await settled();
  assert.equal(testAPI.settings.ip_quality_retention_days,7);
  assert.equal(testAPI.settings.tool_record_retention_days,365);
  assert.equal(testAPI.settings.task_retention_days,0);
  assert.equal(testAPI.settings.client_connection_retention_days, 45, '连接保留期未保存'); assert.equal(testAPI.settings.acme_email, 'certs@example.test', '邮箱未保存'); assert.equal(testAPI.settings.default_agent_engines.length, 0, '不允许关闭所有默认内核');
  assert.equal(testAPI.settings.cnip_source.ipv4_url, ipv4.value); assert.equal(testAPI.settings.cnip_source.ipv6_url, ipv6.value); assert.equal(testAPI.settings.cnip_source.format, 'auto');
  assert.ok(save.disabled, '保存后仍要求保存'); assert.equal(status(), ''); assert.ok(form.querySelector('[role=status]').hidden);
  changed('ui_font_scale', '110');
  changed('acme_email', ''); form.requestSubmit(); await waitFor(() => testAPI.settings.revision === 3, '邮箱清空未保存'); await settled(); assert.equal(testAPI.settings.acme_email, '');
  assert.equal(testAPI.settings.ui_font_scale, 110, '文字大小未按数字保存');
  assert.equal(document.documentElement.dataset.fontScale, '110', '已保存文字大小没有应用到原生界面');
  assert.equal(getComputedStyle(document.documentElement).fontSize, '17.6px', '已保存文字大小计算字号不符');
  assert.equal([...form.elements.ui_font_scale.options].map(option => Number(option.value)).join(','), '90,100,110', '文字大小选项缺失');
  const beforePending = writes(); let release;
  testAPI.settingsGate = new Promise(resolve => { release = resolve; });
  changed('panel_description', '正在提交'); form.requestSubmit(); form.requestSubmit();
  await waitFor(() => form.getAttribute('aria-busy') === 'true', '未进入提交状态');
  assert.equal(writes(), beforePending + 1, '重复提交产生多个请求'); assert.ok(save.disabled && form.querySelector('fieldset').disabled, '提交未锁定表单'); assert.equal(status(), '有未保存更改'); assert.equal(form.getAttribute('aria-busy'), 'true');
  // A queued input arriving after the captured request must remain a draft.
  changed('panel_description', '后续输入'); release(); await waitFor(() => testAPI.settings.revision === 4, '延迟保存未结束'); await settled(); testAPI.settingsGate = null;
  assert.equal(testAPI.settings.panel_description, '正在提交', '请求没有保留提交快照'); assert.equal(form.elements.panel_description.value, '后续输入', '完成请求覆盖后续输入'); assert.ok(!save.disabled, '后续输入被误判为已保存');
  form.requestSubmit(); await waitFor(() => testAPI.settings.revision === 5, '后续草稿未保存'); await settled(); assert.equal(testAPI.settings.panel_description, '后续输入'); assert.ok(save.disabled);
  const refresh = async () => {
    const before = testAPI.calls.filter(call => call.method === 'GET' && call.path === '/settings').length;
    [...document.querySelectorAll('.a-top button')].find(button => button.textContent === '刷新').click();
    await waitFor(() => testAPI.calls.filter(call => call.method === 'GET' && call.path === '/settings').length > before, '设置刷新未读取 API');
    await delay(30);
  };
  changed('panel_description', '保留的刷新草稿');
  await waitFor(()=>!document.getAnimations().some(animation=>animation.id.startsWith('analytics-')), '设置反馈未结束');
  const description = form.elements.panel_description;
  description.focus(); description.setSelectionRange(1, 4); window.scrollTo({top:120,behavior:'instant'});
  await new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve))); const scroll = scrollY;
  testAPI.settings.panel_description = '其他会话的设置'; testAPI.settings.revision++;
  await refresh();
  assert.equal(document.querySelector('#panel-settings-form'), form, '刷新重建设置表单');
  assert.equal(description.value, '保留的刷新草稿', '刷新覆盖设置草稿');
  assert.equal(document.activeElement, description, '刷新丢失设置焦点'); assert.equal(description.selectionStart, 1); assert.equal(description.selectionEnd, 4);
  assert.equal(scrollY, scroll, '刷新改变设置滚动位置');
  const warning = toast('设置已由其他会话修改', 'warn');
  assert.ok(warning && !page.textContent.includes('设置已由其他会话修改'), '并发修改没有浮动提示');
  await refresh();
  assert.equal(toast('设置已由其他会话修改', 'warn'), warning, '同一修订重复弹出');
  form.requestSubmit(); await settled(); assert.ok(toast('数据已发生变化或存在冲突') && status().includes('有未保存更改'), '草稿刷新偷偷采用新修订编号');
  changed('panel_description', '后续输入'); await refresh();
  assert.equal(description.value, '其他会话的设置', '无草稿刷新未同步当前设置'); assert.ok(save.disabled);
  const interval = form.elements.agent_metrics_interval_seconds;
  assert.equal([...interval.options].map(option => option.value).join(','), '1,2,3,5,15,30', '指标上报间隔选项不匹配');
  for (const seconds of [2, 3]) {
    changed(interval.name, String(seconds));
    form.requestSubmit();
    await waitFor(() => testAPI.settings.agent_metrics_interval_seconds === seconds, '指标间隔未按数值保存');
    await settled();
    await refresh();
    assert.equal(interval.value, String(seconds), '重新读取设置没有恢复保存的指标间隔');
    assert.ok(save.disabled, '恢复的指标间隔仍被标记为草稿');
  }
  const flattened = [...document.querySelectorAll('.a-settings-sections .a-card')];
  assert.ok(flattened.length >= 8 && flattened.every(card => {
    const cs = getComputedStyle(card);
    return cs.borderLeftWidth === '0px' && cs.borderRightWidth === '0px' && cs.borderBottomWidth === '0px' && cs.borderRadius === '0px';
  }), '面板设置右栏仍存在嵌套卡片边框');
  if (innerWidth <= 640) {
    for (const tab of ['agents', 'retention']) {
      document.querySelector(`[data-panel-tab="${tab}"]`).click();
      const fields = [...form.querySelectorAll('section:not([hidden]) .a-settings-metrics .a-field')];
      assert.ok(fields.length >= 4, `${tab} 表单字段缺失`);
      const lefts = fields.map(el => el.getBoundingClientRect().left);
      assert.ok(Math.max(...lefts) - Math.min(...lefts) <= 1, `${tab} 360px 表单未折为单列`);
      for (let i = 1; i < fields.length; i++) assert.ok(fields[i].getBoundingClientRect().top > fields[i - 1].getBoundingClientRect().top, `${tab} 表单行顺序异常`);
    }
  }
  document.querySelector('[data-panel-tab="api"]').click();
  assert.ok(save.hidden, 'API 只读分栏仍展示禁用态保存设置按钮');
  document.querySelector('[data-panel-tab="proxies"]').click();
  assert.ok(save.hidden, '部署状态只读分栏仍展示禁用态保存设置按钮');
  const proxy = await waitFor(() => [...document.querySelectorAll('[aria-label="代理入口"] button')].find(button => button.textContent === '管理组件'), '代理组件入口未加载');
  assert.equal(document.querySelectorAll('.a-settings-sections .a-badge:not(.a-status-badge)').length, 0, '部署状态或代理入口仍存在旧版 .a-badge');
  assert.ok(document.querySelectorAll('.a-settings-sections .a-status-badge').length >= 4, '部署状态与代理入口缺少标准 statusBadge');
  if (innerWidth > 640) {
    const actionHead = document.querySelector('[aria-label="代理入口"] th[data-column="操作"]').getBoundingClientRect();
    const actionBtn = proxy.getBoundingClientRect();
    assert.ok(Math.abs(actionBtn.right - actionHead.right) <= 1.5, `管理组件未右对齐操作表头: btn=${actionBtn.right} head=${actionHead.right}`);
  } else {
    const proxyScroll = document.querySelector('[aria-label="代理入口"]');
    assert.ok(proxyScroll.scrollWidth <= proxyScroll.clientWidth + 1, '移动端代理入口表格横向溢出');
  }
  proxy.click();
  const manager = await waitFor(() => document.querySelector('dialog[open] .a-proxy-list'), '真实代理组件未打开');
  const proxyDialog = manager.closest('dialog');
  assert.ok(proxyDialog.querySelector('.a-dialog-head .a-probe-name'), '代理组件弹窗缺少目标节点旗帜');
  assert.equal(proxyDialog.querySelector('.a-card'), null, '代理组件弹窗仍存在内层 .a-card 嵌套');
  assert.equal(proxyDialog.querySelectorAll('h2,h3').length, 1, '代理组件弹窗仍存在重复标题');
  assert.equal(proxyDialog.querySelectorAll('.a-badge:not(.a-status-badge)').length, 0, '代理组件弹窗存在旧版 .a-badge');
  proxyDialog.querySelector('[aria-label=关闭]').click();
  document.querySelector('[data-panel-tab="basics"]').click();
  assert.ok(!save.hidden, '切回可编辑分栏后保存设置按钮未恢复');
  location.hash = '#themes';
  const size = await waitFor(() => {
    const target = document.querySelector('[data-scale="90"]');
    return target && !target.disabled && target;
  }, '字号选择未就绪');
  size.click();
  await waitFor(() => testAPI.settings.ui_font_scale === 90 && document.documentElement.dataset.fontScale === '90' && getComputedStyle(document.documentElement).fontSize === '14.4px', '主题页没有保存并应用字号');
  const motion = document.querySelector('[name=motion]');
  assert.ok(motion.checked, '无偏好时动效应默认开启');
  motion.click();
  await waitFor(() => !motion.checked && document.documentElement.dataset.themeMotion === 'off' && testAPI.uiPreferences.values.themes?.motion === false, '动效开关未保存或未立即生效');
  await testSettingsAPIKeysRuntime();
  if (new URLSearchParams(location.search).has('preview')) await new Promise(() => {});
}

async function testSiteBranding(testAPI) {
  const form=await waitFor(()=>document.querySelector('#site-branding-form'),'Logo settings did not load');
  const save=form.querySelector('[type=submit]'), file=form.elements.logo_file;
  const siteIcon=()=>document.querySelector('#qch-site-icon');
  const select=async(name,blob)=>{
    const transfer=new DataTransfer();transfer.items.add(new File([blob],name,{type:blob.type}));file.files=transfer.files;
    file.dispatchEvent(new Event('change',{bubbles:true}));
    await waitFor(()=>file.getAttribute('aria-busy')==='false','Logo image read did not settle');
  };
  const canvas=document.createElement('canvas');canvas.width=180;canvas.height=36;
  const context=canvas.getContext('2d');context.fillStyle='#7c3aed';context.fillRect(0,0,180,36);
  const blob=await new Promise(resolve=>canvas.toBlob(resolve,'image/png'));
  assert.ok(save.disabled&&!document.querySelector('.a-brand img'),'default brand unavailable');
  assert.ok(siteIcon()?.href.endsWith('/assets/favicon.svg'),'default browser icon missing');
  await select('brand.png',blob);
  await waitFor(()=>!save.disabled&&form.querySelector('.a-mark img'),'Logo preview not ready');
  assert.ok(!document.querySelector('.a-brand img'),'unsaved preview became public');
  assert.ok(siteIcon().href.endsWith('/assets/favicon.svg'),'unsaved preview changed browser icon');
  testAPI.brandingFailure=true;form.requestSubmit();await waitFor(()=>toast('Logo 保存失败') && !form.matches('[aria-busy=true]'),'Logo failure missing');
  assert.ok(!save.disabled&&form.querySelector('.a-mark img')&&!document.querySelector('.a-brand img'),'Logo failure lost preview');
  testAPI.brandingFailure=false;form.requestSubmit();await waitFor(()=>testAPI.branding.revision===2,'Logo save failed');
  await waitFor(()=>document.querySelector('.a-brand img')?.complete&&save.disabled,'saved logo not applied');
  await waitFor(()=>siteIcon().href.startsWith('data:image/png;base64,'),'saved browser icon not applied');
  const browserIcon=new Image();browserIcon.src=siteIcon().href;await browserIcon.decode();
  const iconCanvas=document.createElement('canvas');iconCanvas.width=iconCanvas.height=64;
  const iconContext=iconCanvas.getContext('2d');iconContext.drawImage(browserIcon,0,0);
  assert.equal(browserIcon.naturalWidth,64);assert.equal(browserIcon.naturalHeight,64);
  assert.equal(iconContext.getImageData(32,0,1,1).data[3],0,'wide browser icon was stretched');
  assert.ok(iconContext.getImageData(32,32,1,1).data[3]>0,'browser icon is empty');
  const {applySiteBranding}=await import('../analytics/site-brand.js');
  applySiteBranding({logo:'data:image/png;base64,AAAA'});
  await waitFor(()=>siteIcon().href.endsWith('/assets/favicon.svg'),'broken browser icon did not fall back');
  applySiteBranding(testAPI.branding);
  await waitFor(()=>siteIcon().href.startsWith('data:image/png;base64,'),'browser icon did not recover');
  const image=document.querySelector('.a-brand img');assert.equal(getComputedStyle(image).objectFit,'contain');assert.equal(form.querySelector(".a-mark img").getBoundingClientRect().width,32);
  const current=testAPI.branding.logo;
  await select('invalid.png',new Blob(['broken'],{type:'image/png'}));
  assert.equal(testAPI.branding.logo,current);assert.ok(toast('图片内容无效'),'invalid image accepted');
  const reset=[...form.querySelectorAll('button')].find(control=>control.textContent==='恢复默认');reset.click();
  assert.ok(!form.querySelector('.a-mark img')&&document.querySelector('.a-brand img'),'reset preview prematurely applied');
  assert.ok(siteIcon().href.startsWith('data:image/png;base64,'),'reset preview changed browser icon');
  form.requestSubmit();await waitFor(()=>testAPI.branding.revision===3,'default not saved');
  await waitFor(()=>!document.querySelector('.a-brand img')&&save.disabled,'default brand not restored');
  assert.ok(siteIcon().href.endsWith('/assets/favicon.svg'),'default browser icon not restored');
}
