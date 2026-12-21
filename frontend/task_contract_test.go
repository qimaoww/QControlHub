package frontend

import (
	"strings"
	"testing"
)

func TestTaskPollingKeepsTheScrollContainerStable(t *testing.T) {
	content := string(mustReadFrontendFile(t, "analytics/operations.js"))
	for _, required := range []string{
		`rowKey: row => row.taskID`,
		`taskTable.updateRows`,
		`syncAgents()`,
		`taskTiming(task)`,
		`patch(context, taskContext(ctx, task, targetAgent, date(task.created_at, {now:observedAt})))`,
		`selection.setBaseAndExtent`,
		`if(follow)output.scrollTop=output.scrollHeight`,
		`const taskPoller = startPagePoller(`, `() => taskRead.load({background:true}), pollDelay)`,
		`cadence.observe(list(tasks))`, `cadence.delay(ctx.state.data.settings?.task_poll_interval_ms)`,
		`taskPoller.start()`, `taskPoller.stop()`, `const metadata = createMetadataReader(ctx.api)`, `readOrderedNodes(metadata.read, '/agents?view=picker')`,
		`keepFailureOnPoll:true`, `void taskRead.load();`,
		`taskRead = readRegion(ctx, '任务', refresh,`, `stack(filter, taskRead.element, section(null, results))`,
		`node('time', {className:'a-task-time a-record-line'`,
		`if (Date.now() - agentsLoadedAt < 30000) return;`,
	} {
		if !strings.Contains(content, required) {
			t.Errorf("task polling is missing in-place refresh contract %q", required)
		}
	}
	if strings.Contains(content, `setTimeout(() => tasks(),`) {
		t.Error("task polling must not rebuild the complete application shell")
	}
	if strings.Contains(content, "正在实时更新") || strings.Contains(content, "实时更新中") {
		t.Error("task polling must not render a routine refresh message")
	}
	// Actual list/detail focus, selection, scrolling, pagination, single-timer,
	// cache, permission and stale-read behavior runs in both native task modes.
	patching := string(mustReadFrontendFile(t, "analytics/live-dom.js"))
	for _, required := range []string{`isActive: () => ctx.current()`, `current.moveBefore`, `if (control) return current`} {
		if !strings.Contains(patching, required) {
			t.Errorf("native keyed polling is missing %q", required)
		}
	}
}
