//go:build linux

package networkdiag

import (
	"context"
	"encoding/json"
	"math"
	"net"
	"os"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

type echoTestConn struct {
	net.PacketConn
	deadline time.Time
	packets  chan []byte
	target   net.Addr
	sent     []time.Time
}

func (c *echoTestConn) SetReadDeadline(deadline time.Time) error {
	c.deadline = deadline
	return nil
}

func (c *echoTestConn) ReadFrom(buf []byte) (int, net.Addr, error) {
	select {
	case <-time.After(time.Until(c.deadline)):
		return 0, nil, os.ErrDeadlineExceeded
	case b := <-c.packets:
		return copy(buf, b), c.target, nil
	}
}

func (c *echoTestConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	c.target = addr
	c.sent = append(c.sent, time.Now())
	packet := slices.Clone(b)
	packet[0] = byte(ipv4.ICMPTypeEchoReply)
	if addr.(*net.IPAddr).IP.To4() == nil {
		packet[0] = byte(ipv6.ICMPTypeEchoReply)
	}
	// #2 overtakes #1 and is duplicated; #3 arrives after its own timeout
	// but while #4 is still pending. Also inject an unrelated echo for #3.
	delays := [][]int{{350}, {30, 35}, {530}, {370}}
	for _, delay := range delays[len(c.sent)-1] {
		time.AfterFunc(time.Duration(delay)*time.Millisecond, func() { c.packets <- packet })
	}
	if len(c.sent) == 3 {
		foreign := slices.Clone(packet)
		foreign[len(foreign)-1] ^= 1
		c.packets <- foreign
	}
	return len(b), nil
}

type interruptedEchoConn struct{ echoTestConn }

func (c *interruptedEchoConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	if len(c.sent) > 0 {
		return 0, net.ErrClosed
	}
	return c.echoTestConn.WriteTo(b, addr)
}

func TestEchoKeepsSamplesAfterSocketError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		conn := &interruptedEchoConn{echoTestConn{packets: make(chan []byte, 1)}}
		cmd := core.DiagnosticCommand{Parameters: core.DiagnosticParameters{IntervalMS: 200, TimeoutMS: 500, Size: 32}}
		report, err := exchangeEchoes(t.Context(), conn, cmd, net.ParseIP("192.0.2.1"), 2)
		if err != net.ErrClosed || !report.Reached || report.Sent != 1 || report.Received != 1 || report.Avg != 350 || report.Stddev != 0 {
			t.Fatalf("partial samples lost: %+v, %v", report, err)
		}
	})
}

func TestTopologyPingCadenceAndOutOfOrderReplies(t *testing.T) {
	for _, target := range []string{"192.0.2.1", "2001:db8::1"} {
		t.Run(target, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cmd := core.DiagnosticCommand{TopologyPing: true, Parameters: core.DiagnosticParameters{Count: 4, IntervalMS: 200, TimeoutMS: 500, Size: 32}}
				conn := &echoTestConn{packets: make(chan []byte, 8)}
				start := time.Now()
				report, err := exchangeEchoes(t.Context(), conn, cmd, net.ParseIP(target), cmd.Parameters.Count)
				if err != nil || report.Sent != 4 || report.Received != 3 || report.Min != 30 || report.Max != 370 || report.Avg != 250 {
					t.Fatalf("incorrect per-packet timing: %+v, %v", report, err)
				}
				for i, at := range conn.sent {
					if at.Sub(start) != time.Duration(i*cmd.Parameters.IntervalMS)*time.Millisecond {
						t.Fatalf("packet %d sent after %s", i+1, at.Sub(start))
					}
				}
				if elapsed := time.Since(start); elapsed != 970*time.Millisecond {
					t.Fatalf("did not finish with the final reply: %s", elapsed)
				}
			})
		})
	}
}

func TestTopologyPingCanceledWhileWaitingForNextSend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		time.AfterFunc(400*time.Millisecond, cancel)
		cmd := core.DiagnosticCommand{TopologyPing: true, Parameters: core.DiagnosticParameters{IntervalMS: 500, TimeoutMS: 1000}}
		conn := &echoTestConn{packets: make(chan []byte, 8)}
		report, err := exchangeEchoes(ctx, conn, cmd, net.ParseIP("192.0.2.1"), 2)
		if err != context.Canceled || report.Sent != 1 || report.Received != 1 {
			t.Fatalf("unexpected cancellation: %+v, %v", report, err)
		}
	})
}

