import { assert, pause, waitFor, createConfigFixture as fixture } from "./config-fixture.mjs";
import { openOutbound, outboundDialog, outboundForm } from "./config-outbounds.mjs";

export async function testOutboundPresetsRuntime() {
  const change = (element, value) => {
    element.value = value;
    element.dispatchEvent(new Event(element.tagName === "SELECT" ? "change" : "input", {bubbles:true}));
  };
  const open = async test => {
    await openOutbound(test,"add");
    await waitFor(()=>document.querySelector("[data-outbound-mode]"), "outbound preset selector missing");
  };
  for (const engine of ["xray", "sing-box"]) {
    const test = await fixture(engine);
    test.select("first");
    await open(test);
    const field = key => document.querySelector(`[data-outbound-value="${key}"]`);
    let input = document.querySelector('textarea[aria-label="出站配置 JSON"]');
    let mode = document.querySelector("[data-outbound-mode]");
    assert(mode.value === "preset" && input.readOnly, "new outbound should start with a preset, not raw JSON");
    change(document.querySelector("[data-outbound-protocol]"), "vless");
    assert(document.querySelector("[data-outbound-credential-label]").textContent.includes("UUID"), "VLESS preset mislabels its credential as a password");
    outboundForm().requestSubmit();
    await waitFor(()=>[...document.querySelectorAll("dialog[open] .a-toast.error")].some(item=>item.textContent.includes("服务器地址")), "incomplete preset submitted");
    assert(!test.writes.length, "incomplete preset wrote source");
    change(field("server"), "edge.example");
    change(field("credential"), "123e4567-e89b-42d3-a456-426614174000");
    change(field("transport"), "ws");
    assert(field("host").checkVisibility(), "WS Host field missing");
    change(field("security"), "tls");
    change(field("serverName"), "sni.example");
    change(field("host"), "host.example");
    change(field("path"), "/relay?token=one");
    change(field("server"), "203.0.113.10");
    const ws = JSON.parse(input.value);
    assert(input.value.includes("host.example") && input.value.includes("sni.example") && input.value.includes("203.0.113.10"), "dial edit overwrote WS routing");
    change(field("transport"), "grpc");
    assert(!field("host").checkVisibility() && field("host").disabled && !input.value.includes("host.example"), "WS Host leaked into gRPC");
    change(field("transport"), "ws");
    assert(JSON.stringify(JSON.parse(input.value)) === JSON.stringify(ws), "transport switch lost WS draft");
    change(field("host"), "https://invalid.example");
    outboundForm().requestSubmit();
    await waitFor(()=>[...document.querySelectorAll("dialog[open] .a-toast.error")].some(item=>item.textContent.includes("WS Host")), "invalid WS Host accepted");
    assert(!test.writes.length, "invalid WS Host wrote source");
    change(field("host"), "host.example");
    assert(field("server").value === "203.0.113.10" && field("port").value === "443", `preset dial fields changed before save (${field("server").value}; ${field("port").value})`);
    test.confirm = true;
    outboundForm().requestSubmit();
    await test.settle(1);
    assert(test.saved().content.includes("host.example") && test.saved().content.includes("sni.example"), "saved source lost independent routing");
    const previousExit = JSON.parse(test.saved().content).outbounds.find(item=>item.tag === "exit-21001");
    await open(test);
    assert(field("tag").value === "exit-21001" && document.querySelector("[data-outbound-protocol]").value === "direct",
      "add-and-bind reused the previously bound outbound's form");
    change(field("tag"), "second-exit");
    outboundForm().requestSubmit();
    await test.settle(2);
    const secondSave = JSON.parse(test.saved().content), secondRoute = engine === "xray" ? secondSave.routing : secondSave.route;
    assert(!test.writes[1].preset_base && !test.writes[1].tag, "add-and-bind retained an edit identity or baseline");
    assert(JSON.stringify(secondSave.outbounds.find(item=>item.tag === "exit-21001")) === JSON.stringify(previousExit) &&
      secondSave.outbounds.some(item=>item.tag === "second-exit") &&
      secondRoute.rules.some(rule=>(rule.outboundTag || rule.outbound) === "second-exit"),
      "second add-and-bind changed the old exit or failed to bind the new exit");
    test.writes.length = 0;
    await open(test);
    input = document.querySelector('textarea[aria-label="出站配置 JSON"]');
    mode = document.querySelector("[data-outbound-mode]");
    change(document.querySelector("[data-outbound-protocol]"), "vless");
    change(field("server"), "edge.example");
    change(field("credential"), "123e4567-e89b-42d3-a456-426614174000");
    change(field("security"), "reality");
    assert(field("serverName").placeholder.includes("必填"), "Reality placeholder conflicts with required ServerName validation");
    change(field("serverName"), "tls.example");
    change(field("publicKey"), "public-only");
    change(field("shortId"), "aabb");
    assert(input.value.includes("public-only") && input.value.includes("tls.example"), "preset did not produce Reality parameters");
    change(mode, "json");
    assert(!input.readOnly && input.value.includes("public-only"), "switching to JSON lost preset output");
    input.value = input.value.replace('"tag":', '"large":9007199254740993,"tag":');
    input.dispatchEvent(new Event("input"));
    change(mode, "preset");
    change(mode, "json");
    assert(input.value.includes("9007199254740993"), "mode switch lost advanced JSON draft");
    test.confirm = true;
    outboundDialog().querySelector('[aria-label=关闭]').click();
    await waitFor(()=>!document.querySelector("dialog"), "preset draft did not close");
    await open(test);
    let release;
    test.peerGate = new Promise(resolve=>{release=resolve;});
    change(document.querySelector("[data-outbound-mode]"), "node");
    assert(document.querySelector("[data-outbound-peer-status]").textContent.includes("正在读取"), "peer picker gave no loading feedback");
    release();
    await waitFor(()=>document.querySelector('[data-outbound-node-select] option[value="peer-node"]'), "deployed peer listing missing");
    const node = document.querySelector("[data-outbound-node-select]");
    assert(!document.querySelector("[data-outbound-peer-status]").checkVisibility(), "empty selection repeats picker instructions");
    assert(!outboundForm().textContent.includes("请避免循环转发"), "redundant connection parameter note");
    assert(![...node.options].some(option=>option.value === test.agent.id), "peer picker permits selecting this same node");
    change(node, "incompatible");
    assert(document.querySelector("[data-outbound-peer-status]").textContent.includes("Snell"), "unsupported peer has no explanation");
    outboundForm().requestSubmit(); await pause();
    assert(!test.writes.length, "incompatible node silently reused another node's outbound");
    change(node, "peer-node");
    change(field("tag"), "node-exit");
    const preview = document.querySelector('textarea[aria-label="出站配置 JSON"]');
    assert(preview.readOnly && preview.value.includes("203.0.113.10") && preview.value.includes("peer.example"), "peer address or TLS not filled");
    const originalPeer = JSON.parse(preview.value);
    const peerSelect = document.querySelector("[data-outbound-peer-select]");
    test.peerEntries = [{agent_id:"peer-node", agent_name:"出口 · JP", engine:"xray", profiles:[
      {tag:"new-first", protocol:"VLESS", port:3443, outbound:{...originalPeer, tag:"new-first"}},
      {tag:"remote-inbound", protocol:"VLESS", port:2443, address:"203.0.113.10", outbound:originalPeer},
    ]}];
    document.querySelector("[data-outbound-peer-reload]").click();
    await waitFor(()=>!document.querySelector("[data-outbound-peer-reload]").disabled, "peer refresh did not finish");
    assert(peerSelect.selectedOptions[0].textContent.includes("remote-inbound"), "refresh silently switched to a different target inbound");
    test.peerEntries[0].profiles.pop();
    document.querySelector("[data-outbound-peer-reload]").click();
    await waitFor(()=>!document.querySelector("[data-outbound-peer-reload]").disabled, "peer removal refresh did not finish");
    assert(peerSelect.value === "" && preview.value === "" &&
      document.querySelector("[data-outbound-peer-status]").textContent.includes("不会自动"), "removed peer silently fell back to another target");
    outboundForm().requestSubmit(); await pause();
    assert(!test.writes.length, "removed peer could still submit its stale credentials");
    test.peerEntries = undefined;
    document.querySelector("[data-outbound-peer-reload]").click();
    await waitFor(()=>!document.querySelector("[data-outbound-peer-reload]").disabled, "restored peer refresh did not finish");
    assert(peerSelect.value === "", "refresh selected an inbound without the user's choice");
    change(peerSelect, "0");
    outboundForm().requestSubmit();
    await test.settle(1);
    const saved = JSON.parse(test.saved().content), route = engine === "xray" ? saved.routing : saved.route;
    assert(saved.outbounds.some(entry=>entry.tag === "node-exit") &&
      route.rules.some(rule=>(rule.outboundTag || rule.outbound) === "node-exit"), "peer outbound lost local inbound binding");
    assert(test.calls.filter(call=>call.method !== "GET").every(call=>!call.path.includes("peer-node")), "peer selection modified target node");
    test.dispose();
  }
  const restricted = await fixture("xray", {noPeerRead:true});
  restricted.select("first");
  await open(restricted);
  assert(document.querySelector('[data-outbound-mode] option[value="node"]').disabled &&
    !restricted.calls.some(call=>call.path.startsWith("/client-access")), "peer selector bypassed client-access permission");
  restricted.dispose();
}
