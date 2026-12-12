package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const proxyObservationMaxAge = 5 * time.Minute

func readProxyReports() map[string]core.ProxyStatus {
	result := map[string]core.ProxyStatus{}
	for _, mode := range []string{"nginx", "caddy"} {
		raw, err := readConfigurationFile(filepath.Join(tlsFrontendRequests, mode+"-status.json"))
		var row core.ProxyStatus
		if err == nil && json.Unmarshal([]byte(raw), &row) == nil {
			result[mode] = row
		}
	}
	return result
}

func (m *tlsFrontendManager) saveProxyObservation(ctx context.Context, mode string, change func(*core.ProxyStatus)) error {
	previous := readProxyReports()[mode]
	row := core.ProxyStatus{Latest: previous.Latest, CheckedAt: previous.CheckedAt, Outcome: previous.Outcome, ObservedAt: previous.ObservedAt, CheckRequestAt: previous.CheckRequestAt, UpdateRequestAt: previous.UpdateRequestAt, CheckAttemptAt: previous.CheckAttemptAt, CheckError: previous.CheckError,
		UpdateStartedAt: previous.UpdateStartedAt, UpdateAt: previous.UpdateAt, UpdateState: previous.UpdateState, UpdateError: previous.UpdateError, State: "unknown"}
	deployments, err := m.load()
	if err == nil {
		ports := map[int]bool{}
		for service, d := range deployments {
			shared := false
			for _, f := range d.Frontends {
				if f.Mode == mode {
					row.Managed = true
					if !d.Stopped {
						ports[f.PublicPort] = true
						shared = strings.Contains(service, "@") || strings.Contains(service, "-shr_")
					}
				}
			}
			if shared {
				row.SharedInstances++
			}
		}
		row.Listeners = len(ports)
		m.observeProxyProcess(ctx, mode, &row)
	}
	if change != nil {
		change(&row)
	} else {
		reconcileProxyAttempt(&row, time.Now().UTC())
	}
	if row.Installed != "" && row.Latest != "" && row.Installed != row.Latest {
		row.NewerInstalled = m.proxyNewer(ctx, mode, row.Installed, row.Latest)
	}
	if previous == row && time.Since(row.ObservedAt) < proxyObservationMaxAge {
		return nil
	}
	return writeProxyReport(tlsFrontendRequests, mode, row, time.Now())
}

func writeProxyReport(directory, mode string, row core.ProxyStatus, now time.Time) error {
	path := filepath.Join(directory, mode+"-status.json")
	row.ObservedAt = now.UTC()
	data, err := json.Marshal(row)
	if err != nil {
		return err
	}
	return replaceAgentMetadata(path, string(data))
}

func (m *tlsFrontendManager) observeProxyProcess(ctx context.Context, mode string, row *core.ProxyStatus) {
	binary := m.proxyBinary(mode)
	installed, err := os.Stat(binary)
	if errors.Is(err, os.ErrNotExist) {
		row.State = "missing"
		if !row.Managed {
			return
		}
	} else {
		if err != nil || validatePrivilegedExecutable(binary) != nil {
			return
		}
		row.Installed = m.proxyVersion(ctx, mode, binary)
	}
	if !row.Managed {
		row.State = "unmanaged"
		return
	}
	service, _, _ := m.serviceDefinition(mode, false)
	state, err := m.services.status(ctx, service)
	if err != nil {
		return
	}
	if state != "active" {
		if installed != nil {
			row.State = state
		}
		return
	}
	if m.checkProxyUnit(ctx, mode) != nil {
		return
	}
	pid, err := managedServiceProcessPID(ctx, m.services, service)
	if err != nil {
		return
	}
	proc := filepath.Join(openRCProcRoot, strconv.Itoa(pid), "exe")
	path, err := os.Readlink(proc)
	if err != nil {
		return
	}
	path = strings.TrimSuffix(path, " (deleted)")
	if mode == "nginx" && path != systemNginxBinary() && privateNginxRevision(path) == "" || mode == "caddy" && path != managedCaddyBinary && !caddyPrivateBinary(path) {
		return
	}
	running, err := m.proxyMasterExecutable(ctx, mode, service, path)
	if err != nil {
		return
	}
	if os.SameFile(running, installed) {
		row.State = "active"
		row.Running = row.Installed
		return
	}
	row.State = "pending"
	if disk, e := os.Stat(path); e == nil && os.SameFile(disk, running) {
		row.Running = m.proxyVersion(ctx, mode, path)
		return
	}
	if privateNginxRevision(path) != "" {
		row.Running = privateNginxRevision(path)
	} else if caddyPrivateBinary(path) {
		row.Running = caddyPrivateName.FindStringSubmatch(filepath.Base(path))[1]
	}
}

