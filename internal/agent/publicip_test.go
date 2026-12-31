package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

func testPanelProbe(endpoint string) panelIPProbe {
	return panelIPProbe{endpoint: endpoint, agentID: "agt_0123456789abcdef", privateKey: ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))}
}

func testManagedProber(t testing.TB, initialIP string) *PublicIPProber {
	t.Helper()
	prober := newPublicIPProber(&tls.Config{MinVersion: tls.VersionTLS12})
	for _, client := range prober.fallback {
		client.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("offline")
		})
	}
	if err := prober.ApplyManagedConfig(core.PublicIPProbeConfig{Enabled: true, IntervalSeconds: 3600, InitialIP: initialIP}); err != nil {
		t.Fatal(err)
	}
	return prober
}

func probeResponseHeaders(r *http.Request) http.Header {
	headers := make(http.Header)
	headers.Set(authn.HeaderNonce, r.Header.Get(authn.HeaderNonce))
	return headers
}

func TestPublicIPProbeRejectsCachedResponse(t *testing.T) {
	var previous string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cache-Control") != "no-cache, no-store" {
			t.Error("cache bypass missing")
		}
		if previous == "" {
			previous = r.Header.Get(authn.HeaderNonce)
		}
		w.Header().Set(authn.HeaderNonce, previous)
		_, _ = w.Write([]byte("198.35.26.96"))
	}))
	defer server.Close()
	panel := testPanelProbe(server.URL)
	if ip, err := panel.request(t.Context(), server.Client(), true); err != nil || ip != "198.35.26.96" {
		t.Fatal("fresh response rejected", err)
	}
	if ip, err := panel.request(t.Context(), server.Client(), true); err == nil || ip != "" {
		t.Fatal("accepted an address cached for a previous probe")
	}
	for _, mode := range []string{"missing", "duplicate"} {
		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			headers := make(http.Header)
			if mode == "duplicate" {
				headers = probeResponseHeaders(r)
				headers.Add(authn.HeaderNonce, previous)
			}
			return &http.Response{Header: headers, StatusCode: 200, Body: io.NopCloser(strings.NewReader("198.35.26.96"))}, nil
		})}
		if ip, err := panel.request(t.Context(), client, true); err == nil || ip != "" {
			t.Errorf("accepted %s response nonce", mode)
		}
	}
}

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
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(authn.HeaderNonce, r.Header.Get(authn.HeaderNonce))
				w.WriteHeader(testCase.status)
				_, _ = w.Write([]byte(testCase.body))
			}))
			defer server.Close()
			got, err := testPanelProbe(server.URL).request(context.Background(), server.Client(), testCase.wantIPv4)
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
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(authn.HeaderNonce, r.Header.Get(authn.HeaderNonce))
		_, _ = w.Write(make([]byte, publicIPProbeMaxBodyBytes+2))
	}))
	defer server.Close()
	if got, err := testPanelProbe(server.URL).request(context.Background(), server.Client(), true); err == nil {
		t.Fatalf("expected oversized response to be rejected, got %q", got)
	}
}

func TestPublicIPProbeNeverFollowsRedirects(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/other" {
			t.Error("followed probe redirect")
			return
		}
		http.Redirect(w, r, "/other", http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	panel := testPanelProbe(server.URL)
	client := publicIPProbeClient("tcp4", &tls.Config{MinVersion: tls.VersionTLS12})
	if got := panel.probeFamily(t.Context(), client, true); got != "" || calls.Load() != 1 {
		t.Fatalf("redirect result %q, attempts %d", got, calls.Load())
	}
	if got, err := requestPublicIPEcho(t.Context(), client, server.URL, true); err == nil || got != "" || calls.Load() != 2 {
		t.Fatalf("external redirect result %q, attempts %d", got, calls.Load())
	}
}

