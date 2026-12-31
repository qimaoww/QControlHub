package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestProbePublicIPEndpointValidatesResponse(t *testing.T) {
	cases := []struct {
		name     string
		body     string
		status   int
		wantIPv4 bool
		want     string
	}{
		{name: "ipv4 echo", body: "93.184.216.34\n", status: http.StatusOK, wantIPv4: true, want: "93.184.216.34"},
		{name: "ipv4 echo without newline", body: "198.35.26.96", status: http.StatusOK, wantIPv4: true, want: "198.35.26.96"},
		{name: "ipv6 echo", body: "2001:4860:4860::8888\n", status: http.StatusOK, wantIPv4: false, want: "2001:4860:4860::8888"},
		{name: "wrong family rejected", body: "2001:4860:4860::8888\n", status: http.StatusOK, wantIPv4: true},
		{name: "v4-mapped v6 rejected for v6", body: "::ffff:93.184.216.34\n", status: http.StatusOK, wantIPv4: false},
		{name: "private address rejected", body: "10.0.0.8\n", status: http.StatusOK, wantIPv4: true},
		{name: "documentation range rejected", body: "2001:db8::1\n", status: http.StatusOK, wantIPv4: false},
		{name: "not an address", body: "your ip is 93.184.216.34\n", status: http.StatusOK, wantIPv4: true},
		{name: "html rejected", body: "<html>1.2.3.4</html>", status: http.StatusOK, wantIPv4: true},
		{name: "ipv4 with trailing junk", body: "93.184.216.34\njunk", status: http.StatusOK, wantIPv4: true},
		{name: "ipv4 after junk line", body: "junk\n93.184.216.34\n", status: http.StatusOK, wantIPv4: true},
		{name: "ipv4 with a second ip", body: "93.184.216.34\n1.1.1.1", status: http.StatusOK, wantIPv4: true},
		{name: "http error", body: "93.184.216.34", status: http.StatusTeapot, wantIPv4: true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(testCase.status)
				_, _ = w.Write([]byte(testCase.body))
			}))
			defer server.Close()
			got, err := probePublicIPEndpoint(context.Background(), server.Client(), server.URL, testCase.wantIPv4)
			if testCase.want == "" {
				if err == nil {
					t.Fatalf("expected rejection, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != testCase.want {
				t.Fatalf("got %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestProbePublicIPEndpointRejectsOversizedBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, publicIPProbeMaxBodyBytes+2))
	}))
	defer server.Close()
	if got, err := probePublicIPEndpoint(context.Background(), server.Client(), server.URL, true); err == nil {
		t.Fatalf("expected oversized response to be rejected, got %q", got)
	}
}

func TestPublicIPProbeFamilyUsesOrderedSameFamilyFallback(t *testing.T) {
	tests := []struct {
		name          string
		primaryStatus int
		primaryBody   string
		primaryDelay  time.Duration
		fallbackBody  string
		want          string
		wantFallback  bool
	}{
		{name: "primary success does not call fallback", primaryStatus: http.StatusOK, primaryBody: "198.35.26.10", fallbackBody: "198.35.26.11", want: "198.35.26.10", wantFallback: false},
		{name: "status failure calls fallback", primaryStatus: http.StatusBadGateway, primaryBody: "198.35.26.10", fallbackBody: "198.35.26.11", want: "198.35.26.11", wantFallback: true},
		{name: "invalid family calls fallback", primaryStatus: http.StatusOK, primaryBody: "2001:db8::1", fallbackBody: "198.35.26.11", want: "198.35.26.11", wantFallback: true},
		{name: "timeout calls fallback", primaryStatus: http.StatusOK, primaryDelay: 3 * time.Second, primaryBody: "198.35.26.10", fallbackBody: "198.35.26.12", want: "198.35.26.12", wantFallback: true},
		{name: "oversized response calls fallback", primaryStatus: http.StatusOK, primaryBody: string(make([]byte, publicIPProbeMaxBodyBytes+1)), fallbackBody: "198.35.26.13", want: "198.35.26.13", wantFallback: true},
	}
	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			primaryCalls, fallbackCalls := 0, 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
				switch request.URL.Path {
				case "/primary":
					primaryCalls++
					if testCase.primaryDelay > 0 {
						select {
						case <-request.Context().Done():
							return
						case <-time.After(testCase.primaryDelay):
						}
					}
					w.WriteHeader(testCase.primaryStatus)
					_, _ = w.Write([]byte(testCase.primaryBody))
				case "/fallback":
					fallbackCalls++
					_, _ = w.Write([]byte(testCase.fallbackBody))
				default:
					http.NotFound(w, request)
				}
			}))
			defer server.Close()
			got := probePublicIPFamily(context.Background(), server.Client(), []string{server.URL + "/primary", server.URL + "/fallback"}, true)
			if got != testCase.want {
				t.Fatalf("probePublicIPFamily() = %q, want %q", got, testCase.want)
			}
			if primaryCalls != 1 {
				t.Fatalf("primary calls = %d, want 1", primaryCalls)
			}
			if (fallbackCalls > 0) != testCase.wantFallback {
				t.Fatalf("fallback calls = %d, want called=%v", fallbackCalls, testCase.wantFallback)
			}
		})
	}
}

