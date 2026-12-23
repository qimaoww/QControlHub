import { actions, button, field, muted, node, pathID } from './ui.js';
import { bindJSONEditor } from './json-editor.js';
import { formatConfigContent, readableConfigSource } from '../modules/code-format.js';

// Full native objects cover options that cannot be represented by a preset.
export async function editInboundSource(ctx, {target, agent, engine, base, workspace, preparing, write, committed, track, isCurrent=ctx.current}) {
  const config = workspace.config;
  const query = workspace.snapshot_task_id ? `?snapshot=${pathID(workspace.snapshot_task_id)}` : '';
  const result = await ctx.api(`${base}/server-inbounds/${pathID(target.tag)}${query}`);
  if (!ctx.current()) return;
  if (!isCurrent()) throw new Error('配置已变化，已保留当前输入，请重新打开入站');
  if (result.version !== config.version) throw new Error('配置已变化，请重新读取后编辑');
  result.fragment = readableConfigSource(result.fragment, engine);
  const editor = field(engine === 'mihomo' ? '入站配置 · YAML' : '入站配置 · JSON','fragment',result.fragment,{multiline:18,required:true,spellcheck:false});
  const form = ctx.form([
    node('p',{className:'a-meta-line'},`${engine} · ${agent.shared_allocation?'共享实例':'主实例'} · 端口 ${target.port || '无固定端口'}`),
    node('div',{className:'a-editor'},editor),
  ],'保存并部署',async values=>{
    if (!isCurrent()) throw new Error('配置已变化，已保留当前输入，请重新打开入站');
    if (!await preparing('deploy')) return;
    if (!isCurrent()) throw new Error('配置已变化，已保留当前输入，请重新打开入站');
    const saved = await write(`${base}/server-inbounds`,{operation:'modify',original_tag:target.tag,expected_version:config.version,fragment:values.fragment,intent:'deploy',snapshot_task_id:workspace.snapshot_task_id},box);
    await committed(saved,box);
  });
  const box = ctx.dialog(`原生源码 · ${target.tag}`,form,{wide:true});
  box.classList.add('a-inbound-source-dialog');
  const input = form.elements.fragment;
  if (engine !== 'mihomo') {
    const status = muted('');
    status.setAttribute('role','status');
    const check = () => {
      try { JSON.parse(input.value); input.setCustomValidity(''); }
      catch { input.setCustomValidity('JSON 语法错误，请检查括号、逗号和引号。'); }
      return input.validity.valid;
    };
    input.addEventListener('input', () => { check(); status.textContent = ''; });
    const tools = actions(button('格式化', () => {
      if (!check()) { input.reportValidity(); return; }
      try {
        input.value = formatConfigContent(input.value, 'JSON');
        input.dispatchEvent(new Event('input',{bubbles:true}));
        status.textContent = '已格式化';
      } catch (error) { status.textContent = error.message; }
    }), button('校验语法', () => {
      if (check()) status.textContent = 'JSON 语法正确';
      else { status.textContent = input.validationMessage; input.reportValidity(); }
    }));
    form.querySelector('fieldset').append(status);
    form.querySelector(':scope > .a-actions').prepend(tools);
    check();
  }
  bindJSONEditor(form.elements.fragment, engine === 'mihomo' ? 'YAML' : 'JSON', ctx.signal);
  track(form,box,true,()=>form.elements.fragment.value !== result.fragment);
  return box;
}
