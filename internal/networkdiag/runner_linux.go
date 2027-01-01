//go:build linux

// Package networkdiag executes a closed set of bounded node diagnostics.
package networkdiag

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"
	"github.com/qimaoww/qcontrolhub/internal/core"
	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

const MaxOutput = 512 << 10
const NextTracePath = "/usr/local/lib/qagent/network-tools/nexttrace"

// Capabilities never return credentials or local database paths.
func Capabilities(ctx context.Context) core.DiagnosticCapabilities {
	c := core.DiagnosticCapabilities{Tools: map[string]core.DiagnosticTool{}, Providers: map[string]string{}, Addresses: []string{}}
	c.Tools["ping"] = pingCapability()
	c.Tools["tcp_probe"] = tcpProbeCapability()
	c.Tools["nexttrace"] = nextTraceCapability(ctx)
	for name, path := range map[string]string{"iperf3": "iperf3"} {
		b, e := probeDiagnosticCommand(ctx, path, "--version")
		t := core.DiagnosticTool{}
		switch {
		case e != nil:
			switch {
			case errors.Is(e, exec.ErrNotFound), errors.Is(e, os.ErrNotExist):
				t.AutoInstall = os.Geteuid() == 0
				t.Error = diagnosticToolName(name) + " 未安装"
				if !t.AutoInstall {
					t.Error += "，Agent 无安装权限；请管理员以 root 准备依赖"
				}
			case errors.Is(e, os.ErrPermission):
				t.Error = diagnosticToolName(name) + " 无执行权限；请节点管理员检查工具权限"
			case errors.Is(e, context.Canceled):
				t.Error = diagnosticToolName(name) + " 版本检测已取消"
			case errors.Is(e, context.DeadlineExceeded):
				t.Error = diagnosticToolName(name) + " 版本检测超时"
			default:
				detail := core.DiagnosticText(redactProviderSecrets(string(b)).(string))
				if len(detail) > 512 {
					detail = detail[:512]
				}
				t.Error = fmt.Sprintf("%s 版本检测失败（%s）", diagnosticToolName(name), core.DiagnosticText(e.Error()))
				if strings.TrimSpace(detail) != "" {
					t.Error += "：" + strings.TrimSpace(detail)
				}
			}
		default:
			t.Version = strings.Split(strings.TrimSpace(string(b)), "\n")[0]
		}
		if name == "iperf3" && t.Error == "" {
			help, e := probeDiagnosticCommand(ctx, path, "--help")
			if e != nil {
				t.Error = fmt.Sprintf("iperf3 选项检测失败：%s", core.DiagnosticText(e.Error()))
			}
			t.Reverse = e == nil && strings.Contains(string(help), "--reverse")
			for _, flag := range []string{"--idle-timeout", "--server-bitrate-limit", "--connect-timeout", "--get-server-output", "--json-stream", "--forceflush"} {
				if e == nil && !strings.Contains(string(help), flag) {
					t.Error = "iperf3 版本不兼容，缺少 " + flag + "；请节点管理员升级至支持该选项的版本（已验证 3.20）"
					break
				}
			}
		}
		c.Tools[name] = t
	}
	for _, p := range []string{"NextTrace-API", "IP.SB", "IPAPI.com", "IPInfo", "IPInsight", "disable-geoip", "DN42"} {
		c.Providers[p] = ""
	}
	c.Providers["ipdb.one"] = "节点未配置 API ID 和密钥"
	if os.Getenv("IPDBONE_API_ID") != "" && os.Getenv("IPDBONE_API_KEY") != "" {
		c.Providers["ipdb.one"] = ""
	}
	c.Providers["IPInfoLocal"] = "节点未配置可读本地数据库"
	for _, p := range localDatabasePaths() {
		if f, e := maxminddb.Open(p); e == nil {
			f.Close()
			c.Providers["IPInfoLocal"] = ""
			break
		}
	}
	c.Providers["chunzhen"] = "本地查询服务不可用"
	endpoint := os.Getenv("NEXTTRACE_CHUNZHENURL")
	if endpoint == "" {
		endpoint = "http://127.0.0.1:2060"
	}
	if endpoint != "" {
		c.Providers["chunzhen"] = "本地查询服务不可用"
		if u, e := url.Parse(endpoint); e == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" {
			values := u.Query()
			values.Set("ip", "1.1.1.1")
			u.RawQuery = values.Encode()
			local, cancel := context.WithTimeout(ctx, time.Second)
			request, e := http.NewRequestWithContext(local, http.MethodGet, u.String(), nil)
			if e == nil {
				client := http.Client{Timeout: time.Second}
				response, e := client.Do(request)
				if e == nil {
					var record map[string]json.RawMessage
					if response.StatusCode == 200 && json.NewDecoder(io.LimitReader(response.Body, 65536)).Decode(&record) == nil && len(record["1.1.1.1"]) > 0 {
						c.Providers["chunzhen"] = ""
					}
					response.Body.Close()
				}
			}
			cancel()
		}
	}
	interfaces, _ := net.Interfaces()
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addresses, _ := iface.Addrs()
		for _, a := range addresses {
			ip, _, e := net.ParseCIDR(a.String())
			if e != nil {
				continue
			}
			s := ip.String()
			if _, e := core.DiagnosticAddress(s); e == nil {
				c.Addresses = append(c.Addresses, s)
			}
		}
	}
	return c
}

// Like NextTrace, ping is usable when either address family can open its
// real ICMP backend. An unavailable family is not a permission denial.
func pingCapability() core.DiagnosticTool {
	var failures []error
	for _, backend := range []struct{ network, address, family string }{
		{"ip4:icmp", "0.0.0.0", "IPv4"}, {"ip6:ipv6-icmp", "::", "IPv6"},
	} {
		conn, err := icmp.ListenPacket(backend.network, backend.address)
		if err == nil {
			conn.Close()
			return core.DiagnosticTool{Version: "QControlHub ICMP v1"}
		}
		failures = append(failures, fmt.Errorf("%s: %w", backend.family, err))
	}
	if rawSocketDenied(failures[0]) && rawSocketDenied(failures[1]) {
		return core.DiagnosticTool{Error: "ICMP 原始套接字检测被拒绝（" + rawSocketFamilyDenials(failures[0], failures[1]) + "）；" + rawSocketRecovery}
	}
	return core.DiagnosticTool{Error: fmt.Sprintf("ICMP 套接字检测失败（%v；%v）", failures[0], failures[1])}
}

