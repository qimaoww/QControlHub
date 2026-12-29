//go:build linux

package networkdiag

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"golang.org/x/sys/unix"
)

func percentileMS(samples []float64, pct float64) float64 {
	if len(samples) == 0 {
		return 0
	}
	sorted := slices.Clone(samples)
	slices.Sort(sorted)
	if len(sorted) == 1 {
		return sorted[0]
	}
	rank := (pct / 100.0) * float64(len(sorted)-1)
	low := int(math.Floor(rank))
	high := int(math.Ceil(rank))
	if low == high {
		return sorted[low]
	}
	frac := rank - float64(low)
	return sorted[low] + frac*(sorted[high]-sorted[low])
}

func tcpProbeCapability() core.DiagnosticTool {
	return core.DiagnosticTool{Version: "QControlHub TCP v1"}
}

func tcpProbe(ctx context.Context, c core.DiagnosticCommand) core.DiagnosticResult {
	return measureTCPProbe(ctx, c, tcpProbeRound)
}

func measureTCPProbe(ctx context.Context, c core.DiagnosticCommand, round func(context.Context, core.DiagnosticCommand, int) (core.DiagnosticResult, pingReport)) core.DiagnosticResult {
	r, report := round(ctx, c, c.Parameters.Count)
	// Confirm loss on a bounded follow-up pass unless the target already answered
	// with explicit TCP RST (refused), which proves host reachability + closed port.
	if c.TopologyPing && report.Received < report.Sent && report.Refused == 0 && completeTCPRound(r, report, c.Parameters.Count) &&
		waitPing(ctx, time.Duration(c.Parameters.IntervalMS)*time.Millisecond) {
		count := core.TopologyPingConfirmationCount(c.Parameters.Count)
		confirmed, check := round(ctx, c, count)
		complete := completeTCPRound(confirmed, check, count) && ctx.Err() == nil
		if complete || report.Received == 0 || confirmed.State == "canceled" {
			r = confirmed
			report.merge(check)
			report.VerifiedLoss = complete && report.Received == 0 && report.Refused == 0
			if complete && report.Received > 0 {
				r.State, r.Error, r.ExitCode = "succeeded", "", 0
				report.TCPStatus = "connected"
			} else if complete && report.Received == 0 && report.Refused > 0 {
				r.State, r.Error, r.ExitCode = "failed", core.DiagnosticTCPRefusedError, 1
				report.TCPStatus = "refused"
			} else if report.VerifiedLoss {
				r.State, r.Error, r.ExitCode = "succeeded", "", 0
				report.TCPStatus = "timeout"
			} else {
				report.TCPStatus = "error"
			}
		}
	}
	if ctx.Err() != nil {
		report.TCPStatus, report.VerifiedLoss = "error", false
		r.State, r.ExitCode, r.At = "canceled", 1, time.Now().UTC()
		r.Error = "测量已停止"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			r.State = "failed"
			r.Error = "测量执行超时"
		}
	}
	report.Protocol = "tcp"
	if report.Port == 0 {
		report.Port = c.Parameters.Port
	}
	if report.Sent > 0 {
		report.Loss = 100 * float64(report.Sent-report.Received) / float64(report.Sent)
	}
	if len(report.samples) > 0 {
		report.P95 = percentileMS(report.samples, 95)
	}
	if report.Sent > 0 || r.State == "succeeded" {
		r.Output, _ = json.Marshal(report)
	}
	return r
}

func completeTCPRound(r core.DiagnosticResult, report pingReport, count int) bool {
	return report.Sent == count && (r.State == "succeeded" && r.Error == "" ||
		(r.State == "failed" && r.Error == core.DiagnosticTCPRefusedError))
}

type tcpProbeOutcome struct {
	connected bool
	refused   bool
	rttMS     float64
	err       error
}

