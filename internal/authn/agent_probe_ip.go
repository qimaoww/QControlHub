package authn

import (
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/netpolicy"
)

var cloudflarePseudoIPv4 = netip.MustParsePrefix("240.0.0.0/4")

// VerifiedAgentProbeIP is for address discovery on signed Agent requests only.
// Cloudflare's shared edge ranges must not grant web access or change the
// authentication, rate-limit or API key identity of a request.
func VerifiedAgentProbeIP(request *http.Request, trustedProxies []*net.IPNet) string {
	connecting := request.Header.Values("CF-Connecting-IP")
	if len(connecting) == 0 {
		return NormalizePublicIP(VerifiedWebIP(request, trustedProxies))
	}
	if len(connecting) != 1 || len(request.Header.Values("CF-Worker")) != 0 {
		return ""
	}
	client := net.ParseIP(strings.TrimSpace(connecting[0]))
	remote := requestPeer(request)
	if client == nil || remote == nil {
		return ""
	}

	// Walk back only through configured proxies. A client cannot opt into
	// Cloudflare handling by putting an edge IP on the left of its own hop.
	chain := forwardingChain(request, remote)
	for i := len(chain) - 1; i >= 0; i-- {
		hop, _ := netip.AddrFromSlice(chain[i])
		if netpolicy.IsCloudflareAddress(hop) {
			// If XFF contains a visitor it must agree with the single-value
			// header. Do not guess across stacked CDNs or forged prefixes.
			if i > 1 || i == 1 && !chain[0].Equal(client) {
				return ""
			}
			return cloudflareVisitorIP(request, client, trustedProxies)
		}
		if !ipTrusted(chain[i], trustedProxies) {
			// A reverse proxy may already have restored the original address.
			// Without a visible edge, accept only what the normal chain proves.
			if i == 0 && chain[i].Equal(client) {
				return NormalizePublicIP(client.String())
			}
			return ""
		}
	}
	return ""
}

func cloudflareVisitorIP(request *http.Request, client net.IP, trustedProxies []*net.IPNet) string {
	address, _ := netip.AddrFromSlice(client)
	address = address.Unmap()
	if cloudflarePseudoIPv4.Contains(address) {
		// Pseudo IPv4 in Overwrite Headers mode replaces both CF-Connecting-IP
		// and XFF. Only in this mode is the original IPv6 in the extra header.
		values := request.Header.Values("CF-Connecting-IPv6")
		if len(values) != 1 {
			return ""
		}
		original, err := netip.ParseAddr(strings.TrimSpace(values[0]))
		if err != nil || !original.Unmap().Is6() {
			return ""
		}
		address = original
	}
	if !netpolicy.IsPublicAddress(address) || netpolicy.IsCloudflareAddress(address) || ipTrusted(address.AsSlice(), trustedProxies) {
		return ""
	}
	return address.String()
}