func diagnosticProcessEnvironment() []string {
	environment := []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C", "HOME=/nonexistent", "NO_COLOR=1"}
	for _, key := range []string{"NEXTTRACE_TOKEN", "NEXTTRACE_API_V4_TOKEN", "NEXTTRACE_IPINFO_TOKEN", "NEXTTRACE_IPINSIGHT_TOKEN", "NEXTTRACE_IPINFOLOCALPATH", "NEXTTRACE_CHUNZHENURL", "IPDBONE_BASE_URL", "IPDBONE_API_ID", "IPDBONE_API_KEY"} {
		if v := os.Getenv(key); v != "" {
			environment = append(environment, key+"="+v)
		}
	}
	return environment
}

// Probe output, duration and descendants are bounded independently of heartbeat
// delivery. The same process identity and environment execute the real tool.
func probeDiagnosticCommand(ctx context.Context, path string, args ...string) ([]byte, error) {
	local, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(local, path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 100 * time.Millisecond
	cmd.Env = diagnosticProcessEnvironment()
	output := &limitedBuffer{limit: 64 << 10}
	cmd.Stdout, cmd.Stderr = output, output
	err := cmd.Run()
	if errors.Is(err, exec.ErrWaitDelay) && cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if local.Err() != nil {
		err = local.Err()
	}
	return output.b.Bytes(), err
}

type limitedBuffer struct {
	b     bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if b.b.Len()+n > b.limit {
		return 0, errors.New("诊断输出超过限制")
	}
	return b.b.Write(p)
}

// Keep a bounded prefix of stderr while continuing to drain the child pipe.
// Returning a write error here can terminate an otherwise healthy long MTR.
type diagnosticStderr struct {
	buffer    bytes.Buffer
	truncated bool
}

func (w *diagnosticStderr) Write(p []byte) (int, error) {
	if !w.truncated {
		available := core.MaxDiagnosticStderrBytes - w.buffer.Len()
		w.buffer.Write(p[:min(len(p), available)])
		if len(p) > available {
			// Drop the incomplete line as it may contain part of a provider token.
			w.buffer.Truncate(bytes.LastIndexByte(w.buffer.Bytes(), '\n') + 1)
			w.truncated = true
		}
	}
	return len(p), nil
}

func Args(c core.DiagnosticCommand) (string, []string, error) {
	a, e := core.DiagnosticAddress(c.Target.Address)
	if e != nil {
		return "", nil, e
	}
	s, e := core.DiagnosticAddress(c.Source.Address)
	if e != nil || s.Is6() != a.Is6() {
		return "", nil, errors.New("两端地址族不一致")
	}
	p := c.Parameters
	if e = p.Validate(a.Is6()); e != nil {
		return "", nil, e
	}
	if c.Role != "probe" && c.Role != "server" && c.Role != "client" {
		return "", nil, errors.New("无效执行角色")
	}
	family := "-4"
	if a.Is6() {
		family = "-6"
	}
	n := strconv.Itoa
	if p.Tool == "iperf3" {
		if c.ByteLimit < 0 || c.ByteLimit > p.TrafficReservation()/2 {
			return "", nil, errors.New("共享测速流量预算无效")
		}
		args := []string{family, "--json", "--bind", s.String(), "--port", n(p.Port)}
		if c.Role == "server" {
			args = append(args, "--server", "--one-off", "--idle-timeout", "10")
			rate := p.Bandwidth
			if rate == 0 && p.Protocol == "udp" {
				rate = 1000000
			}
			if rate > 0 {
				args = append(args, "--server-bitrate-limit", strconv.FormatInt(rate*int64(p.Streams)*2, 10))
			}
			return "iperf3", args, nil
		}
		args = append(args, "--client", a.String(), "--parallel", n(p.Streams), "--length", n(p.Size), "--connect-timeout", "5000", "--get-server-output", "--json-stream", "--forceflush", "--interval", "1")
		if p.Reverse {
			args = append(args, "--reverse")
		}
		if c.ByteLimit > 0 {
			args = append(args, "--bytes", strconv.FormatInt(c.ByteLimit, 10))
		} else {
			args = append(args, "--time", n(p.Duration))
		}
		if p.Bandwidth > 0 {
			args = append(args, "--bitrate", strconv.FormatInt(p.Bandwidth, 10))
		}
		if p.Protocol == "udp" {
			args = append(args, "--udp")
		}
		return "iperf3", args, nil
	}
	if p.Tool == "ping" {
		return "", nil, nil
	}
	path, err := os.Executable()
	if err != nil {
		return "", nil, fmt.Errorf("无法定位 Agent 执行文件：%w", err)
	}
	return path, []string{"network-trace-stream"}, nil
}

// runProcess uses a process group and a parent-death signal. A killed or
// re-executed Agent cannot leave a listening server behind. Cancellation is
// independent of taskLifecycleMu and WSS result delivery.
func runProcess(ctx context.Context, c core.DiagnosticCommand, ready func(), launched func(int) error, progress ...func(json.RawMessage)) core.DiagnosticResult {
	r := core.DiagnosticResult{ID: c.ID, State: "failed", Cleaned: true, At: time.Now().UTC(), ExitCode: -1}
	path, args, err := Args(c)
	if err != nil {
		r.Error = err.Error()
		return r
	}
	if c.Parameters.Tool == "ping" {
		if c.Parameters.Protocol == "tcp" {
			return tcpProbe(ctx, c)
		}
		return ping(ctx, c)
	}
	streaming := c.Parameters.Tool == "traceroute" || c.Parameters.Tool == "mtr"

	cmd := exec.CommandContext(ctx, path, args...)
	if streaming {
		body, _ := json.Marshal(c)
		cmd.Stdin = bytes.NewReader(body)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	// Inherit only operator-supplied NextTrace settings. Disable implicit loops,
	// proxy inheritance and interactive token discovery.
	cmd.Env = diagnosticProcessEnvironment()
	out := &limitedBuffer{limit: MaxOutput}
	stderr := &diagnosticStderr{}
	cmd.Stdout = out
	stream := &snapshotWriter{}
	if streaming {
		if len(progress) > 0 {
			stream.publish = progress[0]
		}
		cmd.Stdout = stream
	}
	iperfStream := &iperfStreamWriter{}
	if c.Parameters.Tool == "iperf3" && c.Role == "client" {
		if len(progress) > 0 {
			iperfStream.publish = progress[0]
		}
		cmd.Stdout = iperfStream
	}
	cmd.Stderr = stderr
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	cmd.WaitDelay = 2 * time.Second
	if err = cmd.Start(); err != nil {
		r.Error = diagnosticToolName(c.Parameters.Tool) + " 启动失败：" + err.Error()
		return r
	}
	if err = launched(cmd.Process.Pid); err != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
		r.Error = "无法持久保存进程归属"
		return r
	}
	done := make(chan error, 1)
	processDone := make(chan struct{})
	var durationEnded atomic.Bool
	go func() { err := cmd.Wait(); close(processDone); done <- err }()
	// A shared full-speed test ends on its byte allowance or wall-clock bound.
	// SIGINT lets iperf3 write its genuine partial/final JSON statistics. This
	// timer is local and independent of the browser/control-plane connection.
	if c.Role == "client" && c.ByteLimit > 0 {
		timer := time.AfterFunc(time.Duration(c.Parameters.Duration)*time.Second, func() {
			select {
			case <-processDone:
				return
			default:
			}
			durationEnded.Store(true)
			_ = cmd.Process.Signal(syscall.SIGINT)
			grace := time.NewTimer(2 * time.Second)
			defer grace.Stop()
			select {
			case <-processDone:
				return
			case <-grace.C:
				_ = cmd.Process.Kill()
			}
		})
		defer timer.Stop()
	}
	if c.Role == "server" {
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
	waitReady:
		for {
			select {
			case err = <-done:
				r.Error = "测速服务端在就绪前退出"
				goto finished
			case <-ticker.C:
				if ownsListener(cmd.Process.Pid, c.Parameters.Port) {
					ready()
					break waitReady
				}
			case <-timer.C:
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				err = <-done
				r.Error = "测速服务端就绪超时"
				goto finished
			case <-ctx.Done():
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				err = <-done
				goto finished
			}
		}
	}
	err = <-done
finished:
	// Wait has reaped this exact child. Never kill by name or by a reused PID.
	r.ExitCode = cmd.ProcessState.ExitCode()
	r.Stderr = core.DiagnosticText(stderr.buffer.String())
	for _, key := range []string{"NEXTTRACE_TOKEN", "NEXTTRACE_API_V4_TOKEN", "NEXTTRACE_IPINFO_TOKEN", "NEXTTRACE_IPINSIGHT_TOKEN", "IPDBONE_API_ID", "IPDBONE_API_KEY"} {
		if secret := os.Getenv(key); secret != "" {
			r.Stderr = strings.ReplaceAll(r.Stderr, secret, "[redacted]")
		}
	}
	// Sanitizing control characters or redacting short tokens can expand text.
	if len(r.Stderr) > core.MaxDiagnosticStderrBytes {
		prefix := r.Stderr[:core.MaxDiagnosticStderrBytes]
		r.Stderr = prefix[:strings.LastIndexByte(prefix, '\n')+1]
	}
	if len(iperfStream.latest) > 0 {
		out.b.Write(iperfStream.latest)
	}
	if streaming && len(stream.latest) > 0 {
		out.b.Write(stream.latest)
	}
	if durationEnded.Load() && ctx.Err() == nil && c.Parameters.Tool == "iperf3" && json.Valid(out.b.Bytes()) {
		var report map[string]json.RawMessage
		_ = json.Unmarshal(out.b.Bytes(), &report)
		var end map[string]json.RawMessage
		_ = json.Unmarshal(report["end"], &end)
		var message string
		_ = json.Unmarshal(report["error"], &message)
		if (len(end["sum_sent"]) > 0 || len(end["sum_received"]) > 0 || len(end["sum"]) > 0) && (message == "" || strings.Contains(message, "interrupt")) {
			delete(report, "error")
			report["limit_reason"] = json.RawMessage(`"duration"`)
			body, _ := json.Marshal(report)
			out.b.Reset()
			out.b.Write(body)
			err = nil
		}
	}
	if json.Valid(out.b.Bytes()) {
		r.Output = append(json.RawMessage(nil), out.b.Bytes()...)
		var decoded any
		if json.Unmarshal(r.Output, &decoded) == nil {
			r.Output, _ = json.Marshal(redactProviderSecrets(core.RedactDiagnosticValue(decoded)))
		}
		if c.Parameters.Tool == "iperf3" {
			var report struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(r.Output, &report) == nil && report.Error != "" {
				r.Error = core.DiagnosticText(report.Error)
			}
		}
		if c.Parameters.Tool == "mtr" {
			var report struct {
				Schema int             `json:"schema_version"`
				Stats  json.RawMessage `json:"stats"`
			}
			if json.Unmarshal(r.Output, &report) != nil || report.Schema != 1 || len(report.Stats) == 0 {
				r.Error = "NextTrace MTR 输出契约不兼容"
			}
		}
		if c.Parameters.Tool == "traceroute" {
			var report map[string]json.RawMessage
			_ = json.Unmarshal(r.Output, &report)
			if _, ok := report["Hops"]; !ok {
				r.Error = "NextTrace 路由输出契约不兼容"
			}
		}
	} else if out.b.Len() > 0 {
		r.Error = "工具输出不符合 JSON 契约"
	}
	if err != nil {
		if r.Error == "" {
			r.Error = fmt.Sprintf("工具退出码 %d", r.ExitCode)
		}
	} else if c.Parameters.Tool == "iperf3" && c.Role == "client" && iperfStream.report["end"] == nil {
		r.Error = "iperf3 未返回完整结束结果"
	} else if streaming && (len(stream.latest) == 0 || stream.partial) {
		r.Error = "NextTrace 未返回完整结束结果"
	} else if r.Error == "" {
		r.State = "succeeded"
	}
	if ctx.Err() != nil {
		r.State = "canceled"
		r.Error = "测量已停止"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			r.State = "failed"
			r.Error = "测量执行超时"
		}
	}
	if r.Error != "" && ctx.Err() == nil {
		r.Error = diagnosticFailure(c, r.Error, r.Stderr, r.ExitCode)
	}
	r.At = time.Now().UTC()
	return r
}

