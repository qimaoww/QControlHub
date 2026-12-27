package frontend

import (
	"strings"
	"testing"
)

func TestClientAccessUsesOneScopedNodeFilter(t *testing.T) {
	content := frontendSources(t, "analytics/client-access.js", "modules/client-access-model.js")
	for _, required := range []string{
		`const agentFilter = resourceField('节点', 'agent', ''`,
		`const search = field('搜索接入配置'`, `normalizeClientAccessFilters`, `groupClientAccessEntries(entries, agents)`,
		`orderNodesBySavedOrder(list(value), ordering.ids())`, `filterClientAccessEntries`,
		`agentFilter.querySelector('select').value`,
		`loadClientDisplayFormat()`, `saveClientDisplayFormat`,
		`const latest = currentRecordsByKey.get(key)`, `if (latest) action(latest, event.currentTarget)`,
		`button('参数详情', withRecord(({ entry, item }) => details(entry, item)))`, `part.secret ? secret(part.label, part.value, false, check, active)`,
		`type: 'password', readonly: true, autocomplete: 'off'`, `if (multiline) input.value = '••••••••'`,
		`disabled:!exported.value`, `...exported.outputs.map(output => secret(`,
		`button('修改显示参数', withRecord(({ entry, item }) => display(entry, item)))`, `dialogFor(entry)('修改显示参数'`, `nodeDialogContext(ctx, agentFor(entry)).dialog`,
		`客户端地址协议栈`, `disabled: Boolean(item.address_overridden)`, `恢复自动识别`,
		`config_id: entry.config_id, config_version: entry.config_version`,
		`/agents/${pathID(entry.agent_id)}/client-address`, `address: '', profile: selector`,
		`clientAccessRecordKey(entry, item)`, `clientAccessBatchExport(groups, requestedFormat)`, `button('复制全部节点'`, `button("复制本组"`,
		`if (!ctx.current() || signal?.aborted || sequence !== readSequence) return`, `patch(tableCard, node('section', { className: 'a-card a-access-table-card' }`,
		`ctx.can('agents.manage', agent)`, `ctx.signal.addEventListener('abort'`,
	} {
		if !strings.Contains(content, required) {
			t.Errorf("native client access contract missing %q", required)
		}
	}
	for _, forbidden := range []string{"预览地址", "服务端配置", "engineFilter", "clientAccessEntryForAddress", "addressModes", "card.dataset.clientEngine"} {
		if strings.Contains(string(mustReadFrontendFile(t, "analytics/client-access.js")), forbidden) {
			t.Errorf("obsolete client control: %s", forbidden)
		}
	}
	navigation := string(mustReadFrontendFile(t, "analytics/app.js"))
	if !strings.Contains(navigation, `["substore-sync", "订阅同步"`) {
		t.Error("client users must retain the subscription sync navigation entry")
	}
	if strings.Count(content, `resourceField('节点', 'agent'`) != 1 {
		t.Error("client access needs one node filter")
	}
	css := string(mustReadFrontendFile(t, "analytics/theme.css"))
	for _, required := range []string{`.a-stack { display: grid; grid-template-columns: minmax(0, 1fr)`, `.a-dialog.wide`, `.a-table-scroll`, `overflow-wrap: anywhere`, `.a-field`, `min-height: 44px`} {
		if !strings.Contains(css, required) {
			t.Errorf("native client access layout missing %q", required)
		}
	}
}

func TestSubStoreSyncUsesCompactPanelPatterns(t *testing.T) {
	content := frontendSources(t, "analytics/app.js", "analytics/substore.js", "modules/substore-model.js")
	for _, required := range []string{
		`'substore-sync': ['substore-sync', 'substorePage']`, `groupSubStoreProfiles`, `savedNodeOrder()`,
		`const writable = ctx.can("settings.manage")`, `target = list(resource.targets).find`,
		`const request = ++serial`, `serial === request`,
		`if (dirty)`, `selectionFields.disabled = true`, `finally { selectionFields.disabled = !resource; }`,
		`subStoreSelectionPayload(profiles)`, `body: { target_id: target.id, selections }`,
		`ctx.api("/substore-sync/selections"`, `ctx.api("/substore-sync/run"`,
		`body: { target_id: item.id }`, `ctx.dialog("Sub-Store 连接设置"`, `ctx.api("/substore-sync/settings"`,
		`ctx.api("/substore-sync/test"`, `local.api('/substore-sync/remote-targets')`,
		`/substore-sync/targets/${pathID(selectedTarget.id)}/remote`, `"/substore-sync/targets/import"`,
		`field("同步模式", "sync_mode"`, `"incremental"`, `"managed"`, `增量更新`, `完全托管`,
		`field("同步组名称", "display_name"`, `field("同步格式", "sync_format"`, `rename_remote`,
		`flatField("搜索节点、内核或入站", "search"`, `resourceField("节点", "agent"`, `subStoreAddressChoices(profile)`,
		`writable && target && !blocked`, `filterSubStoreProfiles`, `statusBadge("可同步", "ok")`,
		`移除面板中的同步关系？Sub-Store 远端组会保留。`, `loadingTable(nodeColumns, "同步节点"`,
		`section("同步组", scopes`, `scopes.updateRows(`, `nodes.updateRows(`, `button("仅看已选"`, `button("关联远端组"`,
	} {
		if !strings.Contains(content, required) {
			t.Errorf("native Sub-Store contract missing %q", required)
		}
	}
	css := string(mustReadFrontendFile(t, "analytics/theme.css"))
	for _, required := range []string{`.a-substore-scopes`, `.a-substore-nodes`, `.a-substore-node-filters`, `.a-substore-engine`, `.a-substore-receipt`} {
		if !strings.Contains(css, required) {
			t.Errorf("native Sub-Store styles missing %q", required)
		}
	}
	for _, forbidden := range []string{"substore-hero", "Sub-Store 使用说明", "同步工作台", `section("同步源"`, "root.replaceChildren"} {
		if strings.Contains(content, forbidden) {
			t.Errorf("redundant Sub-Store presentation: %q", forbidden)
		}
	}
}