func TestPublicIPProbeClientIgnoresEnvironmentProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("198.35.26.96"))
	}))
	defer server.Close()
	if got, err := probePublicIPEndpoint(context.Background(), publicIPProbeClient("tcp4"), server.URL, true); err != nil || got != "198.35.26.96" {
		t.Fatalf("direct probe used environment proxy: address=%q error=%v", got, err)
	}
}

func TestPublicIPProbeUsesFreshConnection(t *testing.T) {
	var connections atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("198.35.26.96"))
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	client := publicIPProbeClient("tcp4")
	client.Transport.(*http.Transport).TLSClientConfig.RootCAs = server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	for range 2 {
		if _, err := probePublicIPEndpoint(t.Context(), client, server.URL, true); err != nil {
			t.Fatal(err)
		}
	}
	if connections.Load() != 2 {
		t.Fatal("a persistent connection pinned the previous egress address")
	}
}

func TestPublicIPProberRechecksRotatedInterface(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const oldIP, newIP = "2001:4860:4860::8844", "2001:4860:4860::8888"
		prober, err := NewPublicIPProber(time.Hour, nil, []string{"https://probe.example.test/v6"})
		if err != nil {
			t.Fatal(err)
		}
		var calls atomic.Int32
		release := make(chan struct{})
		prober.httpV6 = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			address := oldIP
			switch calls.Add(1) {
			case 2:
				<-release
			case 3:
				address = newIP
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(address))}, nil
		})}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go prober.Run(ctx)
		synctest.Wait()
		sample := func(ip string) core.HostMetrics {
			m := core.HostMetrics{NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{ip}}}}
			prober.applySnapshot(&m)
			return m
		}
		sample(oldIP)
		prober.applySnapshot(&core.HostMetrics{}) // A partial collection is not an address removal.
		sample(oldIP)
		synctest.Wait()
		if calls.Load() != 1 {
			t.Fatal("unchanged interfaces triggered a probe")
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		changed := sample(newIP)
		close(release)
		synctest.Wait()
		if changed.PublicIPv6 != "" || changed.PublicIPv6Source != "" || !changed.PublicIPv6ObservedAt.IsZero() {
			t.Fatalf("advertised removed IP during refresh: %s", changed.PublicIPv6)
		}
		if got := sample(newIP); got.PublicIPv6 != newIP || got.PublicIPv6Source != core.PublicIPProbeSourceAgent || got.PublicIPv6ChangedAt.IsZero() || calls.Load() != 3 {
			t.Fatalf("late response won or refresh was delayed: %s, %d calls", got.PublicIPv6, calls.Load())
		}
	})
}