func diagnosticToolName(tool string) string {
	switch tool {
	case "nexttrace", "traceroute":
		return "NextTrace"
	case "mtr":
		return "NextTrace MTR"
	case "iperf3":
		return "iperf3"
	default:
		return "Ping"
	}
}

// Summarize known failures without guessing reachability from a silent UDP
// probe. Bounded, redacted tool diagnostics remain available separately.
func diagnosticFailure(c core.DiagnosticCommand, message, stderr string, exit int) string {
	text := strings.ToLower(message + "\n" + stderr)
	name := diagnosticToolName(c.Parameters.Tool)
	switch {
	case strings.Contains(text, "connection refused"):
		return name + " 连接被拒绝；请确认目标服务端、端口和防火墙允许 TCP 控制连接"
	case strings.Contains(text, "address already in use"):
		return name + " 端口已被占用；请选择其他已授权端口，不会关闭已有服务"
	case strings.Contains(text, "address family not supported"):
		return name + " 所选地址族不可用；请检查 Agent 的地址族限制和节点 IPv4/IPv6 配置"
	case strings.Contains(text, "cannot assign requested address"):
		return name + " 源地址不可用；请确认该地址仍分配给所选节点"
	case strings.Contains(text, "network is unreachable"), strings.Contains(text, "no route to host"):
		return name + " 无法连接目标网络；请检查所选地址族、节点路由和网络连通性"
	case strings.Contains(text, "permission denied"), strings.Contains(text, "operation not permitted"):
		if (c.Parameters.Tool == "traceroute" || c.Parameters.Tool == "mtr") && strings.Contains(text, "icmp_socket") {
			return name + " 测量子进程原始套接字检测被拒绝；" + rawSocketRecovery
		}
		return name + " 权限不足；请节点管理员检查 Agent 的执行权限和原始套接字能力"
	case strings.Contains(text, "dns resolution failed"), strings.Contains(text, "no such host"):
		return name + " 域名解析失败；请检查节点 DNS 和查询服务网络，已获得的探测结果仍会保留"
	case c.Parameters.Tool == "iperf3" && (strings.Contains(text, "timed out") || strings.Contains(text, "timeout")):
		return "iperf3 连接或测试超时；请检查目标端口和 TCP 控制连接，UDP 测试也需要该连接"
	case c.Parameters.Tool == "iperf3" && strings.Contains(text, "unable to receive parameters from client"):
		return "iperf3 服务端未能接收客户端测速参数；请检查两端所选网卡地址、网络连通性、端口防火墙及 iperf3 版本兼容"
	case c.Parameters.Tool == "iperf3" && strings.Contains(text, "unable to send parameters to server"):
		return "iperf3 客户端未能向服务端发送测速参数；请检查两端所选网卡地址、网络连通性、端口防火墙及 iperf3 版本兼容"
	case c.Parameters.Tool == "iperf3" && strings.Contains(text, "control socket has closed unexpectedly"):
		return "iperf3 控制连接意外中断；请检查两端网络稳定性和端口防火墙"
	case c.Parameters.Tool == "iperf3" && strings.Contains(text, "unable to connect to server"):
		return "iperf3 无法连接测速服务端；请检查目标端口、防火墙和两端网络连通性"
	case strings.HasPrefix(message, "工具退出码 "):
		return fmt.Sprintf("%s 执行失败（退出码 %d）；请展开工具诊断查看详情", name, exit)
	default:
		return message
	}
}

