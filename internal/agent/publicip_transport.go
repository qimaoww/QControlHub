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

// The transport opens a fresh socket for each request. Keep the optional
// local bind on that request, never on a dialer shared across workers.
type probeSourceKey struct{}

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
	transport := &http.Transport{
		// Never honor an operator HTTP(S)_PROXY here: the probe must report the
		// node's own egress address, not a proxy's, so it cannot be mistaken
		// for a node address candidate.
		Proxy: nil,
		// A persistent connection can keep using a deprecated source IP
		// even after the kernel has selected a new one for fresh routes.
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, address string) (net.Conn, error) {
			dialer := net.Dialer{Timeout: publicIPProbeTimeout, KeepAlive: 30 * time.Second}
			if source, ok := ctx.Value(probeSourceKey{}).(netip.Addr); ok {
				dialer.LocalAddr = &net.TCPAddr{IP: source.AsSlice()}
			}
			return dialer.DialContext(ctx, network, address)
		},
		TLSClientConfig: tlsConfig.Clone(),
		// Concurrent source-bound probes must never multiplex one TLS socket.
		ForceAttemptHTTP2:     false,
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

// All observations must identify a single public client address, never a
// relay or scoped address.
func verifiedProbeAddress(value string) (netip.Addr, bool) {
	address, err := netip.ParseAddr(value)
	address = address.Unmap()
	return address, err == nil && address.Zone() == "" && netpolicy.IsPublicAddress(address) && !netpolicy.IsCloudflareAddress(address)
}

func (panel panelIPProbe) request(ctx context.Context, client *http.Client, wantIPv4 bool) (string, error) {
	// Reserve the rest of the five-second family budget for the two echoes.
	requestContext, cancel := context.WithTimeout(ctx, publicIPPanelTimeout)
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
	return readProbeAddress(response.Body, wantIPv4)
}

func probePublicIPFallback(ctx context.Context, client *http.Client, wantIPv4 bool, deadline time.Time) string {
	endpoints := [...]string{"https://api6.ipify.org", "https://6.ident.me"}
	if wantIPv4 {
		endpoints = [...]string{"https://api.ipify.org/", "https://4.ident.me"}
	}
	for index, endpoint := range endpoints {
		remaining := time.Until(deadline)
		if ctx.Err() != nil || remaining <= 0 {
			break
		}
		attempt, cancel := context.WithTimeout(ctx, remaining/time.Duration(len(endpoints)-index))
		address, err := requestPublicIPEcho(attempt, client, endpoint, wantIPv4)
		cancel()
		if err == nil {
			return address
		}
		slog.Debug("public IP fallback failed", "family_ipv4", wantIPv4, "attempt", index+1, "error", publicIPProbeErrorCategory(err))
	}
	return ""
}

func requestPublicIPEcho(ctx context.Context, client *http.Client, endpoint string, wantIPv4 bool) (string, error) {
	// Never copy the signed panel request or any of its identifying headers.
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", publicIPProbeSafeError(err)
	}
	request.Header.Set("Cache-Control", "no-cache, no-store")
	response, err := client.Do(request)
	if err != nil {
		return "", publicIPProbeSafeError(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("probe endpoint returned HTTP status %d", response.StatusCode)
	}
	return readProbeAddress(response.Body, wantIPv4)
}

func readProbeAddress(reader io.Reader, wantIPv4 bool) (string, error) {
	body, err := io.ReadAll(io.LimitReader(reader, publicIPProbeMaxBodyBytes+1))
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
	address, ok := verifiedProbeAddress(string(match[1]))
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