func TestPublicIPProberRefreshesFamiliesIndependently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const v4, oldV6, newV6 = "198.35.26.96", "2001:4860:4860::8844", "2001:4860:4860::8888"
		prober, err := NewPublicIPProber(time.Hour, []string{"https://probe.example.test/v4"}, []string{"https://probe.example.test/v6"})
		if err != nil {
			t.Fatal(err)
		}
		var calls4, calls6 atomic.Int32
		release := make(chan struct{})
		prober.httpV4 = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			calls4.Add(1)
			<-release
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(v4))}, nil
		})}
		prober.httpV6 = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			address := oldV6
			switch calls6.Add(1) {
			case 2, 4, 5:
				return nil, errors.New("temporary failure")
			case 3:
				address = newV6
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(address))}, nil
		})}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go prober.Run(ctx)
		synctest.Wait()
		_, first := prober.Snapshot()
		close(release)
		if first != oldV6 {
			t.Error("slow IPv4 delayed the verified IPv6 result")
		}
		synctest.Wait()
		sample := func(v6 string) {
			prober.applySnapshot(&core.HostMetrics{NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{"10.0.0.1", v6}}}})
			synctest.Wait()
		}
		sample(oldV6)
		time.Sleep(time.Minute)
		sample(newV6)
		if a, b := prober.Snapshot(); a != v4 || b != "" || calls4.Load() != 1 || calls6.Load() != 2 {
			t.Errorf("unexpected refresh after IPv6 rotation: %q, %q, calls %d/%d", a, b, calls4.Load(), calls6.Load())
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if _, b := prober.Snapshot(); b != newV6 || calls6.Load() != 3 {
			t.Fatalf("no early recovery after IPv6 rotation: %q", b)
		}
		time.Sleep(58 * time.Minute)
		synctest.Wait()
		if calls4.Load() != 2 || calls6.Load() != 3 {
			t.Fatal("IPv6 refresh shifted the IPv4 schedule")
		}
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if _, b := prober.Snapshot(); b != "" || calls6.Load() != 5 {
			t.Fatal("expected exactly one early retry after losing a verified address")
		}
	})
}

// Measure only the telemetry path, without network I/O. The rotating case
// changes the last IPv6 on each snapshot to exercise the full comparison.
func BenchmarkPublicIPSnapshot(b *testing.B) {
	for _, count := range []int{2, 16} {
		var samples [2]core.HostMetrics
		for i := range count {
			samples[0].NetworkInterfaces = append(samples[0].NetworkInterfaces, core.HostNetworkInterface{
				Name:      fmt.Sprintf("eth%d", i),
				Addresses: []string{fmt.Sprintf("10.0.0.%d", i+1), fmt.Sprintf("2001:db8::%x", i+1)},
			})
		}
		samples[1].NetworkInterfaces = cloneNetworkInterfaces(samples[0].NetworkInterfaces)
		samples[1].NetworkInterfaces[count-1].Addresses[1] = fmt.Sprintf("2001:db8::%x", count+1)
		for _, rotate := range []bool{false, true} {
			b.Run(fmt.Sprintf("nic%d/rotate%t", count, rotate), func(b *testing.B) {
				prober, err := NewPublicIPProber(time.Hour, []string{"https://echo.example.test/4"}, []string{"https://echo.example.test/6"})
				if err != nil {
					b.Fatal(err)
				}
				prober.applySnapshot(&samples[0])
				b.ReportAllocs()
				index := 0
				for b.Loop() {
					if rotate {
						index = 1 - index
					}
					prober.applySnapshot(&samples[index])
				}
			})
		}
	}
}

func TestPublicIPProbeFamilyRedactsEndpointFromDebugLog(t *testing.T) {
	var logBytes bytes.Buffer
	previous := slog.Default()
	defer slog.SetDefault(previous)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBytes, &slog.HandlerOptions{Level: slog.LevelDebug})))

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("198.35.26.96"))
	}))
	const secretPath = "/vendor-private-probe-path-7f3"
	endpoint := server.URL + secretPath
	server.Close()
	if got := probePublicIPFamily(context.Background(), publicIPProbeClient("tcp4"), []string{endpoint}, true); got != "" {
		t.Fatalf("closed endpoint must fail, got %q", got)
	}
	logged := logBytes.String()
	for _, secret := range []string{endpoint, secretPath, "127.0.0.1"} {
		if strings.Contains(logged, secret) {
			t.Fatalf("debug log leaked probe endpoint detail %q: %s", secret, logged)
		}
	}
	if !strings.Contains(logged, "public IP probe endpoint failed") {
		t.Fatalf("expected a bounded probe failure debug record: %s", logged)
	}
	if !strings.Contains(logged, "error=network") {
		t.Fatalf("expected a bounded network error category in debug record: %s", logged)
	}
}