// Check the child's own socket inode, without consuming an iperf one-off
// control connection or confusing another process's listener with readiness.
func ownsListener(pid, port int) bool {
	fds, _ := filepath.Glob(fmt.Sprintf("/proc/%d/fd/*", pid))
	sockets := map[string]bool{}
	for _, f := range fds {
		link, _ := os.Readlink(f)
		if strings.HasPrefix(link, "socket:[") {
			sockets[strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")] = true
		}
	}
	for _, name := range []string{"tcp", "tcp6"} {
		b, _ := os.ReadFile("/proc/net/" + name)
		for _, line := range strings.Split(string(b), "\n") {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" || !sockets[f[9]] {
				continue
			}
			parts := strings.Split(f[1], ":")
			p, _ := strconv.ParseInt(parts[len(parts)-1], 16, 32)
			if int(p) == port {
				return true
			}
		}
	}
	return false
}

type pingReport struct {
	Sent         int       `json:"sent"`
	Received     int       `json:"received"`
	Loss         float64   `json:"loss_percent"`
	Min          float64   `json:"min_ms"`
	Avg          float64   `json:"avg_ms"`
	Max          float64   `json:"max_ms"`
	P95          float64   `json:"p95_ms,omitempty"`
	Stddev       float64   `json:"stdev_ms"`
	Reached      bool      `json:"reached"`
	Unreachable  int       `json:"unreachable"`
	Refused      int       `json:"refused,omitempty"`
	Protocol     string    `json:"protocol,omitempty"`
	Port         int       `json:"port,omitempty"`
	TCPStatus    string    `json:"tcp_status,omitempty"`
	VerifiedLoss bool      `json:"verified_loss,omitempty"`
	samples      []float64 `json:"-"`
}

func ping(ctx context.Context, c core.DiagnosticCommand) core.DiagnosticResult {
	return measurePing(ctx, c, pingRound)
}

func measurePing(ctx context.Context, c core.DiagnosticCommand, round func(context.Context, core.DiagnosticCommand, int) (core.DiagnosticResult, pingReport)) core.DiagnosticResult {
	r, report := round(ctx, c, c.Parameters.Count)
	// Space the check away from the last packet, even after an immediate ICMP
	// error. A partial first round is evidence too: never replace it with a retry.
	if c.TopologyPing && report.Received < report.Sent && completePingRound(r, report, c.Parameters.Count) &&
		waitPing(ctx, time.Duration(c.Parameters.IntervalMS)*time.Millisecond) {
		count := core.TopologyPingConfirmationCount(c.Parameters.Count)
		confirmed, check := round(ctx, c, count)
		complete := completePingRound(confirmed, check, count) && ctx.Err() == nil
		// On local retry failure keep a complete first measurement with echoes;
		// a zero-reply first round alone cannot prove a total outage.
		if complete || report.Received == 0 || confirmed.State == "canceled" {
			r = confirmed
			report.merge(check)
			report.VerifiedLoss = complete && report.Received == 0
			if complete && report.Received > 0 {
				r.State, r.Error, r.ExitCode = "succeeded", "", 0
			}
		}
	}
	if ctx.Err() != nil {
		r.State, r.ExitCode, r.At = "canceled", 1, time.Now().UTC()
		r.Error = "测量已停止"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			r.State = "failed"
			r.Error = "测量执行超时"
		}
	}
	if report.Sent > 0 {
		report.Loss = 100 * float64(report.Sent-report.Received) / float64(report.Sent)
	}
	if report.Protocol == "" {
		report.Protocol = "icmp"
	}
	if len(report.samples) > 0 {
		report.P95 = percentileMS(report.samples, 95)
	}
	if report.Sent > 0 || r.State == "succeeded" {
		r.Output, _ = json.Marshal(report)
	}
	return r
}

