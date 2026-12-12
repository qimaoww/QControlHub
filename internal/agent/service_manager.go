package agent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const (
	ServiceManagerSystemd = "systemd"
	ServiceManagerOpenRC  = "openrc"
)

const rcServicePath = "/sbin/rc-service"
const rcUpdatePath = "/sbin/rc-update"

// ServiceManager is the small, fixed adapter used for privileged service
// operations. The executable path is selected locally and never comes from a
// task sent by the control plane.
type ServiceManager struct {
	kind             string
	executable       string
	enableExecutable string
	processVerifier  func(context.Context, *ServiceManager, string) error
}

func NewServiceManager(kind string) (*ServiceManager, error) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "", ServiceManagerSystemd:
		return defaultSystemdServiceManager(), nil
	case ServiceManagerOpenRC:
		return &ServiceManager{
			kind:             ServiceManagerOpenRC,
			executable:       openRCHelperExecutable("rc-service", rcServicePath),
			enableExecutable: openRCHelperExecutable("rc-update", rcUpdatePath),
			processVerifier:  verifyManagedServiceProcessPermissions,
		}, nil
	default:
		return nil, fmt.Errorf("unsupported QCH_SERVICE_MANAGER %q", kind)
	}
}

func openRCServiceExecutable() string {
	return openRCHelperExecutable("rc-service", rcServicePath)
}

func openRCHelperExecutable(name, legacyPath string) string {
	// Alpine 3.22 and older install OpenRC below /sbin. /usr-merged Alpine
	// installations expose the canonical regular file below /usr/sbin and a
	// compatibility path through /sbin. Prefer the non-symlinked parent so the
	// privileged-executable validation remains meaningful.
	for _, candidate := range []string{"/usr/sbin/" + name, legacyPath} {
		if info, err := os.Lstat(candidate); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return candidate
		}
	}
	return legacyPath
}

func (manager *ServiceManager) Kind() string {
	if manager == nil || manager.kind == "" {
		return ServiceManagerSystemd
	}
	return manager.kind
}

func defaultSystemdServiceManager() *ServiceManager {
	return &ServiceManager{kind: ServiceManagerSystemd, executable: systemctlPath, enableExecutable: systemctlPath, processVerifier: verifyManagedServiceProcessPermissions}
}

func selectedServiceManager(managers ...*ServiceManager) *ServiceManager {
	if len(managers) > 0 && managers[0] != nil {
		return managers[0]
	}
	return defaultSystemdServiceManager()
}

func (manager *ServiceManager) enableHelper() string {
	if manager != nil && manager.enableExecutable != "" {
		return manager.enableExecutable
	}
	if manager != nil && manager.Kind() == ServiceManagerOpenRC {
		return openRCHelperExecutable("rc-update", rcUpdatePath)
	}
	return systemctlPath
}

func (manager *ServiceManager) validate() error {
	if manager == nil {
		return errors.New("service manager is required")
	}
	if manager.kind != ServiceManagerSystemd && manager.kind != ServiceManagerOpenRC {
		return fmt.Errorf("unsupported service manager %q", manager.kind)
	}
	if err := validatePrivilegedExecutable(manager.executable); err != nil {
		return fmt.Errorf("unsafe %s service helper: %w", manager.kind, err)
	}
	if err := validatePrivilegedExecutable(manager.enableHelper()); err != nil {
		return fmt.Errorf("unsafe %s enablement helper: %w", manager.kind, err)
	}
	return nil
}