func TestPublicIPProbeFallbackOrderAndPanelRecovery(t *testing.T) {
	const endpoint = "https://panel.example.test/agent/v1/public-ip"
	panel := testPanelProbe(endpoint)
	prober := testManagedProber(t, "198.35.26.96")
	var calls []string
	recovered := false
	panelTransport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls = append(calls, r.URL.String())
		if r.Header.Get(authn.HeaderSignature) == "" {
			t.Fatal("missing panel signature")
		}
		if !recovered {
			return &http.Response{Header: probeResponseHeaders(r), StatusCode: 204, Body: http.NoBody}, nil
		}
		return &http.Response{Header: probeResponseHeaders(r), StatusCode: 200, Body: io.NopCloser(strings.NewReader("2001:4860:4860::8888"))}, nil
	})
	prober.httpV4.Transport, prober.httpV6.Transport = panelTransport, panelTransport
	for _, client := range prober.fallback {
		client.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls = append(calls, r.URL.String())
			if r.Method != http.MethodGet || r.Body != nil || len(r.Header) != 1 || r.Header.Get("Cache-Control") != "no-cache, no-store" {
				t.Fatal("unexpected headers or payload on external request")
			}
			body := "198.35.26.97" // Wrong family on api6; do not accept it as IPv6.
			if r.URL.Host == "6.ident.me" {
				body = "2001:4860:4860::8844"
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
	}
	prober.probeFamily(t.Context(), panel, 0)
	prober.probeFamily(t.Context(), panel, 1)
	if !slices.Equal(calls, []string{endpoint, "https://api6.ipify.org", "https://6.ident.me"}) {
		t.Fatalf("seeded IPv4 and unavailable IPv6: %v", calls)
	}
	if a, b := prober.Snapshot(); a != "198.35.26.96" || b != "2001:4860:4860::8844" {
		t.Fatalf("unexpected addresses: %q, %q", a, b)
	}
	calls = nil
	prober.probeFamily(t.Context(), panel, 0)
	recovered = true
	prober.probeFamily(t.Context(), panel, 1)
	if !slices.Equal(calls, []string{endpoint, "https://api.ipify.org/", endpoint}) {
		t.Fatalf("IPv4 first fallback and recovered IPv6: %v", calls)
	}
	if a, b, sa, sb := prober.SnapshotWithSources(); a != "198.35.26.97" || b != "2001:4860:4860::8888" || sa != core.PublicIPProbeSourceControlPlane || sb != sa {
		t.Fatalf("managed probe did not return to the panel: %q, %q", a, b)
	}
}

func TestPublicIPProbeFallbackTimeBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		prober := testManagedProber(t, "")
		var calls []string
		stall := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls = append(calls, r.URL.Host)
			<-r.Context().Done()
			return nil, r.Context().Err()
		})
		prober.httpV4.Transport, prober.fallback[0].Transport = stall, stall
		start := time.Now()
		delay := prober.probeFamily(t.Context(), testPanelProbe("https://panel.example.test"), 0)
		if time.Since(start) != publicIPProbeTimeout || delay != time.Hour || !slices.Equal(calls, []string{"panel.example.test", "api.ipify.org", "4.ident.me"}) {
			t.Fatalf("unexpected probe budget: elapsed=%v, delay=%v, attempts=%v", time.Since(start), delay, calls)
		}
	})
}

func TestPublicIPProbeFallbackDoesNotTrustPanelTLS(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("external client accepted the panel's private CA")
	}))
	defer server.Close()
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	prober := newPublicIPProber(server.Client().Transport.(*http.Transport).TLSClientConfig)
	if _, err := requestPublicIPEcho(t.Context(), prober.fallback[0], server.URL, true); publicIPProbeErrorCategory(err) != "tls" {
		t.Fatalf("expected an untrusted echo certificate, got %v", err)
	}
}

func TestPublicIPProbeDisableCancelsFallbackChain(t *testing.T) {
	for _, stopAt := range []string{"panel.example.test", "api.ipify.org"} {
		t.Run(stopAt, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				prober := testManagedProber(t, "")
				var canceled bool
				stall := roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if canceled {
						t.Error("attempt after cancellation")
					}
					if r.URL.Host == stopAt {
						<-r.Context().Done()
						canceled = errors.Is(r.Context().Err(), context.Canceled)
					}
					return nil, errors.New("offline")
				})
				prober.httpV4.Transport, prober.fallback[0].Transport = stall, stall
				go prober.probeFamily(t.Context(), testPanelProbe("https://panel.example.test"), 0)
				synctest.Wait()
				if err := prober.ApplyManagedConfig(core.PublicIPProbeConfig{}); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if !canceled {
					t.Fatal("disable did not interrupt the active request")
				}
			})
		})
	}
}

func TestPublicIPProbeDoesNotSeedFromOutboundProxy(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "https://panel.example.test/agent/v1/connect", nil)
	proxy, _ := url.Parse("http://proxy.example.test")
	c := &Client{http: &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy)}}}
	if c.directPanelConnection(req) {
		t.Fatal("treated proxied WSS connection as a direct observation")
	}
}

func TestPublicIPProbeClientIgnoresEnvironmentProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("HTTPS_PROXY", "http://127.0.0.1:1")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(authn.HeaderNonce, r.Header.Get(authn.HeaderNonce))
		_, _ = w.Write([]byte("198.35.26.96"))
	}))
	defer server.Close()
	if got, err := testPanelProbe(server.URL).request(context.Background(), publicIPProbeClient("tcp4", &tls.Config{MinVersion: tls.VersionTLS12}), true); err != nil || got != "198.35.26.96" {
		t.Fatalf("direct probe used environment proxy: address=%q error=%v", got, err)
	}
}