func waitPing(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

func completePingRound(r core.DiagnosticResult, report pingReport, count int) bool {
	return report.Sent == count && (r.State == "succeeded" ||
		r.State == "failed" && r.Error == core.DiagnosticPingUnreachableError)
}

// Pool RTT distributions by replies, not by rounds. Both rounds contribute
// all transmitted packets to loss, including the first round's misses.
func (p *pingReport) merge(other pingReport) {
	p.Sent += other.Sent
	p.Unreachable += other.Unreachable
	p.Refused += other.Refused
	if len(other.samples) > 0 {
		p.samples = append(p.samples, other.samples...)
	}
	if other.Received == 0 {
		return
	}
	if p.Received == 0 {
		p.Min, p.Max = other.Min, other.Max
	} else {
		p.Min, p.Max = min(p.Min, other.Min), max(p.Max, other.Max)
	}
	weight := float64(other.Received) / float64(p.Received+other.Received)
	delta := other.Avg - p.Avg
	variance := (1-weight)*p.Stddev*p.Stddev + weight*other.Stddev*other.Stddev + weight*(1-weight)*delta*delta
	p.Avg += weight * delta
	p.Stddev = math.Sqrt(variance)
	p.Received += other.Received
	p.Reached = true
	if len(p.samples) > 0 {
		p.P95 = percentileMS(p.samples, 95)
	}
}

func pingRound(ctx context.Context, c core.DiagnosticCommand, count int) (core.DiagnosticResult, pingReport) {
	r := core.DiagnosticResult{ID: c.ID, State: "failed", Cleaned: true, ExitCode: -1}
	target, _ := core.DiagnosticAddress(c.Target.Address)
	network := "ip4:icmp"
	if target.Is6() {
		network = "ip6:ipv6-icmp"
	}
	conn, err := icmp.ListenPacket(network, c.Source.Address)
	if err != nil {
		r.Error = "ICMP 套接字创建失败：" + err.Error()
		return r, pingReport{}
	}
	defer conn.Close()
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()
	report, err := exchangeEchoes(ctx, conn, c, net.IP(target.AsSlice()), count)
	if err == nil && report.Unreachable > 0 && report.Received == 0 {
		err = errors.New(core.DiagnosticPingUnreachableError)
	}
	r.State = "succeeded"
	r.ExitCode = 0
	if err != nil {
		r.State = "failed"
		r.Error = err.Error()
		r.ExitCode = 1
	}
	r.At = time.Now().UTC()
	return r, report
}

// Topology pings run at the configured cadence even if earlier probes are
// still in flight. A single reader owns the per-sequence deadlines and RTTs.
func exchangeEchoes(ctx context.Context, conn net.PacketConn, c core.DiagnosticCommand, target net.IP, count int) (pingReport, error) {
	protocol, requestType, replyType := 1, icmp.Type(ipv4.ICMPTypeEcho), icmp.Type(ipv4.ICMPTypeEchoReply)
	if target.To4() == nil {
		protocol, requestType, replyType = 58, ipv6.ICMPTypeEchoRequest, ipv6.ICMPTypeEchoReply
	}
	p := c.Parameters
	interval := time.Duration(p.IntervalMS) * time.Millisecond
	timeout := time.Duration(p.TimeoutMS) * time.Millisecond
	// Distinguish parallel commands and late replies from the first round,
	// even if the kernel delivers them to a socket with the same 16-bit ID.
	marker := make([]byte, 2+p.Size)
	if _, err := rand.Read(marker); err != nil {
		return pingReport{}, errors.New("无法分配 ICMP 标识")
	}
	id, payload := int(binary.BigEndian.Uint16(marker)), marker[2:]
	buf := make([]byte, 65536)
	pending := make(map[int]time.Time)
	var report pingReport
	var nextSend time.Time
	var sum, sum2 float64
	for ctx.Err() == nil {
		now := time.Now()
		var wake time.Time
		for seq, start := range pending {
			deadline := start.Add(timeout)
			if !now.Before(deadline) {
				delete(pending, seq)
			} else if wake.IsZero() || deadline.Before(wake) {
				wake = deadline
			}
		}
		if report.Sent < count && (c.TopologyPing || len(pending) == 0) {
			if !now.Before(nextSend) {
				seq := report.Sent + 1
				msg := icmp.Message{Type: requestType, Body: &icmp.Echo{ID: id, Seq: seq, Data: payload}}
				packet, err := msg.Marshal(nil)
				if err != nil {
					return report, err
				}
				start := time.Now()
				if _, err := conn.WriteTo(packet, &net.IPAddr{IP: target}); err != nil {
					return report, err
				}
				report.Sent++
				pending[seq] = start
				nextSend = start.Add(interval)
				continue
			}
			if wake.IsZero() || nextSend.Before(wake) {
				wake = nextSend
			}
		}
		if wake.IsZero() {
			break
		}
		if len(pending) == 0 {
			waitPing(ctx, time.Until(wake))
			continue
		}
		if err := conn.SetReadDeadline(wake); err != nil {
			return report, err
		}
		n, peer, err := conn.ReadFrom(buf)
		at := time.Now()
		if errors.Is(err, os.ErrDeadlineExceeded) {
			continue
		}
		if err != nil {
			return report, err
		}
		reply, err := icmp.ParseMessage(protocol, buf[:n])
		if err != nil {
			continue
		}
		var seq int
		if reply.Type == replyType {
			ip, ok := peer.(*net.IPAddr)
			echo, isEcho := reply.Body.(*icmp.Echo)
			if !ok || !ip.IP.Equal(target) || reply.Code != 0 || !isEcho || echo.ID != id || !bytes.Equal(echo.Data, payload) {
				continue
			}
			seq = echo.Seq
		} else {
			seq = unreachableSequence(reply, protocol, id, target, payload)
		}
		start, ok := pending[seq]
		if !ok || !at.Before(start.Add(timeout)) {
			continue
		}
		delete(pending, seq)
		if reply.Type != replyType {
			report.Unreachable++
			continue
		}
		ms := float64(at.Sub(start)) / float64(time.Millisecond)
		report.Received++
		report.samples = append(report.samples, ms)
		sum += ms
		sum2 += ms * ms
		if report.Received == 1 || ms < report.Min {
			report.Min = ms
		}
		report.Max = max(report.Max, ms)
		// Preserve completed samples even if a later socket operation fails.
		report.Reached = true
		report.Avg = sum / float64(report.Received)
		report.Stddev = math.Sqrt(math.Max(0, sum2/float64(report.Received)-report.Avg*report.Avg))
		report.P95 = percentileMS(report.samples, 95)
	}
	return report, ctx.Err()
}

// Manager persists admission before execution and terminal results before
// delivery. Replayed commands, including across an Agent restart, never run
// twice. An incomplete journal entry after restart is a failed measurement.
type Manager struct {
	topologyReady chan struct{}
	Prepare       func(context.Context, string) error
	mu            sync.Mutex
	path          string
	entries       map[string]*entry
	life          *sync.Mutex
	ctx           context.Context
	lock          *os.File
	wg            sync.WaitGroup
}

const diagnosticJournalLimit = 128

var errDiagnosticJournalFull = errors.New("诊断执行记录已满，请稍后重试")

type entry struct {
	TopologyAcknowledged bool                   `json:"topology_acknowledged,omitempty"`
	BootID               string                 `json:"boot_id,omitempty"`
	PID                  int                    `json:"pid,omitempty"`
	ProcessStart         string                 `json:"process_start,omitempty"`
	Command              core.DiagnosticCommand `json:"command"`
	Result               core.DiagnosticResult  `json:"result"`
	cancel               context.CancelFunc
	renewed              time.Time
}

func New(ctx context.Context, path string, life *sync.Mutex) (*Manager, error) {
	m := &Manager{path: path, entries: map[string]*entry{}, life: life, ctx: ctx, topologyReady: make(chan struct{}, 1)}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(path) {
		return nil, errors.New("诊断状态路径必须是绝对路径")
	}
	parent, err := os.Lstat(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	owner, okOwner := parent.Sys().(*syscall.Stat_t)
	if !parent.IsDir() || parent.Mode()&os.ModeSymlink != 0 || parent.Mode().Perm()&0022 != 0 || !okOwner || owner.Uid != uint32(os.Geteuid()) {
		return nil, errors.New("诊断状态目录归属或权限不安全")
	}
	for _, name := range []string{path, path + ".lock", path + ".tmp"} {
		info, e := os.Lstat(name)
		if errors.Is(e, os.ErrNotExist) {
			continue
		}
		if e != nil {
			return nil, e
		}
		owner, ok := info.Sys().(*syscall.Stat_t)
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || !ok || owner.Uid != uint32(os.Geteuid()) {
			return nil, errors.New("诊断状态文件归属或权限不安全")
		}
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("诊断状态已被另一个 Agent 使用")
	}
	m.lock = lock
	ok := false
	defer func() {
		if !ok {
			lock.Close()
		}
	}()

	if info, e := os.Stat(path); e == nil && info.Size() > 70<<20 {
		return nil, errors.New("诊断日志超过限制")
	}
	if b, e := os.ReadFile(path); e == nil {
		if e = json.Unmarshal(b, &m.entries); e != nil {
			return nil, e
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return nil, e
	}
	for _, e := range m.entries {
		if !e.Result.Terminal() || !e.Result.Cleaned {
			e.Result.State = "failed"
			if e.Command.TopologyPing {
				e.Result.Sequence++
			}
			e.Result.Error = core.DiagnosticRestartError
			e.Result.Cleaned = reclaim(e)
			e.Result.At = time.Now().UTC()
		}
	}
	if e := m.save(); e != nil {
		return nil, e
	}
	ok = true
	go m.watch()
	return m, nil
}
func (m *Manager) save() error {
	b, e := json.Marshal(m.entries)
	if e != nil {
		return e
	}
	if e = os.MkdirAll(filepath.Dir(m.path), 0700); e != nil {
		return e
	}
	f, e := os.OpenFile(m.path+".tmp", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if e != nil {
		return e
	}
	_, e = f.Write(b)
	if e == nil {
		e = f.Sync()
	}
	closeErr := f.Close()
	if e == nil {
		e = closeErr
	}
	if e != nil {
		return e
	}
	if e = os.Rename(m.path+".tmp", m.path); e != nil {
		return e
	}
	dir, e := os.Open(filepath.Dir(m.path))
	if e != nil {
		return e
	}
	defer dir.Close()
	return dir.Sync()
}

// record makes room only under pressure. Keep results that can still be
// replayed for execution, results that may still be in flight, and records
// needed to recover resources after a restart.
func (m *Manager) record(e *entry, now time.Time) error {
	var evict *entry
	var evictID string
	if len(m.entries) >= diagnosticJournalLimit {
		for id, old := range m.entries {
			if !old.Result.Terminal() || !old.Result.Cleaned ||
				!old.Command.Deadline.Add(core.DiagnosticCommandLease).Before(now) ||
				!old.Result.At.Add(core.DiagnosticCommandLease).Before(now) ||
				old.pendingTopologyReceipt(now) {
				continue
			}
			if evict == nil || old.Result.At.Before(evict.Result.At) || old.Result.At.Equal(evict.Result.At) && id < evictID {
				evict, evictID = old, id
			}
		}
		if evict == nil {
			return errDiagnosticJournalFull
		}
		delete(m.entries, evictID)
	}
	m.entries[e.Command.ID] = e
	if err := m.save(); err != nil {
		delete(m.entries, e.Command.ID)
		if evict != nil {
			m.entries[evictID] = evict
		}
		return err
	}
	return nil
}

func (m *Manager) Apply(commands []core.DiagnosticCommand) []core.DiagnosticResult {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	results := []core.DiagnosticResult{}
	for _, c := range commands {
		e, exists := m.entries[c.ID]
		if exists {
			expected := e.Command
			received := c
			received.Role = expected.Role
			// Scheduling metadata may be absent after a panel rollback.
			received.IndependentTopologyPing = expected.IndependentTopologyPing
			received.TopologyPing = expected.TopologyPing
			eb, _ := json.Marshal(expected)
			rb, _ := json.Marshal(received)
			if !bytes.Equal(eb, rb) {
				results = append(results, core.DiagnosticResult{ID: c.ID, State: "failed", Error: "重复标识的参数不一致", Cleaned: e.Result.Cleaned, At: now})
				continue
			}
			e.renewed = now
			if e.Result.Terminal() && !e.Result.Cleaned {
				e.Result.Cleaned = reclaim(e)
				_ = m.save()
			}
			if c.Role == "stop" && e.cancel != nil {
				e.cancel()
			}
			results = append(results, e.Result)
			continue
		}
		if c.Role == "stop" {
			r := core.DiagnosticResult{ID: c.ID, State: "canceled", Cleaned: true, At: now}
			if len(c.ID) <= 100 && strings.HasPrefix(c.ID, "ndg_") {
				if err := m.record(&entry{Command: c, Result: r, renewed: now}, now); err != nil && !errors.Is(err, errDiagnosticJournalFull) {
					r.State = "failed"
					r.Error = "无法保存停止记录"
				}
			}
			results = append(results, r)
			continue
		}
		r := core.DiagnosticResult{ID: c.ID, State: "running", At: now}
		invalid := func(message string) { r.State = "failed"; r.Error = message; r.Cleaned = true }
		maxWindow := 12 * time.Minute
		if c.TopologyPing && c.Parameters.Tool == "ping" {
			maxWindow = 20 * time.Minute
		}
		if len(c.ID) > 100 || !strings.HasPrefix(c.ID, "ndg_") || c.SessionID == "" || c.Deadline.Before(now) || c.Deadline.After(now.Add(maxWindow)) {
			invalid("诊断标识或期限无效")
		}
		if _, _, err := Args(c); err != nil {
			invalid(err.Error())
		}
		local := false
		interfaces, _ := net.Interfaces()
		for _, iface := range interfaces {
			addresses, _ := iface.Addrs()
			for _, address := range addresses {
				ip, _, _ := net.ParseCIDR(address.String())
				if ip != nil && ip.String() == c.Source.Address {
					local = true
				}
			}
		}
		if !local {
			invalid("源地址未分配到此节点")
		}
		backgroundPing := c.IndependentTopologyPing && c.Role == "probe" && c.Parameters.Tool == "ping"
		c.IndependentTopologyPing = backgroundPing
		active := 0
		for _, other := range m.entries {
			if other.Command.IndependentTopologyPing == backgroundPing && (!other.Result.Terminal() || !other.Result.Cleaned) {
				active++
			}
		}
		if backgroundPing {
			if active >= core.MaxConcurrentTopologyPings {
				invalid("节点拓扑探测并发已满")
			}
		} else if active > 0 {
			invalid("节点正在执行其他网络诊断")
		}
		reserved := false
		if !r.Terminal() && !backgroundPing {
			if !m.life.TryLock() {
				invalid("节点正在执行部署或升级")
			} else {
				// Transfer the acquired lock to run, without an admission/start
				// gap in which an ordinary deployment could make stop wait.
				reserved = true
			}
		}
		if c.TopologyPing && r.Terminal() {
			// A rejected probe has a terminal receipt even though it never ran.
			r.Sequence = 1
		}
		e = &entry{Command: c, Result: r, renewed: now}
		if err := m.record(e, now); err != nil {
			if reserved {
				m.life.Unlock()
			}
			if errors.Is(err, errDiagnosticJournalFull) {
				invalid(err.Error())
			} else {
				invalid("无法持久保存执行记录")
			}
			results = append(results, r)
			continue
		}
		if !r.Terminal() {
			ctx, cancel := context.WithDeadline(m.ctx, c.Deadline)
			e.cancel = cancel
			m.wg.Add(1)
			go m.run(ctx, c, reserved)
		} else {
			m.notifyTopologyReceipt(e, now)
		}
		results = append(results, r)
	}
	return results
}
func (m *Manager) run(ctx context.Context, c core.DiagnosticCommand, locked bool) {
	defer m.wg.Done()
	// Foreground diagnostics reserve the task lifecycle only as needed;
	// independent topology pings do not install tools or open listeners.
	defer func() {
		if locked {
			m.life.Unlock()
		}
	}()
	r := func() core.DiagnosticResult {
		if m.Prepare != nil && c.Parameters.Tool != "ping" {
			tool := c.Parameters.Tool
			if tool == "traceroute" || tool == "mtr" {
				tool = "nexttrace"
			}
			capability := Capabilities(ctx).Tools[tool]
			if capability.AutoInstall {
				m.mu.Lock()
				e := m.entries[c.ID]
				e.Result.Stage = "installing"
				e.Result.Sequence++
				err := m.save()
				m.mu.Unlock()
				if err == nil {
					err = m.Prepare(ctx, tool)
				}
				if err == nil {
					capability = Capabilities(ctx).Tools[tool]
					if capability.Error != "" {
						err = fmt.Errorf("准备后能力复检失败：%s", capability.Error)
					}
				}
				if err != nil {
					state := "failed"
					message := "诊断依赖准备失败：" + core.DiagnosticText(err.Error())
					if errors.Is(ctx.Err(), context.Canceled) {
						state = "canceled"
						message = "测量已停止"
					}
					if errors.Is(ctx.Err(), context.DeadlineExceeded) {
						message = "诊断依赖准备超时"
					}
					return core.DiagnosticResult{ID: c.ID, State: state, Cleaned: true, Error: message, At: time.Now().UTC(), ExitCode: -1}
				}
				m.mu.Lock()
				e.Result.Stage = ""
				e.Result.Sequence++
				err = m.save()
				m.mu.Unlock()
				if err != nil {
					return core.DiagnosticResult{ID: c.ID, State: "failed", Cleaned: true, Error: "依赖准备状态保存失败", At: time.Now().UTC(), ExitCode: -1}
				}
			} else if capability.Error != "" {
				return core.DiagnosticResult{ID: c.ID, State: "failed", Cleaned: true, Error: capability.Error, At: time.Now().UTC(), ExitCode: -1}
			}
		}
		// Only preparation needs the lifecycle lock on a receiver. Its ready
		// listener must not block independent stop or the peer client.
		if c.Role == "server" {
			m.life.Unlock()
			locked = false
		}
		return runProcess(ctx, c, func() {
			m.mu.Lock()
			defer m.mu.Unlock()
			e := m.entries[c.ID]
			e.Result.State = "ready"
			e.Result.At = time.Now().UTC()
			if err := m.save(); err != nil {
				e.cancel()
			}
		}, func(pid int) error {
			m.mu.Lock()
			defer m.mu.Unlock()
			e := m.entries[c.ID]
			e.PID = pid
			e.BootID = bootID()
			e.ProcessStart = processStart(pid)
			if e.ProcessStart == "" || e.BootID == "" {
				return errors.New("process identity unavailable")
			}
			return m.save()
		}, func(output json.RawMessage) {
			m.mu.Lock()
			defer m.mu.Unlock()
			e := m.entries[c.ID]
			e.Result.Output = output
			e.Result.At = time.Now().UTC()
			e.Result.Sequence++
			if err := m.save(); err != nil {
				e.cancel()
			}
		})
	}()
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entries[c.ID]
	r.Sequence = e.Result.Sequence + 1
	e.Result = r
	if e.cancel != nil {
		e.cancel()
		e.cancel = nil
	}
	if err := m.save(); err != nil {
		e.Result.State = "failed"
		e.Result.Error = "结果持久化失败"
	}
	m.notifyTopologyReceipt(e, time.Now())
}

func (m *Manager) notifyTopologyReceipt(e *entry, now time.Time) {
	if e.pendingTopologyReceipt(now) {
		select {
		case m.topologyReady <- struct{}{}:
		default:
		}
	}
}

func (e *entry) pendingTopologyReceipt(now time.Time) bool {
	return e.Command.TopologyPing && !e.TopologyAcknowledged &&
		e.Result.Terminal() && e.Result.Cleaned && e.Result.Sequence > 0 &&
		now.Before(e.Command.Deadline.Add(core.TopologyProbeReceiptGrace))
}

func (m *Manager) TopologyReceiptsReady() <-chan struct{} { return m.topologyReady }

func (m *Manager) PendingTopologyReceipts() []core.DiagnosticResult {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	var pending []core.DiagnosticResult
	for _, e := range m.entries {
		if e.pendingTopologyReceipt(now) {
			pending = append(pending, e.Result)
		}
	}
	slices.SortFunc(pending, func(a, b core.DiagnosticResult) int { return a.At.Compare(b.At) })
	return pending[:min(len(pending), 2*core.MaxConcurrentTopologyPings)]
}

func (m *Manager) AcknowledgeTopologyReceipt(ack core.TopologyProbeAck) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.entries[ack.ID]
	if e == nil || !e.pendingTopologyReceipt(time.Now()) || e.Result.Sequence != ack.Sequence {
		return nil
	}
	e.TopologyAcknowledged = true
	if err := m.save(); err != nil {
		e.TopologyAcknowledged = false
		return err
	}
	return nil
}

func (m *Manager) watch() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-m.ctx.Done():
			m.mu.Lock()
			for _, e := range m.entries {
				if e.cancel != nil {
					e.cancel()
				}
			}
			m.mu.Unlock()
			m.wg.Wait()
			m.lock.Close()
			return
		case <-t.C:
			m.mu.Lock()
			changed := false
			for id, e := range m.entries {
				if e.cancel != nil && time.Since(e.renewed) > core.DiagnosticCommandLease {
					e.cancel()
				}
				if e.Result.Terminal() && e.Result.Cleaned && time.Since(e.Result.At) > 24*time.Hour {
					delete(m.entries, id)
					changed = true
				}
			}
			if changed {
				_ = m.save()
			}
			m.mu.Unlock()
		}
	}
}

