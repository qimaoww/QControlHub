//go:build linux

package networkdiag

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestTCPProbeRoundConnectedAndP95(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	cmd := core.DiagnosticCommand{
		ID:           "ndg_tcp1-forward",
		TopologyPing: true,
		Source:       core.DiagnosticEndpoint{Address: "127.0.0.1"},
		Target:       core.DiagnosticEndpoint{Address: "127.0.0.1"},
		Parameters: core.DiagnosticParameters{
			Tool:       "ping",
			Protocol:   "tcp",
			Count:      4,
			IntervalMS: 20,
			TimeoutMS:  500,
			Port:       port,
		},
	}
	res := tcpProbe(context.Background(), cmd)
	if res.State != "succeeded" || res.ExitCode != 0 {
		t.Fatalf("unexpected TCP probe result: %+v", res)
	}
	var report pingReport
	if err := json.Unmarshal(res.Output, &report); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	if report.Sent != 4 || report.Received != 4 || report.Loss != 0 || !report.Reached || report.TCPStatus != "connected" {
		t.Fatalf("unexpected connected report: %+v", report)
	}
	if report.Protocol != "tcp" || report.Port != port || report.P95 < report.Min || report.P95 > report.Max {
		t.Fatalf("invalid protocol/port/p95: %+v", report)
	}
}

func TestTCPProbeRefusedDoesNotMarkReachableOrConfirm(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close() // Port now closed -> immediate RST (ECONNREFUSED)

	cmd := core.DiagnosticCommand{
		ID:           "ndg_tcp2-forward",
		TopologyPing: true,
		Source:       core.DiagnosticEndpoint{Address: "127.0.0.1"},
		Target:       core.DiagnosticEndpoint{Address: "127.0.0.1"},
		Parameters: core.DiagnosticParameters{
			Tool:       "ping",
			Protocol:   "tcp",
			Count:      3,
			IntervalMS: 20,
			TimeoutMS:  500,
			Port:       port,
		},
	}
	rounds := 0
	res := measureTCPProbe(context.Background(), cmd, func(ctx context.Context, c core.DiagnosticCommand, count int) (core.DiagnosticResult, pingReport) {
		rounds++
		return tcpProbeRound(ctx, c, count)
	})
	if rounds != 1 {
		t.Fatalf("expected 1 round on explicit RST refusal, got %d", rounds)
	}
	if res.State != "failed" || res.Error != core.DiagnosticTCPRefusedError {
		t.Fatalf("expected refused failure, got %+v", res)
	}
	var report pingReport
	if err := json.Unmarshal(res.Output, &report); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	if report.Reached || report.Received != 0 || report.Refused != 3 || report.TCPStatus != "refused" || report.Loss != 100 {
		t.Fatalf("unexpected refused report: %+v", report)
	}
}

func TestTCPProbeTimeoutRunsConfirmationRound(t *testing.T) {
	cmd := core.DiagnosticCommand{
		ID:           "ndg_tcp3-forward",
		TopologyPing: true,
		Parameters: core.DiagnosticParameters{
			Tool:       "ping",
			Protocol:   "tcp",
			Count:      5,
			IntervalMS: 10,
			TimeoutMS:  100,
			Port:       8443,
		},
	}
	calls := 0
	res := measureTCPProbe(context.Background(), cmd, func(_ context.Context, _ core.DiagnosticCommand, count int) (core.DiagnosticResult, pingReport) {
		calls++
		return core.DiagnosticResult{ID: cmd.ID, State: "succeeded", Cleaned: true, At: time.Now().UTC()}, pingReport{
			Sent:      count,
			Received:  0,
			Loss:      100,
			Protocol:  "tcp",
			Port:      8443,
			TCPStatus: "timeout",
		}
	})
	if calls != 2 {
		t.Fatalf("expected 2 rounds (primary + confirmation), got %d", calls)
	}
	var report pingReport
	if err := json.Unmarshal(res.Output, &report); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	if !report.VerifiedLoss || report.Sent != 8 || report.Received != 0 || report.TCPStatus != "timeout" {
		t.Fatalf("unexpected timeout report: %+v", report)
	}
}

func TestTCPProbeMixedLocalFailureDoesNotProveLoss(t *testing.T) {
	cmd := core.DiagnosticCommand{TopologyPing: true, Parameters: core.DiagnosticParameters{Count: 2, Protocol: "tcp", Port: 443}}
	for name, other := range map[string]tcpProbeOutcome{
		"timeout": {}, "connected": {connected: true, rttMS: 12}, "refused": {refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			rounds := 0
			result := measureTCPProbe(t.Context(), cmd, func(context.Context, core.DiagnosticCommand, int) (core.DiagnosticResult, pingReport) {
				rounds++
				return summarizeTCPRound(core.DiagnosticResult{Cleaned: true}, 443, []tcpProbeOutcome{other, {err: errors.New("bind failed")}})
			})
			var report pingReport
			if json.Unmarshal(result.Output, &report) != nil || rounds != 1 || result.State != "failed" || report.TCPStatus != "error" || report.VerifiedLoss {
				t.Fatalf("local failure counted as a network outcome: %+v, %+v, rounds=%d", result, report, rounds)
			}
		})
	}
}

func TestPercentileMS(t *testing.T) {
	got := percentileMS([]float64{10, 20, 30, 40, 50}, 95)
	if got != 48 {
		t.Fatalf("percentileMS = %v, want 48", got)
	}
	if percentileMS([]float64{12.5}, 95) != 12.5 {
		t.Fatalf("single sample percentile failed")
	}
}
