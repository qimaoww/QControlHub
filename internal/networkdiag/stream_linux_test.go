//go:build linux

package networkdiag

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"strings"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestIPerfStreamPreservesIncrementalAndFinalStatistics(t *testing.T) {
	var snapshots []json.RawMessage
	w := &iperfStreamWriter{publish: func(b json.RawMessage) { snapshots = append(snapshots, b) }}
	events := "{\"event\":\"start\",\"data\":{\"cookie\":\"private\",\"system_info\":\"private host\"}}\n" +
		"{\"event\":\"interval\",\"data\":{\"sum\":{\"start\":0,\"end\":1,\"bytes\":125000}}}\n" +
		"{\"event\":\"end\",\"data\":{\"sum_sent\":{\"bytes\":125123,\"bits_per_second\":1000984}}}\n"
	for i := 0; i < len(events); i += 7 {
		end := min(i+7, len(events))
		if _, err := w.Write([]byte(events[i:end])); err != nil {
			t.Fatal(err)
		}
	}
	if len(snapshots) != 3 || strings.Contains(string(w.latest), "private") {
		t.Fatalf("unsafe or missing events: %s", w.latest)
	}
	var partial, final map[string]json.RawMessage
	_ = json.Unmarshal(snapshots[1], &partial)
	_ = json.Unmarshal(w.latest, &final)
	if partial["end"] != nil || !strings.Contains(string(final["end"]), "125123") || !strings.Contains(string(final["intervals"]), "125000") {
		t.Fatal("incremental and upstream final totals were conflated")
	}
	for _, bad := range []string{"not JSON\n", `{"event":"interval","data":{"sum":` + strings.Repeat(" ", MaxOutput) + "\n"} {
		if _, err := (&iperfStreamWriter{}).Write([]byte(bad)); err == nil {
			t.Fatal("accepted malformed/oversized stream")
		}
	}
}

func TestDiagnosticStderrDrainsNoisyChild(t *testing.T) {
	// A full pipe must not turn warnings into a failed probe. Split the last
	// line at the byte limit so no fragment of a credential is retained.
	cmd := exec.Command("sh", "-c", "echo warning >&2 && cat >&2 && echo finished")
	cmd.Stdin = strings.NewReader(strings.Repeat("x", core.MaxDiagnosticStderrBytes*4))
	var stderr diagnosticStderr
	var stdout bytes.Buffer
	cmd.Stderr, cmd.Stdout = &stderr, &stdout
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if stderr.buffer.String() != "warning\n" || stdout.String() != "finished\n" {
		t.Fatalf("stderr bytes = %d, stdout = %q", stderr.buffer.Len(), stdout.String())
	}
}

func TestDiagnosticFailureMessages(t *testing.T) {
	c := core.DiagnosticCommand{Parameters: core.DiagnosticParameters{Tool: "iperf3"}}
	for _, tc := range [][2]string{{"connection refused", "TCP 控制连接"}, {"address already in use", "不会关闭已有服务"}, {"no route to host", "地址族"}, {"operation not permitted", "权限"}, {"address family not supported by protocol", "地址族不可用"}, {"cannot assign requested address", "源地址不可用"}, {"DNS resolution failed", "DNS"}, {"connection timed out", "UDP 测试"}} {
		if got := diagnosticFailure(c, "工具退出码 1", tc[0], 1); !strings.Contains(got, tc[1]) {
			t.Fatalf("%s: %s", tc[0], got)
		}
		if got := diagnosticFailure(c, "unable to connect to server", tc[0], 1); !strings.Contains(got, tc[1]) {
			t.Fatalf("specific cause %q lost: %s", tc[0], got)
		}
	}
	for _, tc := range []struct{ message, want string }{
		{"error - unable to receive parameters from client: Bad file descriptor", "iperf3 服务端未能接收客户端测速参数；请检查两端所选网卡地址、网络连通性、端口防火墙及 iperf3 版本兼容"},
		{"unable to send parameters to server", "iperf3 客户端未能向服务端发送测速参数；请检查两端所选网卡地址、网络连通性、端口防火墙及 iperf3 版本兼容"},
		{"control socket has closed unexpectedly", "iperf3 控制连接意外中断；请检查两端网络稳定性和端口防火墙"},
		{"Unable to connect to server", "iperf3 无法连接测速服务端；请检查目标端口、防火墙和两端网络连通性"},
	} {
		if got := diagnosticFailure(c, "工具退出码 1", tc.message, 1); got != tc.want {
			t.Errorf("stderr %q: %s", tc.message, got)
		}
		if got := diagnosticFailure(c, tc.message, "", 1); got != tc.want {
			t.Errorf("message %q: %s", tc.message, got)
		}
	}
	c.Parameters.Tool = "mtr"
	const other = "unable to connect to server"
	if got := diagnosticFailure(c, other, "", 1); got != other {
		t.Errorf("unrelated tool: %s", got)
	}
}
