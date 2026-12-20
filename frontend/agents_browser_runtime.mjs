import { installAgentFixture } from "./browser/agent-fixture.mjs";
import { testCapabilitySettingsRuntime } from "./browser/capability-settings.mjs";
import { testAgentBatchLayout } from "./browser/agent-batch-layout.mjs";
import { testAdminRuntime } from "./browser/agent-actions.mjs";
import { testWriteOnlyCoreUninstall, testNativeNodeTaskLifecycle } from "./browser/agent-detail-actions.mjs";
import { testEmptyRuntime, testSharedNodeRuntime, testReadonlyRuntime } from "./browser/agent-access.mjs";
import { testEnrollmentLayoutRuntime } from "./browser/enrollment.mjs";
import { testUsersLayoutRuntime } from "./browser/users-layout.mjs";
import { testRegionRuntime } from "./browser/regions.mjs";
import { testPortNamesAndRuntimeRefresh, testClientNodeOrderRuntime } from "./browser/node-runtime.mjs";
import { testClientLayoutRuntime } from "./browser/client-layout.mjs";
import { testSystemTCPRuntime } from "./browser/system-tcp.mjs";
import { testLargeLogRuntime, testLogPreferenceRestoreRuntime } from "./browser/core-logs.mjs";
import { testTrafficLayoutRuntime, testDenseTrafficLayoutRuntime } from "./browser/traffic-layout.mjs";
import { testConfigLayoutRuntime } from "./browser/config-layout.mjs";
import { testShellLayoutRuntime } from "./browser/shell-layout.mjs";
import { testSelectionRuntime } from "./browser/selections.mjs";
import { testCardCoordinateRuntime } from "./browser/card-coordinates.mjs";
import { testCardMoveRuntime } from "./browser/card-movement.mjs";
import { testMotionRuntime } from "./browser/motion.mjs";
import { testPopupRuntime } from "./browser/popups.mjs";
import { assert, waitFor } from "./browser/assertions.mjs";
import { testAgentTimeZoneLayout } from "./browser/agent-time-zone-layout.mjs";

const mode = new URLSearchParams(location.search).get("mode") || "admin";
const scenario = installAgentFixture(mode);

