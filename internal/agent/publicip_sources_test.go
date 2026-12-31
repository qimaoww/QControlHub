package agent

import (
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestPublicIPProbeBindsSeparateConnections(t *testing.T) {
	// Different loopback sources stand in for two NIC addresses behind different NATs.
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			t.Error(err)
			return
		}
		w.Header().Set(authn.HeaderNonce, r.Header.Get(authn.HeaderNonce))
		switch host {
		case "127.0.0.2":
			io.WriteString(w, "198.35.26.96")
		case "127.0.0.3":
			io.WriteString(w, "93.184.216.34")
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	defer server.Close()
	prober := newPublicIPProber(&tls.Config{RootCAs: server.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs})
	prober.fallback[0].Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		t.Error("a verified route must suppress external echoes")
		return nil, context.Canceled
	})
	sources := []netip.Addr{netip.MustParseAddr("127.0.0.2"), netip.MustParseAddr("127.0.0.3")}
	ip, bindings := prober.discoverFamily(t.Context(), testPanelProbe(server.URL), 0, "", sources)
	want := []core.PublicIPBinding{{Address: "198.35.26.96", LocalAddress: "127.0.0.2"}, {Address: "93.184.216.34", LocalAddress: "127.0.0.3"}}
	if ip != want[0].Address || !slices.Equal(bindings, want) {
		t.Fatalf("unexpected bound observations %s %+v", ip, bindings)
	}
}

func TestPublicIPProbeMultiIPSeedWithdrawalAndDedup(t *testing.T) {
	const primary, extra = "2001:4860:4860::8888", "2001:4860:4860::8844"
	prober := newPublicIPProber(&tls.Config{MinVersion: tls.VersionTLS12})
	sample := core.HostMetrics{NetworkInterfaces: []core.HostNetworkInterface{{Name: "eth0", Addresses: []string{primary, extra, "fd00::1", "fd00::2", "fd00::3", "fd00::4", extra, "fe80::1", "10.0.0.1"}}}}
	prober.applySnapshot(&sample)
	if err := prober.ApplyManagedConfig(core.PublicIPProbeConfig{Enabled: true, InitialIP: primary}); err != nil {
		t.Fatal(err)
	}
	var requests atomic.Int32
	prober.httpV6.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		requests.Add(1)
		source, ok := r.Context().Value(probeSourceKey{}).(netip.Addr)
		if !ok || source.String() == primary || !source.Is6() {
			t.Errorf("unexpected source %s", source)
		}
		value := map[string]string{extra: extra, "fd00::1": extra, "fd00::2": "fd00::2", "fd00::3": "2606:4700:4700::1111"}[source.String()]
		if value == "" {
			return nil, context.DeadlineExceeded
		}
		return &http.Response{Header: probeResponseHeaders(r), StatusCode: 200, Body: io.NopCloser(strings.NewReader(value))}, nil
	})
	prober.probeFamily(t.Context(), testPanelProbe("https://panel.invalid"), 1)
	prober.applySnapshot(&sample)
	if requests.Load() != 5 || sample.PublicIPv6 != primary || !slices.Equal(sample.PublicIPBindings, []core.PublicIPBinding{{Address: extra, LocalAddress: extra}}) {
		t.Fatalf("requests=%d primary=%s bound=%+v", requests.Load(), sample.PublicIPv6, sample.PublicIPBindings)
	}
	old := sample.PublicIPBindings
	sample.NetworkInterfaces[0].Addresses = []string{extra}
	prober.applySnapshot(&sample)
	if sample.PublicIPv6 != extra {
		t.Fatalf("lost a working secondary: %+v", sample)
	}
	sample.NetworkInterfaces = []core.HostNetworkInterface{}
	prober.applySnapshot(&sample)
	if sample.PublicIPv6 != "" || len(sample.PublicIPBindings) != 0 || old[0].Address != extra {
		t.Fatal("withdrawal failed or mutated an earlier snapshot")
	}
}

func TestPublicIPProbeMultiIPBoundedStalledSources(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var addresses []string
		for i := 1; i <= 32; i++ {
			addresses = append(addresses, netip.AddrFrom4([4]byte{10, 0, 0, byte(i)}).String())
		}
		sources := probeSources([]core.HostNetworkInterface{{Name: "eth0", Addresses: addresses}}, true)
		if len(sources) != core.MaxPublicIPBindingsPerFamily {
			t.Fatal("source limit not applied")
		}
		ctx, cancel := context.WithTimeout(t.Context(), publicIPPanelTimeout)
		defer cancel()
		var inflight, calls atomic.Int32
		start := time.Now()
		primary, bindings := probeRoutes(ctx, sources, "", func(ctx context.Context) string {
			calls.Add(1)
			if inflight.Add(1) > publicIPSourceWorkers+1 {
				t.Error("unbounded probe fanout")
			}
			defer inflight.Add(-1)
			if ctx.Value(probeSourceKey{}) == sources[len(sources)-1] {
				return "198.35.26.96"
			}
			<-ctx.Done()
			return ""
		})
		if primary != "198.35.26.96" || len(bindings) != 1 || calls.Load() != int32(len(sources)+1) || time.Since(start) > publicIPPanelTimeout {
			t.Fatalf("late source starved: %s %+v calls=%d", primary, bindings, calls.Load())
		}
	})
}
