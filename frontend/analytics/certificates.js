import { createPoller } from "../modules/poller.js";
import { receiptSignal, submitWithReceipt } from './batch-receipts.js';
import { resourceField } from './resource-picker.js';
import { segmentedField } from './preset-picker.js';
import { actionMenu } from './action-menu.js';
import { panelNavigation, panelSections } from './panel-layout.js';
import { certificateViews } from './certificate-views.js';
import { nodeName } from './node-region.js';
import { summaryStrip } from './summary-strip.js';
import { bindPreferenceFields } from "./preferences.js";
import { beginRead, readRegion, loadingTable, dialogContext, skeletonBlock } from "./loading.js";
import { patch } from "./live-dom.js";
import { certificateOrderPresentation, certificateOrderDiagnostic } from "../modules/certificate-order.js";
import { filterbar, node, button, actions, stack, grid, section, table, badge, statusBadge, field, muted, list, pathID, notice, code } from "./ui.js";
import { formatDate as date } from "./appearance.js";

const certStates = {
  ready:['可用','ok'], available:['可用','ok'], issued:['已签发','ok'], succeeded:['成功','ok'], active:['有效','ok'], valid:['有效','ok'],
  queued:['排队中','warn'], running:['签发中','warn'], validating:['验证中','warn'], canceling:['取消中','warn'],
  retrying:['等待重试','warn'], pending:['等待签发','warn'], issuing:['签发中','warn'], expiring:['即将到期','warn'], expired:['已过期','bad'],
  waiting_dns:['等待 DNS','warn'], processing:['处理中','warn'], failed:['失败','bad'], revoked:['已撤销'], canceled:['已取消'],
  synced:['已同步','ok'], blocked:['同步受阻','warn'], unverified:['来源待确认','warn'], paused:['已暂停'],
  detached:['已解除关联'], disabled:['未启用同步'], deleted:['已删除'], offline:['节点离线','warn'],
  unsupported:['不支持','warn'], invalid:['无效','bad'],
};
const certStatus = value => statusBadge(...(Object.hasOwn(certStates,value) ? certStates[value] : ['未知']));
const sourceName = value => ({ acme: "ACME", import: "导入", "self-signed": "自签", caddy: "Caddy", node: "节点证书" })[value] || value;

