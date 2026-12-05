import { readableConfigSource } from '../modules/code-format.js';
import { assert, pause, waitFor, createConfigFixture } from "./config-fixture.mjs";

const portState = cell => cell.innerText.replace(/\s+/g, " ").trim();
const failureButton = test => test.row("second")?.querySelector('button[aria-label*="部署失败"]');

export async function testInboundDeploymentRuntime() {
  if (new URLSearchParams(location.search).has("preview")) {
    const test = await createConfigFixture("xray", {shared:matchMedia("(max-width: 48rem)").matches,
      failedDeployment:true, disabled:[{section:"inbounds", tag:"second"}]});
    test.row("second").cells[4].scrollIntoView({block:"center"});
    await new Promise(() => {});
  }
  await testRefreshOwnership();
  await testSupersededSaveReadback();
  await testPaginatedDeployment();
  await testWorkspaceReceiptBoundaries();
  await testSupersededDeploymentReceipts();
  for (const engine of ["xray", "sing-box", "mihomo", "ss-rust"]) for (const shared of [false, true]) {
    const section = engine === "mihomo" ? "listeners" : engine === "ss-rust" ? "servers" : "inbounds";
    const test = await createConfigFixture(engine, {shared, disabled:[{section, tag:"first"}]});
    const disabledStatus = () => portState(test.row("first").cells[4]);
    assert(disabledStatus() === "已停用 · 待部署", "initial disabled target missing");
    test.confirm = true; test.taskStatus = "failed";
    test.taskError = "部署失败：端口已被其他服务占用，请检查监听地址。";
    test.taskOutput = "部署中止，已保留原运行配置。";
    try {
      test.select("second"); test.click("modify");
      await waitFor(()=>test.topDialog()?.querySelector('form [name=port]'), "deployment editor did not open");
      const form = test.topDialog().querySelector("form");
      assert(form.elements.intent.value === "deploy" && !form.querySelector('select[name=intent]') && form.querySelector('[type=submit]').textContent === "保存并部署", "editor retained validation-only/save-only choices");
      test.submit("deploy"); await test.settle(1);
      assert(test.sawTaskDetails, "saving no longer automatically opens task details");
      await waitFor(()=>failureButton(test) && !failureButton(test).hidden, "failed deployment was not shown in the inbound status column");
      assert(![...test.root.querySelectorAll("button")].some(button=>button.textContent === "部署任务详情") && !test.root.textContent.includes("保存并校验"), "removed task-details or validation entry remains");
      const region = test.root.querySelector("[data-deployment-status]");
      assert(test.root.querySelector(".a-live-target .a-live-engine .a-status-badge,.a-live-mobile-view .a-status-badge")?.textContent.startsWith("内核") && region.closest(".a-card-head")?.querySelector("h2")?.textContent === "入站配置", "runtime state is missing from the workspace or deployment lost its inbound context");
      const row = test.row("second");
      assert(disabledStatus() === "已停用 · 部署失败", "failed deploy hid disabled target");
      assert(row.cells[0].textContent === "21002" && row.cells[4].contains(failureButton(test)) && portState(row.cells[4]) === "启用 · 部署失败", "failed deployment hid the enabled target state or left the status column");
      assert(failureButton(test).getBoundingClientRect().width < 140, "failure button stretches across the status column");
      const before = test.calls.length;
      assert(failureButton(test).getAttribute("aria-label").includes("启用"), "accessible failure action lost the saved target");
      failureButton(test).click();
      await waitFor(()=>test.topDialog()?.textContent.includes(test.taskError), "clicking failed port did not read its actual failure reason");
      const reads = test.calls.slice(before).filter(call => /^\/tasks\/[^/?]+$/.test(call.path));
      assert(reads.length === 1, "opening a failed port downloaded the full task more than once");
      assert(test.topDialog().textContent.includes(engine) && test.topDialog().textContent.includes(shared ? "共享实例" : "主实例") && test.topDialog().textContent.includes(test.agent.name), "failure reason lacks node/core/instance identity");
      assert(test.topDialog().scrollWidth <= test.topDialog().clientWidth + 1, "failure details overflow the viewport");
      test.topDialog().querySelector('[aria-label="关闭"]').click(); await pause();
      test.taskReadFailure = 403; failureButton(test).click();
      await waitFor(()=>test.topDialog()?.querySelector('[role=alert]')?.textContent && !test.topDialog().querySelector('[aria-busy=true]'), "revoked task read did not finish");
      assert(!test.topDialog().textContent.includes(test.taskError) && !test.topDialog().textContent.includes(test.taskOutput) && !failureButton(test).hidden, "revoked task read disclosed details or cleared the known failure");
      test.topDialog().querySelector('[aria-label="关闭"]').click(); await pause();
      test.taskReadFailure = null;
      for (const taskOverride of [{config_version:99}, {engine:"another-core"}, {shared_instance:!shared}, {agent_id:"another-node"}, {id:"unrelated-task"}, {shared_traffic_id:"another-allocation"}]) {
        test.taskOverride = taskOverride; failureButton(test).click();
        await waitFor(()=>test.topDialog()?.querySelector('[role=alert]')?.textContent && !test.topDialog().querySelector('[aria-busy=true]'), "mismatched task response did not finish");
        assert(!test.topDialog().textContent.includes(test.taskError) && !test.topDialog().textContent.includes(test.taskOutput), "another target's task entered the failure dialog");
        test.topDialog().querySelector('[aria-label="关闭"]').click(); await pause();
      }
      assert(test.writes.length === 1 && test.writes[0].intent === "deploy", "reading failure details repeated or changed the deployment");
      if (engine === "xray") {
        const anchor = (cell,index) => cell.getBoundingClientRect()[index === 4 && matchMedia("(max-width: 48rem)").matches ? "right" : "left"];
        const positions = [...row.cells].map(anchor);
        for (const [status, label] of [["pending","启用 · 等待执行"], ["running","启用 · 部署中"], ["canceled","启用 · 部署已取消"], ["succeeded","启用"]]) {
          test.taskStatus = status;
          await waitFor(()=>portState(row.cells[4]) === label, `deployment transition to ${label} did not preserve the enabled target`);
          assert(disabledStatus() === label.replace("启用","已停用"), "disabled and enabled targets diverged at the same deployment state");
          assert(![...region.querySelectorAll(".a-badge")].some(item=>!item.closest("[hidden]") && item.textContent === "已部署"), "successful deployment retained a duplicate applied badge");
          assert([...row.cells].every((cell,index)=>Math.abs(anchor(cell,index)-positions[index])<1), "deployment state changes shift the inbound columns");
        }
        test.deploymentState = "unknown";
        await waitFor(()=>portState(row.cells[4]) === "启用 · 部署结果待确认", "unknown result hid the enabled target state");
        assert(disabledStatus() === "已停用 · 部署结果待确认", "unknown result hid the disabled target state");
      }
    } finally { test.dispose(); }
  }
}

