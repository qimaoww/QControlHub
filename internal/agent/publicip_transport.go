package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"regexp"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/authn"
	"github.com/qimaoww/qcontrolhub/internal/netpolicy"
)

// publicIPProbeResponse matches a body that is exactly one IP address with
// optional surrounding whitespace. Multiline mode is intentionally disabled so
// a response carrying extra content on another line is rejected.
var publicIPProbeResponse = regexp.MustCompile(`^\s*([0-9a-fA-F:.]+)\s*$`)

type panelIPProbe struct {
	endpoint   string
	agentID    string
	privateKey ed25519.PrivateKey
}

func (c *Client) directPanelConnection(handshake *http.Request) bool {
	transport, ok := c.http.Transport.(*http.Transport)
	if !ok || handshake == nil {
		return false
	}
	if transport.Proxy == nil {
		return true
	}
	proxy, err := transport.Proxy(handshake)
	return err == nil && proxy == nil
}

func publicIPProbeClient(network string, tlsConfig *tls.Config) *http.Client {
	dialer := &net.Dialer{Timeout: publicIPProbeTimeout, KeepAlive: 30 * time.Second}
	transport := &http.Transport{
		// Never honor an operator HTTP(S)_PROXY here: the probe must report the
		// node's own egress address, not a proxy's, so it cannot be mistaken
		// for a node address candidate.
		Proxy: nil,
		// A persistent connection can keep using a deprecated source IP
		// even after the kernel has selected a new one for fresh routes.
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, address)
		},
		TLSClientConfig:       tlsConfig.Clone(),
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   publicIPProbeTimeout,
		ResponseHeaderTimeout: publicIPProbeTimeout,
		IdleConnTimeout:       90 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("public IP probe redirects are disabled")
		},
	}
}

func (panel panelIPProbe) probeFamily(ctx context.Context, client *http.Client, wantIPv4 bool) string {
	address, err := panel.request(ctx, client, wantIPv4)
	if err != nil {
		// Raw transport errors can contain the panel URL or network address.
		slog.Debug("public IP probe endpoint failed", "family_ipv4", wantIPv4, "error", publicIPProbeErrorCategory(err))
		return ""
	}
	return address
}

// Both the initial WSS observation and subsequent direct requests must
// identify a single public client address, never a relay or scoped address.
func verifiedPanelAddress(value string) (netip.Addr, bool) {
	address, err := netip.ParseAddr(value)
	address = address.Unmap()
	return address, err == nil && address.Zone() == "" && netpolicy.IsPublicAddress(address) && !netpolicy.IsCloudflareAddress(address)
}

func (panel panelIPProbe) request(ctx context.Context, client *http.Client, wantIPv4 bool) (string, error) {
	requestContext, cancel := context.WithTimeout(ctx, publicIPProbeTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(requestContext, http.MethodGet, panel.endpoint, nil)
	if err != nil {
		return "", publicIPProbeSafeError(err)
	}
	request.Header.Set("User-Agent", publicIPProbeUserAgent)
	request.Header.Set("Accept", "text/plain")
	request.Header.Set("Cache-Control", "no-cache, no-store")
	if err := authn.SignRequest(request, nil, panel.agentID, panel.privateKey, time.Now().UTC()); err != nil {
		return "", publicIPProbeSafeError(err)
	}
	response, err := client.Do(request)
	if err != nil {
		return "", publicIPProbeSafeError(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK && response.StatusCode != http.StatusNoContent {
		return "", fmt.Errorf("probe endpoint returned HTTP status %d", response.StatusCode)
	}
	nonces := response.Header.Values(authn.HeaderNonce)
	if len(nonces) != 1 || nonces[0] != request.Header.Get(authn.HeaderNonce) {
		return "", errors.New("probe response does not match this request")
	}
	if response.StatusCode == http.StatusNoContent {
		return "", nil
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, publicIPProbeMaxBodyBytes+1))
	if err != nil {
		return "", publicIPProbeSafeError(err)
	}
	if len(body) > publicIPProbeMaxBodyBytes {
		return "", errors.New("probe response exceeds the size limit")
	}
	match := publicIPProbeResponse.FindSubmatch(body)
	if match == nil {
		return "", errors.New("probe response is not a bare IP address")
	}
	address, ok := verifiedPanelAddress(string(match[1]))
	if !ok {
		return "", errors.New("probe response is not a trusted globally routable address")
	}
	if address.Is4() != wantIPv4 {
		family := "IPv6"
		if wantIPv4 {
			family = "IPv4"
		}
		return "", fmt.Errorf("probe endpoint answered with the wrong family for %s", family)
	}
	return address.String(), nil
}
