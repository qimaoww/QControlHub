package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const sharedHeartbeatConfig = `{"inbounds":[{"tag":"own","protocol":"http","port":24101}],"outbounds":[{"tag":"direct","protocol":"freedom"}]}`

func sharedHeartbeatFixture(t testing.TB, count int) (*Executor, string, string) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "shares")
	command := filepath.Join(dir, "systemctl")
	calls := filepath.Join(dir, "calls")
	script := `#!/bin/sh
cd "${0%/*}" || exit 1
echo "$@" >> calls
[ "$1" = is-active ] || exit 0
shift
for service do
  if [ -e "$service" ]; then cat "$service"; else echo active; fi
done
`
	if err := os.WriteFile(command, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	e := &Executor{Services: &ServiceManager{kind: ServiceManagerSystemd, executable: command}}
	addHeartbeatInstances(t, e, root, 0, count)
	return e, root, calls
}

func addHeartbeatInstances(t testing.TB, e *Executor, root string, first, count int) {
	t.Helper()
	for i := range count {
		id := fmt.Sprintf("shr_%016x", first+i)
		spec, err := sharedInstanceSpecAtRoot(core.EngineXray, EngineSpec{}, id, ServiceManagerSystemd, root)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(spec.ConfigPath), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(spec.ConfigPath, []byte(sharedHeartbeatConfig), 0600); err != nil {
			t.Fatal(err)
		}
		if err := e.commitSharedDeployment(spec, core.Task{ConfigID: "config-" + id, ConfigVersion: 1, ID: "task-" + id, ConfigContent: sharedHeartbeatConfig}); err != nil {
			t.Fatal(err)
		}
	}
}

