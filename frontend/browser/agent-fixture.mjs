import { accountStorage, setStorageAccount } from "../modules/account-storage.js";
import { assert } from "./assertions.mjs";
import { clientLayoutFixture } from "./client-layout.mjs";

export function installAgentFixture(mode) {
const navigationUser = mode === "navigation-preview-user" || new URLSearchParams(location.search).get("role") === "user";
if (mode === "navigation-preview" || mode === "navigation-preview-user") mode = "tasks-preview";
const initialAnchor = location.hash;
const readPermissions = ["overview.read", "agents.read", "deployments.read", "client-access.read", "catalogs.read", "agent-config.read", "configs.read", "tasks.read", "settings.read", "audit.read", "metrics.read", "traffic.read", "templates.read", "core-logs.read"];
const tcpRules = [
  { key: "net.ipv4.tcp_congestion_control", label: "拥塞控制算法", choices: ["bbr", "bbr2", "bbr3", "cubic", "reno"] },
  { key: "net.core.default_qdisc", label: "默认队列算法", choices: ["fq", "fq_codel", "fq_pie", "pfifo_fast", "sfq", "cake"] },
  { key: "net.ipv4.tcp_rmem", label: "TCP 接收缓冲区：最小 / 默认 / 最大（字节）", tuple: true, min: 1, max: 1073741824 },
  { key: "net.ipv4.tcp_wmem", label: "TCP 发送缓冲区：最小 / 默认 / 最大（字节）", tuple: true, min: 1, max: 1073741824 },
  { key: "net.core.rmem_max", label: "接收缓冲区上限（字节）", min: 4096, max: 1073741824 },
  { key: "net.core.wmem_max", label: "发送缓冲区上限（字节）", min: 4096, max: 1073741824 },
  { key: "net.core.somaxconn", label: "监听连接队列上限", min: 128, max: 65535 },
  { key: "net.core.netdev_max_backlog", label: "网卡接收积压队列上限", min: 64, max: 1000000 },
  { key: "net.ipv4.tcp_max_syn_backlog", label: "TCP SYN 队列上限", min: 128, max: 1000000 },
  { key: "net.ipv4.tcp_mtu_probing", label: "MTU 探测（0 / 1 / 2）", max: 2 },
  { key: "net.ipv4.tcp_ecn", label: "ECN（0 / 1 / 2）", max: 2 },
  { key: "net.ipv4.tcp_fastopen", label: "TCP Fast Open（0 / 1 / 2 / 3）", max: 3 },
  { key: "net.ipv4.tcp_sack", label: "SACK（0 / 1）", max: 1 },
  { key: "net.ipv4.tcp_window_scaling", label: "窗口缩放（0 / 1）", max: 1 },
];
const onlineAgent = (id, features = ["agent-self-upgrade-v1", "core-uninstall-v1"]) => ({
  id,
  can_manage: true,
  name: id.toUpperCase(),
  os: "linux",
  arch: "amd64",
  status: "online",
  version: "1.2.3",
  capabilities: ["mihomo", "sing-box"],
  supported_capabilities: ["mihomo", "xray", "sing-box", "ss-rust"],
  features,
  labels: {},
  metrics: {},
  runtime: {
    mihomo: { installed: true, service_status: "running" },
    "sing-box": { installed: false, service_status: "unknown" },
  },
  last_seen: "2026-08-24T00:00:00Z",
  enrolled_at: "2026-08-24T00:00:00Z",
  enrollment_command_available: id === "alpha",
});
const populatedAgents = [
  {
    ...onlineAgent("alpha"),
    labels: {},
    metrics: {
      cpu_available: true,
      cpu_percent: 18.6,
      memory_available: true,
      memory_used_bytes: 1288490189,
      memory_total_bytes: 4294967296,
      disk_available: true,
      disk_used_bytes: 17179869184,
      disk_total_bytes: 53687091200,
      network_available: true,
      network_rx_bps: 1887437,
      network_tx_bps: 645120,
      network_rx_bytes: 9878424781,
      network_tx_bytes: 4617089843,
      public_ipv4: "8.8.8.8",
      public_ipv4_source: "agent-config",
      clock_sync: { status: "synchronized", offset_milliseconds: -1.375, checked_at: "2026-11-01T00:00:00Z" },
      collected_at: "2026-08-30T09:00:00Z",
    },
  },
  // The control plane resolves automatic GeoIP in the node list, so this node
  // carries the code and must not need a per-node lookup request.
  { ...onlineAgent("bravo"), region_code: "SG" },
  { ...onlineAgent("charlie"), status: "offline" },
  { ...onlineAgent("delta", []) },
];
populatedAgents[0].time_zone = {
  mode: "custom", time_zone: "America/New_York", applied_time_zone: "America/New_York",
  status: "applied", error: "", revision: 2,
};

const testAPI = {
  calls: [],
  submittedTasks: [],
  taskStates: new Map(),
  batchReceipts: new Map(),
  pendingTasks: [],
  enrollmentFailure: false,
  enrollmentDeleteFailure: false,
  enrollmentDeleteGate: null,
  renameFailure: false,
  renameGate: null,
  timeZoneSaves: [],
  timeZoneSaveFailure: false,
  timeZoneSaveGate: null,
  profileNames: {},
  profileModes: {},
  profileAddresses: {},
  profileSaves: [],
  profileSaveFailure: false,
  profileSaveGate: null,
  deployments: [],
  savedConfigs: [],
  agentsFailure: false,
  metricSamples: new Map(),
  metricFailure: false,
  enrollmentRecords: [
    {
      id: "enr-alpha",
      name: "alpha",
      reusable: true,
      used_count: 1,
      max_uses: 0,
      command_available: true,
    },
  ],
  taskMode: "immediate",
  agents: populatedAgents,
};
window.__agentsBrowserTestAPI = testAPI;
if (mode === "tasks-preview") {
  if (!initialAnchor) location.hash = "#tasks";
  testAPI.retryConfig = { id: "cfg-preview", name: "VLESS · WebSocket · TLS", agent_id: "alpha", engine: "sing-box", version: 3,
    content: JSON.stringify({ log: { level: "info" }, inbounds: [{ type: "vless", tag: "vless-ws", listen: "127.0.0.1", listen_port: 21001, transport: { type: "ws", path: "/proxy" } }] }, null, 2) };
  testAPI.previewTasks = [{ id: "failed-tls", agent_id: "alpha", engine: "sing-box", action: "deploy", status: "failed", config_id: "cfg-preview", config_version: 2, attempt: 1,
    created_at: new Date().toISOString(),
    error: "[阶段:证书准备] tls: internal error；[原因:网络超时] 检查节点到 ACME 的 DNS/TCP 443/TLS；未设置 ACME 邮箱，未启用 ZeroSSL；已恢复原反代状态；业务配置与服务未替换\n[错误] 请求 https://acme-v02.api.letsencrypt.org/directory 超时\n[告警] unable to get instance ID: mkdir /nonexistent: read-only file system",
    output: "[信息] 域名：very-long-domain-name-for-managed-tls-readiness-check.example.test\n[信息] 证书 storage：/var/lib/qcontrolhub-tls/caddy/certificates/acme-v02.api.letsencrypt.org-directory/very-long-domain-name-for-managed-tls-readiness-check.example.test\n[告警] 本机监听和节点出站检查不证明公网 HTTP-01 可达。\nrollback: 原配置、反代路由与服务状态已恢复。" }];
}
if (mode.startsWith("client-order")) {
  location.hash = "#client-access";
  testAPI.clientAccessEntries = [
    ["bravo", "mihomo"], ["alpha", "xray"], ["charlie", "xray"], ["alpha", "mihomo"],
  ].map(([agent_id, engine]) => ({
    agent_id, agent_name: agent_id.toUpperCase(), engine,
    address: `${agent_id}.example.test`, source: "test",
    profiles: [20002, 20001].map(port => ({
      tag: `${agent_id}-${port}`, port, protocol: "test",
      profile: { format: "URI", uri: `test-${agent_id}-${port}`, fields: [] },
    })),
  }));
}
if (mode.startsWith("client-layout")) {
  location.hash = "#client-access";
  const fixture = clientLayoutFixture();
  testAPI.agents = fixture.agents;
  testAPI.clientAccessEntries = fixture.entries;
}
if (mode.startsWith("enrollment")) testAPI.enrollmentRecords = [];
if (mode.startsWith("users-layout")) {
  location.hash = initialAnchor === '#users?preview=list' ? initialAnchor : '#users';
  testAPI.users = [
    { id: "cdn", username: "cdn", role: "user" },
    { id: "new-user", username: "new-user", display_name: "UnallocatedUser".repeat(12), role: "user",
      disabled: true, allocations:{owned_nodes:0,shared_nodes:0} },
    { id: "admin", username: "admin", role: "admin" },
  ];
  testAPI.agents = populatedAgents.map((agent, index) => ({
    ...agent,
    name: ["Catixs HK", "Tokyo Edge", `Frankfurt-${"long-node-name-".repeat(6)}`, "自有节点"][index],
    features: ["shared-traffic-v1", "shared-engines-v1", "independent-egress-v1"],
    capabilities: ["mihomo", "xray", "sing-box", "ss-rust"],
  }));
  testAPI.userAccess = {
    cdn: { isolated: true, revision: 4, owned_agent_ids: ["delta"], shares: [
      { id: "shr_alpha", agent_id: "alpha", enabled: true, status: "pending", engines: ["mihomo", "xray", "sing-box", "ss-rust"], ports: [], limit_bytes: 0, used_bytes: 0 },
      { id: "shr_bravo", agent_id: "bravo", enabled: true, status: "accepted", engines: ["mihomo", "xray"], ports: [31001, 31002], limit_bytes: 50 * 1024 ** 3, used_bytes: 12 * 1024 ** 3 },
    ] },
    "new-user": { isolated: true, revision: 1, owned_agent_ids: [], shares: [] },
    admin: { isolated: false, revision: 1, owned_agent_ids: [], shares: [] },
  };
  testAPI.allocationWrites = [];
}
if (mode === "shared-node" || mode === "shared-node-mobile") {
  testAPI.agents = [
    { ...populatedAgents[0], can_manage: false, capabilities: ["mihomo"], supported_capabilities: ["mihomo"], shared_engines: ["mihomo"], labels: {}, enrollment_command_available: false,
      features:[...(populatedAgents[0].features || []), "shared-core-lifecycle-v1"],
      shared_allocation:{id:"shr_alpha", enabled:true, status:"accepted", owner_username:"admin", ports:[21001,21002], used_bytes:1288490189, limit_bytes:10 * 1024 ** 3},
      runtime:{mihomo:{installed:true, service_status:"active", existing_config_unsupported_reason:"host-only discovery",
        imported_resource_update_error:"host-only resource", instance:{id:"instance-alpha-recipient", created:true,
        deployed_at:"2026-12-25T10:30:00Z", saved_config_id:"cfg-recipient", saved_version:2, deployed_config_id:"cfg-recipient", deployed_version:1}}} },
    populatedAgents[1],
  ];
}
if (mode === "logs-restore") {
  // Seed the server response before boot; browser storage has no authority.
  testAPI.agents = populatedAgents.map((agent) => ({
    ...agent,
    features: [...(agent.features || []), "core-logs-v1", "core-log-status-v1"],
    runtime: { ...agent.runtime, xray: { installed: true, core_log_status: "active" } },
  }));
  testAPI.uiPreferences = {revision:1,values:{logs:{
    agent_id: "bravo",
    engine: "xray",
    level: "warning",
    q: "pressure entry 1999",
    limit: '2000',
    automatic: false,
  }}};
}
if (mode.startsWith("traffic-layout") || mode.startsWith("motion")) {
  location.hash = "#traffic";
  setStorageAccount({ role: "admin" });
  if (!accountStorage.getItem("qcontrolhub:node-card-order"))
    accountStorage.setItem("qcontrolhub:node-card-order", JSON.stringify(["alpha", "delta", "bravo", "charlie"]));
  testAPI.trafficCandidates = [
    { agent_id: "alpha", name: "误删的 VLESS 入口", engine: "xray", port: 443, protocol: "both", kind: "deleted" },
    { agent_id: "bravo", name: "新增的香港入口", engine: "sing-box", port: 9443, protocol: "tcp", kind: "new" },
    { agent_id: "alpha", name: "暂不恢复的端口", engine: "mihomo", port: 10443, protocol: "both", kind: "deleted" },
  ];
  testAPI.agents = populatedAgents.map(agent=>({...agent,features:[...(agent.features||[]),"port-traffic-v1"]}));
  const issue = "; dual accounting unavailable: single-protocol policy uses listener-only accounting; dual accounting requires TCP+UDP because core counters and outbound marks are shared";
  testAPI.trafficPolicies = ["xray", "sing-box", "mihomo", "ss-rust"].map((engine, index) => ({
    id: `trf_layout_${index}`, agent_id: testAPI.agents[index % testAPI.agents.length].id,
    name: ["VLESS-REALITY-8443", "vless-in-443", "香港入口", "SS-2022"][index], engine,
    port: 8443 + index, protocol: index < 2 ? "tcp" : "both", cycle: "monthly",
    cycle_anchor: "2026-09-01", period_start: "2026-09-01", period_end: "2026-10-01",
    quota_enabled: false, monitoring_enabled: true,
    received_bytes: 3e9, sent_bytes: index > 1 ? 3e9 : 31.6e9, used_bytes: index > 1 ? 6e9 : 34.6e9,
    receive_bps: 7000, send_bps: 137000, enforcement_available: index !== 1,
    enforcement_error: index === 0 ? issue : index === 1 ? "dual accounting unavailable: unknown route target api" : "",
    last_reported_at: new Date().toISOString(), last_collected_at: new Date().toISOString(),
    ...(index > 1 ? {accounting: {source: "nft-dual", client_received: 1e9, client_sent: 2e9, target_received: 2e9, target_sent: 1e9}} : {}),
  }));
  if (mode === "traffic-layout-dense" || mode === "traffic-layout-dense-mobile") {
    const names = { alpha: "VMShell HK", delta: "Zouter HK", bravo: "DataWave HK", charlie: "legendvps SG" };
    testAPI.agents = testAPI.agents.map(agent => ({ ...agent, name: names[agent.id], status: "online" }));
    testAPI.trafficPolicies = [
      ["alpha", 443, "xray", "VMShell-HK-VLESS", "tcp", 88.8],
      ["delta", 8443, "mihomo", "vless-enc-tcp-reality-vision", "tcp", 10.4],
      ["delta", 35966, "ss-rust", "2022-blake3-aes-128-gcm", "both", 157.7],
      ["delta", 22222, "ss-rust", "2022-blake3-aes-128-gcm", "both", 0.00024],
      ["delta", 36623, "ss-rust", "2022-blake3-aes-128-gcm", "both", 0.00008],
      ["delta", 52717, "ss-rust", "2022-blake3-aes-128-gcm", "both", 27.3],
      ["bravo", 29293, "ss-rust", "2022-blake3-aes-128-gcm", "both", 248.5],
      ["bravo", 45690, "ss-rust", "2022-blake3-aes-128-gcm", "both", 39.1],
      ["bravo", 46767, "sing-box", "ss2022-bcf9b7aa", "both", 0.00006],
      ["bravo", 31680, "xray", "HongKong-VLESS-Reality-Vision-Backup", "tcp", 44.6],
      ["bravo", 10086, "mihomo", "mixed-in", "both", 3.2],
      ["bravo", 56821, "sing-box", "tuic-hk-main", "both", 12.7],
      ["charlie", 443, "sing-box", "vless-in-443", "tcp", 6.4],
      ["charlie", 22222, "ss-rust", "2022-blake3-aes-128-gcm", "both", 94.1],
      ["charlie", 22229, "sing-box", "VLESS-Vision-Reality", "tcp", 71.5],
      ["charlie", 8443, "xray", "edge-singapore-secondary", "tcp", 1.9],
      ["charlie", 39999, "mihomo", "socks-in", "both", 0.00012],
    ].map(([agent_id, port, engine, name, protocol, usedGB], index) => {
      const used = (index === 5 ? 0 : usedGB) * 1024 ** 3;
      const received = used * (index % 3 === 0 ? 0.5 : 0.48);
      return {
        id: `trf_dense_${index}`, agent_id, port, engine, name, protocol,
        cycle: "monthly", cycle_anchor: "2026-09-01", period_start: "2026-09-01", period_end: "2026-10-01",
        quota_enabled: [0, 1, 2, 3, 5].includes(index), limit_bytes: ([0, 2, 5].includes(index) ? 100 : 50) * 1024 ** 3, monitoring_enabled: true,
        ...(index === 6 ? { shared_quota: { id: 'share-traffic-layout', limit_bytes: 300 * 1024 ** 3, used_bytes: 225 * 1024 ** 3 } } : {}),
        received_bytes: received, sent_bytes: used - received, used_bytes: used,
        receive_bps: index % 4 === 0 ? 0 : 7000 + index * 1500,
        send_bps: index % 4 === 0 ? 0 : 6900 + index * 1500,
        enforcement_available: true,
        accounting: { source: "nft-dual", client_received: received, client_sent: used - received, target_received: used - received, target_sent: received },
        last_reported_at: new Date().toISOString(), last_collected_at: new Date().toISOString(),
      };
    });
    testAPI.trafficPolicies.push(...Array.from({length:44}, (_, index) => ({...testAPI.trafficPolicies[16], id:`trf_dense_extra_${index}`, port:40000+index})));
    testAPI.agents.forEach((agent,index) => { agent.region_code = ['HK','US','SG',''][index]; });
  }
}
if (mode.startsWith("motion-cards")) {
  testAPI.agents.push(...[1, 2, 3, 4].map(index => onlineAgent(`card-extra-${index}`)));
  testAPI.trafficPolicies.push(...testAPI.trafficPolicies.slice(0, 4).map((policy, index) => ({
    ...policy, id: `trf_card_extra_${index}`, port: policy.port + 100,
  })));
  testAPI.trafficEndpoints = [
    { agent_id: "alpha", name: "Discovered Mihomo listener", engine: "mihomo", port: 19443, protocol: "both" },
    { agent_id: "delta", name: "Discovered SS listener", engine: "ss-rust", port: 19444, protocol: "both" },
  ];
}
if (mode.startsWith("motion-cards")) location.hash = initialAnchor || "#node-settings";
else if (mode.startsWith("motion")) location.hash = "#node-settings";
else if (mode.startsWith("api-layout")) location.hash = initialAnchor === '#api?tab=docs' ? initialAnchor : '#api';
if (mode.startsWith("api-layout")) testAPI.settings = { panel_name: "QControlHub" };
const layoutConfig = engine => engine === "mihomo" ? "log-level: info\nlisteners:\n  - name: socks-in\n    type: socks\n    port: 1080\n    listen: 0.0.0.0\nrules:\n  - MATCH,DIRECT\n" : engine === "ss-rust" ? JSON.stringify({server:"0.0.0.0",server_port:8388,method:"aes-256-gcm",password:"demo-not-a-real-secret",mode:"tcp_and_udp",fast_open:true,ipv6_first:false,timeout:300,unknown:{nested:[true,false,"fixture"],large:"9007199254740993"}}).replace(/"large":"9007199254740993"/,'"large":9007199254740993') : JSON.stringify({log:{loglevel:"warning"},dns:{servers:["1.1.1.1","8.8.8.8"]},inbounds:[{tag:"socks-in",listen:"127.0.0.1",...(engine==="xray"?{port:1080,protocol:"socks",settings:{auth:"noauth",udp:true}}:{listen_port:1080,type:"socks"})},{tag:"http-in",listen:"127.0.0.1",...(engine==="xray"?{port:8080,protocol:"http"}:{listen_port:8080,type:"http"})}],outbounds:[{tag:"direct",...(engine==="xray"?{protocol:"freedom"}:{type:"direct"})}],...(engine==="xray"?{routing:{domainStrategy:"AsIs",rules:[]}}:{route:{final:"direct"}})},null,2);
if (mode.startsWith("motion")) testAPI.settings = { panel_name: "Motion preview", revision: 1, ui_font_scale: 100, default_agent_engines: ["mihomo", "sing-box"] };
if (mode.startsWith("capabilities-settings")) {
  location.hash = "#settings-engines";
  testAPI.settings = { panel_name: "QControlHub Browser Smoke", panel_description: "可信远程编排", revision: 1,
    time_zone: "browser", time_display: "absolute-relative", ui_font_scale: 100, default_config_editor: "structured", default_agent_engines: ["mihomo", "sing-box"],
    task_page_size: 100, task_poll_interval_ms: 600, agent_heartbeat_interval_seconds: 15, agent_metrics_interval_seconds: 1, agent_offline_threshold_seconds: 45,
    task_stale_timeout_seconds: 120, install_task_stale_timeout_seconds: 360, task_max_attempts: 3, public_ip_probe_interval_seconds: 300,
    core_log_minimum_level: "debug", core_log_retention_days: 7, client_connection_retention_days: 30, agent_core_log_max_mib: 16, agent_core_log_rotate_count: 1,
    metric_retention_days: 7, audit_retention_days: 90, task_retention_days: 0, ip_quality_retention_days: 0, tool_record_retention_days: 0, config_revision_retention: 0,
    webhook_url: "", notify_task_failed: true, notify_agent_offline: true, notify_agent_online: true, notify_traffic_quota: true, acme_email: "", cnip_source: null,
  };
}
if (mode.startsWith("config-layout")) {
  testAPI.agents = populatedAgents.map((agent,index)=>({...agent,name:["香港 · HK-01","新加坡 · SG-02","东京 · JP-03","美国 · US-04"][index],features:["managed-config-read-v1","config-files-v1","independent-egress-v1"],capabilities:["xray","sing-box","mihomo","ss-rust"],runtime:Object.fromEntries(["xray","sing-box","mihomo","ss-rust"].map(engine=>[engine,{installed:true,service_status:"running",version:{xray:"26.3.27","sing-box":"1.13.19",mihomo:"1.19.0","ss-rust":"1.25.0"}[engine]}]))}));
  testAPI.layoutTasks = new Map();
  testAPI.layoutConfigs = new Map();
  location.hash = "#live-config";
}
if (mode === "uninstall-writeonly")
  setStorageAccount({ role: "user" });
if (mode.startsWith("bbr")) {
  setStorageAccount({ role: ["bbr-readonly", "bbr-writeonly"].includes(mode) ? "user" : "admin" });
  accountStorage.setItem("qcontrolhub:node-card-order", JSON.stringify(["alpha", "delta", "bravo", "charlie"]));
  testAPI.tcpTasks = [];
  testAPI.tcpMutations = [];
  testAPI.agents = populatedAgents.map((agent, index) => ({
    ...agent, features: index === 3 ? [] : ["system-bbr-v1"],
    metrics: { bbr: {
      available: true, collected_at: new Date().toISOString(), kernel_release: "6.12.46-amd64",
      congestion_control: index === 1 ? "cubic" : "bbr", default_qdisc: "fq_codel",
      available_algorithms: ["reno", "cubic", "bbr"], persistence: "unmanaged",
      parameters: Object.fromEntries(tcpRules.map((rule) => [rule.key,
        rule.key === "net.ipv4.tcp_congestion_control" ? (index === 1 ? "cubic" : "bbr") :
        rule.key === "net.core.default_qdisc" ? "fq_codel" : rule.tuple ? "4096 131072 16777216" :
        rule.max < 4 ? "1" : "4096",
      ])),
      qdiscs: [{ device: "eth0", kind: "mq", root: true }, { device: "eth0", kind: "fq_codel", parent: "1:1", handle: "0:" }],
    } },
  }));
  if (mode === "bbr-preview") {
    testAPI.settings = { panel_name: "QControlHub" };
    testAPI.agents.forEach((agent, index) => {
      agent.name = ["香港 · HK-01", "新加坡 · SG-02", "东京 · JP-03", "美国 · US-04"][index];
    });
  }
  location.hash = "#system-bbr";
}

const json = (value, status = 200, headers = {}) =>
  new Response(value === null ? null : JSON.stringify(value), {
    status,
    headers: { "Content-Type": "application/json", ...headers },
  });

const fixtureFetch = window.fetch.bind(window);
window.fetch = async (input, options = {}) => {
  if (input === "/assets/preset-plans.json") return fixtureFetch(input, options);
  const url = new URL(input instanceof Request ? input.url : input, location.href);
  const path = url.pathname.replace(/^\/api\/v1/, "");
  const method = String(options.method || (input instanceof Request ? input.method : "GET")).toUpperCase();
  testAPI.calls.push({ method, path, query: url.search });
  if (path === '/preferences/ui') {
    testAPI.uiPreferences ||= {values:{},revision:0};
    if (method === 'PATCH') {
      const body=JSON.parse(options.body);
      assert.equal(new Headers(options.headers).get('X-QControlHub-CSRF'), 'browser-test-csrf');
      if (body.revision!==testAPI.uiPreferences.revision) return json({error:'preference revision conflict'},409);
      for(const [page,fields] of Object.entries(body.values)) Object.assign(testAPI.uiPreferences.values[page] ||= {},fields);
      testAPI.uiPreferences.revision++;
    }
    return json(testAPI.uiPreferences);
  }
  if (path === '/tasks/failures' && method === 'POST') {
    testAPI.failureRecords ||= new Map();
    if (!testAPI.failureRecords.has(options.body)) testAPI.failureRecords.set(options.body,`tsk_${testAPI.failureRecords.size.toString(16).padStart(16,'0')}`);
    return json({id:testAPI.failureRecords.get(options.body)},201);
  }
  if (path.startsWith('/preferences/page-size/')) {
    const page = path.split('/').at(-1);
    const preferences = testAPI.pageSizes ||= {};
    preferences[page] ||= { page_size: 30, revision: 0 };
    if (method === 'PUT') {
      if (testAPI.pageSizeFailure) return json({error:'每页条数保存失败'},503);
      const body = JSON.parse(options.body);
      if (body.revision !== preferences[page].revision) return json({error:'每页条数已更新'},409);
      assert.ok([30,50,100,200].includes(body.page_size));
      preferences[page] = { page_size: body.page_size, revision: body.revision + 1 };
    }
    return json(preferences[page]);
  }
  if (path === '/preferences/node-view') {
    testAPI.nodeView ||= { view: 'cards', revision: 1 };
    if (method === 'PUT') {
      assert.equal(new Headers(options.headers).get('X-QControlHub-CSRF'), 'browser-test-csrf');
      const body = JSON.parse(options.body);
      if (body.revision !== testAPI.nodeView.revision) return json({ error: 'node view revision conflict' }, 409);
      assert.ok(['cards', 'list'].includes(body.view), '节点视图提交非法值');
      testAPI.nodeView = { view: body.view, revision: testAPI.nodeView.revision + 1 };
    }
    return json(testAPI.nodeView);
  }
  if (path === "/preferences/traffic-order") {
    testAPI.trafficOrder ||= { ids: JSON.parse(accountStorage.getItem("qcontrolhub:traffic-card-order") || "[]"), revision: 1 };
    if (method === "PUT") {
      assert.equal(new Headers(options.headers).get("X-QControlHub-CSRF"), "browser-test-csrf");
      if (testAPI.failTrafficOrder) return json({ error: "fixture save failed" }, 503);
      const input = JSON.parse(options.body);
      if (input.revision !== testAPI.trafficOrder.revision) return json({ error: "traffic order revision conflict" }, 409);
      testAPI.trafficOrder = { ids: input.ids, revision: testAPI.trafficOrder.revision + 1 };
    }
    return json(testAPI.trafficOrder);
  }
  if (path === "/preferences/node-order") {
    testAPI.nodeOrder ||= JSON.parse(accountStorage.getItem("qch:test:node-order") || "null") || { ids: JSON.parse(accountStorage.getItem("qcontrolhub:node-card-order") || "null") || testAPI.agents.map(agent => agent.id), revision: 1 };
    if (method === "PUT") {
      assert.equal(new Headers(options.headers).get("X-QControlHub-CSRF"), "browser-test-csrf");
      if (testAPI.failNodeOrder) return json({ error: "fixture save failed" }, 503);
      const input = JSON.parse(options.body), selected = new Set(input.ids), ids = [...input.ids];
      testAPI.nodeOrder = { ids: testAPI.nodeOrder.ids.map(id => selected.has(id) ? ids.shift() : id), revision: testAPI.nodeOrder.revision + 1 };
    }
    // Mock persistence survives this fixture's document reload; real database
    // durability and isolated devices are covered by the account-order suite.
    accountStorage.setItem("qch:test:node-order", JSON.stringify(testAPI.nodeOrder));
    return json(testAPI.nodeOrder);
  }
  if (mode === "tasks-preview") {
    const certificate = {
      id: "responsive-certificate", name: "移动布局示例", source: "import", owned: true,
      status: "valid", domains: ["a-long-name-for-mobile-certificate-details.example.test"],
      key_type: "ECDSA P-256", not_before: "2026-11-01T10:20:30Z",
      not_after: "2027-02-01T10:20:30Z", saved_at: "2026-11-01T10:20:30Z",
      fingerprint: "A1:BC:29:3D:47:5F:68:70:81:99:A0:BB:C5:D0:E7:FE:00:12:24:36:48:5A:6C:7E:80:92:A4:B6:C8:DA:EC:FE",
    };
    if (method === "GET" && path === "/certificates") return json({ items: [certificate], encryption_ready: true });
    if (method === "GET" && path === `/certificates/${certificate.id}`) return json({ certificate });
    if (method === "GET" && path === "/tasks") return json(testAPI.previewTasks);
    if (method === "GET" && path.endsWith("/retry-editor")) return json({ task: testAPI.previewTasks[0], config: testAPI.retryConfig });
    if (method === "POST" && path.endsWith("/edit-retry")) {
      const payload = JSON.parse(options.body);
      testAPI.retryConfig = { ...testAPI.retryConfig, content: payload.content, version: testAPI.retryConfig.version + 1 };
      return json({ config: testAPI.retryConfig, task: { id: "preview-retry" } });
    }
  }
  if (method === "GET" && path === "/agent-access") return json({ isolated: false, revision: 1, shares: [] });
  if (mode.startsWith("traffic-layout") || mode.startsWith("motion")) {
    if (path === "/traffic-usage") {
      if (testAPI.trafficDetailFailure?.policyID === url.searchParams.get('policy_id')) {
        return json({ error: testAPI.trafficDetailFailure.message }, testAPI.trafficDetailFailure.status);
      }
      const month = url.searchParams.get('month') || new Date().toISOString().slice(0,7);
      const policy = url.searchParams.get('policy_id'), agent = url.searchParams.get('agent_id');
      const days = testAPI.trafficDays || (testAPI.trafficPolicies || []).map(item => ({
        agent_id:item.agent_id, policy_id:item.id, day:month + '-01',
        received_bytes:item.received_bytes || 0, sent_bytes:item.sent_bytes || 0, used_bytes:item.used_bytes || 0,
      }));
      return json({month, timezone:'UTC', days:days.filter(day => (!policy || !day.policy_id || day.policy_id === policy) && (!agent || !day.agent_id || day.agent_id === agent))});
    }
    if (path === "/traffic-policies") {
      const policies = (testAPI.trafficPolicies || []).map(policy => ({ deployment_confirmed: true, is_current_user: true, ...policy }));
      return json(url.searchParams.get('view') === 'page' ? { policies, agents: testAPI.agents.map(agent => ({id:agent.id,name:agent.name,region_code:agent.labels?.region_code || agent.region_code || '',status:agent.status,can_manage:agent.can_manage,capabilities:agent.capabilities})) } : policies);
    }
    if (path === "/traffic-endpoints") return json([...(testAPI.trafficPolicies || []).filter(p => p.deployment_confirmed !== false), ...(testAPI.trafficEndpoints || [])].map(endpoint => ({ is_current_user: true, ...endpoint })));
    if (path === "/traffic-endpoints/sync") {
      if (method === "GET") {
        if (testAPI.trafficPreviewGate) await testAPI.trafficPreviewGate;
        if (testAPI.trafficPreviewUnauthorized) return json({ error: "session expired" }, 401);
        if (testAPI.trafficPreviewFailure) return json({ error: "preview unavailable" }, 500);
        return json({ snapshot: "scan-version-1", candidates: testAPI.trafficCandidates.map(candidate => ({ is_current_user: true, ...candidate })) });
      }
      const body = JSON.parse(options.body);
      testAPI.trafficSnapshot = body.snapshot;
      testAPI.trafficSelection = body.selections;
      if (testAPI.trafficSyncGate) await testAPI.trafficSyncGate;
      if (testAPI.trafficSyncStale) return json({error:"配置或部署版本已变化，请重新扫描"},409);
      if (testAPI.trafficSyncFailure) return json({ error: "sync unavailable" }, 500);
      testAPI.trafficCandidates = testAPI.trafficCandidates.filter(candidate => {
        if (!body.selections.some(item => item.agent_id === candidate.agent_id && item.port === candidate.port)) return true;
        testAPI.trafficPolicies.push({ ...candidate, id: `trf_sync_${candidate.port}`, quota_enabled: false, monitoring_enabled: true });
        return false;
      });
      return json({ changed_agents: [...new Set(body.selections.map(item => item.agent_id))] });
    }
  }
  if (method === "GET" && mode.startsWith("shared-node") && path === "/agents/alpha/configs/mihomo/workspace") {
    if (testAPI.inboundFailure) return json({error:'temporary inbound failure'}, 503);
    if (testAPI.inboundGate) await testAPI.inboundGate;
    return json({ agent: testAPI.agents.find(agent => agent.id === "alpha"), config: { updated_at: "2026-12-25T11:05:00Z" }, inbound_rows: [] });
  }
  if (method === "GET" && mode.startsWith("node-task-lifecycle") && path === "/agents/runtime-parity/configs/sing-box/workspace") {
    return json({ agent: testAPI.agents.find(agent => agent.id === "runtime-parity") });
  }
  if (mode.startsWith("config-layout")) {
    if (!["GET", "HEAD", "OPTIONS"].includes(method)) assert.equal(new Headers(options.headers).get("X-QControlHub-CSRF"), "browser-test-csrf");
    if (path === "/access-controls") return json(testAPI.agents.flatMap(agent => ["xray", "sing-box"].flatMap(engine => {
      const config = testAPI.layoutConfigs.get(`${agent.id}-${engine}`);
      return ["socks-in", "http-in"].map((tag, i) => ({
        agent_id: agent.id, agent_name: agent.name, agent_status: agent.status, engine, tag, port: i ? 8080 : 1080,
        config_id: config?.id, config_version: config?.version ?? 8, block_mainland_destination: !i, block_mainland_source: Boolean(i),
      }));
    })));
    if (path === "/settings") return json({panel_name:"QControlHub"});
    if (path.endsWith("/workspace")) {
      const [, , agentID, , engine] = path.split("/"), key = `${agentID}-${engine}`;
      if (!testAPI.layoutConfigs.has(key)) testAPI.layoutConfigs.set(key, {id:`cfg-layout-${key}`,agent_id:agentID,engine,version:8,name:"节点实际配置",description:"",updated_at:"2026-11-05T10:00:00Z",content:layoutConfig(engine)});
      return json({agent:testAPI.agents.find(agent=>agent.id===agentID),config:testAPI.layoutConfigs.get(key),
        catalog:{fields:[{key:"dns",label:"DNS",scope:"global"}]},present_fields:{dns:true},
        managed_objects:['xray','sing-box'].includes(engine) ? [
          {section:'inbounds',tag:'socks-in',enabled:true,inbound:true},
          {section:'outbounds',tag:'direct',kind:engine==='xray'?'freedom':'direct',enabled:true,inbound:false},
        ] : [],
        protocols:[{key:'socks',name:'SOCKS'}],
        inbounds:[{tag:'socks-in',port:1080,protocol:'socks'}],
        inbound_rows:[
          {section:'inbounds',tag:'socks-in',target_tag:'socks-in',port:1080,projection_index:0,client_export:true},
          {section:'inbounds',tag:'http-in',target_tag:'http-in',port:8080},
        ],
        inbound_targets:["socks-in","http-in"].map((tag,i)=>({tag,port:i?8080:1080,kind:i?"http":"socks"}))});
    }
    if (path.endsWith("/fields/dns")) return json({key:"dns",version:8,present:true,fragment:'{"servers":["1.1.1.1","8.8.8.8"]}'});
    if (/^\/configs\/cfg-layout-[^/]+\/revisions(?:\/\d+)?$/.test(path)) {
      const config = [...testAPI.layoutConfigs.values()].find(item=>item.id===path.split("/")[2]);
      return json(/\/\d+$/.test(path)?config:[config]);
    }
    if (method === "POST" && /^\/agents\/[^/]+\/configs\/[^/]+\/source$/.test(path)) {
      const [, , agentID, , engine] = path.split("/"), key = `${agentID}-${engine}`, previous = testAPI.layoutConfigs.get(key), input = JSON.parse(options.body);
      if (input.version !== previous.version || input.intent !== "deploy") return json({error:"配置已变化或部署方式无效"},409);
      if (testAPI.layoutSaveGate) await testAPI.layoutSaveGate;
      const saved = {...previous,...input,version:previous.version+1,updated_at:"2026-11-05T10:00:01Z"};
      if (engine === "ss-rust") saved.content = saved.content.replace(/\n +|\n$/g, "");
      testAPI.layoutConfigs.set(key,saved);
      const task = {id:options.headers?.["X-Config-Task-ID"] || `layout-${testAPI.layoutTasks.size}`,agent_id:agentID,engine,config_id:saved.id,config_version:saved.version,action:"deploy",status:"succeeded"};
      testAPI.layoutTasks.set(task.id,task);return json({config:saved,task});
    }
    if (method === "PUT" && /^\/agents\/[^/]+\/configs\/[^/]+$/.test(path)) {
      const [, , agentID, , engine] = path.split("/"), key = `${agentID}-${engine}`, previous = testAPI.layoutConfigs.get(key), input = JSON.parse(options.body);
      if (input.version !== previous.version) return json({error:"配置已变化"},409);
      if (testAPI.layoutSaveGate) await testAPI.layoutSaveGate;
      const saved = {...previous,...input,version:previous.version+1,updated_at:"2026-11-05T10:00:01Z"};
      if (engine === "ss-rust") saved.content = saved.content.replace(/\n +|\n$/g, "");
      testAPI.layoutConfigs.set(key,saved); return json(saved);
    }
    if (path === "/tasks" && method === "POST") {
      const input = JSON.parse(options.body);
      const task = {id:`layout-${testAPI.layoutTasks.size}`,status:"succeeded",...input};
      testAPI.layoutTasks.set(task.id,task);return json(task);
    }
    if (path.startsWith("/tasks/") && testAPI.layoutTasks.has(path.split("/")[2])) {
      const task = testAPI.layoutTasks.get(path.split("/")[2]);
      return json(path.endsWith("/config-snapshot")?{content:layoutConfig(task.engine)}:task);
    }
  }
  if (mode.startsWith("motion") && method === "POST" && path === "/auth/login")
    return json({ error: "test login failure" }, 401);
  if (!["GET", "HEAD", "OPTIONS"].includes(method))
    assert.equal(
      new Headers(options.headers).get("X-QControlHub-CSRF"),
      "browser-test-csrf",
      `mutation ${method} ${path} 缺少 CSRF 头`,
    );
  if (method === "GET" && path === "/auth/session")
    return json(mode === "tasks-preview" && navigationUser
      ? { role: "user", user_id: "navigation-user", username:"operator-with-a-very-long-account-name-for-navigation", permissions: ["overview.read", "agents.read", "agent-config.read", "core-logs.read", "tasks.read", "agent-access.read"], csrf_token: "browser-test-csrf" }
      : mode === "uninstall-writeonly"
      ? { role: "user", permissions: ["agents.read", "tasks.execute", "metrics.read"], csrf_token: "browser-test-csrf" }
      : mode === "bbr-writeonly"
      ? { role: "user", permissions: ["agents.read", "agents.manage", "tasks.execute"], csrf_token: "browser-test-csrf" }
      : mode.startsWith("shared-node")
      ? { role: "user", user_id: "recipient", permissions: ["agents.read", "agents.manage", "enrollment.manage", "agent-config.read", "agent-config.write", "configs.read", "tasks.read", "tasks.execute", "metrics.read"], csrf_token: "browser-test-csrf" }
      : mode === "readonly" || mode.endsWith("-readonly")
      ? { role: "user", permissions: readPermissions, csrf_token: "browser-test-csrf" }
      : { role: "admin", csrf_token: "browser-test-csrf" });
  if (method === "GET" && path === "/system-tcp/parameters") return json(tcpRules);
  if (method === "GET" && path === "/system-tcp/tasks") {
    const latest = new Map();
    for (const task of testAPI.tcpTasks || []) {
      if (url.searchParams.get("agent_id") && task.agent_id !== url.searchParams.get("agent_id")) continue;
      if (!latest.has(task.agent_id) || task.created_at >= latest.get(task.agent_id).created_at) latest.set(task.agent_id, task);
    }
    return json([...latest.values()]);
  }
  if (mode.startsWith("bbr") && path === "/tasks") {
    if (method === "GET") return json(testAPI.tcpTasks.filter((task) => task.action === url.searchParams.get("action") && (!url.searchParams.get("agent_id") || task.agent_id === url.searchParams.get("agent_id"))));
    if (method === "POST") {
      const payload = JSON.parse(options.body);
      testAPI.tcpMutations.push(payload);
      if (testAPI.tcpFailure) return json({ error: "TCP test failure" }, 503);
      const task = { ...payload, id: `tcp-${testAPI.tcpTasks.length}`, created_at: new Date().toISOString(), status: "pending" };
      testAPI.tcpTasks.push(task);
      return json(task, 201);
    }
  }
  if (mode.startsWith("motion") && method === "GET" && path === "/tasks")
    return json(testAPI.tasks || []);
  if (method === "GET" && path === "/overview")
    return json(mode.startsWith("client-layout")
      ? { agents: testAPI.agents.length, agents_online: testAPI.agents.filter((agent) => agent.status === "online").length }
      : { agents: mode === "empty" ? 0 : populatedAgents.length, agents_online: mode === "empty" ? 0 : 3 });
  if (method === "GET" && path === "/settings/notifications") return json({
    webhook_signing_configured: true,
    configuration: { revision: 1, channels: [], rules: [], templates: {} },
    events: { 'agent.offline': '节点离线' }, variables: ['agent'], variable_descriptions: { agent: '节点名称' },
    defaults: { 'agent.offline': { title: '节点离线', body: '{{agent}}' } }, update: {},
  });
  if (method === "GET" && path === "/settings/notifications/deliveries") return json([]);
  if (path === "/branding") return json({logo: testAPI.branding?.logo || ""});
  if (path === "/settings/web-access") {
    testAPI.webAccess ||= { node_ip_only: initialAnchor === '#settings?node_ip_only=true', revision: 1 };
    if (method === 'GET') return json(testAPI.webAccess);
    const body = JSON.parse(options.body);
    assert.equal(Object.keys(body).sort().join(','), 'node_ip_only,revision');
    if (testAPI.webAccessDenied) return json({ error: '请先通过已有节点的 IP 访问面板。' }, 400);
    if (body.revision !== testAPI.webAccess.revision) return json({ error: '面板访问限制已更改' }, 409);
    testAPI.webAccess = { node_ip_only: body.node_ip_only, revision: body.revision + 1 };
    return json(testAPI.webAccess);
  }
  if (path === "/settings/branding") {
    testAPI.branding ||= {logo:"",revision:1};
    if (method === "GET") return json(testAPI.branding);
    if (testAPI.brandingGate) await testAPI.brandingGate;
    if (testAPI.brandingFailure) return json({error:"Logo 保存失败"},409);
    const body=JSON.parse(options.body);
    if (body.revision !== testAPI.branding.revision) return json({error:"Logo 已由其他会话修改"},409);
    testAPI.branding={logo:body.logo,revision:body.revision+1}; return json(testAPI.branding);
  }
  if (method === "GET" && path === "/settings")
    return json(testAPI.settings || { panel_name: "QControlHub Browser Smoke" });
  if (mode.startsWith("users-layout") && method === "GET" && path === "/agent-directory") return json(testAPI.agents);
  if (mode.startsWith("users-layout") && method === "GET" && path === "/users")
    return json(testAPI.users);
  if (mode.startsWith("users-layout") && /^\/users\/[^/]+\/agent-access$/.test(path)) {
    const id = decodeURIComponent(path.split("/")[2]);
    const access = testAPI.userAccess[id];
    if (method === "GET") return json(access);
    if (method === "PUT") {
      const payload = JSON.parse(options.body);
      if (payload.revision !== access.revision) return json({ error: "stale allocation" }, 409);
      for (const share of payload.shares) {
        const previous = access.shares.find(item => item.agent_id === share.agent_id);
        if (share.reinvite && (!share.enabled || previous?.status !== "rejected"))
          return json({ error: "only a rejected share can be reinvited" }, 400);
      }
      testAPI.allocationWrites.push({ user_id: id, ...payload });
      testAPI.userAccess[id] = {
        ...access, ...payload, revision: access.revision + 1,
        shares: payload.shares.map(share => {
          const previous = access.shares.find(item => item.agent_id === share.agent_id);
          const invite = share.enabled && (share.reinvite || !previous?.enabled || (previous.status === "accepted" && share.engines.some(engine => !previous.engines.includes(engine))));
          return {
            id: `shr_${share.agent_id}`, used_bytes: 0, ...previous, ...share,
            status: invite ? "pending" : previous?.status || "pending", reinvite: false,
          };
        }),
      };
      return json(testAPI.userAccess[id]);
    }
  }
  if (path === "/settings/deployment" && mode.startsWith("capabilities-settings"))
    return json({ secure_transport: true, database_tls_verified: true, config_encryption_configured: true, webhook_signing_configured: true, trusted_proxy_count: 1, control_plane_version: "preview", agent_package_version: "preview" });
  if (method === "PUT" && path === "/settings" && (mode.startsWith("capabilities-settings") || mode.startsWith("motion"))) {
    if (testAPI.settingsGate) await testAPI.settingsGate;
    if (testAPI.settingsFailure) return json({ error: "settings save failed" }, 409);
    const body = JSON.parse(options.body);
    assert.equal(new Headers(options.headers).get("X-QControlHub-CSRF"), "browser-test-csrf");
    if (body.revision !== testAPI.settings.revision) return json({error: "settings revision conflict"}, 409);
    testAPI.settings = { ...body, revision: testAPI.settings.revision + 1 };
    return json(testAPI.settings);
  }
  if (method === "GET" && /^\/agents\/[^/]+\/proxies$/.test(path)) {
    const agent = testAPI.agents.find(item => item.id === path.split("/")[2]);
    if (!agent || agent.can_manage === false) return json({error:"无权查看节点代理"},403);
    return json({agent_id:agent.id,status:agent.status,supported:agent.features.includes("managed-proxies-v1"),...agent.managed_proxies,tasks:testAPI.proxyTasks});
  }
  if (method === "GET" && path === "/agents" && testAPI.agentsFailure) return json({error:"temporary runtime failure"}, testAPI.agentsFailure === 403 ? 403 : 503);
  if (method === "GET" && path === "/agents") {
    if (testAPI.agentsGate) await testAPI.agentsGate;
    if (mode === "bbr-preview") {
      for (const agent of testAPI.agents)
        if (agent.status === "online") agent.metrics.bbr.collected_at = new Date().toISOString();
    }
    if (mode === 'empty') return json([]);
    if (url.searchParams.get('view') === 'detail') return json(testAPI.agents.filter(a => a.id === url.searchParams.get('agent_id')));
    if (url.searchParams.get('view') === 'monitor') {
      return json(testAPI.agents.map(({id, name, status, arch, last_seen, can_manage, region_code, labels, node_ips, metrics, runtime}) => ({
        id, name, status, arch, last_seen, can_manage, region_code, labels, node_ips, metrics,
        runtime: Object.fromEntries(Object.entries(runtime || {}).filter(([,state]) => state.installed)
          .map(([key, state]) => [key, {installed:true, service_status:state.service_status}]))
      })));
    }
    return json(testAPI.agents);
  }
  if (method === "GET" && path === "/core-log-sources") return json(testAPI.logSources || testAPI.agents.flatMap(agent => ["mihomo", "xray", "sing-box", "ss-rust"].map(engine => ({agent_id:agent.id,name:agent.name,instance_id:"main",engine,owner_id:"",username:"主实例",features:agent.features,status:agent.status === "offline" ? "offline" : (agent.features || []).includes("core-logs-v1") ? agent.runtime?.[engine]?.core_log_status || "pending" : "unsupported",grant_revision:"fixture"}))));
  if (method === "GET" && path === "/core-logs" && (mode.startsWith("logs") || mode.startsWith("motion"))) {
    const limit = Number(url.searchParams.get("limit") || 1000);
    const agent = url.searchParams.get("agent_id") || "alpha";
    if (testAPI.logGates?.[`${agent}:${limit}`]) await testAPI.logGates[`${agent}:${limit}`];
    if (options.signal?.aborted) throw new DOMException("Aborted", "AbortError");
    if (testAPI.logFailure) return json({ error: "temporary log failure" }, testAPI.logFailure);
    const etag = `"fixture:${agent}:${limit}:${testAPI.logNewCount || 0}:${Boolean(testAPI.longLogs)}:${testAPI.logRevision || 0}:${testAPI.logCounts || ''}"`;
    const conditional = new Headers(options.headers).get("If-None-Match");
    testAPI.logResponses ||= [];
    if (conditional === etag) {
      testAPI.logResponses.push({ agent, limit, status: 304, conditional });
      return json(null, 304, { ETag: etag });
    }
    testAPI.logResponses.push({ agent, limit, status: 200, conditional });
    return json(["mihomo", "xray", "sing-box", "ss-rust"].flatMap((engine, engineIndex) =>
      Array.from({ length: Math.min(limit, testAPI.logCounts?.[engineIndex] ?? limit) }, (_, index) => ({
        id: engineIndex * 10000 + (index < (testAPI.logNewCount || 0) ? 9000 + testAPI.logNewCount - index : index + 1 - (testAPI.logNewCount || 0)), agent_id: agent, instance_id: url.searchParams.get("instance_id") || "main", engine, level: "warning",
        message: `${agent} ${engine} pressure entry ${index - (testAPI.logNewCount || 0)}${testAPI.logRevision ? " corrected" : ""}${testAPI.longLogs ? " 长日志连接内容".repeat(180) : ""}`, logged_at: "2026-09-06T00:00:00Z",
      }))), 200, { ETag: etag });
  }
  if (method === "GET" && path === "/deployments") return json(testAPI.deployments);
  if (method === "GET" && path === "/client-access" && testAPI.clientAccessEntries)
    return json(testAPI.clientAccessEntries);
  if (method === "GET" && path === "/client-access" && ["ports","ports-mobile","shell-layout","shell-layout-mobile","readonly","regions","regions-preview"].includes(mode)) {
    if (testAPI.accessGate) await testAPI.accessGate;
    const profiles = (address) => [20001,20002].map((port,index) => {
      const tag = `ss-rust-${index+1}`;
      const name = testAPI.profileNames[port] || tag;
      const mode = testAPI.profileModes[port] || "auto";
      const override = testAPI.profileAddresses[port] || "";
      const effective = override || (mode === "ipv6" ? "[2001:db8::1]" : address);
      return {tag,port,client_name:testAPI.profileNames[port] || "",protocol:"Shadowsocks",address:effective,address_mode:mode,address_overridden:Boolean(override),profile:{format:"Shadowsocks SIP002 URI",uri:`ss://example@${effective}:${port}#${encodeURIComponent(name)}`,fields:[]}};
    });
    return json([{agent_id:"alpha",agent_name:"ALPHA",engine:"ss-rust",config_version:8,address:"edge.example.com",source:"test",address_mode:"auto",profiles:profiles("edge.example.com"),address_options:[
      {address:"edge.example.com",family:"ipv4",source:"test",profiles:profiles("edge.example.com")},
      {address:"2001:db8::1",family:"ipv6",source:"test",profiles:profiles("[2001:db8::1]")},
    ]}]);
  }
  if (method === "PUT" && path === "/agents/alpha/client-address") {
    const payload = JSON.parse(options.body);
    testAPI.profileSaves.push(payload);
    if (testAPI.profileSaveFailure) return json({error:"temporary profile save failure"},503);
    if (testAPI.profileSaveGate) await testAPI.profileSaveGate;
    if (payload.profile) {
      if (payload.name !== undefined) testAPI.profileNames[payload.profile.port] = payload.name;
      if (payload.address_mode !== undefined) testAPI.profileModes[payload.profile.port] = payload.address_mode;
      if (payload.address !== undefined) testAPI.profileAddresses[payload.profile.port] = payload.address;
    } else if (payload.address !== undefined || payload.ip_source) {
      const agent = testAPI.agents.find(agent => agent.id === 'alpha');
      agent.labels = { ...agent.labels };
      for (const key of ['client_address', 'public_host', 'public_ip', 'node_ip_mode', 'node_ip_interface']) delete agent.labels[key];
      if (payload.address) agent.labels.client_address = payload.address;
      if (payload.ip_source) agent.labels.node_ip_mode = payload.ip_source;
      if (payload.ip_interface) agent.labels.node_ip_interface = payload.ip_interface;
    }
    return json(payload);
  }
  if (method === "PUT" && /^\/agents\/[^/]+\/name$/.test(path)) {
    if (testAPI.renameFailure) return json({ error: "temporary rename failure" }, 503);
    const agentID = decodeURIComponent(path.split("/")[2]);
    const { name } = JSON.parse(String(options.body || "{}"));
    if (testAPI.renameGate) await testAPI.renameGate;
    testAPI.agents = testAPI.agents.map((agent) => agent.id === agentID ? { ...agent, name } : agent);
    return json({ name });
  }
  if (method === "PUT" && /^\/agents\/[^/]+\/time-zone$/.test(path)) {
    if (testAPI.timeZoneSaveFailure) return json({ error: "temporary time zone failure" }, 503);
    const agentID = decodeURIComponent(path.split("/")[2]);
    const input = JSON.parse(String(options.body || "{}"));
    const agent = testAPI.agents.find((item) => item.id === agentID);
    const same = input.mode === agent.time_zone?.mode && (input.mode === "auto" || input.time_zone === agent.time_zone?.time_zone);
    if (input.revision !== (agent.time_zone?.revision || 0) && !same) return json({ error: "Agent time zone settings changed; reload and retry" }, 409);
    testAPI.timeZoneSaves.push({ agentID, ...input });
    agent.time_zone = {
      mode: input.mode, time_zone: input.time_zone || agent.time_zone?.time_zone || "",
      applied_time_zone: agent.time_zone?.applied_time_zone || "", status: "applying", error: "",
      revision: (agent.time_zone?.revision || 0) + 1,
    };
    const saved = structuredClone(agent.time_zone);
    if (testAPI.timeZoneSaveGate) await testAPI.timeZoneSaveGate;
    return json(saved);
  }
  if (method === "DELETE" && /^\/agents\/[^/]+$/.test(path)) {
    if (testAPI.deleteHang) {
      await new Promise((_, reject) => {
        if (options.signal?.aborted) reject(options.signal.reason);
        else options.signal?.addEventListener("abort", () => reject(options.signal.reason), { once: true });
      });
    }
    if (testAPI.deleteGate) await testAPI.deleteGate;
    if (testAPI.deleteFailure) return json({ error: "temporary delete failure" }, 503);
    const agentID = decodeURIComponent(path.split("/")[2]);
    testAPI.agents = testAPI.agents.filter((agent) => agent.id !== agentID);
    return json(null, 204);
  }
  if (method === "PUT" && /^\/agents\/[^/]+\/capabilities\/[^/]+$/.test(path)) {
    if (testAPI.capabilityFailure || testAPI.capabilityFailures?.has(path.split("/").at(-1))) return json({ error: "capability save failure" }, 409);
    const [, , id, , engine] = path.split("/");
    const { enabled } = JSON.parse(options.body);
    const agent = testAPI.agents.find((item) => item.id === id);
    if (agent.runtime?.[engine]?.installed) {
      agent.capability_transitions ||= {};
      agent.capability_transitions[engine] = { task_id: `capability-${Date.now()}`, status: "pending", enabled };
      return json({ enabled: agent.capabilities.includes(engine), task_id: agent.capability_transitions[engine].task_id }, 202);
    }
    agent.capabilities = agent.capabilities.filter((item) => item !== engine);
    if (enabled) agent.capabilities.push(engine);
    return json({ enabled });
  }
  if (method === "GET" && path === "/regions")
    return testAPI.regionCatalogFailure ? json({ error: "temporary catalog failure" }, 503) : json(["CN", "HK", "MO", "TW", "US", "SG", "JP", "GB", "DE", "FR", "AQ", "KR", "CA", "AU", "NL", "IN", "AT", "BE", "BO", "BR", "CH", "ES", "FI", "FK", "IE", "IS", "IT", "LU", "MX", "MY", "NO", "NZ", "PH", "PL", "RS", "RU", "SE", "SV", "TH", "TR", "VN", "ZA"]);
  if (method === "PUT" && /^\/agents\/[^/]+\/region$/.test(path)) {
    if (testAPI.regionSaveFailure) return json({ error: "temporary region save failure" }, 503);
    if (testAPI.regionSaveGate) await testAPI.regionSaveGate;
    const agent = testAPI.agents.find((item) => item.id === path.split("/")[2]);
    const { country_code } = JSON.parse(options.body);
    if (country_code) agent.labels.region_code = country_code;
    else delete agent.labels.region_code;
    return json({ country_code });
  }
  if (method === "GET" && path === "/agents/alpha/region") {
    const country_code = testAPI.agents.find((item) => item.id === "alpha")?.labels.region_code || "TW";
    if (testAPI.regionLookupGate) await testAPI.regionLookupGate;
    return json({ ip: "8.8.8.8", country_code });
  }
  if (method === "GET" && path === "/enrollment-tokens") return json(testAPI.enrollmentRecords);
  if (method === "GET" && /^\/agents\/[^/]+\/configs$/.test(path)) return json(testAPI.savedConfigs.filter((item) => path.includes(item.agent_id)));
  if (path === '/metrics/runtime-parity' && testAPI.historyGate) await testAPI.historyGate;
  if (method === "GET" && path.startsWith("/metrics/")) return testAPI.metricFailure ? json({error:"temporary metric history failure"},503) : json(testAPI.metricSamples.get(path.slice('/metrics/'.length)) || []);
  if (method === "POST" && path === "/enrollment-tokens") {
    testAPI.lastEnrollmentRequest = JSON.parse(options.body);
    if (testAPI.enrollmentGate) await testAPI.enrollmentGate;
    if (testAPI.enrollmentFailure) return json({ error: "temporary enrollment failure" }, 503);
    return json({ token: "browser-test-enrollment", name: "browser-node" });
  }
  if (method === "POST" && /^\/agents\/[^/]+\/enrollment-command$/.test(path))
    return json({ token: "browser-test-enrollment", name: "ALPHA" });
  if (method === "POST" && path === "/enrollment-tokens/enr-alpha/command")
    return json({ token: "browser-test-enrollment", name: "ALPHA" });
  if (method === "DELETE" && path.startsWith("/enrollment-tokens/")) {
    if (testAPI.enrollmentDeleteGate) await testAPI.enrollmentDeleteGate;
    if (testAPI.enrollmentDeleteFailure) return json({ error: "temporary enrollment deletion failure" }, 503);
    const id = decodeURIComponent(path.slice("/enrollment-tokens/".length));
    testAPI.enrollmentRecords = testAPI.enrollmentRecords.filter(record => record.id !== id);
    return json(null, 204);
  }
  if (method === "POST" && path === "/tasks") {
    const payload = JSON.parse(String(options.body || "{}"));
    testAPI.submittedTasks.push(payload);
    if (testAPI.taskMode !== "deferred") return json({ id: `task-${payload.agent_id}` });
    return await new Promise((resolve) => {
      testAPI.pendingTasks.push({
        payload,
        ok: (value) => {
          testAPI.taskStates.set(value.id, {id:value.id, agent_id:payload.agent_id, action:payload.action,
            engine:payload.engine, shared_traffic_id:payload.expected_instance_id, status:'pending'});
          if (payload.batch_id) {
            const batch = testAPI.batchReceipts.get(payload.batch_id) || [];
            batch.push({batch_id:payload.batch_id, agent_id:payload.agent_id, action:payload.action,
              engine:payload.engine, instance_id:payload.expected_instance_id, task_id:value.id});
            testAPI.batchReceipts.set(payload.batch_id, batch);
          }
          resolve(json(value));
        },
        fail: (message, status = 503) => resolve(json({ error: message }, status)),
        skip: () => resolve(json(null, 204)),
      });
    });
  }
  if (method === 'GET' && path.startsWith('/task-batches/')) {
    const id = path.split('/').at(-1);
    const batch = id === 'latest-node' ? [...testAPI.batchReceipts.values()].at(-1) : testAPI.batchReceipts.get(id);
    return json((batch || []).map(item => ({...item, status:testAPI.taskStates.get(item.task_id)?.status || 'unknown'})));
  }
  if (method === 'GET' && path === '/tasks' && url.searchParams.get('view') === 'status') {
    const ids = url.searchParams.get('task_ids').split(',');
    assert.ok(ids.length <= 100, '任务状态查询超过分组上限');
    return json(ids.map(id => testAPI.taskStates.get(id)).filter(Boolean));
  }
  if (method === "GET" && /^\/tasks\/[^/]+$/.test(path) && mode === "uninstall-writeonly")
    return json({ error: "tasks.read permission required" }, 403);
  if (method === "GET" && /^\/tasks\/[^/]+$/.test(path))
    return json(testAPI.taskStates.get(path.split("/")[2]) || { status: "pending" });
  if (method === "POST" && path === "/auth/logout") return json(null, 204);
  return json([]);
};

  return { mode, testAPI, onlineAgent, populatedAgents, initialAnchor };
}