func TestPublicIPProbeFamilyLogsTimeoutCategory(t *testing.T) {
	var logBytes bytes.Buffer
	previous := slog.Default()
	defer slog.SetDefault(previous)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBytes, &slog.HandlerOptions{Level: slog.LevelDebug})))

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		<-request.Context().Done()
	}))
	defer server.Close()

	const secretPath = "/vendor-timeout-probe-path-8c1"
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if got := probePublicIPFamily(ctx, server.Client(), []string{server.URL + secretPath}, true); got != "" {
		t.Fatalf("deadline endpoint must fail, got %q", got)
	}
	logged := logBytes.String()
	if !strings.Contains(logged, "error=timeout") {
		t.Fatalf("expected a bounded timeout category in debug record: %s", logged)
	}
	for _, secret := range []string{secretPath, "127.0.0.1"} {
		if strings.Contains(logged, secret) {
			t.Fatalf("debug log leaked probe endpoint detail %q: %s", secret, logged)
		}
	}
}

func TestPublicIPProbeFamilyLogsTLSCategory(t *testing.T) {
	var logBytes bytes.Buffer
	previous := slog.Default()
	defer slog.SetDefault(previous)
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBytes, &slog.HandlerOptions{Level: slog.LevelDebug})))

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("198.35.26.96"))
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	defer server.Close()

	const secretPath = "/vendor-tls-probe-path-9d2"
	if got := probePublicIPFamily(context.Background(), publicIPProbeClient("tcp4"), []string{server.URL + secretPath}, true); got != "" {
		t.Fatalf("untrusted TLS endpoint must fail, got %q", got)
	}
	logged := logBytes.String()
	if !strings.Contains(logged, "error=tls") {
		t.Fatalf("expected a bounded TLS category in debug record: %s", logged)
	}
	for _, secret := range []string{secretPath, "127.0.0.1"} {
		if strings.Contains(logged, secret) {
			t.Fatalf("debug log leaked probe endpoint detail %q: %s", secret, logged)
		}
	}
}

func TestPublicIPProbeErrorCategoryPreservedThroughSafeError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{name: "canceled", err: context.Canceled, want: "canceled"},
		{name: "deadline", err: context.DeadlineExceeded, want: "timeout"},
		{name: "tls certificate", err: &tls.CertificateVerificationError{Err: errors.New("x509: unknown authority")}, want: "tls"},
		{name: "network", err: &net.OpError{Op: "dial", Err: errors.New("connection refused")}, want: "network"},
		{name: "network timeout", err: &net.OpError{Op: "dial", Err: &net.DNSError{IsTimeout: true}}, want: "timeout"},
		{name: "http", err: errors.New("probe endpoint returned HTTP status 502"), want: "http"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			safe := publicIPProbeSafeError(testCase.err)
			if safe == nil {
				t.Fatalf("publicIPProbeSafeError(%v) returned nil", testCase.err)
			}
			if got := publicIPProbeErrorCategory(safe); got != testCase.want {
				t.Fatalf("category after safe error = %q, want %q", got, testCase.want)
			}
		})
	}
}

func TestProbePublicIPEndpointRedactsMalformedEndpoint(t *testing.T) {
	const secret = "https://[private-vendor-host:bad"
	_, err := probePublicIPEndpoint(context.Background(), publicIPProbeClient("tcp4"), secret, true)
	if err == nil {
		t.Fatalf("expected malformed endpoint to fail")
	}
	if strings.Contains(err.Error(), "private-vendor-host") || strings.Contains(err.Error(), "https://") {
		t.Fatalf("returned error leaked endpoint: %v", err)
	}
}

