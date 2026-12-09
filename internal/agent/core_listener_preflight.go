package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func bindCoreListener(network, address string) error {
	if network == "udp" {
		socket, err := net.ListenPacket(network, address)
		if err != nil {
			return err
		}
		return socket.Close()
	}
	socket, err := net.Listen(network, address)
	if err != nil {
		return err
	}
	return socket.Close()
}

// RunCoreListenerPreflight is the transient service's only operation. It
// accepts local bind addresses and never reads a config file.
func RunCoreListenerPreflight(network, address string) error {
	host, port, err := net.SplitHostPort(address)
	number, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || portErr != nil || number == 0 || (network != "tcp" && network != "udp") {
		return errors.New("invalid listener probe address or transport")
	}
	if host != "" && !strings.EqualFold(host, "localhost") {
		if _, err := netip.ParseAddr(host); err != nil {
			return errors.New("listener probe requires a local IP address")
		}
	}
	return bindCoreListener(network, address)
}

func coreListenerProbeError(engine, protocol, address string, err error) error {
	switch {
	case errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return fmt.Errorf("%s %s 监听预检 %s：%w；请检查服务绑定低端口的权限（CAP_NET_BIND_SERVICE）", engine, protocol, address, err)
	case errors.Is(err, syscall.EADDRINUSE):
		return fmt.Errorf("%s %s 监听预检 %s：%w；端口已被占用", engine, protocol, address, err)
	default:
		return fmt.Errorf("%s %s 监听预检 %s：%w；请检查监听地址及服务权限", engine, protocol, address, err)
	}
}

func (e *Executor) coreListenerBindProbe(ctx context.Context) listenerBindProbe {
	if e.serviceManager().Kind() != ServiceManagerSystemd {
		return bindCoreListener
	}
	return listenerProbeWithFallback(bindCoreListener, func(network, address string) error {
		return e.systemdCoreListenerProbe(ctx, network, address)
	})
}

func listenerProbeWithFallback(bind, serviceBind listenerBindProbe) listenerBindProbe {
	return func(network, address string) error {
		err := bind(network, address)
		if errors.Is(err, syscall.EACCES) || errors.Is(err, syscall.EPERM) {
			return serviceBind(network, address)
		}
		return err
	}
}

func (e *Executor) systemdCoreListenerProbe(ctx context.Context, network, address string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	executable, err = ipQualityExecutable(executable)
	if err != nil {
		return err
	}
	identity, err := managedCoreServiceIdentity()
	if err != nil {
		return err
	}
	runner := e.validationSystemdRunPath
	if runner == "" {
		runner = "/usr/bin/systemd-run"
	}
	if err := validatePrivilegedExecutable(runner); err != nil {
		return err
	}
	// Older Agent units may lack BIND_SERVICE even though the managed core
	// has it. Grant it only to this short-lived, unprivileged socket probe.
	probeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	output, err := run(probeCtx, runner, "--pipe", "--wait", "--collect", "--quiet", "--service-type=exec",
		"--property=User="+strconv.FormatUint(uint64(identity.uid), 10),
		"--property=Group="+strconv.FormatUint(uint64(identity.gid), 10),
		"--property=CapabilityBoundingSet=CAP_NET_BIND_SERVICE", "--property=AmbientCapabilities=CAP_NET_BIND_SERVICE",
		"--property=NoNewPrivileges=yes", "--property=ProtectSystem=strict", "--property=ProtectHome=yes",
		"--property=PrivateTmp=yes", "--property=PrivateDevices=yes", "--property=RestrictAddressFamilies=AF_INET AF_INET6",
		"--property=RuntimeMaxSec=5s", "--", executable, "probe-core-listener", network, address)
	if err != nil {
		return fmt.Errorf("以内核服务权限复查失败：%w；%s", err, strings.TrimSpace(output))
	}
	return nil
}