export async function certificatesPage(ctx) {
  let resource = { items: [] }, loaded = false, readFailed = false, currentTab = 'list';
  const columns = ['名称 / 域名','来源节点','签发方式','归属','状态','到期时间','操作'];
  const results = node('div', {className:'a-certificate-inventory'}, loadingTable(columns, '证书'));
  const search = field("搜索证书", "search", "", { type: "search", "aria-label": "搜索证书", placeholder: "证书名称、域名、来源或节点" });
  const nameFor = (id,name) => id || name ? nodeName(ctx, {id:id || '',name:name || id,...(!id?{region_code:''}:{})}) : '—';
  let selectedStatus = 'all', expanded = '', bindingRead = 0, bindingRows = null, bindingError = '';
  const stats = summaryStrip([['all','全部证书'],['valid','有效','ok'],['expiring','30 天内到期','warn'],['failed','签发失败','bad']], status => {
    selectedStatus = status;
    if (currentTab !== 'list') tabs.querySelector('[data-panel-tab="list"]').click();
    draw();
  });
  function classify(cert) {
    if (cert.status === 'failed') return 'failed';
    const expiry = Date.parse(cert.not_after);
    if (cert.status === 'revoked' || !Number.isFinite(expiry) || expiry <= Date.now()) return '';
    return expiry - Date.now() <= 30*86400_000 ? 'expiring' : 'valid';
  }
  let bindingsController;
  async function expandBindings(id) {
    bindingsController?.abort();
    expanded = expanded === id ? '' : id;
    const sequence = ++bindingRead;
    bindingRows = null; bindingError = ''; draw();
    if (!expanded) return;
    bindingsController = new AbortController();
    const signal = AbortSignal.any([ctx.signal, bindingsController.signal]);
    const finish = beginRead(ctx, '部署绑定', results.querySelector('.a-expanded-detail'), {signal});
    try {
      const detail = await ctx.api('/certificates/'+pathID(id), {signal});
      if (!ctx.current() || bindingRead !== sequence) return;
      bindingRows = list(detail.bindings);
    } catch (error) {
      if (!ctx.current() || bindingRead !== sequence) return;
      bindingError = error.message;
      ctx.announce(bindingError, 'error');
    } finally { finish(); }
    draw();
  }
  let modalRead = 0, accountManager;
  let listRead = 0;
  async function reload() {
    const request = ++listRead;
    const value = await ctx.api("/certificates");
    if (!ctx.current() || request !== listRead) return;
    resource = value;
    loaded = true;
    readFailed = false;
    draw(true);
    syncCreate();
  }
  // A confirmed write must not become a failed mutation if a subsequent
  // read fails. Keep independent reads independent, including grant changes.
  async function afterWrite(message, reads) {
    if (!ctx.current()) return;
    const dismiss = ctx.announce(message);
    const names = Object.keys(reads);
    const results = await Promise.allSettled(names.map(name => reads[name]()));
    const failed = names.filter((_, index) => {
      const result = results[index];
      return result.status === 'rejected' && result.reason?.name !== 'AbortError' && !result.reason?.intentionalCancellation;
    });
    if (failed.length && ctx.current()) {
      dismiss?.();
      ctx.announce(`${message}，${failed.join('、')}刷新失败`, 'warn');
    }
  }
  const run = (control, action) => ctx.mutate(control, action);
  async function readOnly(control, action) {
    if (control?.disabled) return;
    if (control) control.disabled = true;
    try { await action(); }
    catch (error) { if (ctx.current() && error.name !== 'AbortError') ctx.announce(error.message, 'error'); }
    finally { if (control?.isConnected) control.disabled = false; }
  }
  function pairFields() {
    return [
      field("证书链 PEM", "certificate", "", { multiline: 8, required: true, spellcheck: false }),
      field("私钥 PEM", "private_key", "", { multiline: 8, required: true, spellcheck: false, autocomplete: "off" }),
    ];
  }
  async function issue(path, payload, renewal = '') {
    function confirmed(receipt, id) {
      if (receipt?.operation_id !== id || !receipt.certificate_id) return;
      if (renewal && receipt.certificate_id !== renewal) return;
      if ((renewal || payload.source === 'acme') && !receipt.order_id) return;
      return {id:receipt.certificate_id};
    }
    return submitWithReceipt(ctx, `certificate.${renewal || 'create'}`,
      async (operation_id, signal) => {
        const result = await ctx.api(path, {method:'POST', signal, body:{...payload, operation_id}});
        return renewal ? confirmed(result, operation_id) : result;
      },
      async id => confirmed(await ctx.api(`/certificate-operations/${id}`, {signal:receiptSignal(ctx)}), id));
  }
  async function create(source) {
    const kind = field('签发方式', '', source === 'acme' ? 'dns' : source, {options:[
      ['dns', 'ACME · DNS-01'], ['http', 'ACME · HTTP-01'], ['import', '上传 PEM'], ['self-signed', '自签'],
    ]});
    const modes = segmentedField(kind, '签发方式');
    const kindInput = kind.querySelector('select');
    const accountField = field('ACME 账号', 'account_id', '', {required:true, options:[['', '选择 ACME 账号']]});
    const method = field('DNS 验证', 'method', 'dns-api', {options:[['dns-api', 'DNS API'], ['dns-manual', '手动添加 TXT 记录']]});
    const dns = field('DNS 凭据账号', 'dns_account_id', '', {required:true, options:[['', '选择 DNS 账号']]});
    const host = resourceField('HTTP-01 认证节点', 'agent_id', '', {required:true, options:[['', '选择节点']]});
    const autoRenew = field('自动续期', 'auto_renew', false, {type:'checkbox', role:'switch'});
    const domains = field('证书覆盖域名（SAN）', 'domains', '', {multiline:3, required:true, hint:'每行一个域名'});
    const keyType = field('密钥类型', 'key_type', 'ecdsa256', {options:[['ecdsa256','ECDSA P-256'],['ecdsa384','ECDSA P-384'],['rsa2048','RSA 2048'],['rsa4096','RSA 4096']]});
    const days = field('有效天数', 'days', 365, {type:'number', min:1, max:3650, required:true});
    const pair = pairFields();
    const form = ctx.form([kind, node('div', {className:'a-form-grid a-certificate-fields'},
      field('名称', 'name', '', {required:true, maxlength:100}), keyType, accountField, method, host, dns, days, domains, pair, autoRenew)],
    '申请证书', async (values, element) => {
      const type = kindInput.value, acme = type === 'dns' || type === 'http';
      const validation = type === 'http' ? 'http-01' : values.method;
      const payload = { name: values.name, source: acme ? 'acme' : type,
        ...(type === 'import' ? {certificate:values.certificate, private_key:values.private_key} : {
          domains: values.domains.split(/[\s,，]+/).filter(Boolean), key_type: values.key_type,
          ...(acme ? {method:validation, account_id:values.account_id, dns_account_id:validation === 'dns-api' ? values.dns_account_id : '',
            agent_id:type === 'http' ? values.agent_id : '', auto_renew:validation !== 'dns-manual' && element.elements.auto_renew.checked} : {days:Number(values.days)}),
        }),
      };
      const certificate = await issue('/certificates', payload);
      if (!ctx.current()) return;
      const openDetail = box.open;
      box.close();
      if (openDetail) detail(certificate.id);
      await afterWrite(acme ? '证书申请已提交' : '证书已保存', {列表:reload});
    });
    form.dataset.sensitive = '';
    const box = ctx.dialog('新建证书', form, {size:'md', fixedFooter:true, surface:'a-certificate-create'});
    const local = dialogContext(ctx, box);
    const fill = (root, items, placeholder, isNode = false) => {
      const control = root.querySelector('select'), old = control.value;
      control.replaceChildren(control.querySelector('button'), node('option', {value:''}, placeholder),
        ...items.map(item => node('option', {value:item.id}, isNode ? nodeName(ctx,item) : item.name)));
      if (items.some(item => item.id === old)) control.value = old;
    };
    let accountsReady = false, nodesReady = false, startedAccounts = false, startedNodes = false;
    const accountRead = readRegion(local, '证书账号', signal => local.api('/certificate-accounts', {signal}), value => {
      const items = list(value);
      fill(accountField, items.filter(item => item.kind === 'acme'), '选择 ACME 账号');
      fill(dns, items.filter(item => item.kind === 'dns'), '选择 DNS 账号');
      accountsReady = true; drawMode();
    }, {clear() { accountsReady = false; fill(accountField, [], '账号不可用'); fill(dns, [], '账号不可用'); drawMode(); }});
    const nodeRead = readRegion(local, '认证节点', signal => local.api('/certificate-http-nodes', {signal}), value => {
      fill(host, list(value), '选择节点', true); nodesReady = true; drawMode();
    }, {clear() { nodesReady = false; fill(host, [], '节点不可用'); drawMode(); }});
    const accountStatus = node('div', {}, accountRead.element), nodeStatus = node('div', {}, nodeRead.element);
    form.querySelector('.a-form-fields').prepend(accountStatus, nodeStatus);
    function show(root, visible, enabled = true) {
      root.hidden = !visible;
      root.querySelector('input, select, textarea').disabled = !visible || !enabled;
    }
    function drawMode() {
      const type = kindInput.value, acme = type === 'dns' || type === 'http', automated = method.querySelector('select').value === 'dns-api';
      form.dataset.certificateForm = acme ? 'acme' : type;
      show(accountField, acme, accountsReady); show(method, type === 'dns'); show(dns, type === 'dns' && automated, accountsReady);
      show(host, type === 'http', nodesReady); show(autoRenew, acme && (type === 'http' || automated));
      show(days, type === 'self-signed'); show(domains, type !== 'import'); show(keyType, type !== 'import');
      pair.forEach(field => show(field, type === 'import'));
      accountStatus.hidden = !acme; nodeStatus.hidden = type !== 'http';
      const submit = form.querySelector('[type=submit]');
      submit.textContent = acme ? '申请证书' : '保存证书'; submit.disabled = acme && (!accountsReady || type === 'http' && !nodesReady);
      if (acme && !startedAccounts) { startedAccounts = true; void accountRead.load(); }
      if (type === 'http' && !startedNodes) { startedNodes = true; void nodeRead.load(); }
      modes.sync();
      kind.querySelector('[aria-pressed="true"]')?.scrollIntoView({ block:'nearest', inline:'nearest', container:'nearest' });
    }
    kindInput.addEventListener('change', drawMode); method.addEventListener('change', drawMode);
    drawMode();
  }
  function detail(id) {
    let data, active = 'orders';
    const placeholder = skeletonBlock(5);
    placeholder.dataset.readPlaceholder = '';
    const detailView = stack(placeholder);
    const body = stack(detailView);
    const box = ctx.dialog('证书详情', body, { size:'lg', surface:'a-cert-detail' });
    box.dataset.certificateId = id;
    const local = dialogContext(ctx, box);
    function pollDelay() {
      // Shared access can be revoked even when all orders are idle.
      // Terminal orders may still have pending DNS or HTTP cleanup.
      const busy = !data?.certificate.owned || ['queued','pending','issuing','processing','retrying'].includes(data.certificate.status) ||
        list(data.orders).some(order => order.stage === 'cleanup' || !['succeeded','failed','canceled'].includes(order.status));
      return busy ? 3000 : 15000;
    }
    const poller = createPoller({
      visibleSignal: local.signal, isActive: local.current,
      run: poll, coalesce: false, delay: pollDelay,
    });
    let pending;
    async function read({ fresh = false } = {}) {
      if (!local.current()) return;
      poller.checkDeadline();
      if (pending && !fresh) return pending;
      const work = readDetail(fresh).finally(() => {
        if (pending === work) { pending = null; poller.start(); }
      });
      pending = work;
      return work;
    }
    async function readDetail(fresh) {
      const sequence = ++modalRead;
      try {
        const next = await local.api(`/certificates/${pathID(id)}`, { fresh });
        if (!local.current() || sequence !== modalRead) return;
        const previous = data?.certificate;
        const cert = next.certificate;
        if (previous && ['owned','source','method','auto_renew'].some(key => previous[key] !== cert[key])) {
          box.querySelector('.a-action-menu:popover-open')?.hidePopover();
        }
        data = next;
        box.querySelector('h2').textContent = cert.name || '证书详情';
        drawDetail();
      } catch (error) {
        if (sequence === modalRead) poller.defer(error);
        if (ctx.current() && box.open && sequence === modalRead && [401, 403, 404].includes(error.status)) {
          box.close(); resource = { items: [] }; draw();
          void reload().catch(failure => { if (ctx.current() && failure.name !== 'AbortError') ctx.announce(failure.message, 'error'); });
        }
        throw error;
      }
    }
    function drawDetail() {
      const certificate = data.certificate;
      const owned = certificate.owned;
      const control = (label, suffix, method, body, confirmText) => button(label, async event => {
        const button = event.currentTarget;
        if (confirmText && !await ctx.confirm(confirmText, label, {tone:method==='DELETE'?'danger':undefined,facts:[['证书',certificate.name],['域名',list(certificate.domains).join(' · ')]]})) return;
        if (!ctx.current() || !box.open) return;
        await run(button, async () => {
          const controls = [...box.querySelectorAll('[data-certificate-action]')].filter(control => control !== button);
          const disabled = controls.map(control => control.disabled);
          controls.forEach(control => { control.disabled = true; });
          try {
            const path = `/certificates/${pathID(id)}${suffix}`;
            if (suffix === '/renew') await issue(path, {}, id);
            else await ctx.api(path, { method, body });
            if (!ctx.current() || !box.open) return;
            if (method === "DELETE" && !suffix) {
              box.close();
              await afterWrite('证书已删除', {列表:reload});
              return;
            }
            await afterWrite('操作已提交', {详情:() => read({fresh:true}), 列表:reload});
          } finally {
            controls.forEach((control, index) => { if (control.isConnected) control.disabled = disabled[index]; });
          }
        });
      }, { 'data-certificate-action':suffix || 'delete', tone:method === 'DELETE' ? 'danger' : suffix === '/renew' ? 'primary' : '' });
      const acme = owned && certificate.source === 'acme';
      const automatic = acme && certificate.method !== 'dns-manual';
      const more = owned && actionMenu('更多证书操作', [
        automatic && control(certificate.auto_renew ? '关闭自动续期' : '启用自动续期', '/auto-renew', 'PUT', { enabled:!certificate.auto_renew }),
        button('替换证书', () => {
          const form = ctx.form(pairFields(), "保存替换", async values => {
            await ctx.api(`/certificates/${pathID(id)}/replace`, { method: "POST", body: values });
            replace.close();
            await afterWrite('证书已替换', {详情:() => read({fresh:true}), 列表:reload});
          });
          form.dataset.sensitive = "";
          const replace = ctx.dialog("替换证书", form);
        }),
        control('删除证书', '', 'DELETE', undefined, '删除此证书及其历史记录？正在使用的证书可能无法删除。'),
      ]);
      if (more && box.querySelector('.a-cert-tools [aria-expanded=true]') && box.querySelector('.a-action-menu:popover-open')) {
        more.setAttribute('aria-expanded', 'true');
      }
      const tools = actions(
        button('刷新', event => void readOnly(event.currentTarget, read), { 'data-certificate-refresh':id }),
        certificate.version > 0 && node('a', {className:'a-button', href:`/api/v1/certificates/${pathID(id)}/public-chain`, download:''}, '下载公开证书链'),
        acme && control('立即续期', '/renew', 'POST', undefined, '提交证书续期申请？'), more);
      tools.classList.add('a-cert-tools');
      const challengeDetails = order => stack(...list(order.challenges).map(challenge => node("div", { className: "a-dialog-section a-stack" },
        node("div", { className: "a-dialog-section-head" },
          node("h3", {}, challenge.domain),
          actions(badge(challenge.type), challenge.status === "pending" ? statusBadge("等待验证", "warn") : certStatus(challenge.status))),
        stack(muted("记录名称"), code(challenge.name)), stack(muted("记录值"), code(challenge.value)))));
      const orders = () => stack(table(["创建时间", "状态", "阶段", "错误", "操作"], list(data.orders).map(order => {
        const presentation = certificateOrderPresentation(order, date);
        return [
          date(order.created_at), statusBadge(presentation.label, presentation.tone), presentation.info,
          stack(presentation.error && node("span", { className: "a-inline-diagnostic" }, presentation.error), presentation.cleanupError && node("span", { className: "a-inline-diagnostic warn" }, presentation.cleanupError)),
          actions(list(order.challenges).length > 0 && order.status !== "waiting_dns" && button("查看认证记录", () => ctx.dialog("域名认证记录", challengeDetails(order), { size:"lg" })),
            owned && order.status === "waiting_dns" && control("继续认证", `/orders/${pathID(order.id)}/continue`, "POST"),
            owned && !["succeeded", "failed", "canceled"].includes(order.status) && control("取消订单", `/orders/${pathID(order.id)}`, "DELETE", undefined, "取消此签发订单？")),
        ];
      }), { label: "签发订单" }), ...list(data.orders).filter(order => order.status === "waiting_dns").map(challengeDetails));
      const bindings = () => table(["节点", "配置", "用户", "内核", "状态", "保存时间"], list(data.bindings).map(binding => [
        nameFor(binding.agent_id,binding.agent_name), binding.config_name || binding.config_id, binding.username || "管理员",
        binding.engine, certStatus(binding.status), date(binding.saved_at),
      ]), { label: "证书绑定" });
      const grants = () => stack(
        table(["用户名", "操作"], list(data.grants).map(grant => [grant.username,
          control("撤销", "/grants", "DELETE", { username: grant.username }, "撤销后停止分发与同步，现有部署保留。确定撤销？")])),
        actions(button("授权使用", () => {
          const form = ctx.form([field("用户名", "username", "", { required: true })], "保存授权", async values => {
            await ctx.api(`/certificates/${pathID(id)}/grants`, { method: "POST", body: values });
            grantDialog.close();
            await afterWrite('证书授权已保存', {详情:() => read({fresh:true})});
          });
          form.dataset.certificateGrant = id;
          const grantDialog = ctx.dialog("证书使用授权", form);
        }, { "data-certificate-grant-open": id })));
      const history = () => table(['保存时间', '有效期截止', '状态'], list(data.versions).map(version => [
        date(version.saved_at || version.created_at), date(version.not_after), version.version === certificate.version ? statusBadge('当前', 'ok') : '历史证书',
      ]), {label:'证书历史'});
      const sections = [
        ['orders', '申请与续期记录', orders], ['bindings', '部署绑定', bindings],
        ...(owned ? [['grants', '证书使用授权', grants]] : []), ['history', '证书历史', history],
      ];
      const [key, title, records] = sections.find(([key]) => key === active) || sections[0];
      active = key;
      const tabs = panelNavigation('证书详情分区', sections.map(([key, label]) => [key, label]), next => {
        if (active !== next) { active = next; drawDetail(); }
      });
      tabs.element.className = 'a-view-control a-panel-segments a-cert-tabs';
      tabs.select(active);
      const domains = list(certificate.domains);
      const facts = [
        ['域名', domains.length && domains.map(domain => node('span', {className:'a-cert-domain'}, domain))], ['密钥类型', certificate.key_type],
        ...(certificate.not_before ? [['有效期开始', date(certificate.not_before)]] : []),
        ['有效期截止', date(certificate.not_after)], ['保存时间', date(certificate.saved_at || certificate.created_at)],
        ...(automatic ? [['自动续期', certificate.auto_renew ? '已开启' : '已关闭']] : []),
      ];
      if (['caddy','node'].includes(certificate.source)) facts.push(
        ['来源节点', nameFor(certificate.agent_id, certificate.source_agent)], ['续期管理方', certificate.source === 'node' ? '原有方式续期' : 'Caddy 自动续期'],
        ['同步状态', certStatus(certificate.sync_status)], ['最近成功同步', date(certificate.last_synced)],
        ['信任来源', ({'system-trusted':'受信任 CA','self-signed':'自签来源',untrusted:'未受信任 / 测试 CA'})[certificate.environment] || '待核验']);
      if (certificate.fingerprint) facts.push(['指纹', node('code', {}, certificate.fingerprint)]);
      const fresh = stack(
        node('div', {className:'a-cert-toolbar'}, actions(certStatus(certificate.status), badge(sourceName(certificate.source)), badge(owned ? '自有证书' : '获授权使用')), tools),
        certificate.error && notice(certificateOrderDiagnostic(certificate.error)),
        node('dl', {className:'a-cert-summary'}, facts.map(([label, value]) => node('div', { 'data-cert-fact': label }, node('dt', {}, label), node('dd', {}, value || '—')))),
        node('section', {className:'a-cert-records'}, tabs.element,
          node('div', {role:'region', 'aria-label':title, 'data-cert-records':active, 'data-refresh-key':active}, records())),
      );
      patch(detailView, fresh);
    }
    const initialRead = readRegion(local, '证书详情', read, () => {}, {view:detailView});
    body.prepend(initialRead.element);
    async function poll() {
      if (!ctx.current() || !box.open) return;
      if (document.querySelector("dialog[open]:last-of-type") !== box || document.querySelector("[aria-busy=true]")) return;
      try {
        await read();
      } catch (error) {
        // A transient failure keeps the current detail until the next tick.
        // Permission failures clear it inside read(), including manual reads.
      }
    }
    // Grant forms remain stable; the refresh control also updates every order.
    void initialRead.load();
  }
  function accounts() {
    if (accountManager?.box.open) return accountManager.refresh();
    let nodes = [], nodesReady = false;
    const accountRows = loadingTable(['名称', '类型', 'CA / DNS 服务商', '操作'], '证书账号');
    const grantRows = loadingTable(['节点', '用户', '域名', '操作'], 'HTTP-01 授权');
    const target = resourceField('自有节点', 'agent_id', '', { required: true, disabled: true, options: [['', '正在读取节点…']] });
    const form = ctx.form([target, field('用户名', 'username', '', { required: true }), field('域名', 'domain', '', { required: true })], '授权 HTTP-01', async values => {
      if (!nodesReady) return;
      await local.api('/certificate-http-grants', { method: 'POST', body: values });
      if (!local.current()) return;
      await grantRead.load(); ctx.announce('HTTP-01 授权已保存');
    });
    const submit = form.querySelector('[type=submit]'); submit.disabled = true;
    const body = stack(
      node('div', { className: 'a-dialog-section a-stack' },
        node('div', { className: 'a-dialog-section-head' }, node('h3', {}, '证书账号'), actions(button('添加 ACME 账号', () => accountForm('acme')), button('添加 DNS 账号', () => accountForm('dns'), { 'data-certificate-new-dns': '' }))),
        accountRows),
      node('div', { className: 'a-dialog-section a-stack' },
        node('div', { className: 'a-dialog-section-head' }, node('h3', {}, 'HTTP-01 授权')),
        grantRows, form));
    document.querySelectorAll('dialog[data-certificate-accounts]').forEach(box => box.close());
    const box = ctx.dialog('证书账号与认证授权', body, { size:"lg" }); box.dataset.certificateAccounts = '';
    const local = dialogContext(ctx, box);
    const accountRead = readRegion(local, '证书账号', signal => local.api('/certificate-accounts', { signal }), items => {
      accountRows.updateRows(list(items).map(account => [account.name, account.kind === 'acme' ? 'ACME' : 'DNS', ({ cloudflare: 'Cloudflare', alidns: '阿里云 DNS', dnspod: 'DNSPod', letsencrypt: "Let's Encrypt", 'letsencrypt-staging': "Let's Encrypt 测试环境", zerossl: 'ZeroSSL' })[account.ca || account.provider] || account.ca || account.provider,
        actions(account.kind === 'dns' && button('检查连接', event => void run(event.currentTarget, async () => { await local.api(`/certificate-accounts/${pathID(account.id)}/check`, { method: 'POST' }); ctx.announce('DNS 读取连接正常'); })),
          account.kind === 'dns' && button('更新凭据', () => accountForm('dns', account)), button('删除', async event => {
            const control = event.currentTarget;
            if (!await ctx.confirm(`删除账号“${account.name}”？`, '删除证书账号', {tone:'danger',facts:[['账号',account.name],['类型',account.kind]]}) || !local.current()) return;
            await run(control, async () => { await local.api(`/certificate-accounts/${pathID(account.id)}`, { method: 'DELETE' }); await accountRead.load(); });
          }, { tone: 'danger' }))]));
    }, { view:accountRows, clear: () => accountRows.updateRows([]) });
    let grants = [];
    const drawGrants = () => grantRows.updateRows(grants.map(grant => [nameFor(grant.agent_id,nodes.find(item=>item.id===grant.agent_id)?.name), grant.username, grant.domain,
      button('撤销', async event => {
        const control = event.currentTarget;
        if (!await ctx.confirm('撤销此域名的 HTTP-01 认证权限？', '撤销授权', {tone:'danger',facts:[['节点',nameFor(grant.agent_id,nodes.find(item=>item.id===grant.agent_id)?.name)],['域名',grant.domain],['用户',grant.username]]}) || !local.current()) return;
        await run(control, async () => { await local.api('/certificate-http-grants', { method: 'DELETE', body: grant }); await grantRead.load(); });
      }, { tone: 'danger' })]));
    const grantRead = readRegion(local, 'HTTP-01 授权', signal => local.api('/certificate-http-grants', { signal }), value => { grants = list(value); drawGrants(); }, { view:grantRows, clear() { grants = []; drawGrants(); } });
    const nodeRead = readRegion(local, '认证节点', signal => local.api('/certificate-http-nodes', { signal }), value => {
      nodes = list(value); nodesReady = true;
      const input = target.querySelector('select'), selected = input.value;
      input.replaceChildren(input.querySelector('button'), node('option', { value: '' }, '选择节点'), ...nodes.filter(item => item.owned).map(item => node('option', { value: item.id }, nodeName(ctx,item))));
      input.value = nodes.some(item => item.owned && item.id === selected) ? selected : ''; input.disabled = submit.disabled = false;
      if (grantRead.ready) drawGrants();
    }, { clear() { nodes = []; nodesReady = false; target.querySelector('select').disabled = submit.disabled = true; } });
    body.prepend(accountRead.element, grantRead.element, nodeRead.element);
    const refresh = () => Promise.all([accountRead.load(), grantRead.load(), nodeRead.load()]);
    accountManager = {box, refresh};
    box.addEventListener('close', () => {
      if (accountManager?.box === box) accountManager = null;
      if (ctx.current() && currentTab === 'accounts') subviews.select('accounts', list(resource.items), true);
    }, {once:true});
    void refresh();
  }
  function accountForm(kind, account = null) {
    const provider = field("DNS 服务商", "provider", account?.provider || "cloudflare", { options: [["cloudflare", "Cloudflare"], ["alidns", "阿里云 DNS"], ["dnspod", "DNSPod"]], disabled: Boolean(account) });
    const credentials = ["token", "access_key_id", "access_key_secret", "secret_id", "secret_key"].map(name => {
      const label = ({ token: "API Token", access_key_id: "Access Key ID", access_key_secret: "Access Key Secret", secret_id: "Secret ID", secret_key: "Secret Key" })[name];
      return field(label, name, "", { type: "password", autocomplete: "new-password" });
    });
    const sync = () => {
      const selected = provider.querySelector("select").value;
      credentials.forEach(control => {
        const name = control.querySelector("input").name;
        const relevant = selected === "cloudflare" ? name === "token" : selected === "alidns" ? name.startsWith("access_key") : name.startsWith("secret_");
        ctx.visible(control, relevant);
        control.querySelector("input").required = relevant;
        control.querySelector("input").disabled = !relevant;
      });
    };
    provider.querySelector("select").addEventListener("change", sync);
    sync();
    const form = ctx.form([
      field("名称", "name", account?.name || "", { required: true }),
      kind === "acme" ? [
        field("CA", "ca", "letsencrypt-staging", { options: [["letsencrypt-staging", "Let's Encrypt 测试环境"], ["letsencrypt", "Let's Encrypt"], ["zerossl", "ZeroSSL"]] }),
        field("邮箱", "email", "", { type: "email", required: true }),
        field("EAB ID", "eab_id", "", { autocomplete: "off" }),
        field("EAB Key", "eab_key", "", { type: "password", autocomplete: "new-password" }),
        field("同意所选 CA 的服务条款", "accept_terms", false, { type: "checkbox", required: true }),
      ] : [provider, credentials],
    ], "保存账号", async (values, element) => {
      const payload = { name: values.name, kind,
        ...(kind === "acme" ? { ca: values.ca, email: values.email, eab_id: values.eab_id, eab_key: values.eab_key, accept_terms: element.elements.accept_terms.checked } :
          { provider: account?.provider || values.provider, credentials: Object.fromEntries(["token", "access_key_id", "access_key_secret", "secret_id", "secret_key"].filter(key => values[key]).map(key => [key, values[key]])) }),
      };
      await ctx.api(account ? `/certificate-accounts/${pathID(account.id)}/credentials` : "/certificate-accounts", { method: account ? "PUT" : "POST", body: account ? { name: payload.name, credentials: payload.credentials } : payload });
      box.close();
      ctx.announce("证书账号已保存");
      await accounts();
    });
    if (kind === "acme") {
      const syncEAB = () => {
        const required = form.elements.ca.value === "zerossl" || Boolean(form.elements.eab_id.value || form.elements.eab_key.value);
        form.elements.eab_id.required = required;
        form.elements.eab_key.required = required;
      };
      form.elements.ca.addEventListener("change", syncEAB);
      form.elements.eab_id.addEventListener("input", syncEAB);
      form.elements.eab_key.addEventListener("input", syncEAB);
      syncEAB();
    }
    form.dataset.sensitive = "";
    form.dataset.certificateAccount = kind;
    const box = ctx.dialog(account ? "更新 DNS 凭据" : `添加 ${kind === "acme" ? "ACME" : "DNS"} 账号`, form);
  }
  function sources() {
    const records = loadingTable(['节点', '域名', '内核', '状态', '最近同步', '操作'], '节点证书来源', {rowKey:row => row.id});
    const content = stack(records);
    const box = ctx.dialog('节点证书来源', content, { size:"lg" });
    box.dataset.certificateSources = '';
    const local = dialogContext(ctx, box);
    const sourceRead = readRegion(local, '节点证书来源', signal => local.api('/certificate-managed-sources', { signal }), value => {
      const sourceItems = list(value);
    records.updateRows(sourceItems.map(source => Object.assign([
      nameFor(source.agent_id,source.agent_name), source.domain, source.engine, certStatus(source.status), date(source.last_synced),
      actions(source.certificate_id && button('查看证书', event => void readOnly(event.currentTarget, () => detail(source.certificate_id)), { 'data-certificate-detail': source.certificate_id }),
        source.status === 'unsupported' && muted('升级节点 Agent 后重试'),
        source.error && node('span', { className: 'a-inline-diagnostic' }, source.error),
        ...(source.status === 'available' ? ['enroll'] : ['unsupported','deleted'].includes(source.status) ? [] : [source.status === 'paused' || source.status === 'detached' ? 'resume' : 'pause', 'detach']).map(action => button(({ enroll: "接入", detach: "解除关联", resume: "恢复同步", pause: "暂停同步" })[action], async event => {
        const control = event.currentTarget;
        const message = action === "detach" ? "停止自动导入和同步？现有证书与绑定保留。" : "接入后同步节点证书，原有 TLS 配置保持不变，确定继续？";
        if (!await ctx.confirm(message, "更新证书来源", {tone:action==="detach"?"danger":undefined,facts:[["节点",nameFor(source.agent_id,source.agent_name)],["域名",source.domain]]}) || !ctx.current()) return;
        await run(control, async () => {
          await ctx.api(`/certificate-managed-sources/${pathID(source.id)}`, { method: "PUT", body: { action } });
          await afterWrite('证书来源已更新', {列表:reload, 来源:sourceRead.load});
        });
      }, { "data-certificate-source": source.id, "data-certificate-source-action": action }))),
    ], {id:source.id})));
    }, { view:records, clear: () => records.updateRows([]) });
    content.prepend(sourceRead.element); void sourceRead.load();
  }
  function draw(refresh = false) {
    if (!loaded || readFailed) return;
    const q = search.querySelector("input").value.toLowerCase();
    const scope = list(resource.items).filter(cert => [cert.name, cert.source_agent, cert.agent_name, sourceName(cert.source), ...(cert.domains || [])].join(' ').toLowerCase().includes(q));
    stats.update({all:scope.length,...Object.fromEntries(['valid','expiring','failed'].map(state=>[state,scope.filter(item=>classify(item)===state).length]))},selectedStatus);
    const visible = scope.filter(cert => selectedStatus === 'all' || classify(cert) === selectedStatus);
    subviews.select(currentTab, list(resource.items), refresh === true);
    const records = visible.map(cert => {
      const domains = list(cert.domains).join(' · ');
      const row = [node('span',{className:'a-record-line',title:[cert.name,domains].filter(Boolean).join(' · ')}, node('strong',{},cert.name), domains && domains !== cert.name && muted(domains)),
        nameFor(cert.agent_id,cert.agent_name || cert.source_agent), sourceName(cert.source), cert.owned?'自有':'共享授权', certStatus(cert.status), date(cert.not_after),
        actions(button('部署绑定',()=>void expandBindings(cert.id),{'aria-expanded':String(expanded===cert.id)}),
        button('详情',event=>void readOnly(event.currentTarget,()=>detail(cert.id)),{'data-certificate-detail':cert.id}))];
      row.id = cert.id;
      return row;
    });
    patch(results,node('div',{className:'a-certificate-inventory'},table(columns,records,{
      label:'证书', rowKey:row=>row.id, afterRow:row=>{
        if (row.id !== expanded) return null;
        const body = bindingError ? actions(button('重试',()=>{expanded='';void expandBindings(row.id);}))
          : bindingRows ? table(['部署节点','配置','内核','状态'],bindingRows.map(item=>[
            nameFor(item.agent_id,item.agent_name),item.config_name || item.config_id,item.engine,certStatus(item.status),
          ]),{label:'部署绑定',emptyText:'暂无部署绑定'}) : skeletonBlock();
        return node('tr',{className:'a-expanded-detail','data-refresh-key':row.id+'-bindings'},node('td',{colspan:7},body));
      },
    })));
  }
  const subviews = certificateViews(ctx, {nameFor, certStatus, detail});
  const initialRead = readRegion(ctx, '证书', reload, () => {}, {
    view: results, retry: 'initial',
    clear() {
      bindingsController?.abort();
      bindingRead++;
      expanded = '';
      bindingRows = null;
      resource = { items: [] };
      stats.update({all:0, valid:0, expiring:0, failed:0}, selectedStatus);
      subviews.select(currentTab, [], true);
      syncCreate();
      readFailed = true;
      results.firstElementChild.updateRows([], false, true);
    },
  });
  bindPreferenceFields(ctx, "certificates", [search], { restore: draw });
  search.querySelector("input").addEventListener("input", draw);
  const accountButton = () => button("账号与认证授权", event => void readOnly(event.currentTarget, accounts), { "data-certificate-accounts-open": "" });
  const ordered = stack(), bound = stack();
  for (const view of [ordered, bound, subviews.accountCards]) view.classList.add('a-certificate-section');
  const sections = [
    ['list', '证书列表', section(null, [results, initialRead.element])],
    ['orders', '申请与续期记录', section('申请与续期记录', ordered)],
    ['accounts', '证书账号与 DNS 凭据', section('证书账号与 DNS 凭据', subviews.accountCards, accountButton())],
    ['bindings', '部署绑定', section('部署绑定', bound)],
  ];
  const createButton = source => button(source === "acme" ? "申请证书" : source === "import" ? "导入证书" : "自签证书",
    () => void create(source).catch(error => { if (ctx.current() && error.name !== "AbortError") ctx.announce(error.message, "error"); }),
    { "data-certificate-create": source, disabled: !resource.encryption_ready, tone: source === "acme" ? "primary" : "", ...(source === "acme" ? { glyph: "plus" } : {}) });
  const applyButton = createButton("acme");
  ctx.pageActions(applyButton);
  const tools = filterbar(search, actions(
    button("节点证书来源", event => void readOnly(event.currentTarget, sources), { "data-certificate-sources-open": "" }),
    ...["import", "self-signed"].map(createButton)));
  tools.classList.add('a-compact-filters');
  const tabs = panelSections(ctx, 'certificates', '证书分区', sections, id => {
    currentTab = id;
    tools.hidden = id !== 'list';
    if (id === 'orders' || id === 'bindings') (id === 'orders' ? ordered : bound).append(subviews.view);
    subviews.select(id, list(resource.items));
  });
  const content = stack(node('div', {className:'a-summary-toolbar'}, stats.element, tabs), tools, sections.map(([, , view]) => view));
  content.classList.add('a-certificate-page');
  const syncCreate = () => {
    applyButton.disabled = !resource.encryption_ready;
    content.querySelectorAll('[data-certificate-create]').forEach(control => { control.disabled = !resource.encryption_ready; });
  };
  void initialRead.load(); ctx.onRefresh(initialRead.load);
  return content;
}