var _ io.Writer = (*limitedBuffer)(nil)

func processStart(pid int) string {
	b, e := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if e != nil {
		return ""
	}
	at := strings.LastIndexByte(string(b), ')')
	if at < 0 {
		return ""
	}
	fields := strings.Fields(string(b)[at+1:])
	if len(fields) < 20 {
		return ""
	}
	return fields[19]
}
func reclaim(e *entry) bool {
	if e.PID > 0 && e.BootID == "" {
		return false
	}
	if e.BootID != "" && e.BootID != bootID() {
		return true
	}
	if e.PID <= 0 || e.ProcessStart == "" || processStart(e.PID) != e.ProcessStart {
		return true
	}
	_ = syscall.Kill(-e.PID, syscall.SIGKILL)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if processStart(e.PID) != e.ProcessStart || processZombie(e.PID) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

func processZombie(pid int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return true
	}
	at := strings.LastIndexByte(string(b), ')')
	return at >= 0 && strings.HasPrefix(string(b)[at+1:], " Z ")
}

// Active reports foreground diagnostics that still block deployment or upgrade.
// A dedicated server may be active even after releasing the lifecycle mutex.
func (m *Manager) Active() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.entries {
		if !e.Command.IndependentTopologyPing && (!e.Result.Terminal() || !e.Result.Cleaned) {
			return true
		}
	}
	return false
}

