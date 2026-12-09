package agent

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestMihomoListenerProbeTransitionsWithOlderAgentPermissions(t *testing.T) {
	const enabled = "listeners: [{name: vision, type: vless, listen: 0.0.0.0, port: 443}]\nrules: ['MATCH,DIRECT']\n"
	const disabled = "listeners: []\nrules: ['MATCH,DIRECT']\n"
	spec := EngineSpec{ConfigPath: filepath.Join(t.TempDir(), "config.yaml")}
	calls := 0
	var serviceErr error
	bind := listenerProbeWithFallback(
		func(network, address string) error {
			return &net.OpError{Op: "listen", Net: network, Err: syscall.EACCES}
		},
		func(network, address string) error {
			if network != "tcp" && network != "udp" || address != "0.0.0.0:443" {
				t.Fatalf("unexpected probe target %s %s", network, address)
			}
			calls++
			return serviceErr
		},
	)
	for _, stage := range []struct {
		name, previous, next string
		active               bool
		shouldProbe          bool
	}{
		{"enable", disabled, enabled, false, true},
		{"retain", enabled, enabled, true, false},
		{"disable", enabled, disabled, true, false},
		{"re-enable", disabled, enabled, false, true},
	} {
		t.Run(stage.name, func(t *testing.T) {
			if err := os.WriteFile(spec.ConfigPath, []byte(stage.previous), 0600); err != nil {
				t.Fatal(err)
			}
			before := calls
			if err := probeMihomoListenerPorts(spec, stage.next, stage.active, bind); err != nil {
				t.Fatal(err)
			}
			if (calls > before) != stage.shouldProbe {
				t.Fatalf("unexpected service-identity probe count: %d", calls-before)
			}
		})
	}
	serviceErr = syscall.EADDRINUSE
	if err := probeMihomoListenerPorts(spec, enabled, false, bind); !errors.Is(err, syscall.EADDRINUSE) || !strings.Contains(err.Error(), "占用") {
		t.Fatalf("fallback must not bypass an occupied port: %v", err)
	}
}

func TestCoreListenerProbeFallbackOnlyOnPermissionFailure(t *testing.T) {
	for _, bindErr := range []error{nil, syscall.EADDRINUSE, syscall.EADDRNOTAVAIL} {
		bind := listenerProbeWithFallback(
			func(_, _ string) error { return bindErr },
			func(_, _ string) error { t.Fatal("unexpected service-identity probe"); return nil },
		)
		if err := bind("tcp", "127.0.0.1:443"); !errors.Is(err, bindErr) {
			t.Fatalf("wanted %v, got %v", bindErr, err)
		}
	}
}

func TestSharedXrayListenerPreflightReportsOccupiedPortBeforeDeployment(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	content := fmt.Sprintf(`{"inbounds":[{"listen":"127.0.0.1","port":%d,"protocol":"vmess"}]}`, port)
	spec := EngineSpec{ConfigPath: filepath.Join(t.TempDir(), "config.json")}
	if err := checkXrayListenerPorts(spec, content, true); err == nil || !strings.Contains(err.Error(), fmt.Sprint(port)) || !strings.Contains(err.Error(), "占用") {
		t.Fatalf("shared listener conflict lacks a useful reason: %v", err)
	}
	if err := os.WriteFile(spec.ConfigPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkXrayListenerPorts(spec, content, true); err != nil {
		t.Fatalf("preflight rejected the instance's retained listener: %v", err)
	}
}

func TestServiceFailureJournalRetainsCoreErrorBesideRestartChatter(t *testing.T) {
	previous := journalctlPath
	journalctlPath = filepath.Join(t.TempDir(), "journalctl")
	t.Cleanup(func() { journalctlPath = previous })
	script := `#!/bin/sh
printf '%06000d\n' 0
case "$1" in
  --namespace=qagent-cores) printf '%s\n' 'listen tcp 0.0.0.0:24120: bind: address already in use' ;;
  *) printf '%s\n' 'systemd scheduled restart' ;;
esac
`
	if err := os.WriteFile(journalctlPath, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	output := serviceFailureJournal(context.Background(), "qagent-xray@shr_0123456789abcdef.service")
	if !strings.Contains(output, "24120: bind: address already in use") || !strings.Contains(output, "systemd scheduled restart") || len(output) > 4096 {
		t.Fatalf("core failure was hidden by service-manager output: %q", output)
	}
}

func TestMihomoFirstDeployPreflightChecksTCPUDPAndInactiveSavedConfig(t *testing.T) {
	for _, transport := range []string{"tcp", "udp"} {
		t.Run(transport, func(t *testing.T) {
			var port int
			if transport == "tcp" {
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()
				port = listener.Addr().(*net.TCPAddr).Port
			} else {
				listener, err := net.ListenPacket("udp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer listener.Close()
				port = listener.LocalAddr().(*net.UDPAddr).Port
			}
			content := fmt.Sprintf("listeners: [{name: first, type: ss, listen: 127.0.0.1, port: %d}]\nrules: ['MATCH,DIRECT']\n", port)
			spec := EngineSpec{ConfigPath: filepath.Join(t.TempDir(), "config.yaml")}
			if err := os.WriteFile(spec.ConfigPath, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			if err := checkMihomoListenerPorts(spec, content, false); err == nil || !strings.Contains(err.Error(), "占用") {
				t.Fatalf("occupied %s listener was accepted: %v", transport, err)
			}
			if err := checkMihomoListenerPorts(spec, content, true); err != nil {
				t.Fatalf("active instance cannot retain its listeners: %v", err)
			}
		})
	}
}
