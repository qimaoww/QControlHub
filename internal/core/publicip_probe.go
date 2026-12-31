package core

import "errors"

const (
	// Retained for metrics reported by older Agents.
	PublicIPProbeSourceAgent        = "agent-config"
	PublicIPProbeSourceControlPlane = "control-plane-config"
)

// The panel never supplies a destination. InitialIP is the verified peer of
// this authenticated connection, sent only on initial policy delivery.
type PublicIPProbeConfig struct {
	Enabled         bool   `json:"enabled,omitempty"`
	IntervalSeconds uint32 `json:"interval_seconds,omitempty"`
	InitialIP       string `json:"initial_ip,omitempty"`
}

func (config PublicIPProbeConfig) Validate() error {
	if config.IntervalSeconds != 0 && (config.IntervalSeconds < 60 || config.IntervalSeconds > 24*60*60) {
		return errors.New("public IP probe interval must be between 60 and 86400 seconds")
	}
	return nil
}