try {
  if (mode.startsWith('session-errors')) {
    const { testSessionErrors } = await import('./browser/session-errors.mjs');
    await testSessionErrors(new URLSearchParams(location.search).get('preview') || '');
  } else if (mode.startsWith('node-list-layout')) {
    const { testNodeListLayout } = await import('./browser/node-list-layout.mjs');
    await testNodeListLayout(scenario);
  } else if (mode.startsWith('node-address')) {
    const { testNodeAddressRuntime } = await import('./browser/node-address.mjs');
    await testNodeAddressRuntime(scenario);
  } else if (mode.startsWith("task-retry")) {
    if (new URLSearchParams(scenario.initialAnchor.split('?')[1]).get('first-read') === 'timeout') {
      const { testTaskFirstRead } = await import('./browser/task-live.mjs');
      await testTaskFirstRead(true);
    }
    if (new URLSearchParams(location.search).get('preview') === 'tasks-live') {
      const { testLiveTaskRuntime } = await import('./browser/task-live.mjs');
      await testLiveTaskRuntime(true);
    }
    const { testEditedRetryDialog } = await import("./browser/task-retry.mjs");
    await testEditedRetryDialog(new URLSearchParams(location.search).has("preview"), scenario.initialAnchor);
    if (!new URLSearchParams(location.search).has('preview')) {
      const { testLiveTaskRuntime } = await import('./browser/task-live.mjs');
      await testLiveTaskRuntime();
    }
  } else if (mode.startsWith("select-menus")) {
    const {testSelectMenusRuntime} = await import("./browser/select-menus.mjs");
    await testSelectMenusRuntime();
  } else if (mode === "archive-engines") {
    const { testArchiveEnginesRuntime } = await import("./browser/archive-engines.mjs");
    await testArchiveEnginesRuntime(new URLSearchParams(location.search).has("preview"));
  } else if (mode.startsWith("agent-time-zone-layout")) {
    await testAgentTimeZoneLayout(scenario);
  } else if (mode.startsWith("capabilities-settings")) {
    await testCapabilitySettingsRuntime(scenario);
  } else if (mode.startsWith("config-layout")) {
    await testConfigLayoutRuntime(scenario);
  } else if (mode.startsWith("bbr")) {
    await testSystemTCPRuntime(scenario, new URLSearchParams(location.search).has("preview"));
  } else if (mode === "connections-reload") {
    const { bootConnectionReloadFixture } = await import("./browser/connection-reload.mjs");
    await bootConnectionReloadFixture();
  } else if (mode.startsWith("connections")) {
    const { testClientConnectionsRuntime } = await import("./browser/client-connections.mjs");
    await testClientConnectionsRuntime(new URLSearchParams(location.search).has("preview"));
  } else if (mode.startsWith("ip-quality")) {
    const { testIPQualityRuntime } = await import("./browser/ip-quality.mjs");
    await testIPQualityRuntime(mode, new URLSearchParams(location.search).has("preview"));
  } else if (mode.startsWith("dashboard")) {
    const { testDashboardRuntime } = await import("./dashboard_browser_runtime.mjs");
    await testDashboardRuntime(mode, new URLSearchParams(location.search).has("preview"));
  } else if (mode.startsWith("api-layout")) {
    const { testSettingsAPIKeysRuntime } = await import("./browser/settings-api-keys.mjs");
    await testSettingsAPIKeysRuntime({ preview:new URLSearchParams(location.search).has("preview"), dense:true });
  } else if (mode === "sharing" || mode === "sharing-mobile") {
    const { testAgentSharingRuntime } = await import("./sharing_browser_runtime.mjs");
    await testAgentSharingRuntime();
  } else if (mode === "users" || mode === "users-mobile") {
    const { testUsersRuntime } = await import("./users_browser_runtime.mjs");
    await testUsersRuntime(new URLSearchParams(location.search).has("preview"));
  } else if (mode === "config-scope" || mode === "substore-scope" || mode === "substore-layout") {
    const { testConfigScopeRuntime, testSubStoreScopeRuntime } = await import("./config_scope_browser_runtime.mjs");
    const test = mode === "config-scope" ? testConfigScopeRuntime : testSubStoreScopeRuntime;
    await test(new URLSearchParams(location.search).has("preview"));
  } else if (mode === "presets" || mode === "presets-mobile") {
    const { testPresetsRuntime } = await import("./presets_browser_runtime.mjs");
    await testPresetsRuntime(new URLSearchParams(location.search).has("preview"));
  } else if (mode === "config-deployment" || mode === "config-deployment-mobile") {
    const { testInboundDeploymentRuntime } = await import("./browser/config-deployment.mjs");
    await testInboundDeploymentRuntime();
  } else if (mode === "config-inbounds" || mode === "config-inbounds-mobile") {
    const { testConfigInboundsRuntime } = await import("./config_inbounds_browser_runtime.mjs");
    await testConfigInboundsRuntime(new URLSearchParams(location.search).has("preview"));
  } else if (mode === "config-inbounds-recovery" || mode === "config-inbounds-recovery-mobile") {
    const { testInboundRecoveryRuntime } = await import("./browser/config-inbounds.mjs");
    await testInboundRecoveryRuntime();
  } else if (mode.startsWith("core-version-inbounds")) {
    const { testConfigInboundVersions } = await import("./browser/config-inbounds.mjs");
    await testConfigInboundVersions(new URLSearchParams(location.hash.split("?")[1]).get("version-preview"));
  } else if (mode === "config-restrictions") {
    const { testConfigRestrictionsRuntime } = await import("./config_restrictions_browser_runtime.mjs");
    await testConfigRestrictionsRuntime();
  } else if (mode === "config-migration") {
    const {testConfigMigrationRuntime} = await import("./config_migration_browser_runtime.mjs");
    await testConfigMigrationRuntime(new URLSearchParams(location.search).has("preview"));
  } else if (mode.startsWith("node-task-lifecycle")) {
    await testNativeNodeTaskLifecycle(scenario);
  } else if (mode === 'admin') {
    await testAdminRuntime(scenario);
  } else if (mode.startsWith("batch-layout")) {
    const { testAgentBatchActions, testStopBatch } = await import('./browser/agent-batch-actions.mjs');
    const batch = new URLSearchParams(scenario.initialAnchor.split('?')[1]).get('batch');
    if (batch && new URLSearchParams(location.search).has('preview')) {
      await testStopBatch(scenario,batch);
    } else {
      await testAgentBatchActions(scenario);
      await testAgentBatchLayout(scenario);
    }
  } else if (mode === "empty") {
    await testEmptyRuntime(scenario);
  } else if (mode.startsWith("shared-node")) {
    await testSharedNodeRuntime(scenario);
  } else if (mode === "readonly") {
    await testReadonlyRuntime(scenario);
  } else if (mode === "network-tools" || mode.startsWith("diagnostic-regions")) {
    await (await import('./browser/network-tools.mjs')).testDiagnosticNodeFlags(new URLSearchParams(location.search).has('preview'));
  } else if (mode.startsWith("regions")) {
    await testRegionRuntime(scenario);
  } else if (mode.startsWith("enrollment")) {
    await testEnrollmentLayoutRuntime(scenario);
  } else if (mode.startsWith("shell-layout")) {
    await testShellLayoutRuntime(scenario);
  } else if (mode === "uninstall-writeonly") {
    await testWriteOnlyCoreUninstall(scenario);
  } else if (mode === "ports" || mode === "ports-mobile") {
    await testPortNamesAndRuntimeRefresh(scenario);
  } else if (mode.startsWith("client-layout")) {
    await testClientLayoutRuntime(scenario);
  } else if (mode.startsWith("client-order")) {
    await testClientNodeOrderRuntime(scenario);
  } else if (mode.startsWith("traffic-layout")) {
    await (mode.includes("dense") ? testDenseTrafficLayoutRuntime : testTrafficLayoutRuntime)(scenario);
  } else if (mode.startsWith("users-layout")) {
    await testUsersLayoutRuntime(scenario);
  } else if (mode === "logs" || mode === "logs-mobile") {
    await testLargeLogRuntime(scenario);
  } else if (mode === "logs-restore") {
    await testLogPreferenceRestoreRuntime(scenario);
  } else if (mode.startsWith('motion-cards-coordinates')) {
    await testCardCoordinateRuntime(scenario, new URLSearchParams(location.search).has('preview'));
  } else if (mode.startsWith('motion-cards')) {
    await testCardMoveRuntime(scenario, new URLSearchParams(location.search).has('preview'));
  } else if (mode.startsWith('motion-selection')) {
    await testSelectionRuntime(scenario, new URLSearchParams(location.search).has('preview'));
  } else if (mode.startsWith('motion-popup')) {
    await testPopupRuntime(scenario, new URLSearchParams(location.search).has('preview'));
  } else if (mode.startsWith('motion')) {
    await testMotionRuntime(scenario, new URLSearchParams(location.search).has('preview'));
  } else if (mode === 'navigation-preview' || mode === 'navigation-preview-user') {
    const session = await (await fetch('/api/v1/auth/session')).json();
    const { startAnalytics } = await import('./analytics/app.js');
    startAnalytics({ app: document.querySelector('#app'), session });
    if (!new URLSearchParams(location.search).has("preview")) {
      const routes = [...document.querySelectorAll('.a-layout > .a-rail a.a-nav-link[href^="#"]')].map(link => link.hash);
      assert.equal(routes.length, 21, "admin navigation must cover all console pages");
      const header = document.querySelector(".a-top");
      for (const route of routes) {
        location.hash = route;
        await waitFor(() => document.body.dataset.page === route.slice(1) &&
          document.querySelector(".a-main > .a-stack:not([aria-busy=true]) > *"), `workspace did not mount for ${route}`);
        assert.equal(document.querySelector(".a-top"), header, "route replaced the shared header");
        assert.ok(header.querySelector("h1").textContent.trim(), `missing page title for ${route}`);
        assert.equal(header.querySelectorAll(".a-page-refresh").length, 1, `missing shared refresh for ${route}`);
      }
    }
  } else if (mode === 'tasks-preview') {
    const { testEditedRetryDialog } = await import('./browser/task-retry.mjs');
    await testEditedRetryDialog(true);
  } else {
    throw new Error(`Unknown browser smoke mode: ${mode}`);
  }
  if (new URLSearchParams(location.search).has('preview')) {
    // Geometry checks must run after the sheet's actual entrance animation,
    // not at the first frame where the target control is already clickable.
    await new Promise(requestAnimationFrame);
    for (const sheet of document.querySelectorAll('dialog[open]')) {
      await Promise.allSettled(sheet.getAnimations().map(animation => animation.finished));
      if (sheet.open) sheet.dataset.previewReady = '';
    }
  }
  document.documentElement.dataset.browserSmoke = "passed";
  if (!new URLSearchParams(location.search).has("preview"))
    document.body.innerHTML = `<pre id="browser-smoke-result">PASS ${mode}${window.cardMovementResult ? " " + window.cardMovementResult : window.logPressureResult ? " " + JSON.stringify(window.logPressureResult) : ""}</pre>`;
} catch (error) {
  document.documentElement.dataset.browserSmoke = "failed";
  document.body.innerHTML = `<pre id="browser-smoke-result"></pre>`;
  document.querySelector("#browser-smoke-result").textContent = String(error?.stack || error);
  console.error(error);
}
