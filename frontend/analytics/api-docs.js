import { bindPreferenceFields } from "./preferences.js";
import { readRegion, skeletonBlock } from './loading.js';
import { panelNavigation } from './panel-layout.js';
import { node, stack, table, field, code, muted, button } from './ui.js';

const groups = [
  ['配置', /\/(?:configs|config-catalogs|templates|access-controls)(?:\/|$)/],
  ['节点与共享', /\/(?:agents|agent-access|agent-directory|ip-quality|system-tcp)(?:\/|$)/],
  ['任务与部署', /\/(?:tasks|deployments)(?:\/|$)/],
  ['证书', /\/certificate/],
  ['流量与日志', /\/(?:traffic|core-log|client-connections|metrics|panel-metrics|overview)/],
  ['客户端与订阅', /\/(?:client-access|substore-sync)/],
  ['设置与用户', /\/(?:settings|preferences|users|audit)/],
];
const groupOf = path => groups.find(([, pattern]) => pattern.test(path))?.[0] || '认证与接入';
const authentication = { public: '公开', session: '会话 / 环境令牌', session_or_api_key: '会话 / API 密钥', api_key: 'API 密钥', agent_signature: 'Agent 签名' };

export function apiDocsPage(ctx) {
  const skeleton = skeletonBlock(5);
  skeleton.dataset.readPlaceholder = '';
  const results = stack(skeleton);
  const search = field('搜索', 'api-filter', '', { placeholder: '用途、路径或方法' });
  const category = field('业务', 'api-group', '', { options: [['', '全部业务'], ...groups.map(([name]) => [name, name]), ['认证与接入', '认证与接入']] });
  let specification;
  const resolve = schema => schema?.$ref ? schema.$ref.split('/').slice(1).reduce((value, key) => value?.[key], specification) || {} : schema || {};
  const type = schema => {
    const value = resolve(schema);
    if (value.anyOf) return value.anyOf.map(type).join(' / ');
    return value.type === 'array' ? `${type(value.items)}[]` : value.type || 'object';
  };
  function schemaView(schema) {
    const value = resolve(schema);
    if (!value.properties) return code(JSON.stringify(value, null, 2));
    return table(['字段', '类型', '要求', '约束'], Object.entries(value.properties).map(([name, property]) => [
      name, type(property), (value.required || []).includes(name) ? '必填' : '可选',
      stack(property.description || '', resolve(property).enum?.join(' / ') || '',
        property.default !== undefined ? `默认：${property.default}` : '',
        property.maxLength ? `最多 ${property.maxLength} 字符` : ''),
    ]), { label: '请求字段', paginate: 0 });
  }
  const docSection = (title, content, subtitle) => node('section', { className: 'a-api-doc-section a-stack' },
    node('div', { className: 'a-api-doc-section-head' }, node('h3', {}, title), subtitle && muted(subtitle)), content);
  const disclosure = (title, content) => node('details', { className: 'a-disclosure' }, node('summary', {}, title), node('div', { className: 'a-disclosure-body a-stack' }, content));
  const opened = new Set();
  function operationDetails({ path, method, operation }, auth) {
    const parameters = operation.parameters || [];
    const body = operation.requestBody?.content?.['application/json'];
    const responses = Object.entries(operation.responses || {});
    const success = responses.find(([status, response]) =>
      status.startsWith('2') && resolve(response).content?.['application/json']?.example != null);
    const detail = stack(
      muted([auth, operation['x-effect'] === 'write' ? '写入 / 管理' : '读取'].filter(Boolean).join(' · ')),
      operation.description && muted(operation.description),
      parameters.length ? table(['参数', '位置', '类型', '要求'], parameters.map(parameter => [
        stack(parameter.name, muted(parameter.description || '')), parameter.in, type(parameter.schema), parameter.required ? '必填' : '可选',
      ]), { label: '路径与查询参数', paginate: 0 }) : null,
      body && schemaView(body.schema),
      disclosure('请求示例', code(body?.example ? JSON.stringify(body.example, null, 2) : method.toUpperCase() + ' ' + path)),
      success && disclosure('响应示例 · ' + success[0], code(JSON.stringify(resolve(success[1]).content['application/json'].example, null, 2))),
      disclosure('响应与错误', table(['状态码', '结果'], responses.map(([status, response]) => [status, resolve(response).description]), { label:'响应状态', paginate:0 })),
      operation['x-resource-scope'] && disclosure('资源范围', muted(operation['x-resource-scope'])),
    );
    return detail;
  }
  const columns = ['方法', '路径', '所需权限', '说明'];
  function operationRows(item) {
    const {path, method, operation} = item;
    const key = method.toUpperCase() + ' ' + path;
    const permission = operation['x-key-policy'] || operation['x-permissions'];
    const auth = authentication[operation['x-authentication']] || operation['x-authentication'];
    const required = permission?.permissions?.length ? permission.permissions.join(permission.any ? ' / ' : ' + ') : auth;
    const content = node('td', {colspan:4});
    const detail = node('tr', {className:'a-api-operation-detail', hidden:!opened.has(key)}, content);
    const toggle = button(path, () => {
      if (detail.hidden) opened.add(key); else opened.delete(key);
      detail.hidden = !opened.has(key);
      toggle.setAttribute('aria-expanded', String(!detail.hidden));
      if (!detail.hidden && !content.hasChildNodes()) content.append(operationDetails(item, required === auth ? null : auth));
    }, { className:'a-api-path', 'aria-expanded':String(!detail.hidden) });
    if (!detail.hidden) content.append(operationDetails(item, required === auth ? null : auth));
    const methodKey = String(method || '').toLowerCase();
    return [node('tr', {'data-operation':key},
      node('td', {'data-column':columns[0]}, node('span', {className:`a-badge a-api-method is-${methodKey}`}, methodKey.toUpperCase())),
      node('td', {'data-column':columns[1]}, toggle),
      node('td', {'data-column':columns[2]}, required || '—'),
      node('td', {'data-column':columns[3]}, operation.summary)), detail];
  }
  const select = category.querySelector('select');
  category.hidden = true;
  const navigation = panelNavigation('接口分组', [['', '全部接口'], ...groups.map(([name]) => [name, name]), ['认证与接入','认证与接入']], value => {
    select.value = value;
    select.dispatchEvent(new Event('change', {bubbles:true}));
  });
  function draw() {
    if (!specification) return;
    const filter = search.querySelector('input').value.trim().toLowerCase();
    const selected = category.querySelector('select').value;
    const operations = Object.entries(specification.paths).flatMap(([path, methods]) => Object.entries(methods).map(([method, operation]) => ({ path, method, operation })))
      .filter(({ path, method, operation }) => `${method} ${path} ${operation.summary}`.toLowerCase().includes(filter)
        && (!selected || selected === groupOf(path)));
    navigation.select(selected);
    function endpointTable(items) {
      const header = node('thead', {}, node('tr', {}, columns.map(title => node('th', {scope:'col'}, title))));
      return node('div', {className:'a-table-scroll a-api-operations', tabindex:0, role:'region','aria-label':'OpenAPI 端点'},
        node('table', {}, header, node('tbody', {}, items.flatMap(operationRows))));
    }
    if (!selected && !filter) {
      const commonPaths = ['/api/v1/api-key','/api/v1/agents','/api/v1/tasks/{id}','/api/v1/traffic-usage'];
      const common = commonPaths.map(path => operations.find(item => item.path === path && item.method === 'get')).filter(Boolean);
      const others = operations.filter(item => !common.includes(item));
      const sample = common.find(item => resolve(item.operation.responses?.['200']).content?.['application/json']?.example != null);
      if (common.length) {
        results.replaceChildren(docSection('常用端点', endpointTable(common)),
          ...(sample ? [docSection('响应示例 · 200', code(JSON.stringify(resolve(sample.operation.responses['200']).content['application/json'].example, null, 2)), sample.method.toUpperCase() + ' ' + sample.path)] : []),
          ...(others.length ? [disclosure('其他端点 · ' + others.length, endpointTable(others))] : []));
        return;
      }
    }
    results.replaceChildren(operations.length ? endpointTable(operations) : muted('没有匹配的接口'));
  }
  for (const control of [search, category]) control.addEventListener(control === search ? 'input' : 'change', draw);
  bindPreferenceFields(ctx, 'api', [search, category], { restore: draw });
  const read = readRegion(ctx, '接口', signal => ctx.api('/openapi.json', { signal }), value => { specification = value; draw(); }, { view:results, clear() { specification = null; results.replaceChildren(); } });
  ctx.onRefresh(read.load); void read.load();
  navigation.select('');
  return node('div', { className: 'a-panel-split a-api-document' }, navigation.element,
    stack(node('h2', {}, 'OpenAPI 接口规范'), search, category, read.element, results));
}