async function testSupersededDeploymentReceipts() {
  for (const shared of [false,true]) {
    const test=await createConfigFixture('xray',{shared});
    const source=()=>test.root.querySelector('form:has([name=content])');
    let release;
    test.confirm=true;
    try {
      source().elements.content.value+='\n ';source().elements.content.dispatchEvent(new Event('input',{bubbles:true}));
      source().requestSubmit();await test.settle(1);
      const firstSource=source().elements.content.value;
      location.hash='#tasks';await waitFor(()=>!source()&&test.calls.some(call=>call.path.startsWith('/tasks?'))&&!test.root.querySelector('[aria-busy=true]'),'pending deployment did not leave for tasks');
      location.hash='#live-config?agent=node&engine=xray';
      await waitFor(()=>source()&&!test.root.querySelector('[aria-busy=true]'),'pending deployment did not recover on return');
      assert(source().elements.content.value===firstSource&&portState(test.row('first').cells[4])==='启用 · 等待执行','route return lost pending deployment or enabled target state');
      const oldReceipt=test.workspace();oldReceipt.deployment={...oldReceipt.deployment,state:'applied',task_status:'succeeded'};
      test.workspaceResponses=[new Promise(resolve=>{release=()=>resolve(oldReceipt);})];
      await waitFor(()=>test.workspaceResponses.length===0,'old deployment poll did not begin');
      const form=source();form.elements.content.value+='\n  ';form.elements.content.dispatchEvent(new Event('input',{bubbles:true}));
      const latest=readableConfigSource(form.elements.content.value,'xray');form.requestSubmit();await test.settle(2);
      assert(test.saved().version===3&&form.elements.content.value===latest,'new source submission lost current revision');
      release();release=null;await pause();
      assert(source()===form&&form.elements.content.value===latest&&portState(test.row('first').cells[4])==='启用 · 等待执行','old successful receipt overwrote newer pending configuration');
      test.taskStatus='failed';
      await waitFor(()=>portState(test.row('first').cells[4])==='启用 · 部署失败','latest failure hid the enabled target');
      assert(form.elements.content.value===latest&&test.saved().version===3&&test.writes.length===2,'failed deployment cleared baseline or repeated write');
      test.taskStatus='succeeded';
      await waitFor(()=>portState(test.row('first').cells[4])==='启用','latest deployment did not converge after recovery');
      assert(source()===form&&form.elements.content.value===latest&&!test.readRequests.length&&test.writes.length===2,'status convergence replaced source or created redundant read/write tasks');
    } finally {release?.();test.dispose();}
  }
}

