//go:build linux

package main

import (
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestPublicIPProbeConfigFromEnvDefaultsAndOptOut(t *testing.T) {
	t.Setenv("QCH_AGENT_PUBLIC_IP_PROBE_IPV4_ENDPOINT", "https://legacy.example.test/v4")
	t.Setenv("QCH_AGENT_PUBLIC_IP_PROBE_IPV6_ENDPOINT", "https://legacy.example.test/v6")
	for value, enabled := range map[string]bool{"": true, "true": true, "false": false, "0": false} {
		t.Setenv(publicIPProbeEnabledEnv, value)
		want := core.PublicIPProbeConfig{Enabled: enabled, IntervalSeconds: 300}
		if got := publicIPProbeConfigFromEnv(5 * time.Minute); got != want {
			t.Errorf("%q: panel probe config = %+v, want %+v", value, got, want)
		}
	}
}
