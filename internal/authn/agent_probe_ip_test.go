package authn

import (
	"net/http/httptest"
	"testing"
)

func TestVerifiedAgentProbeIP(t *testing.T) {
	const (
		proxy      = "10.80.0.2"
		otherProxy = "10.80.0.1"
		edge       = "172.69.135.152"
		edge6      = "2606:4700::1"
		client     = "198.35.26.96"
		client6    = "2001:4860:4860::8888"
		pseudo     = "242.1.2.3"
		otherCDN   = "93.184.216.34"
	)
	trusted, err := ParseTrustedProxies([]string{proxy, otherProxy, otherCDN})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, peer, chain, connecting, ipv6, want string }{
		{"direct", client, "", "", "", client},
		{"standard trusted CDN", proxy, client6 + ", " + otherCDN, "", "", client6},
		{"direct Cloudflare", edge, client, client, "", client},
		{"dedicated header without XFF", edge, "", client6, "", client6},
		{"trusted proxies after edge", proxy, client6 + ", " + edge + ", " + otherProxy, client6, "", client6},
		{"IPv6 edge IPv4 visitor", proxy, client + ", " + edge6, client, "", client},
		{"restored upstream", proxy, client, client, "", client},
		{"mapped IPv4", proxy, client + ", ::ffff:" + edge, "::ffff:" + client, "", client},
		{"overwrite headers", proxy, pseudo + ", " + edge, pseudo, client6, client6},
		{"spurious IPv6 header", edge, client, client, client6, client},
		{"no edge evidence", proxy, client, client6, "", ""},
		{"direct forged header", client, "", client6, "", ""},
		{"untrusted relay after edge", proxy, client6 + ", " + edge + ", " + client, client6, "", ""},
		{"spoofed edge before actual peer", client, client6 + ", " + edge, client6, "", ""},
		{"extra forwarded visitor", proxy, client6 + ", " + client + ", " + edge, client, "", ""},
		{"conflicting data", proxy, client + ", " + edge, client6, "", ""},
		{"malformed hop", proxy, "bad, " + edge, client, "", ""},
		{"private visitor", edge, "", "10.0.0.5", "", ""},
		{"edge as visitor", edge, "", edge6, "", ""},
		{"trusted relay as visitor", edge, "", otherCDN, "", ""},
		{"missing IPv6", edge, pseudo, pseudo, "", ""},
		{"wrong family", edge, pseudo, pseudo, client, ""},
		{"mapped wrong family", edge, pseudo, pseudo, "::ffff:" + client, ""},
		{"scoped address", edge, pseudo, pseudo, client6 + "%eth0", ""},
		{"missing client info", proxy, edge, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("GET", "/agent/v1/public-ip", nil)
			req.RemoteAddr = tc.peer
			if tc.chain != "" {
				req.Header.Set("X-Forwarded-For", tc.chain)
			}
			if tc.connecting != "" {
				req.Header.Set("CF-Connecting-IP", tc.connecting)
			}
			if tc.ipv6 != "" {
				req.Header.Set("CF-Connecting-IPv6", tc.ipv6)
			}
			if got := VerifiedAgentProbeIP(req, trusted); got != tc.want {
				t.Errorf("got %q want %q", got, tc.want)
			}
		})
	}
	req := httptest.NewRequest("GET", "/agent/v1/connect", nil)
	req.RemoteAddr = proxy + ":443"
	req.Header.Set("X-Forwarded-For", client+", "+edge)
	req.Header.Set("CF-Connecting-IP", client)
	if VerifiedAgentProbeIP(req, trusted) != client || VerifiedWebIP(req, trusted) != "" || VerifiedAgentPublicIP(req, trusted) != "" || ClientIP(req, trusted) != edge {
		t.Fatal("probe-only CDN trust affected another identity")
	}
	req.Header.Add("CF-Connecting-IP", client)
	if VerifiedAgentProbeIP(req, trusted) != "" {
		t.Fatal("accepted duplicate visitor headers")
	}
	req.Header.Set("CF-Connecting-IP", client)
	req.Header.Set("CF-Worker", "example.test")
	if VerifiedAgentProbeIP(req, trusted) != "" {
		t.Fatal("accepted a Worker subrequest as a direct visitor")
	}
}