func tcpProbeRound(ctx context.Context, c core.DiagnosticCommand, count int) (core.DiagnosticResult, pingReport) {
	r := core.DiagnosticResult{ID: c.ID, State: "failed", Cleaned: true, ExitCode: -1}
	target, err := netip.ParseAddr(c.Target.Address)
	if err != nil {
		r.Error = "目标地址无效：" + err.Error()
		r.At = time.Now().UTC()
		return r, pingReport{Protocol: "tcp", Port: c.Parameters.Port, TCPStatus: "error"}
	}
	srcAddr, err := netip.ParseAddr(c.Source.Address)
	if err != nil {
		r.Error = "源地址无效：" + err.Error()
		r.At = time.Now().UTC()
		return r, pingReport{Protocol: "tcp", Port: c.Parameters.Port, TCPStatus: "error"}
	}
	network := "tcp4"
	if target.Is6() {
		network = "tcp6"
	}
	port := c.Parameters.Port
	if port <= 0 {
		port = core.DashboardProbeDefaultPort
	}
	dst := net.JoinHostPort(target.String(), strconv.Itoa(port))
	interval := time.Duration(c.Parameters.IntervalMS) * time.Millisecond
	timeout := time.Duration(c.Parameters.TimeoutMS) * time.Millisecond
	localAddr := &net.TCPAddr{IP: net.IP(srcAddr.AsSlice()), Port: 0}

	outcomes := make([]tcpProbeOutcome, count)
	var wg sync.WaitGroup
	sent := 0

	for i := 0; i < count; i++ {
		if ctx.Err() != nil {
			break
		}
		if i > 0 && !waitPing(ctx, interval) {
			break
		}
		sent++
		idx := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			probeCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			dialer := net.Dialer{
				LocalAddr: localAddr,
				Control: func(_, _ string, raw syscall.RawConn) error {
					var ctrlErr error
					if err := raw.Control(func(fd uintptr) {
						// Cap kernel SYN retries to 1 so each probe stays tightly
						// bounded by probeCtx's timeout without lingering retries.
						_ = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_SYNCNT, 1)
					}); err != nil {
						ctrlErr = err
					}
					return ctrlErr
				},
			}
			start := time.Now()
			conn, dialErr := dialer.DialContext(probeCtx, network, dst)
			elapsedMS := float64(time.Since(start)) / float64(time.Millisecond)
			if dialErr == nil {
				rttMS := readTCPHandshakeRTT(conn, elapsedMS)
				abortCloseTCP(conn)
				outcomes[idx] = tcpProbeOutcome{connected: true, rttMS: rttMS}
				return
			}
			if errors.Is(dialErr, syscall.ECONNREFUSED) {
				outcomes[idx] = tcpProbeOutcome{refused: true}
				return
			}
			var netErr net.Error
			if errors.Is(dialErr, context.DeadlineExceeded) || errors.As(dialErr, &netErr) && netErr.Timeout() {
				return
			}
			outcomes[idx] = tcpProbeOutcome{err: dialErr}
		}()
	}
	wg.Wait()
	return summarizeTCPRound(r, port, outcomes[:sent])
}

func summarizeTCPRound(r core.DiagnosticResult, port int, outcomes []tcpProbeOutcome) (core.DiagnosticResult, pingReport) {
	report := pingReport{
		Sent:     len(outcomes),
		Protocol: "tcp",
		Port:     port,
	}
	var sum, sum2 float64
	var firstLocalErr error
	for _, o := range outcomes {
		switch {
		case o.connected:
			ms := o.rttMS
			report.Received++
			report.samples = append(report.samples, ms)
			sum += ms
			sum2 += ms * ms
			if report.Received == 1 || ms < report.Min {
				report.Min = ms
			}
			if ms > report.Max {
				report.Max = ms
			}
			report.Reached = true
		case o.refused:
			report.Refused++
		case o.err != nil:
			report.Sent--
			if firstLocalErr == nil {
				firstLocalErr = o.err
			}
		}
	}
	if report.Received > 0 {
		report.Avg = sum / float64(report.Received)
		report.Stddev = math.Sqrt(math.Max(0, sum2/float64(report.Received)-report.Avg*report.Avg))
		report.P95 = percentileMS(report.samples, 95)
	}
	// A local dial failure is not a missing response. Even a simultaneous
	// timeout or successful handshake cannot validate this round's loss rate.
	if firstLocalErr != nil {
		report.TCPStatus = "error"
		r.State = "failed"
		r.Error = "TCP 探测本地失败：" + firstLocalErr.Error()
		r.ExitCode = 1
	} else if report.Received > 0 {
		report.TCPStatus = "connected"
		r.State = "succeeded"
		r.ExitCode = 0
	} else if report.Refused > 0 {
		report.TCPStatus = "refused"
		r.State = "failed"
		r.Error = core.DiagnosticTCPRefusedError
		r.ExitCode = 1
	} else {
		report.TCPStatus = "timeout"
		r.State = "succeeded"
		r.ExitCode = 0
	}
	if report.Sent > 0 {
		report.Loss = 100 * float64(report.Sent-report.Received) / float64(report.Sent)
	}
	r.At = time.Now().UTC()
	return r, report
}

func readTCPHandshakeRTT(conn net.Conn, fallbackMS float64) float64 {
	tc, ok := conn.(*net.TCPConn)
	if !ok {
		return fallbackMS
	}
	raw, err := tc.SyscallConn()
	if err != nil {
		return fallbackMS
	}
	var kernelMS float64
	_ = raw.Control(func(fd uintptr) {
		info, err := unix.GetsockoptTCPInfo(int(fd), unix.IPPROTO_TCP, unix.TCP_INFO)
		if err == nil && info != nil && info.Rtt > 0 {
			kernelMS = float64(info.Rtt) / 1000.0
		}
	})
	if kernelMS > 0 {
		return kernelMS
	}
	return fallbackMS
}

// abortCloseTCP sends immediate RST via SO_LINGER=0 so periodic probes never
// accumulate TIME_WAIT sockets on either endpoint.
func abortCloseTCP(conn net.Conn) {
	if tc, ok := conn.(*net.TCPConn); ok {
		if raw, err := tc.SyscallConn(); err == nil {
			_ = raw.Control(func(fd uintptr) {
				_ = unix.SetsockoptLinger(int(fd), unix.SOL_SOCKET, unix.SO_LINGER, &unix.Linger{Onoff: 1, Linger: 0})
			})
		}
	}
	_ = conn.Close()
}
