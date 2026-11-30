import { editInboundAccess } from './access-control.js';
import { loadingTable, preparedDialog, readRegion } from './loading.js';
import { nodeName, nodeDialogContext } from './node-region.js';
import { summaryStrip } from './summary-strip.js';
import { actions, badge, button, field, filterbar, list, muted, node, pathID, stack } from './ui.js';
import { resourceField } from './resource-picker.js';
import { bindPreferenceFields } from './preferences.js';
import { taskDetail } from './operations.js';

function policyText(entry) {
  if (entry.block_mainland_destination && entry.block_mainland_source) return '限制中国大陆目标与来源';
  if (entry.block_mainland_destination) return '限制中国大陆目标';
  if (entry.block_mainland_source) return '限制中国大陆来源';
  return '默认放行';
}

export function accessPoliciesPage(ctx) {
  const headers = ['所属节点', '入站标签', '内核', '当前访问策略', '状态', '操作'];
  const result = loadingTable(headers, '入站访问策略', { emptyText:'没有匹配的入站策略' });
  const search = field('搜索入站', 'search', '', {type:'search', placeholder:'搜索入站标签、内核或端口'});
  const picker = resourceField('所属节点', 'agent', '', { options:[['','全部节点']] });
  const select = picker.querySelector('select');
  const requested = new URLSearchParams(location.hash.split('?')[1]).get('agent') ||
    (location.hash.startsWith('#access-control-agent-') ? location.hash.slice('#access-control-agent-'.length) : '');
  select.value = requested;
  let selected = requested, active = 'all', entries = [], agents = new Map();
  const scopeInput = node('input',{type:'hidden',name:'scope',value:active});
  const preferences = bindPreferenceFields(ctx,'access-control',[picker,search,scopeInput],{
    explicit:requested ? ['agent'] : [],
    restore() {
      selected = select.value || requested; active = scopeInput.value || 'all';
      if (policiesRead.ready) { options(); draw(); }
    },
  });
  const stats = summaryStrip([['all','已配置入站'],['limited','启用限制'],['source','限制大陆来源']], key => { active = scopeInput.value = key; preferences.save({scope:key}); draw(); });
  const agentFor = entry => agents.get(entry.agent_id) || {id:entry.agent_id,name:entry.agent_name || entry.agent_id,status:entry.agent_status};
  const limited = entry => entry.block_mainland_destination || entry.block_mainland_source;
  function edit(entry) {
    const agent = agentFor(entry);
    return preparedDialog(nodeDialogContext(ctx,agent), '入站访问限制 · ' + entry.tag, ['禁止访问大陆目标','禁止大陆来源连接'], async local => {
      const [current, policies] = await Promise.all([
        local.api('/agents/' + pathID(entry.agent_id) + '/configs/' + pathID(entry.engine) + '/workspace'),
        local.api('/access-controls'),
      ]);
      if (!local.current()) return;
      const siblings = list(policies).filter(item => item.agent_id === entry.agent_id && item.engine === entry.engine);
      const fresh = siblings.find(item => item.tag === entry.tag && item.port === entry.port && item.config_id === current.config?.id && item.config_version === current.config?.version);
      if (!current.config?.id || !fresh || current.agent?.id !== entry.agent_id) throw new Error('入站配置已变化，请刷新后重新选择。');
      editInboundAccess(local, {agent:current.agent, engine:entry.engine, entry:fresh, siblings,
        async onSaved(saved, box) {
          box.close();
          ctx.announce('访问策略已保存，部署任务已提交');
          void policiesRead.load();
          if (saved.task?.id && ctx.can('tasks.read')) await taskDetail(nodeDialogContext(ctx,agent),saved.task.id);
        },
      });
    });
  }
  function draw() {
    const q = search.querySelector('input').value.trim().toLowerCase();
    const scope = entries.filter(entry => (!selected || entry.agent_id === selected) &&
      [entry.tag, entry.engine, entry.port, policyText(entry)].some(value => String(value ?? '').toLowerCase().includes(q)));
    stats.update({all:scope.length,limited:scope.filter(limited).length,source:scope.filter(entry => entry.block_mainland_source).length}, active);
    const rows = scope.filter(entry => active === 'all' || (active === 'source' ? entry.block_mainland_source : limited(entry)));
    result.updateRows(rows.map(entry => [
      nodeName(ctx, agentFor(entry)), stack(node('strong',{},entry.tag), muted('端口 ' + entry.port)),
      badge(entry.engine), policyText(entry), badge(limited(entry) ? '已启用' : '默认', limited(entry) ? 'ok' : ''),
      button(ctx.can('agent-config.write') && ctx.can('tasks.execute') && agentFor(entry).status === 'online' ? '编辑策略' : '查看策略', () => edit(entry)),
    ]));
  }
  function options(rosterReady = agentsRead.ready) {
    const available = new Map(agents);
    for (const entry of entries) {
      if (!available.has(entry.agent_id)) available.set(entry.agent_id,agentFor(entry));
    }
    if (selected && !requested && rosterReady && !available.has(selected)) {
      selected = ''; preferences.save({agent:''});
    }
    select.replaceChildren(select.querySelector('button'), node('option',{value:''},'全部节点'),
      ...Array.from(available.values(), a => node('option',{value:a.id,'data-status':a.status},nodeName(ctx,a))));
    if (selected && !available.has(selected)) select.append(node('option',{value:selected},'所选节点暂无入站'));
    select.value = selected;
  }
  const policiesRead = readRegion(ctx, '入站访问策略', signal => ctx.api('/access-controls',{signal}), value => {
    entries = list(value); options(); draw();
  }, {view:result, clear() { entries = []; options(); draw(); }});
  const agentsRead = readRegion(ctx, '节点信息', signal => ctx.api('/agents',{signal}), value => {
    agents = new Map(list(value).map(agent => [agent.id,agent]));
    if (policiesRead.ready) { options(true); draw(); }
  }, {clear() { agents.clear(); if (policiesRead.ready) { options(); draw(); } }});
  const load = () => Promise.all([policiesRead.load(),ctx.can('agents.read') && agentsRead.load()]);
  select.addEventListener('change', () => { selected = select.value; draw(); });
  search.querySelector('input').addEventListener('input', draw);
  ctx.onRefresh(load);
  void load();
  const page = stack(stats.element, filterbar(actions(picker,search)), policiesRead.element,ctx.can('agents.read') && agentsRead.element,result);
  page.classList.add('a-access-policies');
  return page;
}