func (m *tlsFrontendManager) proxyVersion(ctx context.Context, mode, path string) string {
	if mode == "nginx" {
		if v := privateNginxRevision(path); v != "" {
			return v
		}
		p, err := nginxHostPlatform()
		if err == nil {
			v, _ := systemNginxRevision(ctx, p, path)
			return v
		}
		return ""
	}
	output, err := m.caddyCommand(ctx, path, "version")
	v := firstWord(output)
	if err != nil || !caddyStableTag.MatchString(v) {
		return ""
	}
	return v
}

func (m *tlsFrontendManager) proxyOperation(ctx context.Context, mode string, action core.Action, build string, explicit bool, requestAt time.Time) error {
	var latest, output string
	var err error
	if !action.ChecksProxy() {
		if err := m.saveProxyObservation(ctx, mode, func(row *core.ProxyStatus) {
			now := time.Now().UTC()
			reconcileProxyAttempt(row, now)
			if row.Managed && row.Listeners > 0 {
				row.UpdateStartedAt = now
			}
		}); err != nil {
			return err
		}
	}
	if action.ChecksProxy() {
		if mode == "nginx" {
			var p nginxPlatform
			p, err = nginxHostPlatform()
			if err == nil {
				_, latest, err = fetchOfficialNginx(ctx, p, "", "check")
			}
		} else {
			_, latest, _, err = m.caddyCandidate(ctx)
		}
	} else if err = m.recoverProxySwitch(ctx, mode); err != nil {
		err = fmt.Errorf("%w：%w", issueRecovery, err)
	} else if mode == "nginx" {
		output, err = m.upgradeManagedNginx(ctx, build, explicit, func(ctx context.Context, binary string) (string, string, error) {
			path, revision, err := m.upgradeNginxBinary(ctx, binary)
			latest = revision
			return path, revision, err
		})
	} else {
		output, err = m.upgradeManagedCaddy(ctx, build, explicit, &latest)
	}
	if action.ProxyComponent() != "" && !action.ChecksProxy() && output == "" && err == nil {
		err = issueNoListeners
	}
	observeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	saveErr := m.saveProxyObservation(observeCtx, mode, func(row *core.ProxyStatus) {
		if action.ChecksProxy() {
			reconcileProxyAttempt(row, time.Now().UTC())
		} else {
			row.UpdateStartedAt = time.Time{}
		}
		if action.ChecksProxy() || output != "" || err != nil {
			recordProxyResult(row, action.ChecksProxy(), latest, err, time.Now().UTC())
			if !requestAt.IsZero() {
				if action.ChecksProxy() {
					row.CheckRequestAt = requestAt
				} else {
					row.UpdateRequestAt = requestAt
				}
			}
		}
	})
	if output != "" {
		fmt.Println(output)
	}
	if action.ChecksProxy() && latest != "" && err == nil {
		fmt.Printf("%s 官方最新版 %s\n", mode, latest)
	}
	if err != nil {
		return errors.Join(fmt.Errorf("%s：%w", mode, err), saveErr)
	}
	return saveErr
}

func (e *Executor) runProxyTask(ctx context.Context, task core.Task, build string) (string, error) {
	services := e.serviceManager().Kind()
	req := tlsFrontendRequest{Action: task.Action, ProxyRequestAt: task.CreatedAt, ProxyBuild: build, Service: DefaultSpecsForServiceManager(services)[core.EngineSingBox].Service, Kind: services, Deadline: tlsOperationDeadline(ctx)}
	var log strings.Builder
	err := e.runTLSFrontendRequest(ctx, req, &log)
	return log.String(), err
}

