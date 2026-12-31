//go:build linux

package main

import (
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const publicIPProbeEnabledEnv = "QCH_AGENT_PUBLIC_IP_PROBE_ENABLED"

func publicIPProbeConfigFromEnv(interval time.Duration) core.PublicIPProbeConfig {
	return core.PublicIPProbeConfig{
		Enabled:         envBool(publicIPProbeEnabledEnv, true),
		IntervalSeconds: uint32(interval / time.Second),
	}
}
