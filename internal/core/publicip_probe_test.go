package core

import (
	"encoding/json"
	"testing"
)

func TestPublicIPProbeConfig(t *testing.T) {
	for seconds, valid := range map[uint32]bool{0: true, 59: false, 60: true, 86400: true, 86401: false} {
		cfg := PublicIPProbeConfig{Enabled: true, IntervalSeconds: seconds}
		if (cfg.Validate() == nil) != valid {
			t.Errorf("unexpected validation for interval %d", seconds)
		}
	}
	// A legacy config must not start probing, even when it supplied URLs.
	var legacy PublicIPProbeConfig
	if err := json.Unmarshal([]byte(`{"ipv4_endpoint":"https://legacy.example.test","ipv6_fallback_endpoint":"https://other.example.test","interval_seconds":300}`), &legacy); err != nil {
		t.Fatal(err)
	}
	if legacy.Enabled || legacy.InitialIP != "" {
		t.Fatal("legacy endpoint configuration enabled probing")
	}
	wire, err := json.Marshal(PublicIPProbeConfig{Enabled: true, IntervalSeconds: 300})
	if err != nil || string(wire) != `{"enabled":true,"interval_seconds":300}` {
		t.Fatalf("unexpected managed policy: %s, %v", wire, err)
	}
}
