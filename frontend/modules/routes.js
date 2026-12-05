export const routeModuleNames = Object.freeze({
  themes: "themes",
  dashboard: "dashboard",
  topology: "dashboard",
  "network-tools": "network-tools",
  certificates: "certificates",
  "ip-quality": "ip-quality",
  agents: "agents",
  "node-settings": "agents",
  "client-access": "client-access",
  "substore-sync": "substore-sync",
  "agent-config": "configs",
  "live-config": "configs",
  "archive-config": "configs",
  tasks: "tasks",
  "core-logs": "core-logs",
  "client-connections": "client-connections",
  traffic: "traffic",
  "system-bbr": "system-bbr",
  notifications: "notifications",
  settings: "settings",
  api: "api-management",
  users: "users",
  "my-quota": "users",
});

const supportedRoutes = new Set(Object.keys(routeModuleNames));
const routeAliases = Object.freeze({
  summary: "dashboard",
  "panel-host": "dashboard",
  "traffic-usage": "dashboard",
  fleet: "dashboard",
  activity: "dashboard",
  enrollment: "node-settings",
  "settings-engines": "settings",
  "settings-basic": "settings",
  "settings-runtime": "settings",
  "settings-data": "settings",
  "settings-notify": "notifications",
  "settings-cnip": "settings",
  "settings-certificates": "settings",
  "settings-deployment": "settings",
  "settings-api-keys": "api",
  "api-docs": "api",
  "preset-node": "live-config",
  "settings-node": "node-settings",
  "new-config": "archive-config",
  templates: "archive-config",
  archive: "archive-config",
  "traffic-new": "traffic",
  "traffic-all": "traffic",
});

// Old policy bookmarks now open the configuration objects for the same node.
export function canonicalRouteHash(value) {
  const hash = String(value || "");
  const old = /^#?access-control(?:-all|-agent-([^?]+))?(?:\?(.*))?$/.exec(hash);
  if (!old) return hash;
  const query = new URLSearchParams(old[2]);
  const target = new URLSearchParams({view:"objects"});
  const agent = query.get("agent") || old[1];
  if (agent) target.set("agent", agent);
  if (query.get("engine")) target.set("engine", query.get("engine"));
  return "#live-config?" + target;
}

export function routeForHash(value) {
  const hash = canonicalRouteHash(value)
    .replace(/^#/, "")
    .split("?", 1)[0];
  if (supportedRoutes.has(hash)) return hash;
  if (hash.startsWith("system-bbr-agent-")) return "system-bbr";
  if (routeAliases[hash]) return routeAliases[hash];
  if (hash.startsWith("preset-node-")) return "live-config";
  if (hash.startsWith("settings-node-") || hash.startsWith("node-"))
    return "node-settings";
  // Every settings section keeps its own hash; an unknown suffix still belongs
  // to the settings page instead of falling through to the dashboard.
  if (hash.startsWith("settings-")) return "settings";
  if (hash.startsWith("traffic-agent-")) return "traffic";
  if (hash.startsWith("config-")) return "archive-config";
  return "dashboard";
}