func BenchmarkSharedHeartbeat(b *testing.B) {
	e, root, calls := sharedHeartbeatFixture(b, 20)
	var survey sharedInstanceSurvey
	for b.Loop() {
		rows := survey.collect(b.Context(), e, core.EngineXray, EngineSpec{}, root)
		if len(rows) != 20 || rows[0].Status != "active" || rows[0].ConfigVersion != 1 {
			b.Fatalf("unexpected statuses: %+v", rows)
		}
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportMetric(float64(strings.Count(string(data), "is-active "))/float64(b.N), "probes/op")
}

func TestSharedHeartbeatRechecksServicesDeploymentAndFiles(t *testing.T) {
	e, root, calls := sharedHeartbeatFixture(t, 2)
	var survey sharedInstanceSurvey
	collect := func() core.SharedInstanceStatus {
		t.Helper()
		rows := survey.collect(t.Context(), e, core.EngineXray, EngineSpec{}, root)
		if len(rows) != 2 || rows[1].Status != "active" || rows[1].ConfigID != "config-shr_0000000000000001" || len(e.sharedAccountingLocks) != 0 {
			t.Fatalf("unrelated instance or guard lifecycle: %+v", rows)
		}
		return rows[0]
	}
	first := collect()
	instance := survey.instances[0]
	if first.ConfigVersion != 1 || instance.proof.file == nil || collect().Status != "active" || survey.instances[0].proof.file != instance.proof.file {
		t.Fatal("stable listener proof not reused")
	}
	stateFile := filepath.Join(filepath.Dir(calls), instance.spec.Service)
	for _, state := range []string{"inactive", "failed", "active"} {
		if err := os.WriteFile(stateFile, []byte(state+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if got := collect(); got.Status != state || (survey.instances[0].proof.file != nil) != (state == "active") {
			t.Fatalf("expected live %s, got %+v", state, got)
		}
	}
	if err := e.commitSharedDeployment(instance.spec, core.Task{ConfigID: first.ConfigID, ID: "redeployed", ConfigVersion: 2, ConfigContent: sharedHeartbeatConfig}); err != nil {
		t.Fatal(err)
	}
	if got := collect(); got.ConfigVersion != 2 || got.AppliedTaskID != "redeployed" || survey.instances[0].proof.state.ConfigVersion != 2 {
		t.Fatalf("retained obsolete deployment: %+v", got)
	}
	proof := survey.instances[0].proof.file
	survey.scannedAt = time.Now().Add(-managedTargetValidCacheTTL)
	if collect().Status != "active" || survey.instances[0].proof.file == proof {
		t.Fatal("periodic full listener recheck skipped")
	}
	// Atomic replacement with equal size, permissions and mtime. A valid local
	// edit loses the deployed identity, an invalid listener still forces stop.
	path := instance.spec.ConfigPath
	replacement := filepath.Join(filepath.Dir(path), "replacement")
	for _, content := range []string{strings.Replace(sharedHeartbeatConfig, "24101", "24102", 1), sharedHeartbeatConfig, strings.Repeat("x", len(sharedHeartbeatConfig))} {
		if err := os.WriteFile(replacement, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(replacement, proof.ModTime(), proof.ModTime()); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replacement, path); err != nil {
			t.Fatal(err)
		}
		got := collect()
		if (got.ConfigVersion == 2) != (content == sharedHeartbeatConfig) || (got.Status == "inactive") != strings.HasPrefix(content, "x") {
			t.Fatalf("incorrect external replacement status: %+v", got)
		}
	}
	data, err := os.ReadFile(calls)
	if err != nil || strings.Count(string(data), "stop ") != 1 || !strings.Contains(string(data), "stop "+instance.spec.Service+"\n") {
		t.Fatalf("protective stop not scoped to the unsafe instance: %s %v", data, err)
	}
}

func TestSharedHeartbeatChurnReleasesInstances(t *testing.T) {
	e, root, _ := sharedHeartbeatFixture(t, 0)
	var survey sharedInstanceSurvey
	collect := func() []core.SharedInstanceStatus {
		return survey.collect(t.Context(), e, core.EngineXray, EngineSpec{}, root)
	}
	const count = 64
	heap := func() uint64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return stats.HeapAlloc
	}
	before := heap()
	var live uint64
	for round := range 16 {
		addHeartbeatInstances(t, e, root, round*count, count)
		id := fmt.Sprintf("shr_%016x", round*count)
		lock := e.lockSharedAccounting(core.EngineXray, id)
		rows := collect()
		lock.Unlock()
		if len(rows) != count-1 || rows[0].ShareID == id || len(e.sharedAccountingLocks) != 0 {
			t.Fatal("heartbeat crossed a lifecycle transition or leaked a guard")
		}
		if rows := collect(); len(rows) != count || rows[0].ShareID != id || rows[0].ConfigID != "config-"+id {
			t.Fatal("released instance not checked again")
		}
		if round == 15 {
			live = heap()
		}
		for _, instance := range survey.instances {
			if err := os.RemoveAll(filepath.Dir(instance.spec.ConfigPath)); err != nil {
				t.Fatal(err)
			}
		}
		if len(collect()) != 0 || cap(survey.instances) != 0 || len(e.sharedAccountingLocks) != 0 {
			t.Fatal("deleted instances retained by the heartbeat or guard map")
		}
	}
	t.Logf("1024 identities: heap before=%d live=%d after=%d, locks=%d, retained slots=%d", before, live, heap(), len(e.sharedAccountingLocks), cap(survey.instances))
}

func TestRuntimeRefreshAfterSessionLoss(t *testing.T) {
	for _, action := range []core.Action{core.ActionDeploy, core.ActionStatus, core.ActionCheckCaddy, core.ActionUpdateNginx, core.ActionMigrateTLS} {
		client := &Client{runtimeRefresh: make(chan struct{}, 1), creds: credentials{CompletedTasks: map[string]completedTask{
			"task": {Success: true, CompletedAt: time.Now().UTC()},
		}}}
		delivery, cancel := context.WithCancel(t.Context())
		cancel()
		client.executeTaskForSession(t.Context(), delivery, core.Task{ID: "task", Action: action, SharedInstance: action == core.ActionStatus}, make(chan core.WireMessage))
		if len(client.runtimeRefresh) != 1 {
			t.Fatalf("lost %s refresh across sessions", action)
		}
	}
}

func TestSharedHeartbeatDiscardsBatchAcrossLifecycle(t *testing.T) {
	e, root, calls := sharedHeartbeatFixture(t, 2)
	dir := filepath.Dir(calls)
	script := `#!/bin/sh
cd "${0%/*}" || exit 1
if [ "$#" -gt 2 ]; then
  echo active
  echo active
  touch observed
  while [ ! -e changed ]; do sleep 0.01; done
else
  echo inactive
fi
`
	if err := os.WriteFile(e.Services.executable, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var survey sharedInstanceSurvey
	observed := make(chan []core.SharedInstanceStatus, 1)
	go func() { observed <- survey.collect(ctx, e, core.EngineXray, EngineSpec{}, root) }()
	for {
		if _, err := os.Stat(filepath.Join(dir, "observed")); err == nil {
			break
		}
		if err := ctx.Err(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Millisecond)
	}
	lock := e.lockSharedAccounting(core.EngineXray, "shr_0000000000000000")
	lock.Unlock()
	if err := os.WriteFile(filepath.Join(dir, "changed"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got := <-observed; len(got) != 2 || got[0].Status != "inactive" || len(e.sharedAccountingLocks) != 0 {
		t.Fatalf("stale pre-deployment process probe: %+v", got)
	}
}

func TestHeartbeatCadenceAndExplicitRefresh(t *testing.T) {
	backend, values := tcpTestBackend(t)
	client := &Client{executor: &Executor{}, bbr: &SystemBBRManager{backend: backend}, clockSync: &core.ClockSyncStatus{CheckedAt: time.Now()}}
	var survey heartbeatSurvey
	beat := func() *core.HeartbeatRequest {
		return client.collectHeartbeat(t.Context(), &survey).Heartbeat
	}
	first := beat()
	values[bbrAlgorithmKey] = "bbr"
	client.proxyIngressReports = []core.ProxyIngressReport{{Revision: 7}}
	if got := beat(); got.Metrics.BBR != first.Metrics.BBR || len(got.ProxyIngressReports) != 1 || got.ProxyIngressReports[0].Revision != 7 {
		t.Fatal("stable fields re-probed or current proxy report suppressed")
	}
	survey.bbrChecked = time.Now().Add(-time.Minute)
	if got := beat(); got.Metrics.BBR.CongestionControl != "bbr" || first.Metrics.BBR.CongestionControl != "cubic" {
		t.Fatal("periodic external change not detected or prior heartbeat mutated")
	}
	values[bbrAlgorithmKey] = "reno"
	survey = heartbeatSurvey{} // the reconnect and explicit refresh path
	if beat().Metrics.BBR.CongestionControl != "reno" {
		t.Fatal("a new session retained the previous TCP configuration")
	}
}

func TestRuntimeBinaryReplacementKeepsSizeAndTime(t *testing.T) {
	e := &Executor{}
	binary := filepath.Join(t.TempDir(), "sing-box")
	for _, version := range []string{"1.11.0", "1.12.0"} {
		tmp := binary + ".new"
		if err := os.WriteFile(tmp, []byte("#!/bin/sh\necho 'sing-box version "+version+"'\n"), 0700); err != nil {
			t.Fatal(err)
		}
		stamp := time.Unix(1000, 0)
		if err := os.Chtimes(tmp, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, binary); err != nil {
			t.Fatal(err)
		}
		if got := e.runtimeBinaryVersion(t.Context(), core.EngineSingBox, binary); got != "v"+version {
			t.Fatalf("expected %s after replacement, got %s", version, got)
		}
	}
}