func (manager *ServiceManager) command(ctx context.Context, service string, action core.Action) (string, error) {
	if !safeServiceName(service) {
		return "", errors.New("configured service name is unsafe")
	}
	if action != core.ActionStart && action != core.ActionStop && action != core.ActionRestart {
		return "", errors.New("unsupported service action")
	}
	var arguments []string
	if manager.Kind() == ServiceManagerOpenRC {
		// Unlike systemd, OpenRC service scripts are not required to make
		// `restart` start an inactive service. Core installation uses restart
		// for both first install and upgrades, so promote that first restart to
		// start when the service is known to be inactive.
		if action == core.ActionRestart {
			status, statusErr := manager.status(ctx, service)
			if statusErr == nil && status == "inactive" {
				action = core.ActionStart
			}
		}
		arguments = []string{service, string(action)}
	} else {
		arguments = []string{string(action), service}
	}
	output, err := run(ctx, manager.executable, arguments...)
	// Explicit configuration changes can exceed systemd's restart burst.
	// Recover only a confirmed rate-limit rejection, once, within this request.
	// Keep automatic crash-loop protection and other failures unchanged.
	if err != nil && ctx.Err() == nil && manager.Kind() == ServiceManagerSystemd && action != core.ActionStop {
		result, resultErr := run(ctx, manager.executable, "show", service, "--property=Result", "--value")
		if resultErr == nil && strings.TrimSpace(result) == "start-limit-hit" {
			if resetErr := manager.resetFailed(ctx, service); resetErr != nil {
				err = errors.Join(err, resetErr)
			} else {
				retryOutput, retryErr := run(ctx, manager.executable, arguments...)
				output += "\nreset systemd start limit for explicit request\n" + retryOutput
				err = retryErr
			}
		}
	}
	if err != nil {
		return output, fmt.Errorf("%s %s %s: %w", manager.Kind(), action, service, err)
	}
	if output == "" {
		output = fmt.Sprintf("%s %s %s completed", manager.Kind(), action, service)
	}
	return output, nil
}

// systemctl prints one active state per explicit unit, in argument order.
// Never attribute partial or diagnostic output to a service: nil makes the
// caller fall back to the regular per-unit probes (also used for OpenRC).
func (manager *ServiceManager) runtimeStatuses(ctx context.Context, services []string) []string {
	if manager.Kind() != ServiceManagerSystemd || len(services) < 2 {
		return nil
	}
	for _, service := range services {
		if !safeServiceName(service) {
			return nil
		}
	}
	output, err := run(ctx, manager.executable, append([]string{"is-active"}, services...)...)
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || (exit.ExitCode() != 3 && exit.ExitCode() != 4) || ctx.Err() != nil {
			return nil
		}
	}
	states := strings.Split(output, "\n")
	if len(states) != len(services) {
		return nil
	}
	for _, state := range states {
		switch state {
		case "active", "inactive", "failed", "activating", "deactivating", "reloading", "unknown":
		default:
			return nil
		}
	}
	return states
}

func (manager *ServiceManager) status(ctx context.Context, service string) (string, error) {
	if !safeServiceName(service) {
		return "", errors.New("configured service name is unsafe")
	}
	if manager.Kind() == ServiceManagerOpenRC {
		output, err := run(ctx, manager.executable, service, "status")
		lower := strings.ToLower(strings.TrimSpace(output))
		if err == nil {
			return "active", nil
		}
		// Shared-only installs deliberately create instance services without a
		// base service. An absent base cannot hold legacy shared listeners;
		// treating this as a collection failure stops every healthy instance.
		if lower == "* rc-service: service `"+strings.ToLower(service)+"' does not exist" {
			return "inactive", nil
		}
		if strings.Contains(lower, "crashed") {
			return "failed", nil
		}
		if strings.Contains(lower, "stopped") || strings.Contains(lower, "not running") || strings.Contains(lower, "inactive") {
			return "inactive", nil
		}
		return output, err
	}
	output, err := run(ctx, manager.executable, "is-active", service)
	if err != nil {
		trimmed := strings.TrimSpace(output)
		if trimmed == "inactive" || trimmed == "failed" || trimmed == "activating" || trimmed == "deactivating" || trimmed == "reloading" {
			return trimmed, nil
		}
		return output, err
	}
	return strings.TrimSpace(output), nil
}

func (manager *ServiceManager) resetFailed(ctx context.Context, service string) error {
	if manager == nil || manager.Kind() != ServiceManagerSystemd {
		return nil
	}
	if !safeServiceName(service) {
		return errors.New("configured service name is unsafe")
	}
	if _, err := run(ctx, manager.executable, "reset-failed", service); err != nil {
		return fmt.Errorf("systemd reset-failed %s: %w", service, err)
	}
	return nil
}