func TestPublicIPProbeUsesFreshConnection(t *testing.T) {
	var connections atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(authn.HeaderNonce, r.Header.Get(authn.HeaderNonce))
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
	client := publicIPProbeClient("tcp4", &tls.Config{MinVersion: tls.VersionTLS12})
	client.Transport.(*http.Transport).TLSClientConfig.RootCAs = server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	for range 2 {
		if _, err := testPanelProbe(server.URL).request(t.Context(), client, true); err != nil {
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
		prober := testManagedProber(t, "198.35.26.96")
		prober.httpV4 = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			return &http.Response{Header: probeResponseHeaders(r), StatusCode: 204, Body: http.NoBody}, nil
		})}
		var calls atomic.Int32
		release := make(chan struct{})
		prober.httpV6 = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			address := oldIP
			switch calls.Add(1) {
			case 2:
				<-release
			case 3:
				address = newIP
			}
			return &http.Response{Header: probeResponseHeaders(r), StatusCode: 200, Body: io.NopCloser(strings.NewReader(address))}, nil
		})}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go prober.Run(ctx, testPanelProbe("https://panel.example.test/agent/v1/public-ip"))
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
		if got := sample(newIP); got.PublicIPv6 != newIP || got.PublicIPv6Source != core.PublicIPProbeSourceControlPlane || got.PublicIPv6ChangedAt.IsZero() || calls.Load() != 3 {
			t.Fatalf("late response won or refresh was delayed: %s, %d calls", got.PublicIPv6, calls.Load())
		}
	})
}

func TestPublicIPProberRefreshesFamiliesIndependently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const v4, oldV6, newV6 = "198.35.26.96", "2001:4860:4860::8844", "2001:4860:4860::8888"
		prober := testManagedProber(t, "")
		var calls4, calls6 atomic.Int32
		release := make(chan struct{})
		prober.httpV4 = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			calls4.Add(1)
			<-release
			return &http.Response{Header: probeResponseHeaders(r), StatusCode: 200, Body: io.NopCloser(strings.NewReader(v4))}, nil
		})}
		prober.httpV6 = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			address := oldV6
			switch calls6.Add(1) {
			case 2, 4, 5:
				return nil, errors.New("temporary failure")
			case 3:
				address = newV6
			}
			return &http.Response{Header: probeResponseHeaders(r), StatusCode: 200, Body: io.NopCloser(strings.NewReader(address))}, nil
		})}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go prober.Run(ctx, testPanelProbe("https://panel.example.test/agent/v1/public-ip"))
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
				prober := testManagedProber(b, "")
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

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(authn.HeaderNonce, r.Header.Get(authn.HeaderNonce))
		_, _ = w.Write([]byte("198.35.26.96"))
	}))
	const secretPath = "/vendor-private-probe-path-7f3"
	endpoint := server.URL + secretPath
	server.Close()
	if got := testPanelProbe(endpoint).probeFamily(context.Background(), publicIPProbeClient("tcp4", &tls.Config{MinVersion: tls.VersionTLS12}), true); got != "" {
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
	if got := testPanelProbe(server.URL+secretPath).probeFamily(ctx, server.Client(), true); got != "" {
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

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(authn.HeaderNonce, r.Header.Get(authn.HeaderNonce))
		_, _ = w.Write([]byte("198.35.26.96"))
	}))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	defer server.Close()

	const secretPath = "/vendor-tls-probe-path-9d2"
	if got := testPanelProbe(server.URL+secretPath).probeFamily(context.Background(), publicIPProbeClient("tcp4", &tls.Config{MinVersion: tls.VersionTLS12}), true); got != "" {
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
	_, err := testPanelProbe(secret).request(context.Background(), publicIPProbeClient("tcp4", &tls.Config{MinVersion: tls.VersionTLS12}), true)
	if err == nil {
		t.Fatalf("expected malformed endpoint to fail")
	}
	if strings.Contains(err.Error(), "private-vendor-host") || strings.Contains(err.Error(), "https://") {
		t.Fatalf("returned error leaked endpoint: %v", err)
	}
}

func TestProbePublicIPEndpointRedactsResponseAddress(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(authn.HeaderNonce, r.Header.Get(authn.HeaderNonce))
		_, _ = w.Write([]byte("999.999.999.999"))
	}))
	defer server.Close()
	_, err := testPanelProbe(server.URL).request(context.Background(), server.Client(), true)
	if err == nil {
		t.Fatalf("expected invalid response address to fail")
	}
	if strings.Contains(err.Error(), "999.999.999.999") {
		t.Fatalf("returned error leaked response address: %v", err)
	}
}

