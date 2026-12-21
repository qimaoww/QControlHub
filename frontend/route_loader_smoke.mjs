import assert from "node:assert/strict";

import { createRouteModuleLoader } from "./modules/route-loader.js";

const deferred = () => {
  let resolve;
  const promise = new Promise((accept) => {
    resolve = accept;
  });
  return { promise, resolve };
};

const dashboardGate = deferred();
let dashboardLoads = 0;
let retryLoads = 0;
const loader = createRouteModuleLoader({
  dashboard: async () => {
    dashboardLoads += 1;
    return dashboardGate.promise;
  },
  retry: async () => {
    retryLoads += 1;
    if (retryLoads === 1) throw new Error("temporary module failure");
    return { page: "recovered" };
  },
});

const firstDashboard = loader.load("dashboard");
const secondDashboard = loader.load("dashboard");
assert.equal(firstDashboard, secondDashboard, "concurrent route loads share one request");
assert.equal(loader.peek("dashboard"), undefined, "pending modules are not exposed as loaded");
await Promise.resolve();
assert.equal(dashboardLoads, 1, "one factory starts for concurrent navigation intent");

const dashboard = { page: "dashboard" };
dashboardGate.resolve(dashboard);
assert.equal(await firstDashboard, dashboard);
assert.equal(loader.peek("dashboard"), dashboard, "resolved modules are synchronously available");
assert.equal(await loader.load("dashboard"), dashboard, "resolved modules stay cached");
assert.equal(dashboardLoads, 1, "cached navigation does not reload its module");

assert.equal(await loader.preload("retry"), undefined, "intent preload absorbs transient failures");
assert.deepEqual(await loader.load("retry"), { page: "recovered" });
assert.equal(retryLoads, 2, "a failed preload does not poison later navigation");
await assert.rejects(loader.load("missing"), /unknown route module/);

// Different keys can share an entry without sharing dependency readiness.
const started = deferred();
const components = deferred();
let attempts = 0;
const shared = {
  async prepareRoute(name) {
    if (name !== "dashboard") return;
    attempts++;
    if (attempts === 1) throw new Error("component unavailable");
    started.resolve();
    await components.promise;
  },
};
const routes = createRouteModuleLoader({ tasks: () => shared, dashboard: () => shared });
assert.equal(await routes.load("tasks"), shared);
assert.equal(attempts, 0);
await assert.rejects(routes.load("dashboard"), /component unavailable/);
assert.equal(routes.peek("dashboard"), undefined, "a failed dependency must not mark the page as loaded");
const intent = routes.preload("dashboard");
await started.promise;
const visit = routes.load("dashboard");
assert.equal(routes.peek("dashboard"), undefined, "navigation waits for the preload's dependencies");
assert.equal(routes.peek("tasks"), shared, "an unrelated page stays ready");
components.resolve();
assert.equal(await intent, shared);
assert.equal(await visit, shared);
assert.equal(routes.peek("dashboard"), shared);
assert.equal(await routes.load("dashboard"), shared);
assert.equal(attempts, 2, "intent and navigation share one retry, warm navigation does not prepare again");