async function testWorkspaceReceiptBoundaries() {
  const limited = await createConfigFixture("xray", {shared:true, noTaskRead:true, failedDeployment:true});
  try {
    const cell = limited.row("first").cells[4];
    assert(portState(cell) === "启用 · 部署失败" && !cell.querySelector("button"), "task read permission changed the saved target or exposed a failure action");
    assert(!limited.calls.some(call => call.path.startsWith("/tasks/")), "passive failure badge read a task");
  } finally { limited.dispose(); }

  const test = await createConfigFixture("xray", {shared:true, failedDeployment:true});
  try {
    const cell = () => test.row("first").cells[4];
    const draft = test.root.querySelector("form [name=content]");
    const original = draft.value;
    cell().querySelector("button").click();
    await waitFor(() => test.topDialog()?.textContent.includes(test.taskError), "initial failure detail missing");
    test.stale = true;
    await waitFor(() => portState(cell()) === "启用 · 部署结果待确认", "superseded workspace retained a failure action");
    assert(!cell().querySelector("button:not([hidden])") && draft.value === original, "external save changed the draft or left stale diagnostics actionable");
    await waitFor(() => test.topDialog()?.textContent.includes("部署状态已变化") && !test.topDialog().textContent.includes(test.taskError), "superseded open detail retained old output");
    test.topDialog().querySelector('[aria-label="关闭"]').click();
    test.stale = false;
    await waitFor(() => portState(cell()) === "启用 · 部署失败", "matching workspace failed to recover");

    test.setAgentContent(test.saved().content.replaceAll("21001", "23101"));
    test.clickButton("读取托管配置");
    await waitFor(() => test.row("first")?.cells[0].textContent === "23101", "node snapshot was not displayed");
    assert(portState(cell()) === "待部署" && !cell().querySelector("button:not([hidden])"), "node snapshot inherited the saved version's failure");
    assert(!test.writes.length, "observing a conflict or reading a snapshot mutated the configuration");
  } finally { test.dispose(); }
}