func TestUnreachableSequenceValidatesQuotedRequest(t *testing.T) {
	target := net.IPv4(192, 0, 2, 1)
	payload := []byte("marker")
	request := icmp.Message{Type: ipv4.ICMPTypeEcho, Body: &icmp.Echo{ID: 12, Seq: 3, Data: payload}}
	b, err := request.Marshal(nil)
	if err != nil {
		t.Fatal(err)
	}
	header := make([]byte, 20)
	header[0], header[9] = 0x45, 1
	copy(header[16:], target.To4())
	quote := append(header, b...)
	match := func(data []byte) int {
		msg := icmp.Message{Type: ipv4.ICMPTypeDestinationUnreachable, Body: &icmp.DstUnreach{Data: data}}
		return unreachableSequence(&msg, 1, 12, target, payload)
	}
	if match(quote[:28]) != 3 || match(quote) != 3 || match(quote[:27]) != 0 {
		t.Fatal("incorrect handling of a truncated echo quote")
	}
	for _, offset := range []int{9, 16, 20, 24, 28} {
		other := slices.Clone(quote)
		other[offset] ^= 1
		if match(other) != 0 {
			t.Fatalf("unrelated quote matched after changing byte %d", offset)
		}
	}
}

func TestTopologyPartialLossKeepsOriginalMissesAndWeightsReplies(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		state, message         string
		check                  pingReport
		wantSent, wantReceived int
	}{
		{"recovery", "succeeded", "", pingReport{Sent: 3, Received: 3, Min: 50, Avg: 50, Max: 50, Reached: true}, 8, 7},
		{"silence", "succeeded", "", pingReport{Sent: 3}, 8, 4},
		{"ICMP error", "failed", core.DiagnosticPingUnreachableError, pingReport{Sent: 3, Unreachable: 3}, 8, 4},
		{"socket error", "failed", "socket error", pingReport{Sent: 1}, 5, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := core.DiagnosticCommand{TopologyPing: true, Parameters: core.DiagnosticParameters{Count: 5}}
			rounds := 0
			result := measurePing(t.Context(), cmd, func(_ context.Context, _ core.DiagnosticCommand, count int) (core.DiagnosticResult, pingReport) {
				rounds++
				if rounds == 1 {
					return core.DiagnosticResult{State: "succeeded"}, pingReport{Sent: 5, Received: 4, Min: 10, Avg: 20, Max: 30, Stddev: 10, Reached: true}
				}
				if count != 3 {
					t.Fatalf("confirmation count: %d", count)
				}
				return core.DiagnosticResult{State: tc.state, Error: tc.message}, tc.check
			})
			var got pingReport
			if err := json.Unmarshal(result.Output, &got); err != nil {
				t.Fatal(err)
			}
			if rounds != 2 || result.State != "succeeded" || !got.Reached || got.VerifiedLoss || got.Sent != tc.wantSent || got.Received != tc.wantReceived || got.Loss != 100*float64(tc.wantSent-tc.wantReceived)/float64(tc.wantSent) {
				t.Fatalf("invalid aggregate: %+v, result: %s", got, result.State)
			}
			wantAvg, wantStddev := 20.0, 10.0
			if tc.check.Received > 0 {
				wantAvg = 230.0 / 7
				wantStddev = math.Sqrt(9500.0/7 - wantAvg*wantAvg)
			}
			if math.Abs(got.Avg-wantAvg) > 1e-9 || math.Abs(got.Stddev-wantStddev) > 1e-9 || got.Min != 10 || got.Max != max(30, tc.check.Max) {
				t.Fatalf("incorrect pooled RTT: %+v", got)
			}
		})
	}
}

func TestTopologyPingDeadlineDuringLossCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		cmd := core.DiagnosticCommand{TopologyPing: true, Parameters: core.DiagnosticParameters{Count: 5, IntervalMS: 200}}
		rounds := 0
		result := measurePing(ctx, cmd, func(_ context.Context, _ core.DiagnosticCommand, count int) (core.DiagnosticResult, pingReport) {
			rounds++
			return core.DiagnosticResult{State: "succeeded"}, pingReport{Sent: count}
		})
		if result.State != "failed" || result.Error != "测量执行超时" || rounds != 1 {
			t.Fatalf("deadline did not stop confirmation: %+v, %d", result, rounds)
		}
	})
}