func TestPublicIPProberClearsFailedFamilyWithoutPollutingOtherFamily(t *testing.T) {
	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(authn.HeaderNonce, r.Header.Get(authn.HeaderNonce))
		requests++
		if requests > 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("198.35.26.10\n"))
	}))
	defer server.Close()
	prober := testManagedProber(t, "")
	prober.httpV4 = server.Client()
	prober.probeFamily(context.Background(), testPanelProbe(server.URL), 0)
	ipv4, ipv6 := prober.Snapshot()
	if ipv4 != "198.35.26.10" {
		t.Fatalf("expected direct endpoint result, got ipv4=%q ipv6=%q", ipv4, ipv6)
	}
	if ipv6 != "" {
		t.Fatalf("expected no IPv6 probe result, got %q", ipv6)
	}
	prober.probeFamily(context.Background(), testPanelProbe(server.URL), 0)
	if got, _ := prober.Snapshot(); got != "" {
		t.Fatalf("failed probe must clear the stale address, got %q", got)
	}
}

func TestPublicIPProberNilIsSafe(t *testing.T) {
	var prober *PublicIPProber
	if ipv4, ipv6 := prober.Snapshot(); ipv4 != "" || ipv6 != "" {
		t.Fatal("nil prober snapshot must be empty")
	}
	prober.Run(context.Background(), panelIPProbe{})
}

func TestManagedPublicIPProbeSeedsOnlyVerifiedFamilyAndClearsOnDisable(t *testing.T) {
	for _, address := range []string{"10.0.0.1", "2001:db8::1", "104.16.0.1", "bad"} {
		prober := testManagedProber(t, address)
		if v4, v6 := prober.Snapshot(); v4 != "" || v6 != "" {
			t.Errorf("accepted invalid initial address %q", address)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		prober := testManagedProber(t, "198.35.26.96")
		var calls4, calls6 atomic.Int32
		mock := func(calls *atomic.Int32, body string) *http.Client {
			return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				return &http.Response{Header: probeResponseHeaders(r), StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
		}
		prober.httpV4 = mock(&calls4, "198.35.26.97")
		prober.httpV6 = mock(&calls6, "2001:4860:4860::8888")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go prober.Run(ctx, testPanelProbe("https://panel.example.test"))
		synctest.Wait()
		if v4, v6 := prober.Snapshot(); v4 != "198.35.26.96" || v6 != "2001:4860:4860::8888" || calls4.Load() != 0 || calls6.Load() != 1 {
			t.Fatal("WSS family was not reused exactly once")
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if v4, _ := prober.Snapshot(); v4 != "198.35.26.97" || calls4.Load() != 1 || calls6.Load() != 2 {
			t.Fatal("timer did not refresh the WSS address")
		}
		if err := prober.ApplyManagedConfig(core.PublicIPProbeConfig{}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Hour)
		synctest.Wait()
		if v4, v6 := prober.Snapshot(); prober.Enabled() || v4 != "" || v6 != "" || calls4.Load() != 1 || calls6.Load() != 2 {
			t.Fatal("disabled policy retained addresses or continued probing")
		}
	})
}

func TestManagedPublicIPProbeRunAppliesConfigImmediately(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(authn.HeaderNonce, r.Header.Get(authn.HeaderNonce))
		_, _ = w.Write([]byte("198.35.26.96"))
	}))
	defer server.Close()
	prober := newPublicIPProber(server.Client().Transport.(*http.Transport).TLSClientConfig)
	prober.httpV4 = server.Client()
	prober.httpV6 = server.Client()
	prober.fallback[1].Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("offline")
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go prober.Run(ctx, testPanelProbe(server.URL))
	if err := prober.ApplyManagedConfig(core.PublicIPProbeConfig{Enabled: true, IntervalSeconds: 60}); err != nil {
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
		client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			requests.Add(1)
			<-release
			return &http.Response{Header: probeResponseHeaders(r), StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("198.35.26.96"))}, nil
		})}
		prober := &PublicIPProber{
			httpV4: client, httpV6: client, interval: time.Minute,
			enabled: true,
		}
		done := make(chan struct{}, 2)
		go func() {
			prober.probeFamily(context.Background(), testPanelProbe("https://panel.example.test"), 0)
			done <- struct{}{}
		}()
		// Keep the response blocked until both callers have reached their wait
		// points. Merely starting the second goroutine can leave it unscheduled
		// until after the first refresh has already completed.
		synctest.Wait()
		go func() {
			prober.probeFamily(context.Background(), testPanelProbe("https://panel.example.test"), 0)
			done <- struct{}{}
		}()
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
