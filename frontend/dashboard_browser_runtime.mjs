import { assertDialogFooter } from "./browser/assertions.mjs";
import { accountStorage, setStorageAccount } from "./modules/account-storage.js";
import { deduplicateProbeGroupName, formatDefaultProbeGroupName } from "./modules/dashboard-model.js";

const assert = (condition, message) => {
  if (!condition) throw new Error(message);
};
const delay = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const waitFor = async (test, message) => {
  const deadline = performance.now() + 7000;
  while (!test()) {
    if (performance.now() > deadline) throw new Error(message);
    await delay(25);
  }
};
const GiB = 1024 ** 3;
// One probe sample a minute, oldest first; the newest one matches `latest`.
const PROBE_TRACE_MS = [41.9, 42.6, 42.1, 43.4, 42.8, 44.9, 43.1, 42.4, 43.0, 44.2, 42.1, 43.8];
const probeHistory = () => PROBE_TRACE_MS.map((ms, index, all) => ({
  id: `s${index + 1}`,
  sampled_at: new Date(Date.now() - 5000 - (all.length - 1 - index) * 60000).toISOString(),
  state: "succeeded",
  forward: { avg_ms: ms, loss_percent: 0, reached: true },
  reverse: { avg_ms: Number((ms + 1.6).toFixed(1)), loss_percent: index === all.length - 1 ? 20 : 0, reached: true },
}));

