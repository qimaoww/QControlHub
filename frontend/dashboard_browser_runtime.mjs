import { accountStorage, setStorageAccount } from "./modules/account-storage.js";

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
    { agent_id: "tokyo", instance_id: "main", name: "东京 · JP-03", region_code: "JP", online: true, capabilities: { tools: { ping: {} }, addresses: ["192.0.2.30"] } },
    { agent_id: "hongkong", instance_id: "main", name: "香港 · HK-01", region_code: "HK", online: true, capabilities: { tools: { ping: {} }, addresses: ["203.0.113.10"] } },
    { agent_id: "singapore", instance_id: "main", name: "新加坡 · SG-02", region_code: "SG", online: true, capabilities: { tools: { ping: {} }, addresses: ["198.51.100.20", "2001:db8::20"] } },
  ];
  if (hasPanel) {
    for (const [index, name, region, address] of [
      [0, "悉尼 · AU-05", "AU", "192.0.2.50"],
      [1, "洛杉矶 · US-07", "US", "192.0.2.70"],
      [2, "温哥华 · CA-11", "CA", "192.0.2.110"],
    ]) {
      const agent = agents.find(({ id }) => id === `dense-${index}`);
      Object.assign(agent, { name, region_code: region, public_ipv4: address, metrics: { ...agent.metrics, public_ipv4: address } });
      diagNodes.push({ agent_id: agent.id, instance_id: "main", name, region_code: region, online: true, capabilities: { tools: { ping: {} }, addresses: [address] } });
    }
  }
  if (preview) diagNodes.push({
    agent_id:"frankfurt", instance_id:"main", name:"法兰克福 · DE-04 · 冗长节点名称测试", region_code:"DE",
    online:false, capabilities:{tools:{ping:{}},addresses:["192.0.2.40"]},
  });

  const fixture = {
    calls: [],
    failed: mode === "dashboard-unavailable",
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
          { agent_id: "tokyo", instance_id: "main", name: "东京 · JP-03", region: "JP", address: "192.0.2.30", online: true, granted: true, ping: true },
          { agent_id: "hongkong", instance_id: "main", name: "香港 · HK-01", region: "HK", address: "203.0.113.10", online: true, granted: true, ping: true },
        ],
        node1_name: "东京 · JP-03",
        node1_region: "JP",
        node2_name: "香港 · HK-01",
        node2_region: "HK",
        bidirectional: true,
        parameters: { tool: "ping", protocol: "icmp", count: 5, interval_ms: 200, timeout_ms: 1000, size: 56 },
        auto_enabled: true,
        auto_interval_seconds: 60,
        revision: 1,
        availability: { ready: true, running: false },
        latest: {
          sampled_at: new Date(Date.now() - 5000).toISOString(),
          forward: { state: "succeeded", sent: 5, received: 5, loss_percent: 0, min_ms: 41.2, avg_ms: 43.8, max_ms: 46.1, stdev_ms: 1.8, reached: true },
          reverse: { state: "succeeded", sent: 5, received: 4, loss_percent: 20, min_ms: 42.0, avg_ms: 45.4, max_ms: 49.0, stdev_ms: 2.6, reached: true },
          hops: [
            {
              hop_index: 0,
              from: "tokyo",
              to: "hongkong",
              forward: { state: "succeeded", sent: 5, received: 5, loss_percent: 0, min_ms: 41.2, avg_ms: 43.8, max_ms: 46.1, stdev_ms: 1.8, reached: true },
              reverse: { state: "succeeded", sent: 5, received: 4, loss_percent: 20, min_ms: 42.0, avg_ms: 45.4, max_ms: 49.0, stdev_ms: 2.6, reached: true },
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
        history: [],
      },
    ],
  };
  const longGroup = "跨洋六跳极速链";
  if (hasPanel) {
    const first = fixture.probes[0];
    const chain = [2, 1, 0, 3, 4, 5].map(index => diagNodes[index]).map(agent => ({
      agent_id: agent.agent_id, instance_id: agent.instance_id, name: agent.name, region: agent.region_code,
      address: agent.capabilities.addresses[0], online: agent.online, granted: true, ping: true,
    }));
    fixture.probes.push({
      ...first, id: "prb_long", group_name: longGroup, name: "",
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
    if (path === "/settings") return json({ panel_name: "QControlHub", ui_font_scale: 100, time_display: "relative", task_poll_interval_ms: 5000 });
    if (path === "/agents") {
      assert(canSession("agents.read"), "unauthorized /agents request");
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
      const current = new Date().toISOString().slice(0, 7);
      const dayCount = month === current ? new Date().getUTCDate() : 28;
      const multiplier = month === fixture.wideAxisMonth ? 40 : (fixture.trafficMultiplier || 1);
      if (fixture.trafficGate) await fixture.trafficGate;
      return json({
        month,
        timezone: "UTC",
        days: Array.from({ length: dayCount }, (_, index) => {
          const received = (1.2 + ((index * 7) % 11) * 0.43) * GiB * multiplier;
          const sent = (0.7 + ((index * 3) % 7) * 0.32) * GiB * multiplier;
          const agentID = agents[index % agents.length].id;
          return {
            policy_id: policyID(agentID),
            agent_id: agentID,
            day: `${month}-${String(index + 1).padStart(2, "0")}`,
            received_bytes: received,
            sent_bytes: sent,
            used_bytes: received + sent,
            peak_receive_bps: 3 * 1024 ** 2,
            peak_send_bps: 1.2 * 1024 ** 2,
          };
        }),
      });
    }
    if (path === "/traffic-policies") {
      assert(canSession("traffic.read"), "unauthorized /traffic-policies request");
      const ts = new Date().toISOString();
      return json({
        agents: agents.map((a) => ({ id: a.id, name: a.name, region_code: a.region_code, status: a.status, is_current_user: current(a.id) })),
        policies: [
          { agent_id: "tokyo", port: 443, received_bytes: 18 * GiB, sent_bytes: 9 * GiB, used_bytes: 27 * GiB, receive_bps: 650 * 1024, send_bps: 310 * 1024, limit_bytes: 40 * GiB, quota_enabled: true, auto_block: true, is_current_user: true, last_collected_at: ts },
          { agent_id: "hongkong", port: 8443, received_bytes: 12 * GiB, sent_bytes: 6 * GiB, used_bytes: 18 * GiB, receive_bps: 420 * 1024, send_bps: 180 * 1024, limit_bytes: 20 * GiB, quota_enabled: true, auto_block: true, is_current_user: true, last_collected_at: ts },
          { agent_id: "singapore", port: 443, received_bytes: 25 * GiB, sent_bytes: 10 * GiB, used_bytes: 35 * GiB, receive_bps: 0, send_bps: 0, limit_bytes: 30 * GiB, quota_enabled: true, auto_block: true, blocked: true, is_current_user: false, owner_name: "partner", last_collected_at: ts },
          ...agents.slice(3).map(agent => ({ agent_id: agent.id, port: 443, is_current_user: current(agent.id) })),
        ].map(policy => ({ id: policyID(policy.agent_id), ...policy })),
      });
    }
    if (path === "/dashboard/probes") {
      assert(canSession("agents.read") && canSession("tasks.read"), "unauthorized /dashboard/probes read");
      if (method === "GET") return json({ pairs: fixture.probes });
      if (method === "POST") {
        assert(canSession("tasks.execute"), "unauthorized probe create");
        const body = JSON.parse(options.body || "{}");
        const groupName = String(body.group_name || "").trim();
        if (fixture.probes.some((p) => p.group_name === groupName)) {
          return json({ error: `监测分组“${groupName}”已存在链路，每个分组仅允许配置一条链路` }, 409);
        }
        const rawNodes = Array.isArray(body.nodes) && body.nodes.length >= 2 ? body.nodes : [body.node1, body.node2].filter(Boolean);
        const created = {
          id: `prb_${fixture.probes.length + 1}`,
          name: body.name || "",
          group_name: groupName,
          target_mode: body.target_mode || "",
          node1: body.node1,
          node2: body.node2,
          nodes: rawNodes,
          chain: rawNodes.filter((ep) => ep?.agent_id).map((ep) => ({
            agent_id: ep.agent_id,
            instance_id: ep.instance_id || "main",
            name: ep.name,
            address: ep.address,
            online: true,
            granted: true,
            ping: true,
          })),
          bidirectional: Boolean(body.bidirectional),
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
      const now = Date.now(), start = now - size * count * 1000;
      const stats = (ms, loss) => ({ avg_ms: ms, min_ms: ms - 2, max_ms: ms + 4, sample_count: 1, reached_count: 1, loss_percent: loss });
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
    if (path.startsWith("/dashboard/probes/")) {
      assert(canSession("tasks.execute"), "unauthorized probe mutation");
      const segments = path.slice("/dashboard/probes/".length).split("/");
      const id = segments[0];
      const action = segments[1] || "";
      const target = fixture.probes.find((p) => p.id === id);
      if (!target) return json({ error: "not found" }, 404);
      if (action === "run" && method === "POST") {
        target.availability = { ready: true, running: true };
        target.active_state = "running";
        return json(target, 201);
      }
      if (action === "stop" && method === "POST") {
        target.availability = { ready: true, running: false };
        target.active_state = "";
        return json(target);
      }
      if (!action && method === "PUT") {
        const body = JSON.parse(options.body || "{}");
        const groupName = String(body.group_name || "").trim();
        if (fixture.probes.some((p) => p.id !== id && p.group_name === groupName)) {
          return json({ error: `监测分组“${groupName}”已存在链路，每个分组仅允许配置一条链路` }, 409);
        }
        Object.assign(target, body, { revision: target.revision + 1 });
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
    if (path === "/client-connections") {
      assert(canSession("core-logs.read"), "unauthorized /client-connections request");
      return json({
        ips: 18,
        flows: 142,
        sources: [{ agent_id: "tokyo", status: "ok" }, { agent_id: "hongkong", status: "ok" }],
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
  const topology = () => card(".a-dash-topo-card");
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
      await waitFor(() => globe() && find(".a-flux-line-rx", traffic()), "readonly user could not read traffic and topology");
      assert(!find('[data-refresh-key^="edit-"]', topology()) && !find('[data-refresh-key^="run-"]', topology()), "readonly user exposed probe write controls");
      chooseGroup("新加坡外部测速");
      await waitFor(() => groupKey() === "新加坡外部测速", "readonly user could not switch group");
    }
    cspClean();
    return;
  }

  await waitFor(() => globe() && find(".a-flux-line-rx", traffic()) && find(".a-host-status")?.textContent !== "无有效采样", "independent dashboard reads did not finish");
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
  const rank = () => all(".a-flux-side [data-lane]");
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

  const baselineMonth = month().value;
  const readsBeforeInvalidMonth = reads("/traffic-usage");
  change(month(), "2026-13");
  assert(month().value === baselineMonth && reads("/traffic-usage") === readsBeforeInvalidMonth, "invalid month changed the active range or requested usage");
  const historicMonth = new Date(Date.UTC(new Date().getUTCFullYear(), new Date().getUTCMonth() - 1, 1)).toISOString().slice(0, 7);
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
  period("month").click();
  await waitFor(() => month().value === baselineMonth && period("month").checked, "period did not return to the live month");

  change(scope(), "current");
  await waitFor(() => fixture.uiPrefs.values.dashboard?.traffic_rank_scope === "current", "rank scope not saved");
  assert(rank().every(entry => current(entry.dataset.lane)), "current-user ranking includes another account's traffic");
  change(scope(), "all");
  find(".a-flux-head .a-con-tools > button", traffic()).click();
  await waitFor(() => find('[aria-label="每日流量明细"] table', dialog()), "daily detail did not open");
  assert(all("thead th", dialog()).length === 6 && find('a[href="#traffic"]', dialog()), "daily detail must have six columns and a path to Traffic");
  const detailTable = find("table", dialog());
  await refresh();
  assert(find("table", dialog()) === detailTable, "background read replaced the open detail table");
  closeDialog();
  find(".a-flux-lanes-head button", traffic()).click();
  await waitFor(() => all(".a-flux-rank-modal-list [data-lane]", dialog()).length === 24, "full ranking is truncated");
  const rankDialog = dialog();
  const rankedNode = all(".a-flux-rank-modal-list [data-lane]", rankDialog).at(-1);
  rankedNode.focus();
  rankedNode.click();
  await waitFor(() => find(".a-flux-node-modal-body", dialog()), "full ranking entry did not open the node detail dialog");
  closeDialog();
  await waitFor(() => dialog() === rankDialog && document.activeElement === rankedNode, "closing node details did not return to the ranked node");
  closeDialog();
  rank()[0].click();
  await waitFor(() => find(".a-flux-node-modal-body", dialog()), "node-specific traffic detail did not open");
  assert(find('a[href^="#traffic"]', dialog()) && find('a[href^="#node-settings"]', dialog()), "node traffic details lost navigation links");
  closeDialog();

  fixture.failed = true;
  fixture.trafficFailed = true;
  await refresh();
  assert(cpu().textContent === "9.4%" && panel().textContent.includes("刷新失败"), "host failure discarded the last sample");
  assert(find(".a-flux-line-rx", traffic()) && find(".a-flux-summary", traffic()).textContent.includes("刷新失败"), "traffic failure removed history or omitted feedback");
  fixture.failed = fixture.trafficFailed = false;
  await refresh();
  assert(find(".a-host-status").textContent === "实时", "host did not recover");
  if (mode === "dashboard-unavailable") { cspClean(); return; }

  const currentGroup = "东京香港专线";
  const otherGroup = "新加坡外部测速";
  const stageTitle = () => find(".a-lm-stage-title", topology());
  const checkLongStageTitle = () => {
    assert(stageTitle()?.textContent.includes("6 站 · 5 跳") && stageTitle().textContent.includes("SG-02 ⇄ CA-11"), "stage did not abbreviate the six-station chain");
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
  assert(find(".a-lm-land", globe()) && find(".a-lm-rail", globe()), "dashboard does not render the 3D land and route layers");
  const inspector = find(".a-dash-inspector", topology());
  assert(inspector.textContent.includes("43.8") && inspector.textContent.includes("45.4"), "inspector did not display both directions");
  const { linkMapCamera, renderLinkMap, renderFleetLinkMap } = await import("./analytics/dashboard-linkmap.js");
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
    assert(distance(path.getPointAtLength(0), from) <= .5 && distance(path.getPointAtLength(len), to) <= .5, "close hop missed the displaced node center");
    let previous = -0.5;
    for (let i = 0; i <= 40; i++) {
      const p = path.getPointAtLength(len * i / 40);
      const projection = ((p.x - from.x) * dx + (p.y - from.y) * dy) / chord;
      const perpendicular = Math.abs((p.x - from.x) * dy - (p.y - from.y) * dx) / chord;
      assert(projection >= previous - .04 && projection <= chord + .5 && perpendicular <= Math.min(4.7, chord * .35), `close hop folds back or balloons outside its chord: ${chord}, ${perpendicular}, ${projection}, ${previous}`);
      previous = projection;
    }
  }
  const history = () => find(".a-probe-history", topology());
  const historyTab = range => find(`[data-refresh-key="${range}"]`, history());
  const historyHits = () => all(".a-probe-history-hit", history());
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
  await waitFor(historyUsesPixelCoordinates, "dashboard history SVG does not match its pixel dimensions");
  assertLossRightAligned();
  assert(inspector.textContent.includes("丢包率") && find(".a-probe-history-loss", inspector) && !find(".a-dash-probe-loss-dot", inspector), "loss was not moved to its own track");
  for (const [range, count] of [["6h", 36], ["24h", 48], ["7d", 56]]) {
    historyTab(range).click();
    await waitFor(() => historyHits().length === count && fixture.uiPrefs.values.dashboard?.topo_history_range === range, `dashboard did not load or persist ${range}`);
  }
  const hit = historyHits()[4];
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
  find('.a-rail a[href="#topology"]').click();
  await waitFor(() => document.title.startsWith("网络拓扑") && globe()?.classList.contains("is-fleet"), "side navigation did not open the panorama");
  assert(find(".a-topo-inspector", topology()) && find(".a-lm-fleet-rail", globe()), "fleet globe or inspector missing");
  await waitFor(isDefaultCamera, "panorama camera did not settle");
  checkBottomVeil(false);
  checkLand(true);
  globeControls("zoom-in").click();
  await waitFor(() => find(".a-lm-veil-floor",globe()), "zoomed panorama did not restore the bottom veil");
  checkBottomVeil(true);
  globeControls("zoom-reset").click();
  await waitFor(isDefaultCamera, "panorama did not restore its full sphere");
  checkBottomVeil(false);
  if (wideWorkspace) {
    assert(columns(".a-topo-console-grid") === 3 && find(".a-topo-rail-shell", topology()), "wide topology lost the monitoring group column");
    assert(globe().getBoundingClientRect().height >= 470, "wide topology globe is compressed");
  } else {
    assert(find('select[name="topo_group_picker"]', topology()), "compact topology lost the group picker");
  }
  find("[data-lm-group]", globe()).dispatchEvent(new MouseEvent("click", { bubbles: true }));
  await waitFor(() => globe() && !globe().classList.contains("is-fleet"), "fleet link did not open the selected group");
  chooseGroup(longGroup, "topo");
  await waitFor(() => stageTitle()?.textContent.includes(longGroup), "standalone topology did not open the six-station chain");
  checkLongStageTitle();
  await waitFor(() => historyHits().length === 30, "standalone history did not load its own default");
  await waitFor(historyUsesPixelCoordinates, "standalone history SVG does not match its pixel dimensions");
  historyTab("24h").click();
  await waitFor(() => historyHits().length === 48 && fixture.uiPrefs.values.topology?.history_range === "24h", "standalone range did not persist independently");
  assertLossRightAligned();
  assert(fixture.uiPrefs.values.dashboard?.topo_history_range === "7d" && !find(".a-dash-probe-loss-dot", history()), "standalone history leaked preferences or renders red dots");
  if (workspaceWidth() < 768) {
    const tables = all(".a-topo-deck-pane .a-table-scroll", topology());
    assert(tables.length === 2, "compact topology lost a detail table");
    for (const table of tables) {
      assert(table.scrollWidth <= table.clientWidth + 1, "compact topology detail requires horizontal scrolling");
      assert(getComputedStyle(find("tbody tr", table)).display === "grid", "compact topology details are not stacked as cards");
    }
  }
  if (mode === "dashboard-mobile") {
    assertPageWidth();
    cspClean();
    return;
  }
  const overviewPicker = find('select[name="topo_group_picker"]', topology());
  if (overviewPicker) change(overviewPicker, "__fleet__");
  else find('[data-refresh-key="topo-overview"]', topology()).click();
  await waitFor(() => globe()?.classList.contains("is-fleet"), "could not return to panorama");
  const group = "亚太核心组";
  assert(all('[data-refresh-key="add-probe-group"]').length === 1, "topology duplicated the create action");
  find('.a-top [data-refresh-key="add-probe-group"]').click();
  await waitFor(() => find('[name="hop_addr_1"]', dialog())?.value, "probe form did not load diagnostics options");
  const groupField = find('[name="group_name"]', dialog());
  assert(!find('[aria-errormessage]', dialog()), "empty probe form showed a duplicate-name error");
  fill(groupField, currentGroup);
  assert(!groupField.checkValidity() && !find(".a-validation", groupField.parentElement).hidden, "duplicate probe group did not show an inline error");
  fill(groupField, group);
  find('[data-refresh-key="add-hop"]', dialog()).click();
  const hopValues = () => all("[data-hop-index]", dialog()).map(control => control.value);
  const hops = hopValues();
  assert(hops.length === 3, "chain builder did not add a third node");
  find('[data-hop-row="2"] [data-hop-action="up"]', dialog()).click();
  assert(hopValues()[1] === hops[2], "moving a node did not update the chain order");
  find('[data-hop-row="1"] [data-hop-action="down"]', dialog()).click();
  const modeButton = value => find(`.a-probe-form-mode [data-choice="${value}"]`, dialog());
  modeButton("ip").click();
  assert(modeButton("ip").getAttribute("aria-pressed") === "true" && find('[name="node2_ip"]', dialog()).required, "segmented mode did not activate the custom IP fields");
  change(find('[name="ip_src_key"]', dialog()), "singapore/main");
  assert(all('[name="ip_src_addr"] option', dialog()).some(option => option.value === "2001:db8::20"), "IP mode lost the authorized IPv6 source");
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
  await waitFor(() => find(`[data-refresh-key="edit-${created.id}"]`, topology()), "new group could not be edited");
  fixture.nodeGate = new Promise(resolve => { release = resolve; });
  find(`[data-refresh-key="edit-${created.id}"]`, topology()).click();
  await waitFor(() => find('button[type="submit"]', dialog()), "group edit did not open");
  assert(find('button[type="submit"]', dialog()).disabled, "edit accepted submissions before loading the authorized node list");
  fixture.nodeGate = null;
  release();
  await waitFor(() => find('[name="hop_addr_2"]', dialog())?.value && !find('button[type="submit"]', dialog()).disabled, "edit did not restore the chain");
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
  operation("run").click();
  await waitFor(() => operation("stop"), "group run action did not reach running state");
  operation("stop").click();
  await waitFor(() => operation("run"), "group stop action did not clear running state");
  operation("delete").click();
  await waitFor(() => find('button[type="submit"]', dialog()) || all("button", dialog()).some(btn => btn.textContent === "删除监测分组"), "confirmation for deleting a group missing");
  all("button", dialog()).find(btn => btn.textContent === "删除监测分组").click();
  await waitFor(() => !dialog() && !fixture.probes.includes(created), "probe group delete did not settle");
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
  await waitFor(() => document.title.startsWith("任务") && find('.a-task-filters [name="status"]')?.value === "failed" && fixture.calls.some(call => call.path === "/tasks" && call.query.includes("status=failed")), "failed-task KPI did not filter actual task reads");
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