// ICMP errors may quote only the original IP and echo headers. Validate the
// request and any payload bytes actually quoted before consuming a sequence.
func unreachableSequence(message *icmp.Message, protocol, id int, target net.IP, payload []byte) int {
	body, ok := message.Body.(*icmp.DstUnreach)
	if !ok {
		return 0
	}
	data := body.Data
	offset := 40
	requestType := icmp.Type(ipv6.ICMPTypeEchoRequest)
	if protocol == 1 {
		if len(data) < 20 || data[0]>>4 != 4 || data[9] != 1 || !net.IP(data[16:20]).Equal(target) {
			return 0
		}
		offset = int(data[0]&15) * 4
		if offset < 20 {
			return 0
		}
		requestType = ipv4.ICMPTypeEcho
	} else if len(data) < 40 || data[0]>>4 != 6 || data[6] != 58 || !net.IP(data[24:40]).Equal(target) {
		return 0
	}
	if len(data) < offset+8 {
		return 0
	}
	original, err := icmp.ParseMessage(protocol, data[offset:])
	if err != nil || original.Type != requestType || original.Code != 0 {
		return 0
	}
	echo, ok := original.Body.(*icmp.Echo)
	if !ok || echo.ID != id || !bytes.HasPrefix(payload, echo.Data) {
		return 0
	}
	return echo.Seq
}