export async function testDashboardRuntime(mode, preview = false) {
  const cspViolations = [];
  document.addEventListener("securitypolicyviolation", (event) => cspViolations.push(event.effectiveDirective));
  const limited = mode === "dashboard-limited";
  const readonly = mode === "dashboard-readonly";
  const hasPanel = !limited && !readonly;
  const session = {
    role: limited || readonly ? "user" : "admin",
    user_id: limited || readonly ? "dashboard-user" : undefined,
    csrf_token: "browser-test-csrf",
    permissions: limited
      ? ["overview.read"]
      : readonly
        ? ["overview.read", "agents.read", "tasks.read", "traffic.read", "metrics.read", "settings.read", "agent-config.read"]
        : ["overview.read", "agents.read", "tasks.read", "tasks.execute", "traffic.read", "metrics.read", "panel-metrics.read", "core-logs.read", "certificates.read", "settings.read", "agent-config.read"],
  };
  setStorageAccount(session);
  accountStorage.setItem("qcontrolhub:node-card-order", JSON.stringify(["tokyo", "hongkong", "singapore", "frankfurt"]));

  const nowISO = new Date().toISOString();
  const agents = [
    { id: "hongkong", name: "香港 · HK-01", region_code: "HK", os: "Debian", arch: "amd64", status: "online", capabilities: ["xray", "sing-box"], public_ipv4: "203.0.113.10" },
    { id: "singapore", name: "新加坡 · SG-02", region_code: "SG", os: "Ubuntu", arch: "arm64", status: "online", capabilities: ["mihomo", "ss-rust"], public_ipv4: "198.51.100.20", public_ipv6: "2001:db8::20" },
    { id: "tokyo", name: "东京 · JP-03", region_code: "JP", os: "Debian", arch: "amd64", status: "online", capabilities: ["sing-box", "xray", "mihomo", "ss-rust"], public_ipv4: "192.0.2.30", clock_skew: true },
    { id: "frankfurt", name: "法兰克福 · DE-04", region_code: "DE", os: "Alpine", arch: "amd64", status: "offline", capabilities: ["sing-box"] },
  ].map((agent) => ({
    ...agent,
    last_seen: new Date(Date.now() - (agent.status === "offline" ? 12 * 60000 : 1000)).toISOString(),
    runtime: Object.fromEntries(agent.capabilities.map((engine, index) => [engine, { installed: true, service_status: index ? "inactive" : "active" }])),
    metrics: {
      cpu_available: agent.status === "online",
      cpu_percent: agent.status === "online" ? 18.4 : 0,
      memory_available: agent.status === "online",
      memory_used_bytes: 2.1 * GiB,
      memory_total_bytes: 4 * GiB,
      network_available: true,
      network_rx_bps: 2048,
      network_tx_bps: 1024,
      collected_at: nowISO,
      public_ipv4: agent.public_ipv4 || "",
      public_ipv6: agent.public_ipv6 || "",
      clock_sync: agent.clock_skew ? { status: "skewed", offset_ms: 4800 } : { status: "ok", offset_ms: 4 },
    },
    features: [],
    labels: {},
  }));

  if (!limited && !readonly) {
    for (let index = 0; index < 20; index++) {
      const source = agents[index % 4];
      agents.push({ ...source, id: `dense-${index}`, name: `节点 ${index + 5}`, status: index < 17 ? "online" : "offline" });
    }
  }
  const policyID = agentID => `traffic-${agentID}`;
  const current = agentID => !["singapore", "frankfurt"].includes(agentID);

  const tasks = [
    { id: "task-1", agent_id: "hongkong", action: "deploy", engine: "xray", status: "succeeded" },
    { id: "task-2", agent_id: "singapore", action: "upgrade-agent", engine: "", status: "running" },
    { id: "task-3", agent_id: "tokyo", action: "restart", engine: "sing-box", status: "pending" },
    { id: "task-4", agent_id: "frankfurt", action: "install", engine: "sing-box", status: "failed" },
  ].map((task, index) => ({ ...task, created_at: new Date(Date.now() - (index + 1) * 60000).toISOString() }));

  const diagNodes = [
    { agent_id: "tokyo", instance_id: "main", name: "东京 · JP-03", region_code: "JP", online: true, node_ips: [{ address: "192.0.2.30", source: "probe" }, { address: "192.0.2.31", source: "probe" }, { address: "2001:db8::30", source: "interface" }], capabilities: { tools: { ping: {}, tcp_probe: {}, nexttrace: {} }, addresses: ["172.26.76.13", "2001:db8::30"] } },
    { agent_id: "hongkong", instance_id: "main", name: "香港 · HK-01", region_code: "HK", online: true,
      node_ips: [{ address: "203.0.113.10", source: "probe" }, { address: "2001:db8::10", source: "probe" }],
      capabilities: { tools: { ping: {}, tcp_probe: {}, nexttrace: {} }, addresses: ["203.0.113.10", "2001:db8::10"] } },
    { agent_id: "singapore", instance_id: "main", name: "新加坡 · SG-02", region_code: "SG", online: true,
      node_ips: [{ address: "198.51.100.20", source: "probe" }, { address: "2001:db8::20", source: "probe" }], capabilities: { tools: { ping: {}, tcp_probe: {}, nexttrace: {} }, addresses: ["198.51.100.20", "2001:db8::20"] } },
  ];
  if (hasPanel) {
    for (const [index, name, region, address] of [
      [0, "悉尼 · AU-05", "AU", "192.0.2.50"],
      [1, "洛杉矶 · US-07", "US", "192.0.2.70"],
      [2, "温哥华 · CA-11", "CA", "192.0.2.110"],
    ]) {
      const agent = agents.find(({ id }) => id === `dense-${index}`);
      Object.assign(agent, { name, region_code: region, public_ipv4: address, metrics: { ...agent.metrics, public_ipv4: address } });
      diagNodes.push({ agent_id: agent.id, instance_id: "main", name, region_code: region, online: true, node_ips: [{ address, source: "probe" }], capabilities: { tools: { ping: {}, tcp_probe: {}, nexttrace: {} }, addresses: [address] } });
    }
  }
  if (preview) diagNodes.push({
    agent_id:"frankfurt", instance_id:"main", name:"法兰克福 · DE-04 · 冗长节点名称测试", region_code:"DE",
    online:false, capabilities:{tools:{ping:{}, tcp_probe:{}, nexttrace:{}},addresses:["192.0.2.40"]},
  });

  const fixture = {
    calls: [],
    failed: mode === "dashboard-unavailable",
    trafficFailed: mode === "dashboard-unavailable",
    gate: null,
    uiPrefs: { values: {}, revision: 1 },
    metrics: {
      cpu_available: true, cpu_percent: 23.6,
      memory_available: true, memory_used_bytes: 3.48 * GiB, memory_total_bytes: 8 * GiB,
      disk_available: true, disk_used_bytes: 26.4 * GiB, disk_total_bytes: 80 * GiB,
      network_available: true, network_rate_available: true, network_rx_bps: 1.6 * 1024 ** 2, network_tx_bps: 864 * 1024,
      network_rx_bytes: 68 * GiB, network_tx_bytes: 42 * GiB,
      panel_runtime: { sample_interval_seconds: 2, sample_window_count: 30, sample_window_capacity: 60, goroutines: 42, go_version: "go1.24.4", process_uptime_seconds: 277560 },
      history: Array.from({ length: 30 }, (_, index) => ({
        collected_at: new Date(Date.now() - (30 - index) * 2000).toISOString(),
        network_available: true, network_rate_available: true,
        network_rx_bps: (index % 5 === 4 ? 1350 + index * 12 : 80 + index * 6) * 1024,
        network_tx_bps: (index % 5 === 4 ? 420 : 55 + index * 4) * 1024,
      })),
    },
    probes: [
      {
        id: "prb_1",
        name: "主用低延迟专线",
        group_name: "东京香港专线",
        target_mode: "",
        node1: { agent_id: "tokyo", instance_id: "main", name: "东京 · JP-03", address: "192.0.2.30" },
        node2: { agent_id: "hongkong", instance_id: "main", name: "香港 · HK-01", address: "203.0.113.10" },
        nodes: [
          { agent_id: "tokyo", instance_id: "main", name: "东京 · JP-03", address: "192.0.2.30" },
          { agent_id: "hongkong", instance_id: "main", name: "香港 · HK-01", address: "203.0.113.10" },
        ],
        chain: [
          { agent_id: "tokyo", instance_id: "main", name: "东京 · JP-03", region: "JP", address: "192.0.2.30", online: true, granted: true, ping: true, tcp_probe: true, nexttrace: true },
          { agent_id: "hongkong", instance_id: "main", name: "香港 · HK-01", region: "HK", address: "203.0.113.10", online: true, granted: true, ping: true, tcp_probe: true, nexttrace: true },
        ],
        node1_name: "东京 · JP-03",
        node1_region: "JP",
        node2_name: "香港 · HK-01",
        node2_region: "HK",
        bidirectional: true,
        capture_route_on_anomaly: true,
        parameters: { tool: "ping", protocol: "icmp", count: 5, interval_ms: 1000, timeout_ms: 1500, size: 56 },
        auto_enabled: true,
        auto_interval_seconds: 60,
        revision: 1,
        availability: { ready: true, running: false },
        latest: {
          sampled_at: new Date(Date.now() - 5000).toISOString(),
          forward: { state: "succeeded", protocol: "icmp", sent: 5, received: 5, loss_percent: 0, min_ms: 41.2, avg_ms: 43.8, max_ms: 46.1, p95_ms: 45.8, stdev_ms: 1.8, reached: true },
          reverse: { state: "succeeded", protocol: "icmp", sent: 5, received: 4, loss_percent: 20, min_ms: 42.0, avg_ms: 45.4, max_ms: 49.0, p95_ms: 48.6, stdev_ms: 2.6, reached: true },
          hops: [
            {
              hop_index: 0,
              from: "tokyo",
              to: "hongkong",
              forward: { state: "succeeded", protocol: "icmp", sent: 5, received: 5, loss_percent: 0, min_ms: 41.2, avg_ms: 43.8, max_ms: 46.1, p95_ms: 45.8, stdev_ms: 1.8, reached: true },
              reverse: { state: "succeeded", protocol: "icmp", sent: 5, received: 4, loss_percent: 20, min_ms: 42.0, avg_ms: 45.4, max_ms: 49.0, p95_ms: 48.6, stdev_ms: 2.6, reached: true },
            },
          ],
        },
        history: probeHistory(),
      },
      {
        id: "prb_2",
        name: "Cloudflare IP",
        group_name: "新加坡外部测速",
        target_mode: "ip",
        node1: { agent_id: "singapore", instance_id: "main", name: "新加坡 · SG-02", address: "198.51.100.20" },
        node2: { name: "1.1.1.1", address: "1.1.1.1" },
        nodes: [
          { agent_id: "singapore", instance_id: "main", name: "新加坡 · SG-02", address: "198.51.100.20" },
          { name: "1.1.1.1", address: "1.1.1.1" },
        ],
        chain: [
          { agent_id: "singapore", instance_id: "main", name: "新加坡 · SG-02", region: "SG", address: "198.51.100.20", online: false, granted: true, ping: false },
        ],
        node1_name: "新加坡 · SG-02",
        node1_region: "SG",
        bidirectional: false,
        parameters: { tool: "ping", protocol: "icmp", count: 5, interval_ms: 200, timeout_ms: 1000, size: 56 },
        auto_enabled: false,
        auto_interval_seconds: 60,
        revision: 2,
        availability: { ready: false, reason: "目标或源节点缺少 ping 能力" },
        latest: {
          sampled_at: new Date(Date.now() - 30000).toISOString(),
          forward: { state: "succeeded", sent: 5, received: 5, loss_percent: 0, min_ms: 2.1, avg_ms: 2.4, max_ms: 2.8, stdev_ms: 0.2, reached: true },
        },
        history: probeHistory().map(({ reverse, ...sample }) => sample),
      },
    ],
  };
  const longGroup = "跨洋六跳极速链";
  const longGroupRemark = "新加坡→香港→东京→悉尼→洛杉矶→温哥华专线";
  if (hasPanel) {
    const first = fixture.probes[0];
    const chain = [2, 1, 0, 3, 4, 5].map(index => diagNodes[index]).map(agent => ({
      agent_id: agent.agent_id, instance_id: agent.instance_id, name: agent.name, region: agent.region_code,
      address: agent.capabilities.addresses[0], online: agent.online, granted: true, ping: true,
    }));
    fixture.probes.push({
      ...first, id: "prb_long", group_name: longGroup, name: longGroupRemark,
      node1: chain[0], node2: chain.at(-1), nodes: chain, chain,
      node1_name: chain[0].name, node1_region: chain[0].region, node2_name: chain.at(-1).name, node2_region: chain.at(-1).region,
      latest: {
        ...first.latest,
        reverse: { ...first.latest.reverse, loss_percent: 4 },
        hops: chain.slice(1).map((to, index) => ({
          hop_index: index, from: chain[index].agent_id, to: to.agent_id,
          forward: first.latest.forward, reverse: { ...first.latest.reverse, loss_percent: index === 4 ? 4 : 0 },
        })),
      },
    });
  }
  const extraPublicTargets = ["203.0.113.1", "198.51.100.1", "192.0.2.1"];
  const addPublicTargets = () => {
    const source = fixture.probes.find(pair => pair.id === "prb_2");
    extraPublicTargets.forEach((address, index) => {
      const target = { name: address, address };
      fixture.probes.push({
        ...source, id: `prb_external_${index}`, name: "", group_name: `公网出口 ${index + 2}`,
        node2: target, nodes: [source.nodes[0], target],
        latest: { ...source.latest, forward: { ...source.latest.forward, avg_ms: 183, loss_percent: 5 } },
      });
    });
  };
  const editOrderPreview = preview && location.hash === "#topology?sort=edit";
  const focusOrderPreview = preview && location.hash === "#topology?sort=focus";
  const savedOrderPreview = preview && location.hash === "#topology?sort=manual";
  if (editOrderPreview || focusOrderPreview || savedOrderPreview) {
    if (savedOrderPreview) fixture.uiPrefs.values.topology = { sort_by: "loss_desc", group_order: ["prb_1", "prb_long", "prb_2"] };
    location.hash = "#topology";
  }
  if (preview && location.hash === "#topology") addPublicTargets();
  const singlePreview = mode === "dashboard-topology-single";
  const doublePreview = mode === "dashboard-topology-double";
  const singlePreviewGroup = "跨洋单向链路";
  if (preview && singlePreview) {
    const source = fixture.probes.find(pair => pair.id === "prb_long");
    const withoutReturn = ({ reverse, ...sample }) => sample;
    fixture.probes.push({
      ...source, id: "prb_one_way", group_name: singlePreviewGroup, bidirectional: false,
      latest: { ...withoutReturn(source.latest), hops: source.latest.hops.map(withoutReturn) },
      history: source.history.map(withoutReturn),
    });
  }

  fixture.routeSessions = new Map();
  fixture.routeSnapshots = new Map();
  const defaultRouteSnapshots = (pair, hopIndex, direction) => {
    const nodes = Array.isArray(pair.nodes) && pair.nodes.length >= 2 ? pair.nodes : [pair.node1, pair.node2].filter(Boolean);
    const src = direction === "reverse" ? (nodes[hopIndex + 1] || nodes[1]) : (nodes[hopIndex] || nodes[0]);
    const dst = direction === "reverse" ? (nodes[hopIndex] || nodes[0]) : (nodes[hopIndex + 1] || nodes[1]);
    const proto = pair.parameters?.protocol === "tcp" ? "tcp" : "icmp";
    const port = proto === "tcp" ? (dst?.port || pair.parameters?.port || 443) : 0;
    const now = Date.now();
    return [
      {
        id: `drs_${pair.id}_${hopIndex}_${direction}_2`,
        pair_id: pair.id,
        hop_index: hopIndex,
        direction,
        mode: "mtr",
        protocol: proto,
        ...(port ? { port } : {}),
        trigger: "manual",
        source_agent_id: src?.agent_id || "",
        source_name: src?.name || "",
        source_address: src?.address || "",
        target_agent_id: dst?.agent_id || "",
        target_name: dst?.name || "",
        target_address: dst?.address || "",
        path_fingerprint: "cn2-fp",
        backbone: "CN2",
        hop_count: 5,
        reached: true,
        stop_reason: "destination_reached",
        target_avg_ms: 43.2,
        target_loss_percent: 0,
        changed_from_previous: true,
        previous_backbone: "163",
        previous_hop_count: 7,
        previous_avg_ms: 78.4,
        captured_at: new Date(now - 120000).toISOString(),
        hops: [
          { ttl: 1, ip: "192.0.2.1", asn: "AS24940", geo: "日本 · 东京", avg_ms: 1.2, min_ms: 0.9, max_ms: 1.8, loss_percent: 0, sent: 10, received: 10 },
          { ttl: 2, ip: "59.43.182.9", asn: "AS4809", network_tag: "CN2", geo: "日本 · 东京 · 电信 CN2", avg_ms: 14.6, min_ms: 13.8, max_ms: 19.4, loss_percent: 0, sent: 10, received: 10 },
          { ttl: 3, ip: "59.43.246.17", asn: "AS4809", network_tag: "CN2", geo: "中国香港 · 电信 CN2", avg_ms: 36.8, min_ms: 35.2, max_ms: 44.5, loss_percent: 0, sent: 10, received: 10 },
          { ttl: 4, ip: "*", loss_percent: 100, sent: 10, received: 0 },
          { ttl: 5, ip: dst?.address || "203.0.113.10", asn: "AS45102", geo: "中国香港", avg_ms: 43.2, min_ms: 41.2, max_ms: 48.0, loss_percent: 0, sent: 10, received: 10, reached: true },
        ],
      },
      {
        id: `drs_${pair.id}_${hopIndex}_${direction}_1`,
        pair_id: pair.id,
        hop_index: hopIndex,
        direction,
        mode: "mtr",
        protocol: proto,
        ...(port ? { port } : {}),
        trigger: "anomaly",
        source_agent_id: src?.agent_id || "",
        source_name: src?.name || "",
        source_address: src?.address || "",
        target_agent_id: dst?.agent_id || "",
        target_name: dst?.name || "",
        target_address: dst?.address || "",
        path_fingerprint: "163-fp",
        backbone: "163",
        hop_count: 7,
        reached: true,
        stop_reason: "destination_reached",
        target_avg_ms: 78.4,
        target_loss_percent: 10,
        captured_at: new Date(now - 900000).toISOString(),
        hops: [
          { ttl: 1, ip: "192.0.2.1", asn: "AS24940", geo: "日本 · 东京", avg_ms: 1.4, min_ms: 1.0, max_ms: 2.1, loss_percent: 0, sent: 10, received: 10 },
          { ttl: 2, ip: "202.97.50.11", asn: "AS4134", network_tag: "163", geo: "中国 · 电信 163", avg_ms: 62.5, min_ms: 58.0, max_ms: 82.0, loss_percent: 10, sent: 10, received: 9 },
          { ttl: 3, ip: dst?.address || "203.0.113.10", asn: "AS45102", geo: "中国香港", avg_ms: 78.4, min_ms: 71.2, max_ms: 92.6, loss_percent: 10, sent: 10, received: 9, reached: true },
        ],
      },
    ];
  };
  const routeKey = (pairID, hop, dir) => `${pairID}:${hop}:${dir}`;
  const getRouteSnapshots = (pair, hop, dir) => {
    const key = routeKey(pair.id, hop, dir);
    if (!fixture.routeSnapshots.has(key)) fixture.routeSnapshots.set(key, defaultRouteSnapshots(pair, hop, dir));
    return fixture.routeSnapshots.get(key);
  };
  if (preview && doublePreview) {
    const active = fixture.probes.find(pair => pair.id === "prb_long");
    active.nodes[0].address = "2001:db8::20";
    active.nodes[1].next_address = active.nodes[1].address;
    active.nodes[1].address = "2001:db8::10";
    active.active_state = "running";
    active.availability.running = true;
    active.latest.reverse = { state: "failed", outcome: "inconclusive", error: "探测超时或节点离线", reached: false, loss_percent: 0 };
    active.latest.hops.at(-1).reverse = active.latest.reverse;
  }
  window.__dashboardBrowserTestAPI = fixture;
  const json = (value, status = 200) => new Response(JSON.stringify(value), {
    status, headers: { "Content-Type": "application/json" },
  });
  const canSession = (perm) => session.role === "admin" || session.permissions.includes(perm);

  window.fetch = async (input, options = {}) => {
    const method = (options.method || (input instanceof Request ? input.method : "GET")).toUpperCase();
    const url = new URL(input instanceof Request ? input.url : input, location.href);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    fixture.calls.push({ method, path, query: url.search });

    if (path === "/preferences/ui") {
      if (method === "PATCH") {
        const body = JSON.parse(options.body || "{}");
        const nextValues = { ...fixture.uiPrefs.values };
        for (const [page, fields] of Object.entries(body.values || {})) {
          nextValues[page] = { ...(nextValues[page] || {}), ...(fields || {}) };
        }
        fixture.uiPrefs = {
          values: nextValues,
          revision: fixture.uiPrefs.revision + 1,
        };
      }
      return json(fixture.uiPrefs);
    }
    if (path === "/preferences/node-order") {
      assert(canSession("agents.read"), "unauthorized node-order request");
      return json({ ids: JSON.parse(accountStorage.getItem("qcontrolhub:node-card-order") || "[]"), revision: 1 });
    }
    if (path === "/auth/session") return json(session);
    if (path === "/agent-access") return json({ isolated: false, shares: [] });
    if (path === "/overview") return json({ agents: limited ? 4 : agents.length, agents_online: limited ? 3 : agents.filter(agent => agent.status === "online").length, node_configs: 12, configs: 2, tasks_pending: 2, tasks_queued: 1, tasks_running: 1, tasks_failed: 1 });
    if (path === "/settings") return json({ panel_name: "QControlHub", ui_font_scale: 100, time_zone: "Asia/Shanghai", time_display: "absolute-relative", task_poll_interval_ms: 5000 });
    if (path === "/agents") {
      assert(canSession("agents.read"), "unauthorized /agents request");
      if (/^#(?:dashboard|topology)/.test(location.hash)) assert(url.searchParams.get('view') === 'dashboard', 'dashboard requested full agents');
      return json(agents.map((agent) => ({ ...agent, metrics: { ...agent.metrics, collected_at: new Date().toISOString() } })));
    }
    if (path === "/tasks") {
      const status = url.searchParams.get("status");
      return json(tasks.filter(task => !status || task.status === status));
    }
    if (path === "/panel-metrics") {
      if (fixture.denied) return json({ error: "permission denied" }, 403);
      assert(hasPanel, "a user without panel-metrics.read requested global host counters");
      const sample = { collected_at: new Date().toISOString(), ...fixture.metrics };
      if (fixture.gate) await fixture.gate;
      return fixture.failed ? json({ error: "test metrics temporarily unavailable" }, 503) : json(sample);
    }
    if (path === "/traffic-usage") {
      assert(canSession("traffic.read"), "unauthorized /traffic-usage request");
      if (fixture.trafficFailed) return json({ error: "test traffic temporarily unavailable" }, 503);
      const month = url.searchParams.get("month");
      assert(url.searchParams.get("view") === "dashboard", "dashboard requested per-policy traffic history");
      const currentMonth = new Date().toISOString().slice(0, 7);
      const dayCount = month === currentMonth ? new Date().getUTCDate() : 28;
      const multiplier = month === fixture.wideAxisMonth ? 40 : (fixture.trafficMultiplier || 1);
      if (fixture.trafficGate) await fixture.trafficGate;
      return json({
        month,
        timezone: "UTC",
        days: Array.from({ length: dayCount }, (_, index) => {
          if (month === fixture.wideAxisMonth && (index === 12 || index === dayCount - 1)) return null;
          const received = (1.2 + ((index * 7) % 11) * 0.43) * GiB * multiplier;
          const sent = (0.7 + ((index * 3) % 7) * 0.32) * GiB * multiplier;
          const agentID = agents[index % agents.length].id;
          return {
            // A pre-upgrade server ignores view and continues to emit detail rows.
            ...(mode === "dashboard-mobile" ? { policy_id: policyID(agentID) } : {
              policy_count: 1, current_policy_count: Number(current(agentID)),
              current_received_bytes: current(agentID) ? received : 0,
              current_sent_bytes: current(agentID) ? sent : 0,
            }),
            agent_id: agentID,
            day: `${month}-${String(index + 1).padStart(2, "0")}`,
            received_bytes: received,
            sent_bytes: sent,
            used_bytes: received + sent,
            peak_receive_bps: 3 * 1024 ** 2,
            peak_send_bps: 1.2 * 1024 ** 2,
          };
        }).filter(Boolean),
      });
    }
    if (path === "/traffic-policies") {
      assert(canSession("traffic.read"), "unauthorized /traffic-policies request");
      const page = url.searchParams.get('view') === 'page';
      assert(page !== canSession('agents.read'), 'traffic-only scope must retain its own directory without duplicating fleet reads');
      const ts = new Date().toISOString();
      const result = {
        agents: agents.map((a) => ({ id: a.id, name: a.name, region_code: a.region_code, status: a.status, is_current_user: current(a.id) })),
        policies: [
          { agent_id: "tokyo", port: 443, received_bytes: 18 * GiB, sent_bytes: 9 * GiB, used_bytes: 27 * GiB, receive_bps: 650 * 1024, send_bps: 310 * 1024, limit_bytes: 40 * GiB, quota_enabled: true, auto_block: true, is_current_user: true, last_collected_at: ts },
          { agent_id: "hongkong", port: 8443, received_bytes: 12 * GiB, sent_bytes: 6 * GiB, used_bytes: 18 * GiB, receive_bps: 420 * 1024, send_bps: 180 * 1024, limit_bytes: 20 * GiB, quota_enabled: true, auto_block: true, is_current_user: true, last_collected_at: ts },
          { agent_id: "singapore", port: 443, received_bytes: 25 * GiB, sent_bytes: 10 * GiB, used_bytes: 35 * GiB, receive_bps: 0, send_bps: 0, limit_bytes: 30 * GiB, quota_enabled: true, auto_block: true, blocked: true, is_current_user: false, owner_name: "partner", last_collected_at: ts },
          ...agents.slice(3).map(agent => ({ agent_id: agent.id, port: 443, is_current_user: current(agent.id) })),
        ].map(policy => ({ id: policyID(policy.agent_id), ...policy })),
      };
      return json(page ? result : result.policies);
    }
    if (path === "/dashboard/probes") {
      assert(canSession("agents.read") && canSession("tasks.read"), "unauthorized /dashboard/probes read");
      if (method === "GET") {
        const snapshot = json({ pairs: fixture.probes });
        await fixture.probeListGate;
        return snapshot;
      }
      if (method === "POST") {
        assert(canSession("tasks.execute"), "unauthorized probe create");
        const body = JSON.parse(options.body || "{}");
        const rawNodes = Array.isArray(body.nodes) && body.nodes.length >= 2 ? body.nodes : [body.node1, body.node2].filter(Boolean);
        const rawGroupName = String(body.group_name || "").trim();
        const groupNameAuto = body.group_name_auto === true || (body.group_name_auto !== false && !rawGroupName);
        if (body.group_name_auto === true && rawGroupName) {
          return json({ error: "自动跟随节点名称时不能同时指定自定义名称" }, 400);
        }
        if (body.group_name_auto === false && !rawGroupName) {
          return json({ error: "请输入监测分组名称" }, 400);
        }
        const occupied = new Set(fixture.probes.map((p) => p.group_name));
        let groupName = rawGroupName;
        if (groupNameAuto) {
          const labels = rawNodes.map((ep, idx) => (body.target_mode === "ip" && idx === rawNodes.length - 1
            ? ep?.address || ep?.name || ""
            : diagNodes.find((n) => n.agent_id === ep?.agent_id)?.name || ep?.name || ep?.address || ""));
          const base = formatDefaultProbeGroupName(labels, { targetMode: body.target_mode || "", bidirectional: Boolean(body.bidirectional) });
          groupName = deduplicateProbeGroupName(base, occupied);
        } else if (occupied.has(groupName)) {
          return json({ error: `监测分组“${groupName}”已存在链路，每个分组仅允许配置一条链路` }, 409);
        }
        const created = {
          id: `prb_${fixture.probes.length + 1}`,
          name: body.name || "",
          group_name: groupName,
          group_name_auto: groupNameAuto,
          target_mode: body.target_mode || "",
          node1: body.node1,
          node2: body.node2,
          nodes: rawNodes,
          chain: rawNodes.filter((ep) => ep?.agent_id).map((ep) => ({
            agent_id: ep.agent_id,
            instance_id: ep.instance_id || "main",
            name: ep.name,
            address: ep.address,
            ...(ep.port ? { port: ep.port } : {}),
            next_address: ep.next_address,
            online: true,
            granted: true,
            ping: true,
            tcp_probe: true,
            nexttrace: true,
          })),
          bidirectional: Boolean(body.bidirectional),
          capture_route_on_anomaly: Boolean(body.capture_route_on_anomaly),
          parameters: body.parameters,
          auto_enabled: Boolean(body.auto_enabled),
          auto_interval_seconds: body.auto_interval_seconds || 60,
          revision: 1,
          availability: { ready: true, running: false },
          latest: null,
          history: [],
        };
        fixture.probes = [created, ...fixture.probes];
        return json(created, 201);
      }
    }
    if (method === "GET" && path.endsWith("/history") && path.startsWith("/dashboard/probes/")) {
      assert(canSession("agents.read") && canSession("tasks.read"), "unauthorized history request");
      const pair = fixture.probes.find(p => p.id === path.split("/")[3]);
      if (!pair) return json({ error: "not found" }, 404);
      const range = url.searchParams.get("range"), hop = url.searchParams.get("hop");
      const [size, count] = { "1h": [120, 30], "6h": [600, 36], "24h": [1800, 48], "7d": [10800, 56] }[range];
      const now = Date.UTC(2026, 0, 1, 17, 16), start = now - size * count * 1000;
      const stats = (ms, loss) => ({ avg_ms: ms, min_ms: ms - 2, max_ms: ms + 4, sample_count: 1, reached_count: 1, loss_percent: loss });
      if (fixture.historyOverride) return json(fixture.historyOverride({ pair, range, hop, size, count, start, stats }));
      const points = Array.from({ length: count }, (_, i) => ({
        bucket_start: new Date(start + i * size * 1000).toISOString(),
        bucket_end: new Date(start + (i + 1) * size * 1000).toISOString(),
        ...(i === 3 ? { sample_count: 0 } : {
          sample_count: 1, forward: stats(42 + i % 7 + Number(hop || 0), i % 4 === 0 ? 20 : i % 3),
          ...(pair.bidirectional ? { reverse: stats(45 + i % 6, i % 5) } : {}),
        }),
      }));
      return json({ pair_id: pair.id, range, bidirectional: pair.bidirectional, points, bucket_seconds: size,
        summary: { sample_count: count - 1, forward: stats(44, 15), ...(pair.bidirectional ? { reverse: stats(47, 11) } : {}) } });
    }
    if (method === "GET" && path.endsWith("/routes") && path.startsWith("/dashboard/probes/")) {
      assert(canSession("agents.read") && canSession("tasks.read"), "unauthorized routes read");
      const pair = fixture.probes.find(p => p.id === path.split("/")[3]);
      if (!pair) return json({ error: "not found" }, 404);
      const hop = Number(url.searchParams.get("hop") || 0);
      const direction = url.searchParams.get("direction") === "reverse" ? "reverse" : "forward";
      const key = routeKey(pair.id, hop, direction);
      const active = fixture.routeSessions.get(key);
      return json({
        pair_id: pair.id,
        hop_index: hop,
        direction,
        snapshots: getRouteSnapshots(pair, hop, direction),
        ...(active && ["preparing", "ready", "running", "stopping"].includes(active.state) ? { active_session: active } : {}),
      });
    }
    if (path.startsWith("/dashboard/probes/")) {
      assert(canSession("tasks.execute"), "unauthorized probe mutation");
      const segments = path.slice("/dashboard/probes/".length).split("/");
      const id = segments[0];
      const action = segments.slice(1).join("/");
      const target = fixture.probes.find((p) => p.id === id);
      if (!target) return json({ error: "not found" }, 404);
      if (action === "routes/trace" && method === "POST") {
        const body = JSON.parse(options.body || "{}");
        const hop = Number(body.hop_index || 0);
        const direction = body.direction === "reverse" ? "reverse" : "forward";
        const modeVal = body.mode === "traceroute" ? "traceroute" : "mtr";
        const proto = body.protocol === "tcp" ? "tcp" : "icmp";
        const portVal = proto === "tcp" ? (Number(body.port) || 443) : 0;
        const sid = `ndg_${String(fixture.routeSessions.size + 1).padStart(16, "0")}`;
        const session = {
          id: sid,
          state: "running",
          request: {
            parameters: { tool: modeVal, protocol: proto, port: portVal, count: modeVal === "mtr" ? 30 : 3 },
          },
          results: {
            [`${sid}-forward`]: {
              id: `${sid}-forward`,
              state: "running",
              output: modeVal === "mtr"
                ? {
                    iteration: 3,
                    stats: [
                      { ttl: 1, ip: "192.0.2.1", geo: { asnumber: "24940", country: "日本", city: "东京" }, snt: 3, received: 3, loss_percent: 0, avg_ms: 1.1, best_ms: 0.9, wrst_ms: 1.4 },
                      { ttl: 2, ip: "59.43.182.9", geo: { asnumber: "4809", whois: "CTG-CN", country: "日本", city: "东京" }, snt: 3, received: 3, loss_percent: 0, avg_ms: 14.2, best_ms: 13.5, wrst_ms: 15.8 },
                      { ttl: 3, ip: "203.0.113.10", geo: { asnumber: "45102", country: "中国香港" }, snt: 3, received: 3, loss_percent: 0, avg_ms: 42.6, best_ms: 41.0, wrst_ms: 45.1 },
                    ],
                  }
                : { Hops: [[{ TTL: 1, Success: true, Address: { IP: "192.0.2.1" }, RTT: 1200000 }]] },
            },
          },
          created_at: new Date().toISOString(),
          updated_at: new Date().toISOString(),
        };
        fixture.routeSessions.set(routeKey(target.id, hop, direction), session);
        fixture.routeSessions.set(sid, session);
        return json(session, 201);
      }
      if (action === "routes/stop" && method === "POST") {
        for (const [key, session] of [...fixture.routeSessions.entries()]) {
          if (key.startsWith(`${target.id}:`)) {
            session.state = "canceled";
            session.updated_at = new Date().toISOString();
            fixture.routeSessions.delete(key);
          }
        }
        return new Response(null, { status: 204 });
      }
      if (action === "run" && method === "POST") {
        target.availability = { ready: true, running: true };
        target.active_state = "running";
        return json(target, 201);
      }
      if (action === "stop" && method === "POST") {
        target.active_state = "stopping";
        return json(target);
      }
      if (!action && method === "PUT") {
        const body = JSON.parse(options.body || "{}");
        const rawNodes = Array.isArray(body.nodes) && body.nodes.length >= 2 ? body.nodes : [body.node1, body.node2].filter(Boolean);
        const rawGroupName = String(body.group_name || "").trim();
        const groupNameAuto = body.group_name_auto === true || (body.group_name_auto !== false && !rawGroupName);
        if (body.group_name_auto === true && rawGroupName) {
          return json({ error: "自动跟随节点名称时不能同时指定自定义名称" }, 400);
        }
        if (body.group_name_auto === false && !rawGroupName) {
          return json({ error: "请输入监测分组名称" }, 400);
        }
        const occupied = new Set(fixture.probes.filter((p) => p.id !== id).map((p) => p.group_name));
        let groupName = rawGroupName;
        if (groupNameAuto) {
          const labels = rawNodes.map((ep, idx) => (body.target_mode === "ip" && idx === rawNodes.length - 1
            ? ep?.address || ep?.name || ""
            : diagNodes.find((n) => n.agent_id === ep?.agent_id)?.name || ep?.name || ep?.address || ""));
          const base = formatDefaultProbeGroupName(labels, { targetMode: body.target_mode || "", bidirectional: Boolean(body.bidirectional) });
          groupName = deduplicateProbeGroupName(base, occupied);
        } else if (occupied.has(groupName)) {
          return json({ error: `监测分组“${groupName}”已存在链路，每个分组仅允许配置一条链路` }, 409);
        }
        Object.assign(target, body, { group_name: groupName, group_name_auto: groupNameAuto, revision: target.revision + 1 });
        return json(target);
      }
      if (!action && method === "DELETE") {
        fixture.probes = fixture.probes.filter((p) => p.id !== id);
        return new Response(null, { status: 204 });
      }
    }
    if (path === "/network-diagnostics/nodes") {
      assert(canSession("tasks.execute"), "unauthorized /network-diagnostics/nodes read");
      if (fixture.nodeGate) await fixture.nodeGate;
      return json(diagNodes);
    }
    if (method === "GET" && path.startsWith("/network-diagnostics/")) {
      assert(canSession("tasks.read"), "unauthorized /network-diagnostics/{id} read");
      const sid = path.slice("/network-diagnostics/".length);
      const sess = fixture.routeSessions.get(sid);
      if (!sess) return json({ error: "not found" }, 404);
      return json(sess);
    }
    if (path === "/client-connections") {
      assert(canSession("core-logs.read"), "unauthorized /client-connections request");
      assert(url.search === "?view=dashboard", "dashboard requested client connection details");
      return json({
        ips: 18,
        flows: 142,
        sources: [],
        timeline: Array.from({ length: 12 }, (_, idx) => ({ time: new Date(Date.now() - (11 - idx) * 3600000).toISOString(), flows: idx * 5 + 3, ips: idx + 1 })),
      });
    }
    if (path === "/certificates") {
      // Certificate inventory is scoped to the authenticated user's resources.
      if (limited || readonly) return json({ items: [] });
      return json({
        items: [
          { id: "crt_1", name: "edge.example.com", owned: true, status: "active", not_after: new Date(Date.now() + 5 * 86400000).toISOString() },
          { id: "crt_2", name: "ok.example.com", owned: true, status: "active", not_after: new Date(Date.now() + 90 * 86400000).toISOString() },
          { id: "crt_failed", name: "expired.example.com", owned: true, status: "failed" },
          { id: "crt_shared", name: "shared.example.com", owned: false, status: "active", not_after: new Date(Date.now() + 2 * 86400000).toISOString() },
        ],
      });
    }
    if (path === "/ip-quality") {
      assert(canSession("agents.read"), "unauthorized /ip-quality request");
      assert(url.search === "?view=dashboard", "dashboard requested full IP quality reports");
      return json({ records: [{ agent_id: "tokyo", status: "succeeded" }, { agent_id: "hongkong", status: "succeeded" }, { agent_id: "singapore", status: "failed" }] });
    }
    if (path.startsWith("/metrics/")) {
      assert(canSession("metrics.read"), "unauthorized /metrics/{id} request");
      return json([
        { sampled_at: new Date(Date.now() - 3600000).toISOString(), cpu_percent: 12, memory_percent: 38.5, rx_rate_bps: 1024, tx_rate_bps: 512 },
        { sampled_at: new Date().toISOString(), cpu_percent: 18, memory_percent: 42.1, rx_rate_bps: 2048, tx_rate_bps: 1024 },
      ]);
    }
    throw new Error(`unexpected dashboard fixture request: ${method} ${path}`);
  };

  document.querySelector('link[href^="/assets/app.css"]')?.remove();
  const topologyPreview = preview && location.hash === "#topology";
  if (!topologyPreview) location.hash = "#dashboard";
  const stylesheet = document.createElement("link");
  stylesheet.rel = "stylesheet";
  stylesheet.href = "/assets/analytics/theme.css";
  const styled = new Promise((resolve, reject) => { stylesheet.onload = resolve; stylesheet.onerror = reject; });
  document.head.append(stylesheet);
  await styled;
  (await import("./analytics/app.js")).startAnalytics({ app: document.querySelector("#app"), session });

  const find = (selector, root = document) => root?.querySelector(selector);
  const all = (selector, root = document) => [...(root?.querySelectorAll(selector) || [])];
  const card = selector => find(`.a-main ${selector}`);
  const panel = () => card(".a-dash-host-card");
  const traffic = () => card(".a-flux");
  // On the first UTC day, the live month renders a single pair of bars.
  const firstOfMonth = new Date().getUTCDate() === 1;
  const liveReceiveSeries = () => find(firstOfMonth ? ".a-flux-solo-rx" : ".a-flux-line-rx", traffic());
  const rank = () => all(".a-flux-side [data-lane]");
  const topology = () => card(".a-dash-topo-card");
  const orderButton = () => find('[data-topo-order="start"]', topology());
  function editGroupOrder() {
    if (orderButton()) orderButton().click();
    else {
      const picker = find('select[name="topo_group_picker"]', topology());
      const action = [...picker.options].find(option => option.label === "调整顺序");
      assert(action, "missing manual edit action in the compact picker");
      change(picker, action.value);
    }
  }
  const globe = () => find("svg.a-lm", topology());
  const cpu = () => find('.a-host-gauge[data-refresh-key="CPU 使用率"] strong', panel());
  const dialog = () => all("dialog.a-dialog[open]").at(-1);
  const reads = (path) => fixture.calls.filter(call => call.path === path && call.method === "GET").length;
  const refreshButton = () => find(".a-page-refresh");
  async function refresh(path = "/overview") {
    await waitFor(() => refreshButton() && !refreshButton().disabled, "refresh remained busy");
    const count = reads(path);
    refreshButton().click();
    await waitFor(() => reads(path) > count && !refreshButton().disabled, `refresh of ${path} did not settle`);
  }
  function change(input, value) {
    input.value = value;
    input.dispatchEvent(new Event("change", { bubbles: true }));
  }
  function fill(input, value) {
    input.value = value;
    input.dispatchEvent(new Event("input", { bubbles: true }));
  }
  function press(el, key) {
    el.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
  }
  const closeDialog = () => find('[aria-label="关闭"]', dialog()).click();
  const groupKey = () => find(".a-con-link[data-group-name]", topology())?.dataset.groupName;
  function chooseGroup(name, prefix = "dash") {
    const compact = find(`select[name="${prefix}_group_picker"]`, topology());
    if (compact && compact.getClientRects().length) change(compact, name);
    else find(`.a-con-link-item[data-group-name="${name}"]`, topology()).click();
  }
  const globeControls = key => find(`[data-refresh-key="lm-${key}"]`, topology());
  const nextFrames = () => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));
  const assertPageWidth = () => assert(document.documentElement.scrollWidth <= innerWidth + 1, "dashboard introduces horizontal page overflow");
  const kpi = key => find(`.a-dash-kpi[data-refresh-key="${key}"]`);
  const kpiValue = key => find(".a-dash-kpi-fig", kpi(key))?.textContent.replace(/\s/g, "");
  const cspClean = () => assert(cspViolations.length === 0, `CSP violations: ${cspViolations.join(", ")}`);

  if (topologyPreview) {
    await waitFor(() => document.title.startsWith("网络拓扑") && globe()?.classList.contains("is-fleet"), "topology preview not ready");
    if (singlePreview || doublePreview) {
      chooseGroup(singlePreview ? singlePreviewGroup : longGroup, "topo");
      await waitFor(() => find(".a-probe-history-hit", topology()), "topology detail preview not ready");
    }
    if (editOrderPreview) editGroupOrder();
    if (focusOrderPreview) orderButton().focus();
    return;
  }
  await waitFor(() => document.title.startsWith("仪表盘") && kpiValue("节点")?.includes("/"), "dashboard not ready");
  if (preview) return;
  assert(kpiValue("节点") === (limited || readonly ? "3/4" : "20/24"), "KPI must cover the whole authorized fleet");
  assert(!document.body.textContent.includes("正在实时更新"), "normal refresh copy leaked into the dashboard");
  if (!hasPanel) {
    assert(!panel() && reads("/panel-metrics") === 0, "host counters leaked to a user without the separate permission");
    if (limited) {
      for (const path of ["/agents", "/tasks", "/traffic-usage", "/traffic-policies", "/dashboard/probes", "/network-diagnostics/nodes", "/client-connections", "/ip-quality", "/settings", "/preferences/node-order"]) {
        assert(reads(path) === 0, `overview-only user requested ${path}`);
      }
      await waitFor(() => reads("/certificates") === 1 && all(".a-edge-item").length === 1, "user certificate inventory was not loaded independently");
      assert(!traffic() && !topology() && !find('[href="#topology"]'), "overview-only view exposed unauthorized cards or route");
      assert(all(".a-dash-kpi").length === 2, "overview-only user exposed unauthorized KPIs");
    } else {
      await waitFor(() => globe() && liveReceiveSeries(), "readonly user could not read traffic and topology");
      assert(!find('[data-refresh-key^="edit-"]', topology()) && !find('[data-refresh-key^="run-"]', topology()), "readonly user exposed probe write controls");
      chooseGroup("新加坡外部测速");
      await waitFor(() => groupKey() === "新加坡外部测速", "readonly user could not switch group");
    }
    cspClean();
    return;
  }

  if (fixture.trafficFailed) {
    await waitFor(() => find(".a-flux-summary .a-con-note.bad", traffic())?.textContent === "读取失败", "initial traffic failure missing");
    const lanes = find(".a-flux-lanes-empty", traffic());
    assert(!lanes.hidden && lanes.textContent === "读取失败" && lanes.classList.contains("bad"), "ranking stuck in loading after traffic failure");
    assert(getComputedStyle(lanes).color === getComputedStyle(find(".a-flux-summary .bad", traffic())).color, "traffic failure tones differ");
    fixture.trafficFailed = false;
    await refresh("/traffic-usage");
    assert(lanes.hidden && rank().length, "traffic ranking did not recover");
  }
  await waitFor(() => globe() && liveReceiveSeries() && find(".a-host-status")?.textContent !== "无有效采样", "independent dashboard reads did not finish");
  if (fixture.failed) {
    assert(cpu().textContent === "—" && panel().textContent.includes("读取失败"), "failed initial host sample became zero");
    assert(globe() && traffic(), "optional host failure blocked the dashboard");
    fixture.failed = false;
    await refresh();
  }
  await waitFor(() => cpu().textContent === "23.6%", "host CPU reading missing");
  assert(kpiValue("任务") === "1进行中" && kpi("任务").textContent.includes("排队 1"), "task count conflates queued and running");
  assert(all(".a-dash-kpi progress").length === 2, "node and engine KPIs must use native progress");
  assert(all(".a-host-gauge progress").length === 3, "host resource gauges missing");
  assert(find(".a-host-throughput-main")?.getAttribute("d").includes("C") && find(".a-host-throughput-tx") && find(".a-host-throughput-dot"), "host throughput lost its smooth double trace or latest ring");
  assert(!find(".a-host-pulse-track"), "host throughput still uses pulse bars");
  const pulse = find(".a-host-spark-wrap");
  const pulseBox = pulse.getBoundingClientRect();
  pulse.dispatchEvent(new PointerEvent("pointermove", { pointerType: "mouse", clientX: pulseBox.right - 1 }));
  assert(find(".a-host-throughput-cursor:not([hidden])") && find(".a-host-pulse-tip:not([hidden])")?.textContent.includes("↓ 接收") && find(".a-host-pulse-tip").textContent.includes("↑ 发送"), "pulse lost the sampled rates");
  const sampleTime = new Date(fixture.metrics.history.at(-1).collected_at)
    .toLocaleTimeString("zh-CN", { hour12: false, timeZone: "Asia/Shanghai" });
  assert(find(".a-host-pulse-tip").textContent.startsWith(sampleTime + " · "), "throughput tooltip did not use the panel time zone");
  pulse.dispatchEvent(new PointerEvent("pointerleave", { pointerType: "mouse" }));
  assert(find(".a-host-pulse-tip").hidden, "pulse tooltip remained after pointer exit");
  assert(all(".a-edge-pulse rect").length === 24, "edge card must show the complete 24-hour pulse");
  assert(getComputedStyle(find(".a-edge-bar.is-recent")).fill === "rgb(15, 23, 42)", "edge recent bars must use ink");
  assert(getComputedStyle(find(".a-edge-quality-pass")).fill === "rgb(15, 23, 42)" && getComputedStyle(find(".a-edge-quality-fail")).fill === "rgb(220, 38, 38)", "edge quality segments use incorrect colors");
  assert(all('.a-edge-item[data-refresh-key="certificates"] .a-status-badge').length === 2 && find(".a-edge-cert-summary").title === "expired.example.com", "certificate summary did not preserve both badges and the urgent name");
  assert(!find(".a-dash-kpi-link").textContent.includes("→") && find(".a-dash-kpi-link").hash === "#tasks?status=failed", "failed-task badge lost its destination or retains the arrow");
  assert(/%$/.test(find(".a-dash-kpi-note").textContent), "engine utilization is missing");
  assert(all(".a-edge-jump").map(link => link.getAttribute("href")).join("|") === "#client-connections|#certificates|#ip-quality", "edge shortcuts missing");
  assert(!find(".a-top").textContent.includes("UTC"), "dashboard header has a duplicated date");
  assert(document.scrollingElement.scrollTop === 0, "loading the selected monitoring group scrolled the dashboard");
  assertPageWidth();

  const figure = () => find(".a-flux-hero-fig strong", traffic())?.textContent;
  const picks = () => all(".a-flux-hit", traffic());
  const period = value => find(`input[name="flux_period"][value="${value}"]`);
  const month = () => find('[name="traffic_month"]');
  const scope = () => find('[name="traffic_rank_scope"]');
  const rangeLabel = () => find('.a-flux-summary[role="group"]', traffic())?.getAttribute("aria-label");
  const assertTrafficAxis = () => {
    const svg = find(".a-flux-svg", traffic());
    const { x, width } = svg.viewBox.baseVal;
    const gridLabels = all(".a-flux-grid-label", svg);
    const zone = find(".a-flux-zone", svg);
    const dates = all(".a-flux-tick-label", svg);
    assert(gridLabels.length && zone && dates.length, "traffic axis is missing labels");
    for (const label of [...gridLabels, zone, ...dates]) {
      const bounds = label.getBBox();
      assert(bounds.x >= x + 1 && bounds.x + bounds.width <= x + width, `traffic axis label ${label.textContent} exceeds the SVG viewBox`);
    }
    const utc = zone.getBBox();
    assert(dates[0].getBBox().x - (utc.x + utc.width) >= 8, "UTC must have at least 8px clearance from the first date");
  };
  await waitFor(() => rank().length === 5, "top-five ranking did not load");
  await document.fonts.ready;
  assert(find(".a-flux-svg :is(.a-flux-line-tx,.a-flux-solo-tx)", traffic()), "traffic trend lost its send series");
  assert(!find(".a-flux-area-tx", traffic()), "send series must not have an area fill");
  for (const [value, label] of [["today", "今日"], ["week", "本周"], ["month", "本月"]]) {
    period(value).click();
    await waitFor(() => rangeLabel()?.startsWith(label), `traffic period ${value} did not apply`);
    assertTrafficAxis();
    const line = find(".a-flux-base", traffic());
    if (value === "today") {
      assert(picks().length === 1 && all(".a-flux-svg :is(.a-flux-solo-rx,.a-flux-solo-tx)", traffic()).length === 2, "single day did not render as a centered pair");
    }
    if (picks().length > 1) {
      const ticks = all(".a-flux-tick", traffic());
      assert(ticks[0].x1.baseVal.value === line.x1.baseVal.value && ticks.at(-1).x1.baseVal.value === line.x2.baseVal.value, "day ticks do not span both axis edges");
    }
    if (picks().length <= 10) {
      assert(all(".a-flux-tick-label", traffic()).length === picks().length, "a short date range lost its daily labels");
    }
  }
  await waitFor(() => fixture.uiPrefs.values.dashboard?.traffic_period === "month", "selected period not saved to account");
  const baselineMonth = month().value;
  const pastMonth = offset => new Date(Date.UTC(new Date().getUTCFullYear(), new Date().getUTCMonth() - offset, 1)).toISOString().slice(0, 7);
  if (firstOfMonth) {
    assert(picks().length === 1 && liveReceiveSeries(), "the first day must render a single day target");
    change(month(), pastMonth(1));
    await waitFor(() => rangeLabel()?.startsWith(pastMonth(1)), "multi-day navigation needs a completed month");
  }
  assert(picks().length > 1, "trend did not render interactive day targets");
  const first = picks()[0];
  first.focus({ preventScroll: true });
  press(first, "ArrowRight");
  assert(document.activeElement === picks()[1], "traffic arrow navigation did not move focus");
  const pinned = document.activeElement;
  press(pinned, "Enter");
  await waitFor(() => pinned.getAttribute("aria-pressed") === "true" && find(".a-flux-summary")?.textContent.includes("已固定"), "day pin missing");
  const tooltip = find(".a-flux-tooltip:not([hidden])", traffic());
  const tipBox = tooltip.getBoundingClientRect();
  const frame = find(".a-flux-plot-frame", traffic()).getBoundingClientRect();
  assert(tooltip.textContent.includes("合计") && tooltip.textContent.includes("发送"), "day tooltip lost its amounts");
  assert(tipBox.left >= frame.left && tipBox.right <= frame.right && tipBox.top >= frame.top && tipBox.bottom <= frame.bottom, "day tooltip escaped the chart frame");
  const originalTraffic = figure();
  const originalHost = panel();
  const originalGauge = cpu();
  const originalPlot = find(".a-flux-svg", traffic());
  const originalGlobe = globe();
  const beforeMeasure = reads("/panel-metrics");
  const beforeScroll = document.scrollingElement.scrollTop;
  const readoutBounds = () => all('.a-host-gauge-head strong, [data-refresh-key="节点速率"] :is(.a-dash-kpi-value, .a-con-sub-item)').map(reading => {
    const { x, y, width, height } = reading.getBoundingClientRect();
    return [x, y, width, height];
  });
  const assertRateSpacing = () => {
    const row = find('.a-dash-kpi-value', kpi("节点速率"));
    const number = find(".a-dash-kpi-fig strong", row).getBoundingClientRect();
    const unit = find(".a-dash-kpi-fig .a-con-unit", row).getBoundingClientRect();
    assert(Math.abs(number.left - row.getBoundingClientRect().left) <= 1, "fleet speed is indented");
    assert(unit.left - number.right <= 5 && unit.left >= number.right, "fleet speed has a gap before the unit");
    for (const item of all(".a-host-rate-item")) {
      const direction = document.createRange();
      direction.selectNode(item.firstChild);
      const gap = find("strong", item).getBoundingClientRect().left - direction.getBoundingClientRect().right;
      assert(gap >= 0 && gap <= 5, "host speed is separated from its direction arrow");
    }
  };
  assertRateSpacing();
  const originalBounds = JSON.stringify(readoutBounds());
  const originalRate = kpiValue("节点速率");
  fixture.metrics.cpu_percent = 9.4;
  fixture.metrics.network_rx_bps = 825;
  fixture.metrics.network_tx_bps = 1.8 * 1024 ** 2;
  for (const agent of agents) agent.metrics.network_rx_bps = 8.25 * 1024 ** 2;
  await waitFor(() => reads("/panel-metrics") > beforeMeasure && cpu().textContent === "9.4%" && kpiValue("节点速率") !== originalRate, "background host and fleet refresh did not update");
  assert(JSON.stringify(readoutBounds()) === originalBounds, "varying digit counts or units moved the live readouts");
  assertRateSpacing();
  assert(find('[data-refresh-key="节点速率"] .a-dash-kpi-head .a-con-trace .a-host-throughput-dot'), "fleet trace did not appear in its header once two samples were available");
  assert(originalHost === panel() && originalGauge === cpu(), "polling replaced the existing host or gauge");
  assert(originalPlot === find(".a-flux-svg", traffic()) && originalGlobe === globe(), "background refresh replaced an unchanged SVG");
  assert(document.activeElement === pinned && pinned.getAttribute("aria-pressed") === "true", "background refresh moved focus or cleared the pinned day");
  assert(document.scrollingElement.scrollTop === beforeScroll && figure() === originalTraffic, "polling shifted position or the selected day");
  fixture.trafficMultiplier = 2;
  await refresh();
  await waitFor(() => figure() !== originalTraffic, "changed traffic did not update pinned readout");
  assert(document.activeElement === pinned && pinned.getAttribute("aria-pressed") === "true", "traffic update replaced a focused day");
  press(pinned, "Escape");
  assert(pinned.getAttribute("aria-pressed") === "false", "Escape did not clear the pin");

  const selectedMonth = month().value;
  const readsBeforeInvalidMonth = reads("/traffic-usage");
  change(month(), "2026-13");
  assert(month().value === selectedMonth && reads("/traffic-usage") === readsBeforeInvalidMonth, "invalid month changed the active range or requested usage");
  const historicMonth = pastMonth(firstOfMonth ? 2 : 1);
  fixture.wideAxisMonth = historicMonth;
  let release;
  fixture.trafficGate = new Promise(resolve => { release = resolve; });
  change(month(), historicMonth);
  await waitFor(() => fixture.calls.some(call => call.path === "/traffic-usage" && call.query.includes(historicMonth)), "month did not request usage");
  assert(find(".a-flux-svg", traffic()) === originalPlot && figure() !== "—", "pending month blanked the old chart");
  fixture.trafficGate = null;
  release();
  await waitFor(() => rangeLabel()?.startsWith(historicMonth), "historical month did not replace the displayed period");
  await waitFor(() => all(".a-flux-grid-label", traffic()).some(label => label.textContent === "240\u00a0GB"), "historical fixture did not exercise the wide Y-axis label");
  assertTrafficAxis();
  await waitFor(() => fixture.uiPrefs.values.dashboard?.traffic_month === historicMonth, "month not saved");
  const base = find(".a-flux-base", traffic());
  const missingDays = picks().filter(hit => hit.getAttribute("aria-label").endsWith("未采集"));
  assert(missingDays.some(hit => Number(hit.dataset.day) === 12) && missingDays.at(-1) === picks().at(-1), "fixture lacks intermediate and trailing gaps");
  for (const series of ["rx", "tx"]) {
    const paths = all(`.a-flux-line-${series}`, traffic());
    assert(paths.length === 1 && paths[0].getAttribute("d").match(/M/g).length === 1, "uncollected dates split the curve");
    const length = paths[0].getTotalLength();
    const end = paths[0].getPointAtLength(length);
    assert(Math.abs(end.x - base.x2.baseVal.value) <= .11 && Math.abs(end.y - base.y1.baseVal.value) <= .1, "curve did not fall to zero on the last day");
    for (let i = 0; i <= 100; i++) assert(paths[0].getPointAtLength(i * length / 100).y <= base.y1.baseVal.value + .1, "curve overshot the zero baseline");
  }
  assert(!find(".a-flux-void-key,.a-flux-void-dot", traffic()), "obsolete uncollected legend or marker remains");
  missingDays.at(-1).focus({ preventScroll: true });
  press(missingDays.at(-1), "Enter");
  const gapTip = find(".a-flux-tooltip:not([hidden])", traffic());
  assert(gapTip?.textContent.includes("0") && gapTip.textContent.includes("未采集"), "uncollected tooltip lost its zero value or provenance");
  for (const dot of all(".a-flux-dot-rx,.a-flux-dot-tx", traffic())) {
    assert(!dot.hasAttribute("hidden") && dot.cy.baseVal.value === base.y1.baseVal.value && Math.abs(dot.cx.baseVal.value - base.x2.baseVal.value) <= .11, "uncollected cursor dot is not on the baseline");
  }
  press(missingDays.at(-1), "Escape");
  period("month").click();
  await waitFor(() => month().value === baselineMonth && period("month").checked, "period did not return to the live month");

  change(scope(), "current");
  await waitFor(() => fixture.uiPrefs.values.dashboard?.traffic_rank_scope === "current", "rank scope not saved");
  assert(rank().every(entry => current(entry.dataset.lane)), "current-user ranking includes another account's traffic");
  change(scope(), "all");
  find(".a-flux-head .a-con-tools > button", traffic()).click();
  await waitFor(() => find('[aria-label="每日流量明细"] table', dialog()), "daily detail did not open");
  assert(all("thead th", dialog()).length === 6 && find('a[href="#traffic"]', dialog()), "daily detail must have six columns and a path to Traffic");
  await assertDialogFooter(dialog(), ["关闭", "流量管理"]);
  const detailTable = find("table", dialog());
  await refresh();
  assert(find("table", dialog()) === detailTable, "background read replaced the open detail table");
  closeDialog();
  find(".a-flux-lanes-head button", traffic()).click();
  await waitFor(() => all(".a-flux-rank-modal-list [data-lane]", dialog()).length === 24, "full ranking is truncated");
  const rankDialog = dialog();
  await assertDialogFooter(rankDialog, ["关闭", "流量管理"]);
  const rankedNode = all(".a-flux-rank-modal-list [data-lane]", rankDialog).at(-1);
  rankedNode.focus();
  rankedNode.click();
  await waitFor(() => find(".a-flux-node-modal-body", dialog()), "full ranking entry did not open the node detail dialog");
  closeDialog();
  await waitFor(() => dialog() === rankDialog && document.activeElement === rankedNode, "closing node details did not return to the ranked node");
  closeDialog();
  rank()[0].click();
  await waitFor(() => find(".a-flux-node-modal-body", dialog()), "node-specific traffic detail did not open");
  const footer = await assertDialogFooter(dialog(), ["流量", "节点", "关闭"]);
  assert(find('a[href^="#traffic?agent="]', footer) && find('a[href^="#node-settings?agent="]', footer), "node traffic details lost navigation links");
  assert(getComputedStyle(find(".a-flux-inspect", dialog())).borderTopWidth === "0px", "nested node detail frame");
  footer.lastElementChild.click();

  fixture.failed = true;
  fixture.trafficFailed = true;
  await refresh();
  assert(cpu().textContent === "9.4%" && panel().textContent.includes("刷新失败"), "host failure discarded the last sample");
  assert(liveReceiveSeries() && find(".a-flux-summary", traffic()).textContent.includes("刷新失败"), "traffic failure removed history or omitted feedback");
  fixture.failed = fixture.trafficFailed = false;
  await refresh();
  assert(find(".a-host-status").textContent === "实时", "host did not recover");
  if (mode === "dashboard-unavailable") { cspClean(); return; }

  const currentGroup = "东京香港专线";
  const otherGroup = "新加坡外部测速";
  const stageTitle = () => find(".a-lm-stage-title", topology());
  const checkLongStageTitle = () => {
    assert(stageTitle()?.textContent.includes("6 站 · 5 跳") && !find(".a-lm-stage-route", stageTitle()), "stage should not render redundant endpoint route beside the group title");
    assert(!stageTitle().textContent.includes("HK-01") && stageTitle().title.includes("香港 · HK-01"), "full route must be available on hover");
  };
  await waitFor(() => groupKey() === currentGroup, "dashboard did not select its first group");
  const workspaceWidth = () => {
    const shell = find(".a-main-shell");
    const css = getComputedStyle(shell);
    return shell.clientWidth - parseFloat(css.paddingLeft) - parseFloat(css.paddingRight);
  };
  const wideWorkspace = workspaceWidth() >= 1024;
  const columns = selector => getComputedStyle(find(selector)).gridTemplateColumns.split(" ").length;
  assert(columns(".a-dash-kpis") === (wideWorkspace ? 4 : 2), "dashboard KPI columns do not match the available workspace");
  assert(columns(".a-dash-ops-row") === (wideWorkspace ? 2 : 1), "host and edge status do not match the available workspace");
  const stageLayout = () => getComputedStyle(find(".a-topo-body", topology())).getPropertyValue("--topology-layout").trim();
  const globeHeight = () => globe().getBoundingClientRect().height;
  const minHeight = wide => stageLayout() === "wide" ? wide : 300;
  assert(globeHeight() >= minHeight(360), `dashboard globe is compressed: ${globeHeight()}`);
  assert(find(".a-lm-land", globe()) && find(".a-lm-rail", globe()), "dashboard does not render the 3D land and route layers");
  const inspector = find(".a-dash-inspector", topology());
  assert(inspector.textContent.includes("43.8") && inspector.textContent.includes("45.4"), "inspector did not display both directions");
  const { linkMapCamera, linkMapSize, projectGeo, renderLinkMap, renderFleetLinkMap } = await import("./analytics/dashboard-linkmap.js");
  const europe = [
    { kind: "node", agentID: "de", name: "法兰克福 · DE-05", region: "DE", online: true },
    { kind: "node", agentID: "nl", name: "阿姆斯特丹 · NL-09", region: "NL", online: true },
  ];
  const nearby = { id: "near", groupName: "欧洲短跳", nodes: europe,
    hops: [{ from: europe[0], to: europe[1], ready: true, forward: { reached: true, avgMS: 8.6, lossPercent: 0 } }] };
  const closeCamera = { ...linkMapCamera(nearby, 360), radius: 150 };
  for (const [map, pathSelector, nodeSelectors] of [
    [renderLinkMap(nearby, { width: 360, camera: closeCamera }), ".a-lm-rail", ['[data-lm-key="node:0"]', '[data-lm-key="node:1"]']],
    [renderFleetLinkMap([nearby], { width: 360, camera: closeCamera, focusGroupName: nearby.groupName }), ".a-lm-rail", ['[data-lm-node="de"]', '[data-lm-node="nl"]']],
  ]) {
    const path = find(pathSelector, map);
    assert(path, "close hop has no route");
    const [from, to] = nodeSelectors.map(selector => {
      const pip = find(`${selector} .a-lm-pip-core`, map);
      return { x: pip.cx.baseVal.value, y: pip.cy.baseVal.value };
    });
    const len = path.getTotalLength(), dx = to.x - from.x, dy = to.y - from.y, chord = Math.hypot(dx, dy);
    assert(chord >= 8 && chord < 26, `fixture is not a short projected hop: ${chord}`);
    const distance = (a, b) => Math.hypot(a.x - b.x, a.y - b.y);
    assert(distance(path.getPointAtLength(0), from) <= .15 && distance(path.getPointAtLength(len), to) <= .15, "close hop missed its true node centers");
    let previous = -0.5;
    for (let i = 0; i <= 40; i++) {
      const p = path.getPointAtLength(len * i / 40);
      const projection = ((p.x - from.x) * dx + (p.y - from.y) * dy) / chord;
      const perpendicular = Math.abs((p.x - from.x) * dy - (p.y - from.y) * dx) / chord;
      assert(projection >= previous - .04 && projection <= chord + .5 && perpendicular <= Math.min(4.7, chord * .35), `close hop folds back or balloons outside its chord: ${chord}, ${perpendicular}, ${projection}, ${previous}`);
      previous = projection;
    }
  }
  const { clusterTopologyNodes, extractCityClusterLabel, matchesGeoKeyword, resolveNodeGeoPoint } = await import("./analytics/dashboard-topo-shared.js");
  const { buildProbeGroupModels } = await import("./modules/dashboard-model.js");
  const geoCases = [
    [{ region: "CA", name: "温哥华 · CA-11" }, 49.28, -123.12, "city"],
    [{ region_code: "JP", name: "大阪 · JP-02" }, 34.69, 135.50, "city"],
    [{ region: "RU", name: "海参崴 · RU-02" }, 43.12, 131.89, "city"],
    [{ region: "US", name: "纽约 · US-04" }, 40.71, -74.01, "city"],
    [{ region: "US", name: "达拉斯" }, 32.78, -96.80, "city"],
    [{ region: "US", name: "MeowBox Dallas" }, 32.78, -96.80, "city"],
    [{ region: "US", name: "MeowBox DallasTX" }, 32.78, -96.80, "city"],
    [{ region: "US", name: "DallasTX" }, 32.78, -96.80, "city"],
    [{ region: "US", name: "US-Dallas1A" }, 32.78, -96.80, "city"],
    [{ region: "US", name: "MeowBoxDallas1" }, 32.78, -96.80, "city"],
    [{ region: "US", name: "Dallas02" }, 32.78, -96.80, "city"],
    [{ region: "US", name: "Taipei101Houston" }, 29.76, -95.37, "city"],
    [{ region: "US", name: "Taipei101 Houston1" }, 29.76, -95.37, "city"],
    [{ region: "US", name: "Taipei101 HoustonTX" }, 29.76, -95.37, "city"],
    [{ region: "US", name: "夏洛特" }, 35.23, -80.84, "city"],
    [{ region: "US", name: "Charlotte" }, 35.23, -80.84, "city"],
    [{ region: "US", name: "CharlotteNC" }, 35.23, -80.84, "city"],
    [{ region: "US", name: "CLT1" }, 35.23, -80.84, "city"],
    [{ name: "Edge-1", geo: { city: "Dallas", subdivision: "Texas", lat: 32.7767, lon: -96.797, country: "US" } }, 32.7767, -96.797, "geoip"],
    [{ region: "US", name: "US edge 91", geo: { city: "Dallas", subdivision: "Texas", lat: 32.7767, lon: -96.797, country: "US" } }, 32.7767, -96.797, "geoip"],
    [{ region: "US", name: "US edge 92", geo: { city: "Charlotte", subdivision: "North Carolina", lat: 35.2271, lon: -80.8431, country: "US" } }, 35.2271, -80.8431, "geoip"],
    [{ region: "US", name: "US edge 93", geo: { city: "Charlotte" } }, 35.23, -80.84, "geoip"],
    [{ region: "US", name: "San Jose" }, 37.34, -121.89, "city"],
    [{ region: "US", name: "San Francisco" }, 37.77, -122.42, "city"],
    [{ region: "US", name: "San Diego" }, 32.72, -117.16, "city"],
    [{ region: "US", name: "美东节点", timeZone: "America/New_York" }, 40.71, -74.01, "timezone"],
    [{ region: "US", name: "Unlocated US host", timeZone: "UTC" }, 39.83, -98.58, "country"],
    [{ region: "US", name: "Unlocated US host", timeZone: "Asia/Shanghai" }, 39.83, -98.58, "country"],
    [{ region: "AU", id: "AU-01", timeZone: "Australia/Perth" }, -31.95, 115.86, "timezone"],
    [{ region: "DE", timeZone: "Europe/Berlin" }, 52.52, 13.40, "timezone"],
    [{ region: "CA", id: "CA-11", timeZone: "America/Vancouver" }, 49.28, -123.12, "timezone"],
    [{ name: "vvo · RU-02" }, 43.12, 131.89, "city"],
    [{ name: "JP-02", timeZone: "Europe/Berlin" }, 35.68, 139.69, "prefix"],
    [{ timeZone: "Asia/Vladivostok" }, 43.12, 131.89, "timezone"],
  ];
  assert(!resolveNodeGeoPoint({ region: "ZZ", name: "纽约 · US-04", timeZone: "America/New_York" }).matched, "unknown country borrowed another country's coordinates");
  assert(!resolveNodeGeoPoint({ region: "ZZ", name: "unlocated", geo: { city: "Dallas", subdivision: "Texas", lat: 32.78, lon: -96.8, country: "US" } }).matched, "unknown country borrowed GeoIP coordinates");
  assert(!resolveNodeGeoPoint({ name: "Unknown endpoint" }).matched, "unknown location acquired false coordinates");
  assert(resolveNodeGeoPoint({ region: "JP", name: "温哥华", timeZone: "America/Los_Angeles" }).source === "country", "foreign hints overrode a known country");
  assert(resolveNodeGeoPoint({ region: "JP", name: "edge-node", geo: { city: "Dallas", lat: 32.78, lon: -96.8, country: "US" } }).source === "country", "foreign GeoIP coordinates overrode a known country");
  assert(resolveNodeGeoPoint({ name: "Edge-1", geo: { city: "Dallas", subdivision: "Texas", lat: 32.7767, lon: -96.797, country: "US" } }).country === "US", "country on regionless GeoIP metadata was not preserved");
  assert(resolveNodeGeoPoint({ region: "US", name: "Charlotte", geo: { city: "Dallas", lat: 32.78, lon: -96.8, country: "US" } }).source === "city", "explicit city name was overwritten by GeoIP coordinates");
  assert(!matchesGeoKeyword("dallas", "las") && !matchesGeoKeyword("laser", "las"), "short Las Vegas code matched a word substring");
  assert(!matchesGeoKeyword("canada", "can") && !matchesGeoKeyword("order", "ord") && !matchesGeoKeyword("seattle", "sea"), "short city codes matched an English word prefix");
  assert(matchesGeoKeyword("CLT1", "clt") && matchesGeoKeyword("LAX2", "lax"), "short city code did not accept a trailing node number");
  assert(!matchesGeoKeyword("San Jose", "san diego") && !matchesGeoKeyword("San Francisco", "san diego"), "San Diego name prefix claimed another city");
  for (const hint of [
    { region: "US", name: "dallasville" },
    { region: "US", name: "HostHatch" },
    { region: "US", name: "HostDare" },
    { region: "DE", name: "Hammer DE" },
    { region: "US", name: "Saturday US" },
    { region: "GB", name: "Edit GB" },
    { region: "US", name: "Buffer US" },
  ]) {
    assert(resolveNodeGeoPoint(hint).source === "country", `vendor or word-prefix name falsely matched a city: ${hint.name}`);
  }
  assert(resolveNodeGeoPoint({ name: "圣地亚哥 · CL-01" }).country === "CL", "regionless Santiago moved to California");
  assert(resolveNodeGeoPoint({ region: "US", name: "圣地亚哥" }).lon === -117.16, "explicit US lost the San Diego alias");
  const charlottesville = resolveNodeGeoPoint({
    region: "US", name: "CHARLOTTESVILLE-VA",
    geo: { city: "Charlottesville", lat: 38.03, lon: -78.48 },
  });
  assert(charlottesville.source === "geoip" && charlottesville.lon === -78.48, "all-caps city prefix overrode the correct location");
  for (const city of ["Las Cruces", "Virginia Beach"]) {
    const resolved = resolveNodeGeoPoint({ region: "US", name: "edge-node", geo: { city } });
    assert(resolved.source === "country", "structured GeoIP city matched a loose node alias");
  }
  const portland = subdivision => resolveNodeGeoPoint({
    region: "US", name: "Edge-1", geo: { city: "Portland", subdivision, country: "US" },
  });
  assert(portland("Maine").lon === -70.25 && portland("US-ME").lon === -70.25, "Maine Portland was confused with Oregon");
  assert(portland("Oregon").lon === -122.68 && portland("OR").lon === -122.68, "Oregon Portland lost its known state match");
  assert(portland("").source === "country" && portland("Texas").source === "country", "ambiguous or mismatched Portland guessed a city");
  const fromProvider = resolveNodeGeoPoint({
    region: "US", name: "Edge-1", geo: { city: "Portland", subdivision: "Maine", country: "US", lat: 43.6591, lon: -70.2568 },
  });
  assert(fromProvider.lat === 43.6591 && fromProvider.lon === -70.2568, "city-center fallback displaced exact GeoIP coordinates");
  const namesakes = ["Maine", "Oregon"].map((subdivision, index) => ({
    id: String(index), region: "US", name: "Edge-1", geo: { city: "Portland", subdivision, country: "US" },
  }));
  assert(clusterTopologyNodes(namesakes, { radiusPx: 0 }).length === 2, "same-name cities in two states collapsed into one cluster");
  const cityLabels = extractCityClusterLabel([{ node: { region: "US", name: "IP-located host", geo: { city: "Dallas", subdivision: "Texas", lat: 32.7767, lon: -96.797 } } }]);
  assert(cityLabels === "达拉斯", `GeoIP city label was not preserved for same-city grouping: ${cityLabels}`);
  const normalized = buildProbeGroupModels({
    pairs: [{ id: "time-zone", nodes: [{ agent_id: "ny" }, { agent_id: "de" }] }],
    agents: [{ id: "ny", name: "美东节点", region_code: "US", time_zone: { applied_time_zone: "America/New_York" } }],
  })[0].nodes[0];
  assert(normalized.timeZone === "America/New_York" && resolveNodeGeoPoint(normalized).lon === -74.01, "agent time zone was not forwarded to the globe");
  const geoNormalized = buildProbeGroupModels({
    pairs: [{ id: "geo-metadata", nodes: [{ agent_id: "live-geo" }, { agent_id: "meta-geo" }, { agent_id: "endpoint-geo" }] , chain: [{}, { agent_id: "meta-geo", geo: { city: "Houston", subdivision: "Texas", latitude: 29.7604, longitude: -95.3698 } }] }],
    agents: [{ id: "live-geo", name: "edge live", region_code: "US", geo: { city: "Dallas", subdivision: "Texas", latitude: 32.7767, longitude: -96.797 } }],
  })[0].nodes;
  assert(geoNormalized[0].geo?.lat === 32.7767 && geoNormalized[0].geo?.lon === -96.797 && geoNormalized[0].geo.city === "Dallas", "live Agent GeoIP metadata was not normalized");
  assert(geoNormalized[1].geo?.lat === 29.7604 && geoNormalized[1].geo?.lon === -95.3698 && geoNormalized[1].geo.city === "Houston", "chain metadata GeoIP was not normalized");
  const mixedGeo = buildProbeGroupModels({
    pairs: [{ id: "stale-agent", nodes: [{ agent_id: "edge" }, { agent_id: "peer" }],
      chain: [{ agent_id: "edge", region: "JP" }, {}] }],
    agents: [{ id: "edge", region_code: "US", geo: { city: "Dallas", latitude: 32.78, longitude: -96.8 } }],
  })[0].nodes[0];
  assert(mixedGeo.region === "JP" && mixedGeo.geo.country === "US"
    && resolveNodeGeoPoint(mixedGeo).source === "country", "stale coordinates crossed the displayed country");
  const endpointGeo = buildProbeGroupModels({
    pairs: [{ id: "endpoint-geo", nodes: [{ agent_id: "node" , geo: { city: "Charlotte", lat: 35.23, lon: -80.84 } }, { agent_id: "other" }] }],
  })[0].nodes[0];
  assert(endpointGeo.geo?.lat === 35.23 && endpointGeo.geo?.city === "Charlotte", "endpoint GeoIP metadata was not normalized");
  const externalGeo = buildProbeGroupModels({
    pairs: [{ id: "external-geo", target_mode: "ip", nodes: [{ agent_id: "node" }, { name: "198.51.100.8", address: "198.51.100.8", geo: { city: "Dallas", lat: 32.78, lon: -96.8 } }] }],
  })[0].nodes[1];
  assert(externalGeo.kind === "ext" && externalGeo.geo === null, "external target unexpectedly inherited GeoIP metadata");
  const withoutSelectedIP = buildProbeGroupModels({
    pairs: [{ id: "no-node-ip", nodes: [{ agent_id: "ny", address: "192.0.2.1", use_node_ip: true }, { agent_id: "de" }], chain: [{ address: "" }, {}] }],
    agents: [{ id: "ny", node_ips: [], metrics: { public_ipv4: "192.0.2.2" } }],
  })[0].nodes[0];
  assert(!withoutSelectedIP.address && !withoutSelectedIP.publicIP, "topology used raw telemetry when the selected node IP was unavailable");
  const radians = Math.PI / 180;
  const vector = (lat, lon) => [Math.cos(lat) * Math.cos(lon), Math.cos(lat) * Math.sin(lon), Math.sin(lat)];
  for (const [hint, lat, lon, source] of geoCases) {
    const geo = resolveNodeGeoPoint(hint);
    assert(geo.lat === lat && geo.lon === lon && geo.source === source, `wrong geographic resolution for ${JSON.stringify(hint)}`);
    const node = { ...hint, name: hint.name || hint.id || "节点", agentID: hint.id || "geo", kind: "node", online: true };
    const camera = { look: vector(lat * radians, lon * radians), radius: 150 };
    const size = linkMapSize(360), expected = projectGeo(camera, size, lat, lon);
    const location = { ...nearby, nodes: [node], hops: [] };
    for (const map of [renderLinkMap(location, { width: 360, camera }), renderFleetLinkMap([location], { width: 360, camera })]) {
      const dot = find(".a-lm-pip-core,.a-lm-fleet-core", map);
      assert(dot && Math.hypot(dot.cx.baseVal.value - expected.x, dot.cy.baseVal.value - expected.y) <= .001, "resolved hub drifted from its orthographic projection");
    }
  }

  const usGeoNodes = [
    { kind: "node", agentID: "lax-1", name: "LAX1", region: "US", online: true },
    { kind: "node", agentID: "lax-2", name: "Halo LAX", region: "US", online: true },
    { kind: "node", agentID: "lax-3", name: "Datawave LAX", region: "US", online: true },
    { kind: "node", agentID: "geo-us-04", name: "US endpoint 04", region: "US", online: true, geo: { city: "Dallas", subdivision: "Texas", lat: 32.7767, lon: -96.797 } },
    { kind: "node", agentID: "geo-us-05", name: "US endpoint 05", region: "US", online: true, geo: { city: "Houston", subdivision: "Texas", lat: 29.7604, lon: -95.3698 } },
    { kind: "node", agentID: "geo-us-06", name: "US endpoint 06", region: "US", online: true, geo: { city: "Charlotte", subdivision: "North Carolina", lat: 35.2271, lon: -80.8431 } },
  ];
  const usGroup = { id: "us-geo-cluster", groupName: "美国节点", nodes: usGeoNodes, hops: [] };
  const usCameras = [
    { look: vector(39.83 * radians, -98.58 * radians), radius: 360 },
    { look: vector(34.5 * radians, -91 * radians), radius: 285 },
  ];
  for (const camera of usCameras) {
    const map = renderFleetLinkMap([usGroup], { width: 600, camera });
    const expectedByID = new Map([
      ["lax-1", [34.05, -118.24]], ["lax-2", [34.05, -118.24]], ["lax-3", [34.05, -118.24]],
      ["geo-us-04", [32.7767, -96.797]], ["geo-us-05", [29.7604, -95.3698]], ["geo-us-06", [35.2271, -80.8431]],
    ]);
    for (const [id, [lat, lon]] of expectedByID) {
      const core = find(`[data-lm-node="${id}"] .a-lm-fleet-core`, map);
      const expected = projectGeo(camera, linkMapSize(600), lat, lon);
      assert(core && Math.hypot(core.cx.baseVal.value - expected.x, core.cy.baseVal.value - expected.y) <= .001, `${id} shifted away from its true globe projection`);
    }
  }
  const clusterMap = renderFleetLinkMap([usGroup], { width: 600, camera: usCameras[0] });
  const tightIDs = [...clusterMap.querySelectorAll(".a-lm-fleet-node.is-tight")].map(element => element.getAttribute("data-lm-node")).sort();
  assert(tightIDs.join(",") === "lax-1,lax-2,lax-3", `distant US cities were merged into the Los Angeles cluster: ${tightIDs.join(",")}`);
  assert([...clusterMap.querySelectorAll(".a-lm-cluster-chip text")].some(element => element.textContent === "+3"), "three co-located LAX nodes did not remain a clickable +3 cluster");

  const spacingNodes = ["PHX", "LAX", "SFO"].map(name => ({
    kind: "node", agentID: name, name, region: "US", online: true,
  }));
  const [phx, lax, sfo] = spacingNodes;
  const spacingGroups = [[phx, lax], [lax, sfo], [sfo, phx]].map((nodes, index) => ({
    id: String(index), groupName: ["Z", "A", "B"][index], nodes, hops: [],
  }));
  const spacingCamera = { look: vector(35 * radians, -117 * radians), radius: 162 };
  const groupMembers = groups => [...renderFleetLinkMap(groups, { width: 360, camera: spacingCamera })
    .querySelectorAll(".a-lm-fleet-node.is-tight")]
    .map(element => element.getAttribute("data-lm-node")).sort().join(",");
  const members = groupMembers(spacingGroups);
  assert(members.split(",").length === 2 && members === groupMembers([...spacingGroups.slice(1), spacingGroups[0]]),
    "reordering groups changed tight-cluster membership or allowed an excessive cluster span");

  const healthy = { available: true, outcome: "reachable", reached: true, avgMS: 16.5, lossPercent: 0 };
  const fault = { available: true, outcome: "unreachable", reached: false, lossPercent: 100 };
  const inconclusive = { available: true, outcome: "inconclusive", reached: false, lossPercent: null };
  const makeLine = (id, { forward = healthy, reverse = null, ready = true, ...groupFlags } = {}) => ({
    ...nearby, ...groupFlags, id, groupName: id,
    hops: [{ ...nearby.hops[0], ready, forward, reverse, bidirectional: Boolean(reverse) }],
  });
  const lineCases = [
    ["ok", "accent", {}, "", true, ".a-lm-wave-band"],
    ["warn", "warn", { forward: { ...healthy, lossPercent: 10 } }, "warn", true, ".a-lm-wave-band"],
    ["latency", "warn", { forward: { ...healthy, avgMS: 219, latencyHigh: true } }, "warn", true, ".a-lm-wave-band"],
    ["jitter", "warn", { forward: { ...healthy, jitterHigh: true } }, "warn", true, ".a-lm-wave-band"],
    ["degraded", "degraded", { forward: { ...healthy, lossPercent: 25 } }, "degraded", true, ".a-lm-wave-band"],
    ["asymmetric", "degraded", { forward: fault, reverse: healthy }, "degraded", true, ".a-lm-wave-band"],
    ["broken", "bad", { forward: fault }, "broken", false, ".a-lm-wave-fault"],
    ["missing-result", "warn", { forward: inconclusive }, "warn", true, ""],
    ["missing-return", "warn", { reverse: inconclusive }, "warn", true, ".a-lm-wave-band"],
    ["active-with-sample", "accent", { running: true }, "", true, ".a-lm-wave-band"],
    ["active-with-sample-while-unready", "accent", { ready: false, running: true }, "", true, ".a-lm-wave-band"],
    ["active-with-fault", "bad", { running: true, forward: fault }, "broken", false, ".a-lm-wave-fault"],
    ["active-without-sample", "idle", { running: true, forward: { available: false } }, "", false, ""],
    ["preparing", "idle", { forward: { available: false, state: "preparing" }, autoEnabled: false }, "", false, ""],
    ["unavailable", "unavailable", { ready: false, forward: { available: false } }, "", false, ""],
    ["paused", "warn", { autoEnabled: false, forward: { ...healthy, lossPercent: 7 } }, "paused", true, ""],
    ["paused-broken", "bad", { autoEnabled: false, forward: fault }, "broken", false, ""],
    ["idle", "idle", { autoEnabled: false, forward: { available: false } }, "", false, ""],
  ];
  const waveSelector = ".a-lm-wave-band,.a-lm-wave-glow,.a-lm-wave-fault,.a-lm-chain-beam";
  const lineOptions = { width: 360, camera: closeCamera };
  const renderCases = (group, metricDir = "both") => [
    renderLinkMap(group, { ...lineOptions, metricDir }),
    renderFleetLinkMap([group], { ...lineOptions, metricDir }),
    renderFleetLinkMap([group], { ...lineOptions, metricDir, focusGroupName: group.groupName }),
  ];
  const ancestors = ".a-lm-hop,.a-lm-fleet-hop";
  const lineHost = document.createElement("div");
  lineHost.hidden = true;
  document.body.append(lineHost);
  try {
    for (const [id, tone, input, mark, twin, wave] of lineCases) {
      const group = makeLine(id, input);
      renderCases(group).forEach((map, index) => {
        lineHost.replaceChildren(map);
        const hop = find(ancestors, map), rail = find(".a-lm-rail,.a-lm-fleet-rail", hop);
        assert(rail.classList.contains(`is-tone-${tone === "accent" && index === 1 ? "quiet" : tone}`), `${id}: wrong line tone at tier ${index}`);
        assert(Boolean(find(".a-lm-line-cut", hop)) === twin && !find(".a-lm-conduit-warn-dash", hop), `${id}: wrong stroke layering`);
        assert(hop.classList.contains("is-paused") === id.startsWith("paused"), `${id}: wrong pause state`);
        assert(Boolean(find(wave || waveSelector, hop)) === Boolean(wave), `${id}: wrong animation layer`);
        assert(!hop.querySelector("[style]"), `${id}: CSP-incompatible style`);
        const stroke = getComputedStyle(rail);
        assert(stroke.strokeLinecap === "round" && (stroke.strokeDasharray === "none") === twin, `${id}: wrong dash geometry`);
        assert((find(".a-lm-mark-ring", hop)?.classList[1] || "") === (id === "paused" && index === 1 ? "" : mark), `${id}: wrong midpoint symbol`);
        if (tone === "degraded") assert(find(".a-lm-mark-dot", hop), "degraded line lost the exclamation dot");
        if (wave && matchMedia("(prefers-reduced-motion: no-preference)").matches && document.documentElement.dataset.themeMotion !== "off") {
          const motion = getComputedStyle(find(wave, hop));
          if (tone === "degraded") assert(motion.animationDuration === "1.85s", "degraded sweep lost its cadence");
        }
      });
    }
    const oneWayFault = makeLine("asymmetric", { forward: fault, reverse: healthy });
    for (const map of renderCases(oneWayFault, "forward")) assert(find(".is-broken", map), "forward filter did not expose the broken direction");
    for (const map of renderCases(oneWayFault, "reverse")) assert(!find(".is-broken,.is-tone-degraded", map), "hidden forward failure overrode the healthy return");
    const low = makeLine("offline", { ready: false });
    const paused = makeLine("paused", { autoEnabled: false, forward: fault });
    const high = makeLine("degraded", { forward: { ...healthy, lossPercent: 25 } });
    const failed = makeLine("broken", { forward: fault });
    for (const groups of [[low, paused, high, failed], [failed, high, paused, low]]) {
      const fleet = renderFleetLinkMap(groups, lineOptions);
      assert(all(".a-lm-fleet-hop", fleet).length === 1 && find(".a-lm-fleet-hop", fleet).dataset.lmGroup === "broken", "shared corridor lost the most severe available state");
    }
    const mixed = makeLine("mixed");
    mixed.hops = [...mixed.hops, makeLine("warning", { forward: { ...healthy, lossPercent: 7 } }).hops[0], high.hops[0]];
    mixed.nodes = [europe[0], europe[1], europe[0], europe[1]];
    const relay = renderLinkMap(mixed, lineOptions);
    assert(all(".a-lm-chain-beam", relay).map(beam => beam.classList[2]).join() === "is-tone-accent,is-tone-warn,is-tone-degraded", "relay crossed a semantic state boundary");
  } finally {
    lineHost.remove();
  }
  const geoStations = [
    [{ kind: "node", agentID: "hk", name: "香港 · HK-02", region: "HK", online: true }, 22.32, 114.17],
    [{ kind: "node", agentID: "sg", name: "新加坡 · SG-03", region: "SG", online: true }, 1.35, 103.82],
    [europe[0], 50.11, 8.68],
    [europe[1], 52.37, 4.90],
    [{ ...europe[1], agentID: "nl-duplicate" }, 52.37, 4.90],
  ];
  const geoNodes = geoStations.map(([station]) => station);
  const geoChain = { ...nearby, id: "eu-asia", groupName: "欧亚四跳", nodes: geoNodes,
    hops: geoNodes.slice(1).map((to, i) => ({ ...nearby.hops[0], from: geoNodes[i], to })) };
  const sizeOpts = { minHeight: 460, maxHeight: 460 };
  const width = 800, size = linkMapSize(width, sizeOpts);
  let visibleCount = 0, hiddenCount = 0;
  for (const radius of [150, 280, 420, 1200]) {
    for (const [latitude, longitude] of [[32, 63], [50, 5], [52, -12], [49, 16], [45, 30], [21, 100], [15, 145], [-22, -125]]) {
      const lookLat = latitude * radians, lookLon = longitude * radians;
      const camera = { look: vector(lookLat, lookLon), radius };
      const options = { width, camera, sizeOpts };
      const chain = renderLinkMap(geoChain, options);
      const fleet = renderFleetLinkMap([geoChain], options);
      const anchorY = size.height * .56;
      const sin = Math.max(.06, Math.min(.766, 1 - (anchorY - 16) / radius));
      const tilt = Math.asin(sin);
      const centerY = Math.min(16 + radius, anchorY + radius * sin);
      for (const [map, selector] of [[chain, (_, i) => `[data-lm-key="node:${i}"]`],
        [fleet, station => `[data-lm-node="${station.agentID}"]`]]) {
        const centers = geoStations.map(([station, lat, lon], index) => {
          const phi = lat * radians, delta = lon * radians - lookLon;
          const pitch = lookLat - tilt;
          const along = Math.cos(phi) * Math.cos(delta);
          const expected = {
            x: size.width / 2 + radius * Math.cos(phi) * Math.sin(delta),
            y: centerY - radius * (Math.sin(phi) * Math.cos(pitch) - along * Math.sin(pitch)),
            z: Math.sin(phi) * Math.sin(pitch) + along * Math.cos(pitch),
          };
          const projected = projectGeo(camera, size, lat, lon);
          assert(Math.hypot(projected.x - expected.x, projected.y - expected.y) < 1e-8, "camera basis is not orthographic");
          const pin = find(selector(station, index), map);
          if (expected.z < .01) {
            assert(!pin, "rear node was rendered or snapped to the limb");
            hiddenCount++;
            return null;
          }
          const dot = pin && find(".a-lm-pip-core,.a-lm-fleet-core", pin);
          const x = dot && Number(dot.getAttribute("cx")), y = dot && Number(dot.getAttribute("cy"));
          assert(dot && Math.hypot(x - expected.x, y - expected.y) <= .15,
            `geographic node drift: ${station.agentID} at ${latitude},${longitude} r=${radius} (${x},${y}) vs (${expected.x},${expected.y})`);
          visibleCount++;
          return { x, y };
        });
        const [, , frankfurt, amsterdam, sameCity] = centers;
        if (amsterdam) assert(amsterdam.x === sameCity.x && amsterdam.y === sameCity.y, "co-located agents left their shared city");
        if (longitude >= -12 && longitude <= 30) assert(amsterdam.x < frankfurt.x && amsterdam.y < frankfurt.y, "Amsterdam is no longer northwest of Frankfurt in the European views");
      }
      assert(!find('[data-lm-key="hop:3"]', chain) && !find('[data-lm-hop="3"]', fleet), "identical coordinates rendered a spurious connection");
      assert(all(".a-lm-rail,.a-lm-fleet-rail", chain).every(path => !/Q/.test(path.getAttribute("d"))), "geographic arc fell back to a 2D lens");
    }
  }
  assert(visibleCount > 0 && hiddenCount > 0, "projection matrix did not exercise both sides of the globe");
  const history = () => find(".a-probe-history", topology());
  const historyTab = range => find(`[data-refresh-key="${range}"]`, history());
  const historyHits = () => all(".a-probe-history-hit", history());
  function checkHistoryTabs() {
    const tabs = find('.a-segments[aria-label="历史时段"]', history());
    assert(tabs && tabs.children.length === 4 && tabs.scrollWidth <= tabs.clientWidth &&
      tabs.offsetWidth < history().clientWidth, "history ranges must fit in a compact segment group");
    const selected = all('.a-button[aria-pressed=true]', tabs);
    assert(selected.length === 1 && getComputedStyle(selected[0]).backgroundColor === 'rgb(255, 255, 255)',
      "history must have one selected white segment");
  }
  const historyUsesPixelCoordinates = () => {
    const svg = find(".a-probe-history-svg", history());
    const bounds = svg?.getBoundingClientRect();
    const transform = svg?.getScreenCTM();
    return bounds && transform && Math.abs(svg.viewBox.baseVal.width - bounds.width) < .1 &&
      Math.abs(transform.a - 1) < .001 && Math.abs(transform.d - 1) < .001;
  };
  const assertLossRightAligned = () => {
    const column = find(".a-dash-inspector-facts > :last-child", history());
    const textBounds = element => {
      const range = document.createRange();
      range.selectNodeContents(element);
      return range.getBoundingClientRect();
    };
    const label = textBounds(find(".a-con-label", column));
    const value = textBounds(find("strong", column));
    assert(Math.abs(label.right - value.right) < 1 && Math.abs(value.right - column.getBoundingClientRect().right) < 1,
      "loss label and value do not share the right edge of their column");
  };
  await waitFor(() => historyHits().length === 30, "one-hour history did not load");
  historyHits().at(-1).dispatchEvent(new PointerEvent("pointermove", { bubbles: true, pointerType: "mouse" }));
  const historyReadout = find(".a-probe-history-readout", history());
  assert(historyReadout.textContent.startsWith("01:14 ·") && historyReadout.title.startsWith("01/02 01:14 ·") &&
    historyHits().at(-1).getAttribute("aria-label").startsWith("01/02 01:14 ·"),
    "history showed the UTC bucket time instead of the panel time zone");
  await waitFor(historyUsesPixelCoordinates, "dashboard history SVG does not match its pixel dimensions");
  checkHistoryTabs();
  assertLossRightAligned();
  assert(inspector.textContent.includes("丢包率") && find(".a-probe-history-loss", inspector) && !find(".a-dash-probe-loss-dot", inspector), "loss was not moved to its own track");
  const historyFactsText = () => all(".a-dash-inspector-facts strong", history()).map(el => el.textContent);
  assert(historyFactsText().join("|") === "44.0/47.0ms|51.0 ms|去15%/回11%",
    `bidirectional history summary did not include both directions: ${historyFactsText().join("|")}`);
  assert(find(".a-probe-history-loss:not(.is-secondary)", history()) && find(".a-probe-history-loss.is-secondary", history()),
    "bidirectional loss track did not separate forward and reverse loss bars");
  for (const [range, count] of [["6h", 36], ["24h", 48], ["7d", 56]]) {
    historyTab(range).click();
    await waitFor(() => historyHits().length === count && fixture.uiPrefs.values.dashboard?.topo_history_range === range, `dashboard did not load or persist ${range}`);
  }
  const hit = historyHits()[4];
  assert(historyHits()[0].getAttribute("aria-label").startsWith("12/26 01:16 ·"),
    "seven-day history did not convert the bucket date across midnight");
  assert(!hit.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true })),
    "mouse press can move focus onto the history bucket");
  assert(getComputedStyle(hit).outlineStyle === "none" && getComputedStyle(hit).stroke === "none",
    "inactive history bucket displays a focus frame");
  hit.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, pointerType: "mouse" }));
  assert(find(".a-probe-history-readout", history()).textContent.includes("ms"), "history hover omitted delay");
  hit.dispatchEvent(new MouseEvent("click", { bubbles: true }));
  assert(hit.getAttribute("aria-pressed") === "true", "history bucket did not pin");
  hit.focus({ preventScroll: true });
  press(hit, "ArrowRight");
  assert(document.activeElement === historyHits()[5], "history keyboard cursor did not move");
  assert(historyHits()[3].getAttribute("aria-label").includes("无采样"), "history implied a value for an empty bucket");
  // Verify asymmetric bidirectional histories: forward-only reachable and reverse-only reachable.
  const unreachStats = () => ({ sample_count: 1, reached_count: 0, loss_percent: 100 });
  fixture.historyOverride = ({ pair, range, size, count, start }) => ({
    pair_id: pair.id, range, bidirectional: true, bucket_seconds: size,
    points: Array.from({ length: count }, (_, i) => ({
      bucket_start: new Date(start + i * size * 1000).toISOString(),
      bucket_end: new Date(start + (i + 1) * size * 1000).toISOString(),
      sample_count: 1,
      forward: { avg_ms: 158, min_ms: 141, max_ms: 230, sample_count: 1, reached_count: 1, loss_percent: 0 },
      reverse: unreachStats(),
    })),
    summary: {
      sample_count: count,
      forward: { avg_ms: 158, min_ms: 141, max_ms: 230, sample_count: count, reached_count: count, loss_percent: 0 },
      reverse: { sample_count: count, reached_count: 0, loss_percent: 100 },
    },
  });
  historyTab("6h").click();
  await waitFor(() => historyFactsText().join("|") === "去 158 ms|去 230 ms|去0%/回100%",
    "forward-only bidirectional history did not label asymmetric summary");
  assertLossRightAligned();
  assert(!find(".a-probe-history-loss:not(.is-secondary)", history()) && all(".a-probe-history-loss.is-secondary.is-bad", history()).length === 36,
    "forward-only bidirectional history rendered primary loss bars for 0% forward loss");
  assert(historyHits()[0].getAttribute("aria-label").includes("去158ms/回— · 去0%/回100%"),
    "forward-only bidirectional hover aria-label lost directional split");
  fixture.historyOverride = ({ pair, range, size, count, start }) => ({
    pair_id: pair.id, range, bidirectional: true, bucket_seconds: size,
    points: Array.from({ length: count }, (_, i) => ({
      bucket_start: new Date(start + i * size * 1000).toISOString(),
      bucket_end: new Date(start + (i + 1) * size * 1000).toISOString(),
      sample_count: 1,
      forward: unreachStats(),
      reverse: { avg_ms: 151, min_ms: 140, max_ms: 220, sample_count: 1, reached_count: 1, loss_percent: 0 },
    })),
    summary: {
      sample_count: count,
      forward: { sample_count: count, reached_count: 0, loss_percent: 100 },
      reverse: { avg_ms: 151, min_ms: 140, max_ms: 220, sample_count: count, reached_count: count, loss_percent: 0 },
    },
  });
  historyTab("24h").click();
  await waitFor(() => historyFactsText().join("|") === "回 151 ms|回 220 ms|去100%/回0%",
    "reverse-only bidirectional history did not fall back to reverse summary");
  assertLossRightAligned();
  assert(find(".a-host-throughput-dot.is-secondary:not(.a-probe-history-cursor)", history()),
    "reverse-only bidirectional history omitted secondary end-dot");
  assert(all(".a-probe-history-loss:not(.is-secondary).is-bad", history()).length === 48 && !find(".a-probe-history-loss.is-secondary", history()),
    "reverse-only bidirectional history rendered secondary loss bars for 0% reverse loss");
  assert(historyHits()[0].getAttribute("aria-label").includes("去—/回151ms · 去100%/回0%"),
    "reverse-only bidirectional hover aria-label lost directional split");
  fixture.historyOverride = null;
  historyTab("7d").click();
  await waitFor(() => historyHits().length === 56 && historyFactsText().join("|") === "44.0/47.0ms|51.0 ms|去15%/回11%",
    "history did not restore after asymmetric override");
  assert(find(".a-dash-inspector-actions [data-refresh-key^=run-]", inspector)?.textContent === "立即探测", "inspector lost its probe action");
  assert(all(".a-con-link-item-metric, .a-con-link-picker option", topology()).some(item => item.textContent.includes("43.8ms · 20%")), "bidirectional group list hid return-path loss");
  const focus = find("[data-lm-key^='hop:']", globe()) || find("[data-lm-key^='node:']", globe());
  focus.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
  await waitFor(() => find(".a-dash-inspector [data-refresh-key=topo-unfocus]"), "focused globe item did not update the dashboard inspector");
  await waitFor(() => fixture.calls.some(call => call.path.endsWith("/history") && call.query.includes("hop=0")), "hop focus did not request hop history");
  find(".a-dash-inspector [data-refresh-key=topo-unfocus]").click();
  await waitFor(() => !find(".a-dash-inspector [data-refresh-key=topo-unfocus]"), "dashboard inspector could not clear focus");
  if (mode === "dashboard-mobile") {
    const zoom = globeControls("zoom-reset").textContent;
    const touch = (target, type, pointerId, clientX) => target.dispatchEvent(new PointerEvent(type, { bubbles: true, pointerType: "touch", pointerId, clientX, clientY: 100 }));
    touch(globe(), "pointerdown", 21, 100);
    touch(globe(), "pointerdown", 22, 170);
    touch(window, "pointermove", 22, 220);
    await waitFor(() => globeControls("zoom-reset").textContent !== zoom, "pinching did not zoom the dashboard globe");
    touch(window, "pointerup", 21, 100);
    touch(window, "pointerup", 22, 220);
    globeControls("zoom-reset").click();
    await waitFor(() => globeControls("zoom-reset").disabled, "pinch reset did not restore the dashboard globe");
  }
  chooseGroup(otherGroup);
  await waitFor(() => groupKey() === otherGroup && fixture.uiPrefs.values.dashboard?.topo_group === otherGroup, "dashboard group did not change or persist");
  chooseGroup(longGroup);
  await waitFor(() => groupKey() === longGroup, "dashboard did not open the six-station chain");
  checkLongStageTitle();
  chooseGroup(currentGroup);
  await waitFor(() => groupKey() === currentGroup, "first group did not restore");
  const isDefaultCamera = () => /^\d+%$/.test(globeControls("zoom-reset").textContent) && globeControls("zoom-reset").disabled;
  await waitFor(isDefaultCamera, "group transition did not settle at the default camera");
  const landPaths = () => all(".a-lm-land", globe()).map(path => path.outerHTML);
  const checkLand = (expectAllSizes) => {
    const globeSVG = globe(), limb = find(".a-lm-limb", globeSVG);
    const gradient = find('radialGradient[id$="-a-lm-land-grad"]', globeSVG);
    assert(gradient?.getAttribute("gradientUnits") === "userSpaceOnUse", "land gradient is not shared in globe coordinates");
    for (const attribute of ["cx","cy","r"])
      assert(gradient.getAttribute(attribute) === limb.getAttribute(attribute), "land gradient does not match the sphere");
    const stops = all("stop",gradient);
    assert(stops.map(stop => stop.getAttribute("offset")).join() === "0,0.48,0.72,0.88,1", "land gradient lost its smooth stops");
    assert(new Set(stops.map(stop => getComputedStyle(stop).stopColor)).size === stops.length, "land gradient stop colors did not apply");
    const paths = all(".a-lm-land",globeSVG), sizes = [...new Set(paths.map(path => Number(path.getAttribute("stroke-width"))))].sort((a,b) => a - b);
    assert(paths.length && paths.every(path => path.getAttribute("stroke") === `url(#${gradient.id})` && getComputedStyle(path).stroke.includes(gradient.id)), "land dots do not use the shared gradient");
    if (expectAllSizes) assert(sizes.join() === "1.26,1.4,1.54,1.69,1.84,2", "full sphere did not render six land dot sizes");
  };
  const checkBottomVeil = (expected) => {
    const globeSVG = globe(), frame = globeSVG.viewBox.baseVal;
    const body = find('[data-refresh-key="lm-globe"]', globeSVG);
    const floor = find(".a-lm-veil-floor",body), veil = find('linearGradient[id$="-a-lm-veil"]', globeSVG);
    assert(Boolean(floor) === expected && Boolean(veil) === expected, "bottom veil does not match the framing");
    if (expected) {
      const fade = floor.previousElementSibling;
      assert(fade.getAttribute("fill") === `url(#${veil.id})` && fade.height.baseVal.value === 56, "cropped globe lost its fade");
      assert(fade.y.baseVal.value + fade.height.baseVal.value === floor.y.baseVal.value && floor.y.baseVal.value + floor.height.baseVal.value >= frame.y + frame.height, "cropped globe shows a bottom seam");
      assert(body.nextElementSibling?.getAttribute("data-refresh-key")?.startsWith("lm-"), "bottom veil sits above interactive layers");
    } else {
      const halo = body.firstElementChild, top = halo.cy.baseVal.value - halo.r.baseVal.value, bottom = halo.cy.baseVal.value + halo.r.baseVal.value;
      assert(frame.y <= top + .01 && frame.y + frame.height >= bottom - .01, "full sphere clips its halo");
    }
  };
  checkLand(false);
  checkBottomVeil(true);
  const pointer = (target, type, x) => target.dispatchEvent(new PointerEvent(type, {
    bubbles: true, pointerId: 7, pointerType: "mouse", isPrimary: true, button: 0, clientX: x, clientY: 100,
  }));
  const beforeDrag = landPaths();
  pointer(globe(), "pointerdown", 100);
  pointer(window, "pointermove", 106);
  await waitFor(() => globe().classList.contains("is-dragging") && landPaths().join() !== beforeDrag.join(), "globe drag did not update the camera");
  await delay(90);
  const whileHeld = landPaths();
  pointer(window, "pointerup", 106);
  assert(JSON.stringify(landPaths()) === JSON.stringify(whileHeld), "globe land paths changed on release at the same camera orientation");
  globeControls("zoom-reset").click();
  await waitFor(isDefaultCamera, "drag reset did not restore the default camera");
  const reset = globeControls("zoom-reset").textContent;
  globeControls("zoom-in").click();
  await waitFor(() => globeControls("zoom-reset").textContent !== reset, "globe zoom did not change");
  // The original globe clamps its zoom to the fitted scene and redraws at
  // animation cadence. Compare the settled value on either side of a read.
  await delay(550);
  const zoom = globeControls("zoom-reset").textContent;
  assert(zoom !== reset, "globe zoom returned to the original camera before refresh");
  const beforeProbes = reads("/dashboard/probes");
  await refresh();
  await waitFor(() => reads("/dashboard/probes") > beforeProbes, "refresh skipped monitoring groups");
  assert(globeControls("zoom-reset").textContent === zoom, "refresh reset the globe camera");
  globeControls("zoom-reset").click();
  await waitFor(isDefaultCamera, "globe reset did not restore the original camera");
  const savedProbes = fixture.probes;
  fixture.probes = [];
  await refresh('/dashboard/probes');
  await waitFor(() => find('[data-refresh-key="add-probe-group"]', topology()), "missing dashboard create action");
  const createGroup = find('[data-refresh-key="add-probe-group"]', topology());
  assert(createGroup.textContent === '新建监测组' && find('svg', createGroup) && topology().textContent.includes('「新建监测组」'),
    "dashboard create action or empty state still uses a literal plus");
  fixture.probes = savedProbes;
  await refresh('/dashboard/probes');
  addPublicTargets();
  find('.a-rail a[href="#topology"]').click();
  await waitFor(() => document.title.startsWith("网络拓扑") && globe()?.classList.contains("is-fleet"), "side navigation did not open the panorama");
  assert(find(".a-topo-inspector", topology()) && find(".a-lm-fleet-rail", globe()), "fleet globe or inspector missing");
  await waitFor(isDefaultCamera, "panorama camera did not settle");
  checkBottomVeil(false);
  checkLand(true);
  assert(globeHeight() >= (stageLayout() === "wide" ? 540 : 320), `panorama globe is compressed: ${globeHeight()}`);
  const css = (element, pseudo) => getComputedStyle(element, pseudo);
  const count = find('.a-dash-topo-filter-btn[aria-pressed="true"] .a-topo-filter-count');
  assert(css(count).backgroundColor === "rgba(0, 0, 0, 0)", "filter count has an opaque background");
  const dock = find(".a-topo-ext-dock", topology());
  const chips = all(".a-topo-ext-chip", dock);
  const dockRect = dock?.getBoundingClientRect();
  assert(chips.length === 4, "panorama did not render four public targets");
  assert(dock.scrollWidth <= dock.clientWidth && css(dock).overflowX === "visible", "public target dock scrolls or clips horizontally");
  for (const chip of chips) {
    const box = chip.getBoundingClientRect();
    assert(box.left >= dockRect.left - 0.5 && box.right <= dockRect.right + 0.5 && chip.scrollWidth <= chip.clientWidth, "public target chip extends past the dock");
    const metric = find(".a-topo-ext-metric", chip).getBoundingClientRect();
    assert(metric.right <= box.right, "public target metric is clipped");
    assert(css(chip).backgroundColor === css(find(".a-topo-globe-stage")).backgroundColor && find(".a-topo-dot", chip), "public target chip uses a colored background or lost its status dot");
  }
  const publicTargetRows = new Set(chips.map(chip => chip.offsetTop)).size;
  if (innerWidth >= 1400) assert(publicTargetRows === 1, "desktop public targets did not fit a single row");
  if (innerWidth === 990) assert(publicTargetRows > 1, "narrow public targets did not wrap");
  if (innerWidth <= 640) {
    assert(publicTargetRows === 2, "mobile public targets did not use two columns");
    const strip = find(".a-topo-strip-bar").getBoundingClientRect();
    const filterBar = find(".a-dash-topo-filter-group", find(".a-topo-strip-bar")).getBoundingClientRect();
    const direction = find(".a-dash-topo-mode-switch", find(".a-topo-strip-bar")).getBoundingClientRect();
    const selects = all(".a-topo-strip-select");
    assert(selects.length === 1 && selects[0].offsetWidth >= strip.width - 1, "domain selector must fill the first row without a sort menu");
    assert(filterBar.width >= strip.width - 1 && direction.width >= strip.width - 1 && direction.top >= filterBar.bottom, "mobile segmented controls do not fill separate rows");
    for (const track of all(".a-topo-strip-bar .a-view-control")) {
      const buttons = [...track.children];
      const widths = buttons.map(button => button.getBoundingClientRect().width);
      assert(Math.max(...widths) - Math.min(...widths) <= 1 && Math.min(...widths) >= track.clientWidth / buttons.length - 5,
        "mobile segmented buttons do not equally fill their track");
    }
  }
  assertPageWidth();
  globeControls("zoom-in").click();
  await waitFor(() => find(".a-lm-veil-floor",globe()), "zoomed panorama did not restore the bottom veil");
  checkBottomVeil(true);
  globeControls("zoom-reset").click();
  await waitFor(isDefaultCamera, "panorama did not restore its full sphere");
  checkBottomVeil(false);
  if (wideWorkspace) {
    const railShell = find(".a-topo-rail-shell", topology());
    assert(columns(".a-topo-console-grid") === 3 && railShell, "wide topology lost the monitoring group column");
    const overview = find(".a-con-link-overview", railShell);
    const railList = find(".a-con-link-list", railShell);
    assert(overview && railList && !railList.contains(overview), "fleet overview must stay pinned outside the scrollable group list");
    const ovRect = overview.getBoundingClientRect(), listRect = railList.getBoundingClientRect();
    assert(listRect.top >= ovRect.bottom - 1, `scrollable group list overlaps pinned fleet overview: ${listRect.top} < ${ovRect.bottom}`);
    const reserved = railList.offsetWidth - railList.clientWidth - railList.clientLeft;
    const edge = listRect.right - reserved;
    for (const item of all(".a-con-link-item", railList)) {
      assert(edge - item.getBoundingClientRect().right >= 8, "group rail item collides with overlay scrollbar");
    }
    const topZ = Number(getComputedStyle(document.querySelector(".a-top")).zIndex || 0);
    assert(topZ >= 10, `top bar z-index too low to stay above topology overlays: ${topZ}`);
  } else {
    assert(find('select[name="topo_group_picker"]', topology()), "compact topology lost the group picker");
  }
  const assertInspectorSubtitle = expected => {
    const subtitle = all(".a-topo-inspector-subject .a-topo-inspector-route", topology());
    if (expected != null) {
      assert(subtitle.length === 1 && subtitle[0].textContent === expected, "chain inspector did not display the custom remark");
    } else {
      assert(subtitle.length === 0 && !find(".a-topo-route-stop", topology()), "chain inspector must not show a redundant fallback route when remark is empty");
    }
  };
  const hoverTarget = find(`.a-con-link-item[data-group-name="${longGroup}"]`, topology());
  if (hoverTarget) {
    hoverTarget.dispatchEvent(new PointerEvent("pointerenter", { pointerType: "mouse" }));
    await waitFor(() => find(".a-topo-inspector-subject .a-con-link-name", topology())?.textContent === longGroup, "fleet hover did not open a chain preview");
    assertInspectorSubtitle(longGroupRemark);
    hoverTarget.dispatchEvent(new PointerEvent("pointerleave", { pointerType: "mouse" }));
  }
  find("[data-lm-group]", globe()).dispatchEvent(new MouseEvent("click", { bubbles: true }));
  await waitFor(() => globe() && !globe().classList.contains("is-fleet"), "fleet link did not open the selected group");
  chooseGroup(longGroup, "topo");
  await waitFor(() => stageTitle()?.textContent.includes(longGroup), "standalone topology did not open the six-station chain");
  const groupNames = () => wideWorkspace
    ? all('.a-con-link-list [data-group-name]', topology()).map(row => row.dataset.groupName)
    : all('select[name="topo_group_picker"] option', topology()).slice(1).map(option => option.value).filter(Boolean);
  const initialGroups = groupNames();
  const originalIndex = initialGroups.indexOf(longGroup);
  const orderControls = () => find('[data-node-drag], [data-topo-move]', topology());
  assert(originalIndex > 0 && !find('select[name="topo_sort_by"]') && !orderControls(), "manual ordering must not have a persistent sort menu or handles");
  if (wideWorkspace) {
    const frame = find(".a-topo-rail-frame", topology());
    const top = find(".a-con-link-list", frame).getBoundingClientRect().top;
    if (!frame.matches(":hover, :has(:focus-visible)")) {
      assert(!orderButton().checkVisibility({ opacityProperty: true }), "order action is permanently visible");
    }
    orderButton().focus();
    assert(orderButton().checkVisibility({ opacityProperty: true }) && find(".a-con-link-list", frame).getBoundingClientRect().top === top,
      "keyboard focus must reveal the edit action without shifting the list");
  }
  const moveGroupUp = async () => {
    if (wideWorkspace) press(find('[data-node-drag="prb_long"]', topology()), "ArrowUp");
    else find('[data-topo-move="up"]', topology()).click();
    await waitFor(() => groupNames()[originalIndex - 1] === longGroup, "group did not move up");
    const saveButton = find('[data-topo-order="save"]');
    const rect = saveButton.getBoundingClientRect();
    if (rect.top > find('.a-top').getBoundingClientRect().bottom && rect.bottom < innerHeight) {
      assert(saveButton.contains(document.elementFromPoint(rect.x + rect.width / 2, rect.y + rect.height / 2)), "draft feedback blocked completion");
    }
  };
  editGroupOrder();
  if (wideWorkspace) {
    const grip = find('[data-node-drag="prb_long"]', topology());
    assert(grip && !find('.is-overview [data-node-drag]', topology()), "only groups can be dragged");
    press(grip, "Enter");
    press(grip, "ArrowUp");
    assert(groupNames()[originalIndex - 1] === longGroup, "drag preview did not move the group");
    press(grip, "Escape");
    assert(groupNames()[originalIndex] === longGroup, "cancel did not restore original order");
  }
  await moveGroupUp();
  find('[data-topo-order="cancel"]').click();
  assert(!orderControls() && groupNames()[originalIndex] === longGroup && !fixture.uiPrefs.values.topology?.group_order, "cancel persisted a draft");
  editGroupOrder();
  await moveGroupUp();
  find('[data-topo-order="save"]').click();
  await waitFor(() => fixture.uiPrefs.values.topology?.group_order?.[originalIndex - 1] === "prb_long", "manual order not persisted");
  assert(groupNames()[originalIndex - 1] === longGroup && stageTitle()?.textContent.includes(longGroup), "moving a group lost the selection");
  assert(!orderControls() && !find('[data-topo-order="save"], select[name="topo_sort_by"]'), "saving left editing controls or a sort menu visible");
  const label = find('select[name="topo_group_picker"] selectedcontent', topology());
  if (label?.textContent) assert(label.textContent.startsWith(longGroup), "editing index leaked into the saved group picker");
  await refresh("/dashboard/probes");
  assert(!orderControls() && groupNames()[originalIndex - 1] === longGroup, "refresh lost the manual order or reopened editing");
  editGroupOrder();
  if (wideWorkspace) press(find('[data-node-drag="prb_long"]', topology()), "ArrowDown");
  else find('[data-topo-move="down"]', topology()).click();
  await waitFor(() => groupNames().join() === initialGroups.join(), "manual move back did not restore the source order");
  find('[data-topo-order="save"]').click();
  await waitFor(() => fixture.uiPrefs.values.topology?.group_order?.[originalIndex] === "prb_long", "restored order was not saved");
  checkLongStageTitle();
  assert(globeHeight() >= (stageLayout() === "wide" ? 430 : 320), `single-chain globe is compressed: ${globeHeight()}`);
  await waitFor(isDefaultCamera, "Pacific chain did not settle at its default camera");
  assert(globeControls("zoom-reset").textContent === "100%", "Pacific chain did not open at 100%");
  const pacificLimb = find(".a-lm-limb", globe());
  const cx = pacificLimb.cx.baseVal.value, cy = pacificLimb.cy.baseVal.value, r = pacificLimb.r.baseVal.value;
  for (const index of [2, 3, 4]) { // Tokyo–Sydney, Sydney–Los Angeles, Los Angeles–Vancouver
    const path = find(`[data-lm-key="hop:${index}"] .a-lm-rail`, globe());
    assert(path, `missing Pacific arc ${index}`);
    const length = path.getTotalLength();
    const from = path.getPointAtLength(0), to = path.getPointAtLength(length);
    const dx = to.x - from.x, dy = to.y - from.y, span = Math.hypot(dx, dy);
    let bow = 0;
    for (let i = 0; i <= 64; i++) {
      const pt = path.getPointAtLength(i * length / 64);
      assert(Math.hypot(pt.x - cx, pt.y - cy) <= r + .15, `Pacific arc ${index} bulges beyond the globe`);
      bow = Math.max(bow, Math.abs((pt.x - from.x) * dy - (pt.y - from.y) * dx) / span);
    }
    assert(bow >= 5, `Pacific arc ${index} has lost its visible curvature`);
  }

  const detailPane = () => find(".a-topo-hops-pane", topology());
  const samplesPane = () => find(".a-topo-samples-pane", topology());
  const assertDetailLayout = (bidirectional) => {
    const hops = detailPane(), samples = samplesPane(), lower = find(".a-topo-lower-deck", topology());
    assert(Boolean(find('th[data-column="回程"]', hops)) === bidirectional && Boolean(find('th[data-column="回程"]', samples)) === bidirectional, "return columns do not match the group directions");
    assert(!hops.textContent.includes("点击行高亮弧线") && find('th[data-column="路径与地址"]', hops), "hop table has redundant copy or separate path columns");
    const timestamps = all(".a-topo-time-cell", samples);
    assert(timestamps.length > 0, "recent samples did not render timestamps");
    for (const stamp of timestamps) {
      assert(stamp.textContent.split(" · ").length === 2 && /前$/.test(stamp.textContent), "sample timestamp must have exactly one relative time");
    }
    for (const cell of all(".a-topo-metric-cell", hops)) assert(css(cell).whiteSpace === "nowrap", "hop reading can split its unit");
    assert(Math.abs(samples.getBoundingClientRect().width - lower.getBoundingClientRect().width) <= 1 && !find(".a-table-scroll", find(".a-topo-history-pane")), "samples are not an independent full-width section");
    for (const label of all(".a-topo-inspector-reading .a-con-label", topology())) {
      assert(!/[←→]/.test(label.textContent) && !/[←→]/.test(css(label, "::before").content), "direction has decorative arrows");
    }
    for (const pane of [hops, samples]) {
      const table = find(".a-table-scroll", pane);
      if (table.clientWidth) assert(table.scrollWidth <= table.clientWidth + 1, "detail table overflows in a standard fixture");
    }
    assertPageWidth();
  };
  assertDetailLayout(true);
  assertInspectorSubtitle(longGroupRemark);
  const routePane = () => find(".a-topo-route-pane", topology());
  await waitFor(() => find(".a-topo-route-bar", routePane()) && find(".a-topo-route-scale", routePane()),
    "topology route panel did not render 8px bars and 3-point scale");
  assert(find(".a-topo-route-pane", topology()).scrollWidth <= find(".a-topo-route-pane", topology()).clientWidth + 1,
    "topology route panel overflows horizontally");
  assert(find(".a-topo-route-diff", routePane())?.textContent.includes("163 → CN2"),
    "topology route panel did not show route change diff");
  const maskBox = find('[data-refresh-key="route-mask-ip"]', routePane());
  maskBox.click();
  await waitFor(() => fixture.uiPrefs.values.topology?.route_mask_ip === true && routePane().textContent.includes("59.43.*.*"),
    "route IP masking did not mask hop IPs or persist preference");
  maskBox.click();
  await waitFor(() => fixture.uiPrefs.values.topology?.route_mask_ip === false && routePane().textContent.includes("59.43.182.9"),
    "route IP unmasking did not restore hop IPs");
  if (mode === "dashboard") {
    find('[data-refresh-key="route-start-btn"]', routePane()).click();
    await waitFor(() => find('[data-refresh-key="route-stop-btn"]', routePane()) && routePane().textContent.includes("MTR 3/30 轮"),
      "starting a live route trace did not enter streaming state");
    find('[data-refresh-key="route-stop-btn"]', routePane()).click();
    await waitFor(() => find('[data-refresh-key="route-start-btn"]', routePane()),
      "stopping a live route trace did not restore the start button");
  }
  const trace = find(".a-topo-trace", topology());
  assert(find(".a-topo-trace-return", trace) && find(".a-topo-trace-point", trace) && find(".a-con-trace-line", trace).getAttribute("d").includes("C"), "bidirectional inspector lost its smooth trace");
  find("tbody td[data-column='路径与地址']", detailPane()).click();
  await waitFor(() => find('[data-refresh-key="topo-unfocus"]', topology()), "hop row did not focus the inspector");
  find('[data-refresh-key="topo-unfocus"]', topology()).click();
  await waitFor(() => !find('[data-refresh-key="topo-unfocus"]', topology()), "hop inspector did not return to the chain");
  await waitFor(() => historyHits().length === 30, "standalone history did not load its own default");
  await waitFor(historyUsesPixelCoordinates, "standalone history SVG does not match its pixel dimensions");
  checkHistoryTabs();
  const beforeSwitch = fixture.calls.length;
  for (const range of ["7d", "6h", "7d", "24h"]) historyTab(range).click();
  await waitFor(() => historyHits().length === 48 && fixture.uiPrefs.values.topology?.history_range === "24h", "standalone range did not persist independently");
  assertLossRightAligned();
  const switchedHistoryReads = fixture.calls.slice(beforeSwitch).filter(call => call.path.endsWith("/history"));
  assert(switchedHistoryReads.length === 1 && switchedHistoryReads[0].query.includes("range=24h"), "superseded history requests reached the server");
  assert(fixture.uiPrefs.values.dashboard?.topo_history_range === "7d" && !find(".a-dash-probe-loss-dot", history()), "standalone history leaked preferences or renders red dots");
  if (workspaceWidth() < 768) {
    const tables = all(".a-topo-deck-pane .a-table-scroll", topology());
    assert(tables.length === 2, "compact topology lost a detail table");
    for (const table of tables) {
      assert(table.scrollWidth <= table.clientWidth + 1, "compact topology detail requires horizontal scrolling");
      assert(getComputedStyle(find("tbody tr", table)).display === "grid", "compact topology details are not stacked as cards");
    }
  }
  chooseGroup(otherGroup, "topo");
  await waitFor(() => stageTitle()?.textContent.includes(otherGroup), "standalone topology did not open a one-way chain");
  assertDetailLayout(false);
  assertInspectorSubtitle("Cloudflare IP");
  const customPair = fixture.probes.find(pair => pair.id === "prb_2");
  const savedSource = customPair.node1.address;
  customPair.node1.address = customPair.nodes[0].address = "10.0.0.8";
  find('[data-refresh-key="edit-prb_2"]', topology()).click();
  await waitFor(() => find('button[type="submit"]:enabled', dialog()), "custom IP edit did not load");
  const customSource = find('[name="ip_src_addr"]', dialog());
  assert(customSource.value === savedSource && ![...customSource.options].some(o => o.value === "10.0.0.8"),
    "edit offered the old fixed NIC instead of the current probe");
  fill(find('[name="name"]', dialog()), "");
  find("form", dialog()).requestSubmit();
  await waitFor(() => !dialog() && !customPair.name, "custom IP edit did not save");
  assert(customPair.node1.address === savedSource && customPair.node1.use_node_ip && !customPair.node2.use_node_ip,
    "editing a legacy group must follow the probe only on its managed source");
  await refresh("/dashboard/probes");
  await waitFor(() => !find(".a-topo-inspector-subject .a-topo-inspector-route", topology()), "inspector fallback route remained after removing the remark");
  assertInspectorSubtitle(null);
  assert(find('th[data-column="丢包率"]', samplesPane()), "one-way samples lost the loss column");
  assert(!find(".a-topo-trace-return", topology()), "one-way trace rendered a return series");
  const overviewPicker = find('select[name="topo_group_picker"]', topology());
  if (overviewPicker) change(overviewPicker, "__fleet__");
  else find('[data-refresh-key="topo-overview"]', topology()).click();
  await waitFor(() => globe()?.classList.contains("is-fleet"), "could not return to panorama");
  const group = "亚太核心组";
  assert(all('[data-refresh-key="add-probe-group"]').length === 1, "topology duplicated the create action");
  find('.a-top [data-refresh-key="add-probe-group"]').click();
  await waitFor(() => find('[name="hop_addr_1"]', dialog())?.value, "probe form did not load diagnostics options");
  const groupField = find('[name="group_name"]', dialog());
  assert(!groupField.required && groupField.value === "" && groupField.placeholder === "默认：JP-03 ⇄ HK-01",
    `new probe group should default to following node names, got required=${groupField.required} value=${groupField.value} placeholder=${groupField.placeholder}`);
  assert(!find('[aria-errormessage]', dialog()), "empty probe form showed a duplicate-name error");
  fill(groupField, currentGroup);
  assert(!groupField.checkValidity() && !find(".a-validation", groupField.parentElement).hidden, "duplicate probe group did not show an inline error");
  fill(groupField, group);
  find('[data-refresh-key="add-hop"]', dialog()).click();
  function checkProbeLayout() {
    const box = dialog();
    const regions = all('.a-dialog-body, .a-probe-form-scroll, .a-form-fields, .a-dash-probe-hop-row, .a-probe-form-custom, .a-probe-form-options, .a-probe-form-parameters', box);
    for (const region of regions.filter(element => element.checkVisibility())) {
      assert(region.scrollWidth <= region.clientWidth, `${region.className} overflows by ${region.scrollWidth - region.clientWidth}px`);
    }
    const body = find('.a-dialog-body', box).getBoundingClientRect();
    const footer = find('.a-dialog-footer', box).getBoundingClientRect();
    assert(footer.left >= body.left - 1 && footer.right <= body.right + 1, 'probe footer outside dialog body');
    const center = name => {
      const rect = find(`[name="${name}"]`, box).getBoundingClientRect();
      return rect.top + rect.height / 2;
    };
    assert(Math.abs(center('auto_enabled') - center('auto_interval_seconds')) <= 1, 'automatic probe and interval are misaligned');
    const segments = find('.a-probe-form-mode .a-field-segments', box);
    const track = segments.getBoundingClientRect();
    assert(track.right - segments.lastElementChild.getBoundingClientRect().right < 6, 'probe mode has an empty track');
    if (matchMedia('(max-width:40rem)').matches) {
      const [group, note] = all('.a-probe-form-basics input', box).map(input => input.getBoundingClientRect());
      assert(group.left === note.left && group.bottom < note.top, 'mobile probe basics must stack');
    } else {
      assert(segments.offsetWidth < segments.parentElement.clientWidth, 'desktop probe mode stretched to full width');
    }
  }
  checkProbeLayout();
  const removeHop = find('[data-hop-action="remove"]:enabled', dialog());
  assert(removeHop && css(removeHop).borderColor === 'rgb(228, 228, 231)' && css(removeHop).backgroundColor === 'rgb(255, 255, 255)',
    'remove hop needs a neutral border on white');
  const hopValues = () => all("[data-hop-index]", dialog()).map(control => control.value);
  const hops = hopValues();
  assert(hops.length === 3, "chain builder did not add a third node");
  find('[data-hop-row="2"] [data-hop-action="up"]', dialog()).click();
  assert(hopValues()[1] === hops[2], "moving a node did not update the chain order");
  find('[data-hop-row="1"] [data-hop-action="down"]', dialog()).click();
  const hopAddr = (idx, side = "addr") => find(`[name="hop_${side}_${idx}"]`, dialog());
  const relayAddresses = all('[data-hop-row="1"] .a-probe-hop-address select', dialog());
  assert(relayAddresses.length === 2 && new Set(relayAddresses.map(field => field.getAttribute("aria-label")).filter(Boolean)).size === 2,
    "relay addresses must have distinct accessible names");
  assert(all("[data-hop-row]", dialog()).every(row => !/前段|后段|起点|终点/.test(row.innerText)), "redundant address labels in probe rows");
  assert(hopAddr(1).value === "203.0.113.10" && hopAddr(0).value === "192.0.2.30", "NAT side must default to the node page IPv4");
  assert([...hopAddr(0).options].map(o => o.value).join(",") === "192.0.2.30,192.0.2.31", "incorrect verified topology candidates");
  change(hopAddr(0), "192.0.2.31");
  change(hopAddr(1, "next"), "2001:db8::10");
  assert(hopAddr(1).value === "203.0.113.10" && hopAddr(2).value === "2001:db8::20", "selecting relay IPv6 modified the IPv4-only segment");
  const modeButton = value => find(`.a-probe-form-mode [data-choice="${value}"]`, dialog());
  const protoButton = value => find(`.a-probe-form-protocol [data-choice="${value}"]`, dialog());
  assert(protoButton("icmp")?.getAttribute("aria-pressed") === "true" && find('[name="count"]', dialog()).value === "5" && find('[name="interval_ms"]', dialog()).value === "1000",
    "new monitoring group did not default to ICMP 5 x 1000ms");
  protoButton("tcp").click();
  assert(protoButton("tcp").getAttribute("aria-pressed") === "true" && find('[name="port"]', dialog()).value === "443" && find('[data-hop-port="1"]', dialog()),
    "switching to TCP did not expose default port and per-node port inputs");
  fill(find('[data-hop-port="1"]', dialog()), "8443");
  protoButton("icmp").click();
  assert(protoButton("icmp").getAttribute("aria-pressed") === "true" && !find('[data-hop-port="1"]', dialog()) && find('[name="size"]', dialog()).value === "56",
    "switching back to ICMP did not restore payload field and hide TCP ports");
  protoButton("tcp").click();
  assert(find('[data-hop-port="1"]', dialog())?.value === "8443", "protocol toggle lost drafted per-node TCP port");
  protoButton("icmp").click();
  modeButton("ip").click();
  assert(modeButton("ip").getAttribute("aria-pressed") === "true" && find('[name="node2_ip"]', dialog()).required, "segmented mode did not activate the custom IP fields");
  checkProbeLayout();
  if (mode === "dashboard-mobile") {
    assertPageWidth();
    cspClean();
    return;
  }
  change(find('[name="ip_src_key"]', dialog()), "tokyo/main");
  change(find('[name="ip_src_addr"]', dialog()), "192.0.2.31");
  fill(find('[name="node2_ip"]', dialog()), "192.0.2.99");
  assert(find('[name="ip_src_addr"]', dialog()).value === "192.0.2.31", "custom target reset the selected IPv4");
  change(find('[name="ip_src_key"]', dialog()), "singapore/main");
  assert(all('[name="ip_src_addr"] option', dialog()).some(option => option.value === "2001:db8::20"), "IP mode lost the authorized IPv6 source");
  fill(find('[name="node2_ip"]', dialog()), "2001:db8::99");
  assert(find('[name="ip_src_addr"]', dialog()).value === "2001:db8::20", "custom IPv6 target did not select a matching source");
  assert(groupField.placeholder === "默认：SG-02 → 2001:db8::99" && find(".a-dash-probe-chain-preview", dialog())?.textContent === "SG-02 → 2001:db8::99",
    `custom IP mode did not update default name preview: placeholder=${groupField.placeholder}, preview=${find(".a-dash-probe-chain-preview", dialog())?.textContent}`);
  const draft = dialog();
  groupField.focus({ preventScroll: true });
  await refresh("/dashboard/probes");
  assert(dialog() === draft && document.activeElement === groupField && groupField.value === group, "topology refresh disturbed the open form");
  modeButton("node").click();
  assert(hopValues().every((value, index) => value === hops[index]) && find('[name="bidirectional"]', dialog()).checked, "mode switch did not restore chain settings");
  find('[name="auto_enabled"]', dialog()).checked = false;
  find("form", dialog()).requestSubmit();
  await waitFor(() => !dialog() && fixture.probes.some(pair => pair.group_name === group && pair.nodes.length === 3), "creating a multi-hop group failed");
  const created = fixture.probes.find(pair => pair.group_name === group);
  assert(created.nodes[1].next_address === "2001:db8::10" && created.nodes[1].next_use_node_ip, "relay IPv6 preference missing in POST");
  const route = buildProbeGroupModels({ pairs: [created], agents })[0];
  assert(route.hops[0].to.address === "203.0.113.10" && route.hops[1].from.address === "2001:db8::10", "two relay legs share the wrong address");
  const missingV6 = structuredClone(created);
  missingV6.chain = missingV6.nodes.map(({ address }) => ({ address, online: true, granted: true, ping: true }));
  missingV6.chain[1].next_address_error = "第 2 段：节点没有 IPv6";
  missingV6.availability = { ready: false, reason: missingV6.chain[1].next_address_error };
  const missingRoute = buildProbeGroupModels({ pairs: [missingV6], agents })[0];
  assert(missingRoute.hops[0].ready && !missingRoute.hops[1].ready && !missingRoute.hops[1].from.address,
    "an unavailable IPv6 segment must not reuse the incoming IPv4 address or disable the other leg");
  const tokyo = created.nodes.find(endpoint => endpoint.agent_id === "tokyo");
  assert(tokyo?.address === "192.0.2.31" && tokyo.use_node_ip === true, "managed topology defaulted to a NAT interface instead of the node IP");
  await waitFor(() => find(`[data-refresh-key="edit-${created.id}"]`, topology()), "new group could not be edited");
  fixture.nodeGate = new Promise(resolve => { release = resolve; });
  find(`[data-refresh-key="edit-${created.id}"]`, topology()).click();
  await waitFor(() => find('button[type="submit"]', dialog()), "group edit did not open");
  assert(find('button[type="submit"]', dialog()).disabled, "edit accepted submissions before loading the authorized node list");
  fixture.nodeGate = null;
  release();
  await waitFor(() => find('[name="hop_addr_2"]', dialog())?.value && !find('button[type="submit"]', dialog()).disabled, "edit did not restore the chain");
  assert(hopAddr(0).value === "192.0.2.31", "editing reset the selected IPv4");
  assert(hopAddr(1, "next").value === "2001:db8::10" && hopAddr(1).value === "203.0.113.10", "editing collapsed the relay addresses");
  fill(find('[name="name"]', dialog()), "验收备注");
  const editForm = find("form", dialog());
  const invalidFields = all(":invalid", editForm).map(el => el.name).filter(Boolean);
  assert(editForm.checkValidity(), `restored group does not pass field validation: ${invalidFields}`);
  const editCall = fixture.calls.length;
  editForm.requestSubmit();
  await waitFor(() => !dialog() || find('[role="alert"]:not([hidden])', editForm)?.textContent, "editing the group did not close the form");
  assert(!dialog(), `edit request failed after ${fixture.calls.slice(editCall).filter(call => call.method === "PUT").length} PUTs: ${find('[role="alert"]:not([hidden])', editForm)?.textContent}`);
  assert(created.name === "验收备注" && created.revision === 2, `edit response did not update data: ${created.name}, revision ${created.revision}`);

  const operation = key => find(`[data-refresh-key="${key}-${created.id}"]`, topology());
  const previousSample = structuredClone(fixture.probes.find(pair => pair.id === "prb_long").latest);
  previousSample.hops = previousSample.hops.slice(0, 2);
  created.latest = previousSample;
  await refresh("/dashboard/probes");
  const displayedReading = () => find(".a-topo-inspector-metrics", topology())?.textContent;
  const previousLatency = previousSample.forward.avg_ms;
  await waitFor(() => displayedReading()?.includes(previousLatency.toFixed(previousLatency >= 100 ? 0 : 1)),
    "previous sample did not reach the topology inspector");
  const previousReading = displayedReading();
  fixture.probeListGate = new Promise(resolve => { release = resolve; });
  operation("run").click();
  await waitFor(() => operation("stop") && !operation("stop").disabled, "run receipt waited for probe list refresh");
  assert(find('.a-topo-inspector [data-refresh-key="status"]', topology())?.textContent === "探测中",
    "topology lost the independent running label");
  assert(displayedReading() === previousReading && !find(".is-tone-running", globe()),
    "a running probe replaced previous metrics or added blue lines");
  operation("stop").click();
  await waitFor(() => created.active_state === "stopping", "the stop control did not submit");
  await waitFor(() => operation("settling")?.textContent === "停止中" && operation("settling").disabled,
    "stop receipt did not disable the control before the list refresh");
  created.availability = { ready: true, running: false };
  created.active_state = "canceled";
  fixture.probeListGate = null;
  release();
  await refresh("/dashboard/probes");
  await waitFor(() => operation("run"), "terminal probe status did not restore the run action");
  const missed = { state: "failed", loss_percent: 100, reached: false, error: "探测超时或节点离线" };
  const lost = { state: "succeeded", outcome: "unreachable", sent: 5, loss_percent: 100, reached: false };
  created.latest = {
    ...previousSample,
    state: "failed",
    reverse: missed,
    hops: previousSample.hops.map(hop => ({ ...hop, reverse: missed })),
  };
  created.history = [created.latest];
  await refresh("/dashboard/probes");
  await waitFor(() => displayedReading()?.includes(missed.error) && samplesPane()?.textContent.includes("探测未完成"),
    "missing return callback was not shown as an incomplete measurement");
  assert(displayedReading().includes(previousLatency.toFixed(previousLatency >= 100 ? 0 : 1)) &&
    !find(".is-broken,.a-lm-wave-fault", globe()) && !samplesPane().textContent.includes("不可达"),
    "the missing return hid a valid forward reading or fabricated a network outage");
  created.latest = {
    ...previousSample,
    forward: lost,
    hops: previousSample.hops.map(hop => ({ ...hop, forward: lost })),
  };
  created.history = [created.latest];
  await refresh("/dashboard/probes");
  await waitFor(() => displayedReading()?.includes("不可达 · 100% 丢包") && samplesPane()?.textContent.includes("不可达"),
    "confirmed packet loss was not distinguishable from an incomplete measurement");
  const bothDirections = find('[data-topo-dir-btn="both"]', topology());
  if (bothDirections?.getAttribute("aria-pressed") !== "true") bothDirections?.click();
  const groupText = () => find(`.a-con-link-item[data-group-name="${group}"] .a-con-link-item-metric`, topology())?.textContent
    || all('select[name="topo_group_picker"] option', topology()).find(option => option.value === group)?.textContent;
  await waitFor(() => groupText()?.includes("不可达"),
    `a healthy return path hid confirmed forward loss from the group list: ${groupText()}`);
  operation("delete").click();
  await waitFor(() => find('button[type="submit"]', dialog()) || all("button", dialog()).some(btn => btn.textContent === "删除监测分组"), "confirmation for deleting a group missing");
  all("button", dialog()).find(btn => btn.textContent === "删除监测分组").click();
  await waitFor(() => !dialog() && !fixture.probes.includes(created), "probe group delete did not settle");

  // Verify user-customizable new-group defaults via "设为新建默认"
  find('.a-top [data-refresh-key="add-probe-group"]').click();
  await waitFor(() => find('[name="hop_addr_1"]', dialog())?.value, "defaults probe form did not load");
  fill(find('[name="group_name"]', dialog()), "TCP默认检验组");
  find('.a-probe-form-protocol [data-choice="tcp"]', dialog()).click();
  fill(find('[name="port"]', dialog()), "8443");
  fill(find('[name="count"]', dialog()), "8");
  fill(find('[name="interval_ms"]', dialog()), "500");
  find('[name="save_as_default"]', dialog()).click();
  find("form", dialog()).requestSubmit();
  await waitFor(() => !dialog() && fixture.uiPrefs.values.topology?.default_protocol === "tcp" && fixture.uiPrefs.values.topology?.default_port === 8443,
    "saving with 设为新建默认 did not persist topology defaults");
  const savedDefaultGroup = fixture.probes.find(p => p.group_name === "TCP默认检验组");
  assert(savedDefaultGroup?.parameters?.protocol === "tcp" && savedDefaultGroup?.parameters?.port === 8443,
    "TCP group payload did not persist protocol and port");
  find('.a-top [data-refresh-key="add-probe-group"]').click();
  await waitFor(() => find('[name="hop_addr_1"]', dialog())?.value, "second probe form did not load saved defaults");
  assert(find('.a-probe-form-protocol [data-choice="tcp"]', dialog()).getAttribute("aria-pressed") === "true"
    && find('[name="port"]', dialog()).value === "8443"
    && find('[name="count"]', dialog()).value === "8"
    && find('[name="interval_ms"]', dialog()).value === "500",
    "new monitoring group dialog did not pre-fill saved account defaults");
  dialog().querySelector('[aria-label="关闭"]').click();
  await waitFor(() => !dialog(), "could not close second defaults dialog");
  fixture.probes = fixture.probes.filter(p => p.id !== savedDefaultGroup.id);

  // Verify creating and editing monitoring groups with default node-following names
  find('.a-top [data-refresh-key="add-probe-group"]').click();
  await waitFor(() => find('[name="hop_addr_1"]', dialog())?.value, "auto-name probe form did not load");
  const autoNameInput = find('[name="group_name"]', dialog());
  assert(autoNameInput.value === "" && autoNameInput.placeholder === "默认：JP-03 ⇄ HK-01",
    `auto-name placeholder mismatch: ${autoNameInput.placeholder}`);
  find('[name="auto_enabled"]', dialog()).checked = false;
  find("form", dialog()).requestSubmit();
  await waitFor(() => !dialog() && fixture.probes.some(p => p.group_name === "JP-03 ⇄ HK-01" && p.group_name_auto),
    "creating a monitoring group with default node-following name failed");
  const autoGroup1 = fixture.probes.find(p => p.group_name === "JP-03 ⇄ HK-01");

  // Second auto-named group on same nodes shows deduplicated placeholder and saves cleanly
  find('.a-top [data-refresh-key="add-probe-group"]').click();
  await waitFor(() => find('[name="hop_addr_1"]', dialog())?.value, "second auto-name probe form did not load");
  assert(find('[name="group_name"]', dialog()).placeholder === "默认：JP-03 ⇄ HK-01 (2)",
    `deduplicated auto-name placeholder mismatch: ${find('[name="group_name"]', dialog()).placeholder}`);
  find('[name="auto_enabled"]', dialog()).checked = false;
  find("form", dialog()).requestSubmit();
  await waitFor(() => !dialog() && fixture.probes.some(p => p.group_name === "JP-03 ⇄ HK-01 (2)" && p.group_name_auto),
    "creating a deduplicated auto-named group failed");
  const autoGroup2 = fixture.probes.find(p => p.group_name === "JP-03 ⇄ HK-01 (2)");

  // Editing an auto-named group keeps input blank and updates name when direction changes
  await waitFor(() => find(`[data-refresh-key="edit-${autoGroup2.id}"]`, topology()), "auto-named group edit button missing");
  find(`[data-refresh-key="edit-${autoGroup2.id}"]`, topology()).click();
  await waitFor(() => find('[name="hop_addr_1"]', dialog())?.value && !find('button[type="submit"]', dialog()).disabled,
    "auto-named group edit dialog did not load");
  const editAutoInput = find('[name="group_name"]', dialog());
  assert(editAutoInput.value === "" && editAutoInput.placeholder === "默认：JP-03 ⇄ HK-01 (2)",
    `edit auto-named group unexpected state: value=${editAutoInput.value} placeholder=${editAutoInput.placeholder}`);
  const editBidir = find('[name="bidirectional"]', dialog());
  editBidir.checked = false;
  editBidir.dispatchEvent(new Event("change", { bubbles: true }));
  assert(editAutoInput.placeholder === "默认：JP-03 → HK-01",
    `unchecking bidirectional did not update auto-name placeholder: ${editAutoInput.placeholder}`);
  find("form", dialog()).requestSubmit();
  await waitFor(() => !dialog() && autoGroup2.group_name === "JP-03 → HK-01" && autoGroup2.group_name_auto,
    "updating direction on an auto-named group did not update its group name");

  // Clearing a custom name in edit mode returns the group to auto-following mode
  await waitFor(() => find(`[data-refresh-key="edit-${autoGroup2.id}"]`, topology()), "edit button missing for custom->auto check");
  find(`[data-refresh-key="edit-${autoGroup2.id}"]`, topology()).click();
  await waitFor(() => find('[name="hop_addr_1"]', dialog())?.value && !find('button[type="submit"]', dialog()).disabled,
    "edit dialog did not open for pinning custom name");
  fill(find('[name="group_name"]', dialog()), "手动固定名");
  find("form", dialog()).requestSubmit();
  await waitFor(() => !dialog() && autoGroup2.group_name === "手动固定名" && !autoGroup2.group_name_auto,
    "setting custom name did not pin group_name_auto=false");
  await waitFor(() => find(`[data-refresh-key="edit-${autoGroup2.id}"]`, topology()), "edit button missing after pinning");
  find(`[data-refresh-key="edit-${autoGroup2.id}"]`, topology()).click();
  await waitFor(() => find('[name="hop_addr_1"]', dialog())?.value && !find('button[type="submit"]', dialog()).disabled,
    "edit dialog did not open for reverting to auto");
  assert(find('[name="group_name"]', dialog()).value === "手动固定名", "pinned custom name not loaded in edit input");
  fill(find('[name="group_name"]', dialog()), "");
  find("form", dialog()).requestSubmit();
  await waitFor(() => !dialog() && autoGroup2.group_name === "JP-03 → HK-01" && autoGroup2.group_name_auto,
    "clearing custom name did not restore auto node-following name");

  fixture.probes = fixture.probes.filter(p => p.id !== autoGroup1.id && p.id !== autoGroup2.id);
  assertPageWidth();

  location.hash = "#dashboard";
  await waitFor(() => kpi("任务")?.querySelector('a[href="#tasks?status=failed"]'), "task KPI lost the failed-task link");
  const beforeHidden = reads("/panel-metrics");
  Object.defineProperty(document, "hidden", { configurable: true, value: true });
  document.dispatchEvent(new Event("visibilitychange"));
  await delay(5200);
  assert(reads("/panel-metrics") === beforeHidden, "hidden dashboard continued host polling");
  delete document.hidden;
  document.dispatchEvent(new Event("visibilitychange"));
  await waitFor(() => reads("/panel-metrics") > beforeHidden, "visible dashboard did not resume polling");

  kpi("任务").querySelector("a").click();
  await waitFor(() => document.title.startsWith("任务") && find('.a-task-filters [name="status"]')?.value === "failed" && fixture.calls.some(call => call.path === "/tasks" && call.query.includes("status=failed") && call.query.includes("exclude_topology_probes=true")), "failed-task KPI did not filter actual task reads");
  await nextFrames();
  cspClean();
}

if (typeof document === "undefined" && process.argv[1]) {
  const { pathToFileURL, fileURLToPath } = await import("node:url");
  if (pathToFileURL(process.argv[1]).href === import.meta.url) {
    const { spawnSync } = await import("node:child_process");
    const result = spawnSync(process.execPath, [fileURLToPath(new URL("./agents_browser_smoke.mjs", import.meta.url))], {
      stdio: "inherit",
      env: { ...process.env, QCH_BROWSER_SMOKE_MODES: process.env.QCH_BROWSER_SMOKE_MODES || "dashboard,dashboard-mobile,dashboard-readonly,dashboard-limited,dashboard-unavailable" },
    });
    if (result.error) throw result.error;
    process.exitCode = result.status ?? 1;
  }
}