func TestProbePublicIPEndpointRedactsResponseAddress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("999.999.999.999"))
	}))
	defer server.Close()
	_, err := probePublicIPEndpoint(context.Background(), server.Client(), server.URL, true)
	if err == nil {
		t.Fatalf("expected invalid response address to fail")
	}
	if strings.Contains(err.Error(), "999.999.999.999") {
		t.Fatalf("returned error leaked response address: %v", err)
	}
}

func TestPublicIPProberClearsFailedFamilyWithoutPollutingOtherFamily(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		if requests > 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("198.35.26.10\n"))
	}))
	defer server.Close()
	prober := &PublicIPProber{
		httpV4: server.Client(), httpV6: server.Client(), interval: time.Minute,
		config: publicIPProbeRuntimeConfig{endpoints: [2][]string{{server.URL}, {}}, source: core.PublicIPProbeSourceAgent},
	}
	prober.probeFamily(context.Background(), 0)
	ipv4, ipv6 := prober.Snapshot()
	if ipv4 != "198.35.26.10" {
		t.Fatalf("expected direct endpoint result, got ipv4=%q ipv6=%q", ipv4, ipv6)
	}
	if ipv6 != "" {
		t.Fatalf("expected no IPv6 probe result, got %q", ipv6)
	}
	prober.probeFamily(context.Background(), 0)
	if got, _ := prober.Snapshot(); got != "" {
		t.Fatalf("failed probe must clear the stale address, got %q", got)
	}
}

func TestPublicIPProberNilIsSafe(t *testing.T) {
	var prober *PublicIPProber
	if ipv4, ipv6 := prober.Snapshot(); ipv4 != "" || ipv6 != "" {
		t.Fatal("nil prober snapshot must be empty")
	}
	prober.Run(context.Background())
}

func TestSingleProbeEndpointDropsBlankAndRejectsFallbackLists(t *testing.T) {
	if got, err := singleProbeEndpoint(nil); err != nil || got != "" {
		t.Fatalf("nil endpoints must yield empty, got %q, %v", got, err)
	}
	if got, err := singleProbeEndpoint([]string{" ", "https://echo.example.com"}); err != nil || got != "https://echo.example.com" {
		t.Fatalf("blank endpoints must be dropped, got %q, %v", got, err)
	}
	if _, err := singleProbeEndpoint([]string{"https://one.example.com", "https://two.example.com"}); err == nil {
		t.Fatal("multiple endpoints must not create a silent fallback chain")
	}
}

func TestPublicIPProberEmptyEndpointsDisables(t *testing.T) {
	prober, err := NewPublicIPProber(0, nil, nil)
	if err != nil || prober.Enabled() {
		t.Fatalf("empty endpoint lists must disable probing, got %+v, %v", prober, err)
	}
	prober, err = NewPublicIPProber(0, []string{"https://echo.example.com"}, nil)
	if err != nil || !prober.Enabled() {
		t.Fatalf("a non-empty IPv4 endpoint must enable probing: %+v, %v", prober, err)
	}
}

func TestNormalizePublicIPProbeEvery(t *testing.T) {
	cases := map[time.Duration]time.Duration{
		0:                      defaultPublicIPProbeEvery,
		10 * time.Millisecond:  minPublicIPProbeEvery,
		time.Duration(1 << 62): maxPublicIPProbeEvery,
		30 * time.Minute:       30 * time.Minute,
	}
	for input, want := range cases {
		if got := normalizePublicIPProbeEvery(input); got != want {
			t.Fatalf("normalizePublicIPProbeEvery(%v) = %v, want %v", input, got, want)
		}
	}
}