func redactProviderSecrets(value any) any {
	switch v := value.(type) {
	case string:
		for _, key := range []string{"NEXTTRACE_TOKEN", "NEXTTRACE_API_V4_TOKEN", "NEXTTRACE_IPINFO_TOKEN", "NEXTTRACE_IPINSIGHT_TOKEN", "IPDBONE_API_ID", "IPDBONE_API_KEY"} {
			if secret := os.Getenv(key); secret != "" {
				v = strings.ReplaceAll(v, secret, "[redacted]")
			}
		}
		return v
	case map[string]any:
		for key, item := range v {
			v[key] = redactProviderSecrets(item)
		}
	case []any:
		for i, item := range v {
			v[i] = redactProviderSecrets(item)
		}
	}
	return value
}

func bootID() string {
	b, e := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if e != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// Match the pinned upstream search order; no account can supply a file path.
func localDatabasePaths() []string {
	if p := os.Getenv("NEXTTRACE_IPINFOLOCALPATH"); p != "" {
		return []string{p}
	}
	paths := []string{"ipinfoLocal.mmdb", filepath.Join(filepath.Dir(NextTracePath), "ipinfoLocal.mmdb"), "/usr/local/share/nexttrace/ipinfoLocal.mmdb", "/usr/share/nexttrace/ipinfoLocal.mmdb"}
	return paths
}