// Never bypass migration recovery, process inspection or update reconciliation.
// A new host must have neither report on disk. An empty map alone could
// also mean both files are unreadable or malformed.
func (m *tlsFrontendManager) proxiesAbsent(directory string, reports map[string]core.ProxyStatus, now time.Time, lstat func(string) (os.FileInfo, error)) bool {
	paths := []string{filepath.Join(m.root, migrationPending), filepath.Join(m.root, "deployments.json"), managedCaddyBinary}
	paths = append(paths, systemNginxPaths...)
	for _, mode := range []string{"nginx", "caddy"} {
		row := reports[mode]
		if len(reports) == 0 {
			paths = append(paths, filepath.Join(directory, mode+"-status.json"))
		} else if row != (core.ProxyStatus{State: "missing", ObservedAt: row.ObservedAt}) || row.ObservedAt.IsZero() || row.ObservedAt.After(now) {
			return false
		}
		binary := managedCaddyBinary
		if mode == "nginx" {
			binary = systemNginxPaths[0]
		}
		_, unit, _ := m.serviceDefinitionForBinary(mode, false, binary)
		paths = append(paths, unit)
	}
	for _, path := range paths {
		if _, err := lstat(path); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return true
}

// Initialize or refresh missing reports under the helper's deployment lock.
// Recheck after locking so a concurrent installation cannot be overwritten.
// The service sandbox may mount /run read-only; flock on the existing local
// lock still serializes with the helper without expanding write permissions.
func (m *tlsFrontendManager) observeAbsentProxies(ctx context.Context) bool {
	reports := readProxyReports()
	now := time.Now()
	if !m.proxiesAbsent(tlsFrontendRequests, reports, now, os.Lstat) {
		return false
	}
	if now.Sub(reports["nginx"].ObservedAt) < proxyObservationMaxAge && now.Sub(reports["caddy"].ObservedAt) < proxyObservationMaxAge {
		return true
	}
	if len(reports) == 0 {
		if err := os.MkdirAll(tlsFrontendRequests, 0700); err != nil {
			return false
		}
	}
	if validateProtectedDirectoryChain(tlsFrontendRequests) != nil || m.services.validate() != nil {
		return false
	}
	lockCtx, cancel := context.WithDeadline(ctx, tlsOperationDeadline(ctx))
	defer cancel()
	lock, err := acquireIPQualityDependencyLock(lockCtx, tlsFrontendLockDir)
	if errors.Is(err, syscall.EROFS) {
		lock, err = openDependencyLock(lockCtx, tlsFrontendLockDir, os.O_RDONLY)
	}
	if err != nil {
		return false
	}
	defer lock.Close()
	return m.refreshAbsentProxyReports(tlsFrontendRequests, readProxyReports(), time.Now(), os.Lstat)
}

func (m *tlsFrontendManager) refreshAbsentProxyReports(directory string, reports map[string]core.ProxyStatus, now time.Time, lstat func(string) (os.FileInfo, error)) bool {
	if !m.proxiesAbsent(directory, reports, now, lstat) {
		return false
	}
	for _, mode := range []string{"nginx", "caddy"} {
		if now.Sub(reports[mode].ObservedAt) < proxyObservationMaxAge {
			continue
		}
		if writeProxyReport(directory, mode, core.ProxyStatus{State: "missing"}, now) != nil {
			return false
		}
	}
	return true
}

func (c *Client) observeProxies(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	manager := tlsFrontendManager{root: tlsFrontendRoot, state: tlsFrontendState, services: c.executor.serviceManager()}
	for ctx.Err() == nil {
		if !manager.observeAbsentProxies(ctx) && ctx.Err() == nil {
			services := manager.services.Kind()
			req := tlsFrontendRequest{ObserveProxies: true, Action: core.ActionStatus, Service: DefaultSpecsForServiceManager(services)[core.EngineSingBox].Service, Kind: services, Deadline: tlsOperationDeadline(ctx)}
			if err := c.executor.runTLSFrontendRequest(ctx, req); err != nil && ctx.Err() == nil {
				slog.Warn("读取托管代理状态失败", "error", core.DiagnosticText(err.Error()))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (m *tlsFrontendManager) proxyNewer(ctx context.Context, mode, installed, latest string) bool {
	if mode == "caddy" {
		return caddyVersionNewer(installed, latest)
	}
	p, err := nginxHostPlatform()
	if err != nil {
		return false
	}
	switch p.family {
	case "debian", "ubuntu":
		_, err = run(ctx, "/usr/bin/dpkg", "--compare-versions", installed, "gt", latest)
		return err == nil
	case "alpine":
		apk, _ := findIPQualityExecutable("apk")
		v, err := run(ctx, apk, "version", "-t", installed, latest)
		return err == nil && v == ">"
	default:
		if !nginxOfficialRevision.MatchString(installed) || !nginxOfficialRevision.MatchString(latest) {
			return false
		}
		rpm, _ := findIPQualityExecutable("rpm")
		v, err := run(ctx, rpm, "--eval", "%{lua:print(rpm.vercmp('"+installed+"','"+latest+"'))}")
		return err == nil && v == "1"
	}
}