func TestManagedPublicIPProbeConfigClearsCacheAndLocalConfigWins(t *testing.T) {
	prober, err := NewPublicIPProber(0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	prober.addresses = [2]string{"198.35.26.96", "2001:4860:4860::8888"}
	prober.sources = [2]string{core.PublicIPProbeSourceControlPlane, core.PublicIPProbeSourceControlPlane}
	if err := prober.ApplyManagedConfig(core.PublicIPProbeConfig{IPv4Endpoint: "https://probe.example.test/v4", IntervalSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	if ipv4, ipv6, source4, source6 := prober.SnapshotWithSources(); ipv4 != "" || ipv6 != "" || source4 != "" || source6 != "" {
		t.Fatalf("changed config retained stale cache: %q %q %q %q", ipv4, ipv6, source4, source6)
	}

	local, err := NewPublicIPProber(0, []string{"https://local.example.test/v4"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := local.ApplyManagedConfig(core.PublicIPProbeConfig{IPv4Endpoint: "https://managed.example.test/v4"}); err != nil {
		t.Fatal(err)
	}
	local.mu.Lock()
	endpoint, source := local.config.endpoints[0][0], local.config.source
	local.mu.Unlock()
	if endpoint != "https://local.example.test/v4" || source != core.PublicIPProbeSourceAgent {
		t.Fatalf("managed config overrode local trust choice: endpoint=%q source=%q", endpoint, source)
	}
}

func TestManagedPublicIPProbeConfigKeepsApprovedFamilyFallback(t *testing.T) {
	prober, err := NewPublicIPProber(0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := prober.ApplyManagedConfig(core.PublicIPProbeConfig{
		IPv4Endpoint:         core.DefaultPublicIPProbeIPv4Endpoint,
		IPv4FallbackEndpoint: core.DefaultPublicIPProbeIPv4Fallback,
		IntervalSeconds:      60,
	}); err != nil {
		t.Fatal(err)
	}
	prober.mu.Lock()
	endpoints := append([]string(nil), prober.config.endpoints[0]...)
	prober.mu.Unlock()
	if len(endpoints) != 2 || endpoints[0] != core.DefaultPublicIPProbeIPv4Endpoint || endpoints[1] != core.DefaultPublicIPProbeIPv4Fallback {
		t.Fatalf("managed IPv4 endpoint chain = %v, want approved primary/fallback", endpoints)
	}
}

func TestManagedPublicIPProbeRunAppliesConfigImmediately(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("198.35.26.96"))
	}))
	defer server.Close()
	prober, err := NewPublicIPProber(0, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	prober.httpV4 = server.Client()
	prober.httpV6 = server.Client()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go prober.Run(ctx)
	if err := prober.ApplyManagedConfig(core.PublicIPProbeConfig{IPv4Endpoint: server.URL, IntervalSeconds: 60}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		ipv4, _, source, _ := prober.SnapshotWithSources()
		if ipv4 == "198.35.26.96" && source == core.PublicIPProbeSourceControlPlane {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("managed config did not trigger an immediate verified probe")
}

func TestPublicIPProberCoalescesConcurrentRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var requests atomic.Int32
		client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			requests.Add(1)
			<-release
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("198.35.26.96"))}, nil
		})}
		prober := &PublicIPProber{
			httpV4: client, httpV6: client, interval: time.Minute,
			config: publicIPProbeRuntimeConfig{endpoints: [2][]string{{"https://probe.example.test/v4"}, {}}, source: core.PublicIPProbeSourceAgent},
		}
		done := make(chan struct{}, 2)
		go func() { prober.probeFamily(context.Background(), 0); done <- struct{}{} }()
		// Keep the response blocked until both callers have reached their wait
		// points. Merely starting the second goroutine can leave it unscheduled
		// until after the first refresh has already completed.
		synctest.Wait()
		go func() { prober.probeFamily(context.Background(), 0); done <- struct{}{} }()
		synctest.Wait()
		if len(done) != 0 {
			t.Error("refresh returned before the shared response was released")
		}
		close(release)
		<-done
		<-done
		if got := requests.Load(); got != 1 {
			t.Fatalf("concurrent refresh made %d requests, want 1", got)
		}
		if ipv4, ipv6 := prober.Snapshot(); ipv4 != "198.35.26.96" || ipv6 != "" {
			t.Fatalf("coalesced refresh lost the response: %q %q", ipv4, ipv6)
		}
	})
}