async function testPaginatedDeployment() {
  const tags = Array.from({length:257}, (_, index) => `入站-${index + 1}`);
  const test = await createConfigFixture("xray", {tags, failedDeployment:true, disabled:[{section:"inbounds", tag:tags[12]}]});
  try {
    const table = test.root.querySelector(".a-port-list");
    const next = [...table.querySelectorAll("button")].find(button => button.textContent === "下一页");
    const row = () => table.querySelector("tbody tr");
    next.click();
    assert(row().cells[0].textContent === "21013" && row().cells[4].dataset.label === "状态" && row().getAttribute("role") === "row", "pagination lost status labels or row semantics");
    test.taskStatus = "running";
    await waitFor(() => portState(row().cells[4]) === "已停用 · 部署中", "second page failed to follow the disabled target");
    for (let i = 0; i < tags.length && !next.disabled; i++) next.click();
    const last = table.querySelector("tbody tr:last-child");
    assert(last.cells[0].textContent === "21257" && portState(last.cells[4]) === "启用 · 部署中", "final page has another port's state");
    test.taskStatus = "failed";
    await waitFor(() => portState(last.cells[4]) === "启用 · 部署失败", "last page did not update");
    last.cells[4].querySelector("button").click();
    await waitFor(() => test.topDialog()?.querySelector("h2")?.textContent === "端口 21257 · 部署失败" && test.topDialog().textContent.includes(test.taskError), "failure action targeted a port on a different page");
    assert(!test.writes.length, "pagination or diagnostics repeated deployment");
  } finally { test.dispose(); }
}

async function testSupersededSaveReadback() {
  const test = await createConfigFixture("xray");
  try {
    test.confirm = true;
    test.supersedeSourceResponse = true;
    const form = test.root.querySelector("form:has([name=content])");
    form.elements.content.value += "\n ";
    form.elements.content.dispatchEvent(new Event("input", {bubbles:true}));
    form.requestSubmit();
    await test.settle(1);
    const recovery = [...test.root.querySelectorAll("button")].find(control => control.textContent === "重新读取配置");
    assert(recovery && form.querySelector("[type=submit]").disabled, "a superseded post-save workspace was silently adopted");
    assert(portState(test.row("first").cells[4]) === "部署结果待确认", "unsynchronized rows presented a newer receipt as their own");
    const fullReads = () => test.calls.filter(call => call.path.endsWith("/workspace")).length;
    const before = fullReads();
    recovery.click();
    await waitFor(() => !recovery.isConnected && !form.querySelector("[type=submit]").disabled, "explicit readback did not recover the current saved revision");
    assert(fullReads() === before + 1, "manual readback downloaded the full workspace twice");
    assert(portState(test.row("first").cells[4]) === "启用 · 待部署" && test.writes.length === 1, "readback recovery changed deployment or repeated the save");
  } finally { test.dispose(); }
}

async function testRefreshOwnership() {
  const test = await createConfigFixture("xray");
  try {
    const field = () => test.root.querySelector("form [name=content]");
    const original = field();
    original.value += "\n ";
    original.dispatchEvent(new Event("input", {bubbles:true}));
    test.clickButton("刷新");
    await waitFor(() => test.confirmations.length > 0 && !test.topDialog(), "refresh did not confirm the unsaved source");
    assert(field() === original && original.value.endsWith("\n "), "canceling refresh lost the source draft");
    test.confirm = true;
    await test.reenter();
    await test.reenter();
    await test.reenter();
    const before = test.calls.length;
    await waitFor(() => test.calls.slice(before).some(call => call.path.endsWith("/workspace?view=deployment")), "deployment polling did not resume");
    await pause();
    const workspaceReads = test.calls.slice(before).filter(call => call.path.includes("/workspace"));
    assert(workspaceReads.length === 1 && workspaceReads[0].path.endsWith("?view=deployment"), "refresh left duplicate polls or downloaded the editor during idle polling");
  } finally { test.dispose(); }
}
