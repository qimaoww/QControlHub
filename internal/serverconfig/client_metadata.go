package serverconfig

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

type clientMetadata struct {
	Forward                    *forwardMetadata                  `json:"forward,omitempty"`
	RealityFormDefaults        *realityFormDefaults              `json:"reality_form_defaults,omitempty"`
	Connection                 *clientConnectionMetadata         `json:"client_connection,omitempty"`
	WebSocket                  *webSocketClientMetadata          `json:"websocket_client,omitempty"`
	NativeTLS                  *core.NodeTLSCertificateReference `json:"native_tls,omitempty"`
	PanelCertificateID         string                            `json:"panel_certificate_id,omitempty"`
	PanelCertificateName       string                            `json:"panel_certificate_name,omitempty"`
	ExternalFrontend           *core.TLSFrontend                 `json:"external_tls_frontend,omitempty"`
	XHTTP                      *xhttpMetadata                    `json:"xhttp,omitempty"`
	TLSALPN                    string                            `json:"managed_tls_alpn,omitempty"`
	TLSAuthorityKey            string                            `json:"tls_authority_key,omitempty"`
	Frontend                   *core.TLSFrontend                 `json:"tls_frontend,omitempty"`
	TLSClientCertificate       string                            `json:"tls_client_certificate,omitempty"`
	Version                    int                               `json:"version"`
	Protocol                   string                            `json:"protocol"`
	SnellBinding               string                            `json:"snell_binding,omitempty"`
	NativeBinding              string                            `json:"native_binding,omitempty"`
	SnellReuse                 bool                              `json:"snell_reuse,omitempty"`
	SnellObfsHost              string                            `json:"snell_obfs_host,omitempty"`
	SnellClientFingerprint     string                            `json:"snell_client_fingerprint,omitempty"`
	SnellShadowTLSALPN         string                            `json:"snell_shadow_tls_alpn,omitempty"`
	SudokuClientKey            string                            `json:"sudoku_client_key,omitempty"`
	SudokuHTTPMaskMode         string                            `json:"sudoku_httpmask_mode,omitempty"`
	SudokuHTTPMaskTLS          bool                              `json:"sudoku_httpmask_tls,omitempty"`
	SudokuHTTPMaskHost         string                            `json:"sudoku_httpmask_host,omitempty"`
	SudokuMultiplex            string                            `json:"sudoku_multiplex,omitempty"`
	WireGuardClientPrivateKey  string                            `json:"wireguard_client_private_key,omitempty"`
	WireGuardClientPublicKey   string                            `json:"wireguard_client_public_key,omitempty"`
	WireGuardClientPrivateKeys map[string]string                 `json:"wireguard_client_private_keys,omitempty"`
	WireGuardAllowedIPs        string                            `json:"wireguard_allowed_ips,omitempty"`
	WireGuardKeepalive         *int                              `json:"wireguard_keepalive,omitempty"`
}

// Raw source edits may retarget a listener without changing its tag or port.
type forwardMetadata struct {
	Target  ForwardTarget `json:"target"`
	Address string        `json:"address"`
	Port    int           `json:"port"`
	Network string        `json:"network"`
}

// Native listeners carry the effective values even when the user left the
// overrides blank. Remember that choice for each field independently.
type realityFormDefaults struct {
	SNI         string `json:"sni"`
	Target      bool   `json:"target,omitempty"`
	ServerNames bool   `json:"server_names,omitempty"`
}

// RestoreRealityFormDefaults prepares the workspace response after preset
// recognition and client export have inspected the effective native values.
func (input *Input) RestoreRealityFormDefaults() {
	defaults := input.realityFormDefaults
	if defaults == nil || input.RealityServerName != defaults.SNI {
		return
	}
	if defaults.Target && input.RealityTarget == xhttpRealityTarget(Input{RealityServerName: defaults.SNI}) {
		input.RealityTarget = ""
	}
	if defaults.ServerNames && input.RealityServerNames == defaults.SNI {
		input.RealityServerNames = ""
	}
}

// Xray and Mihomo do not encode a client WS Host in their server listener.
// Bind detached client values to the exact saved endpoint and peer.
type webSocketClientMetadata struct {
	Plain           bool   `json:"plain,omitempty"`
	Tag             string `json:"tag"`
	Listen          string `json:"listen"`
	Path            string `json:"path"`
	PeerHash        string `json:"peer_hash"`
	CertificatePath string `json:"certificate_path"`
	PrivateKeyPath  string `json:"private_key_path"`
	ServerName      string `json:"server_name,omitempty"`
	Host            string `json:"host,omitempty"`
	Port            int    `json:"port"`
}

func webSocketClientIdentity(input Input) webSocketClientMetadata {
	return webSocketClientMetadata{Plain: !input.TLSEnabled, Tag: input.Tag, Listen: input.Listen, Port: input.Port, Path: input.TransportPath,
		PeerHash: fmt.Sprintf("%x", sha256.Sum256([]byte(input.Credential))), CertificatePath: input.CertificatePath, PrivateKeyPath: input.PrivateKeyPath}
}

// PublicPresetMetadata contains only form intent and a binding to the native
// listener. Only this package can construct a non-empty value.
type PublicPresetMetadata struct{ encoded string }

func (m PublicPresetMetadata) String() string { return m.encoded }

// MarshalPresetMetadata keeps client secrets in the encrypted payload. A
// form-only record can also be stored on panels without an encryption key.
func MarshalPresetMetadata(engine core.Engine, input Input, previous string) (string, PublicPresetMetadata, error) {
	private, err := MarshalClientMetadataWithPrevious(input, previous)
	forward := input.Protocol == ProtocolPortForward && input.ForwardTarget != nil
	if err != nil || !forward && (engine != core.EngineMihomo || input.Protocol != ProtocolVLESS || !input.RealityEnabled) {
		return private, PublicPresetMetadata{}, err
	}
	metadata := clientMetadata{Version: 1, Protocol: input.Protocol, NativeBinding: clientConnectionBinding(input)}
	if private != "" {
		if err := json.Unmarshal([]byte(private), &metadata); err != nil {
			return "", PublicPresetMetadata{}, err
		}
	}
	if forward {
		metadata.Forward = &forwardMetadata{Target: *input.ForwardTarget, Address: input.TargetAddress, Port: input.TargetPort, Network: input.Network}
	} else {
		defaults := realityFormDefaults{Target: input.RealityTarget == "", ServerNames: input.RealityServerNames == ""}
		if !defaults.Target && !defaults.ServerNames {
			return private, PublicPresetMetadata{}, nil
		}
		defaults.SNI, err = normalizeRealityServerName(input.RealityServerName)
		if err != nil {
			return "", PublicPresetMetadata{}, err
		}
		metadata.RealityFormDefaults = &defaults
	}
	encoded, err := json.Marshal(metadata)
	if private != "" {
		return string(encoded), PublicPresetMetadata{}, err
	}
	return "", PublicPresetMetadata{encoded: string(encoded)}, err
}

// MarshalClientMetadata extracts client-only values for separately encrypted,
// versioned storage. Never copy server private material or unrelated protocols.
func MarshalClientMetadata(input Input) (string, error) {
	metadata := clientMetadata{Version: 1, Protocol: input.Protocol}
	if input.Transport != "xhttp" {
		metadata.NativeBinding = clientConnectionBinding(input)
	}
	clientSNI := ""
	if names := xhttpRealityNames(input); input.RealityEnabled && len(names) > 0 && names[0] != input.RealityServerName {
		clientSNI = input.RealityServerName
	}
	if input.Transport != "xhttp" && (input.ClientAddress != "" || input.ClientPort != 0 || input.ClientHost != "" || input.TLSClientALPN != "" || clientSNI != "") {
		metadata.Connection = &clientConnectionMetadata{Binding: clientConnectionBinding(input), Address: input.ClientAddress, Port: input.ClientPort, Host: input.ClientHost, ALPN: input.TLSClientALPN, RealitySNI: clientSNI}
	}
	if input.Transport == "websocket" && !input.RealityEnabled && !proxiedTLS(input) {
		ws := webSocketClientIdentity(input)
		ws.Host = input.TransportHost
		if input.TLSEnabled {
			ws.ServerName = input.TLSServerName
		}
		metadata.WebSocket = &ws
	}
	if input.PanelCertificateID == "" && input.TLSEnabled && !input.RealityEnabled && (input.TLSMode == "" || input.TLSMode == "native") && input.CertificatePath != "" && input.PrivateKeyPath != "" && input.TLSServerName != "" {
		metadata.NativeTLS = &core.NodeTLSCertificateReference{Tag: input.Tag, Domain: input.TLSServerName, CertificatePath: input.CertificatePath, PrivateKeyPath: input.PrivateKeyPath}
	}
	if input.PanelCertificateID != "" {
		metadata.PanelCertificateID = input.PanelCertificateID
		metadata.PanelCertificateName = input.TLSServerName
	}
	if input.Transport == "xhttp" {
		metadata.XHTTP = marshalXHTTPMetadata(input)
		metadata.TLSClientCertificate = input.TLSClientCertificate
		encoded, err := json.Marshal(metadata)
		return string(encoded), err
	}
	switch input.Protocol {
	case ProtocolSnell, ProtocolSnellShadowTLS, ProtocolSnellV6, ProtocolSnellV6Unshaped, ProtocolSnellV6ShadowTLS, ProtocolSnellV6UnshapedShadowTLS:
		normalizeSnellInput(&input)
		metadata.SnellBinding = snellMetadataBinding(input)
		metadata.SnellReuse, metadata.SnellObfsHost = input.SnellReuse, input.SnellObfsHost
		metadata.SnellClientFingerprint, metadata.SnellShadowTLSALPN = input.SnellClientFingerprint, input.SnellShadowTLSALPN
	case ProtocolSudoku:
		normalizeSudokuInput(&input)
		metadata.SudokuClientKey, metadata.SudokuHTTPMaskMode = input.SudokuClientKey, input.SudokuHTTPMaskMode
		metadata.SudokuHTTPMaskTLS, metadata.SudokuHTTPMaskHost = input.SudokuHTTPMaskTLS, input.SudokuHTTPMaskHost
		metadata.SudokuMultiplex = input.SudokuMultiplex
	case ProtocolWireGuard:
		metadata.WireGuardClientPrivateKey, metadata.WireGuardClientPublicKey = input.WireGuardClientPrivateKey, input.WireGuardClientPublicKey
		if len(input.WireGuardAdditionalClients) > 0 {
			metadata.WireGuardClientPrivateKeys = map[string]string{}
			for _, peer := range input.WireGuardAdditionalClients {
				metadata.WireGuardClientPrivateKeys[peer.PublicKey] = peer.PrivateKey
			}
		}
		metadata.WireGuardAllowedIPs, metadata.WireGuardKeepalive = input.WireGuardAllowedIPs, &input.WireGuardKeepalive
	default:
		_, preset := singBoxPresetFor(input.Protocol)
		if input.TLSClientCertificate == "" && !preset && !proxiedTLS(input) && input.PanelCertificateID == "" && metadata.NativeTLS == nil && metadata.WebSocket == nil && metadata.Connection == nil {
			return "", nil
		}
		metadata.TLSClientCertificate = input.TLSClientCertificate
	}
	encoded, err := json.Marshal(metadata)
	return string(encoded), err
}

// ApplyClientMetadata hydrates parsed source with client-only values. The
// store scopes metadata to a configuration version and inbound tag.
func ApplyClientMetadata(input *Input, encoded string) error {
	defer func() {
		if input != nil && input.parsedEngine != "" {
			input.SourceOnly = !matchesParsedPreset(input.parsedEngine, *input)
		}
	}()
	if input == nil || strings.TrimSpace(encoded) == "" {
		return nil
	}
	var metadata clientMetadata
	if err := json.Unmarshal([]byte(encoded), &metadata); err != nil {
		return fmt.Errorf("decode client metadata: %w", err)
	}
	if metadata.Version != 1 {
		return errors.New("unsupported client metadata version")
	}
	bindingInput := *input
	if input.Protocol == ProtocolWireGuard && metadata.Protocol == ProtocolWireGuard {
		// Preserve the original endpoint binding when source edits reorder peers.
		for _, peer := range input.wireGuardClients() {
			if _, known := metadata.WireGuardClientPrivateKeys[peer.PublicKey]; known || peer.PublicKey == metadata.WireGuardClientPublicKey {
				bindingInput.WireGuardClientPublicKey = metadata.WireGuardClientPublicKey
				break
			}
		}
	}
	binding := clientConnectionBinding(bindingInput)
	if metadata.NativeBinding != "" && metadata.NativeBinding != binding {
		return nil
	}
	// A source edit can reuse a tag for another protocol or rotate a peer.
	// Stale metadata must neither overwrite source nor break the workspace.
	if metadata.XHTTP != nil && input.Transport == "xhttp" {
		if metadata.XHTTP.Binding != xhttpBinding(*input) {
			return nil
		}
		applyXHTTPMetadata(input, metadata)
		if isXHTTPGroup(input.Protocol) {
			if metadata.PanelCertificateID != "" && input.CertificatePath == core.PanelCertificatePrefix+metadata.PanelCertificateID+"/cert.pem" && input.PrivateKeyPath == core.PanelCertificatePrefix+metadata.PanelCertificateID+"/key.pem" {
				input.PanelCertificateID = metadata.PanelCertificateID
			}
			return nil
		}
		if metadata.Protocol == ProtocolXHTTPTLS && (input.TLSEnabled || metadata.Frontend != nil) {
			input.Protocol = ProtocolXHTTPTLS
		}
	}
	if nativeProtocol(metadata.Protocol) != nativeProtocol(input.Protocol) {
		return nil
	}
	if ref := metadata.Forward; ref != nil && input.Protocol == ProtocolPortForward && metadata.NativeBinding == binding &&
		ref.Address == input.TargetAddress && ref.Port == input.TargetPort && ref.Network == input.Network {
		input.ForwardTarget = &ref.Target
	}
	if connection := metadata.Connection; connection != nil && connection.Binding == binding {
		input.ClientAddress, input.ClientPort, input.ClientHost, input.TLSClientALPN = connection.Address, connection.Port, connection.Host, connection.ALPN
		if connection.RealitySNI != "" && input.RealityEnabled && slices.Contains(xhttpRealityNames(*input), connection.RealitySNI) {
			input.RealityServerName = connection.RealitySNI
		}
	}
	if input.parsedEngine == core.EngineMihomo && input.Protocol == ProtocolVLESS && input.RealityEnabled {
		input.realityFormDefaults = metadata.RealityFormDefaults
	}
	f := metadata.Frontend
	if metadata.ExternalFrontend != nil {
		f = metadata.ExternalFrontend
	}
	if f != nil && input.Tag == f.Tag && input.Listen == "127.0.0.1" && input.Port == f.BackendPort && input.Transport == f.Transport && input.TransportPath == f.Path && !input.TLSEnabled && !input.RealityEnabled {
		input.TLSMode, input.TLSPublicPort, input.TLSServerName = f.Mode, f.PublicPort, f.Domain
		input.TLSACMEEmail, input.TLSStaticHTML = f.ACMEEmail, f.StaticHTML
		input.CertificatePath, input.PrivateKeyPath = f.CertificatePath, f.PrivateKeyPath
		input.TLSEnabled = true
		input.TLSALPN = metadata.TLSALPN
	}
	if metadata.PanelCertificateID != "" && input.CertificatePath == core.PanelCertificatePrefix+metadata.PanelCertificateID+"/cert.pem" && input.PrivateKeyPath == core.PanelCertificatePrefix+metadata.PanelCertificateID+"/key.pem" {
		input.PanelCertificateID = metadata.PanelCertificateID
		input.TLSServerName = metadata.PanelCertificateName
	}
	if native := metadata.NativeTLS; metadata.WebSocket == nil && native != nil && input.TLSEnabled && !input.RealityEnabled && input.Tag == native.Tag && input.CertificatePath == native.CertificatePath && input.PrivateKeyPath == native.PrivateKeyPath && input.TLSServerName == "" {
		input.TLSServerName = native.Domain
	}
	if input.TLSEnabled {
		input.TLSClientCertificate = metadata.TLSClientCertificate
	}
	if ws := metadata.WebSocket; ws != nil && input.Transport == "websocket" && ws.Plain == !input.TLSEnabled && !input.RealityEnabled && !proxiedTLS(*input) {
		identity := *ws
		identity.ServerName, identity.Host = "", ""
		if identity == webSocketClientIdentity(*input) && (input.TLSServerName == "" || input.TLSServerName == ws.ServerName) {
			if input.TLSServerName == "" {
				input.TLSServerName = ws.ServerName
			}
			if input.TransportHost == "" {
				input.TransportHost = ws.Host
			}
		}
	}
	if preset, ok := singBoxPresetFor(metadata.Protocol); ok && nativeProtocol(input.Protocol) == preset.base && input.Transport == preset.transport && input.TLSEnabled == preset.tls && input.RealityEnabled == preset.reality {
		input.Protocol = metadata.Protocol
	}
	switch input.Protocol {
	case ProtocolSnell, ProtocolSnellShadowTLS, ProtocolSnellV6, ProtocolSnellV6Unshaped, ProtocolSnellV6ShadowTLS, ProtocolSnellV6UnshapedShadowTLS:
		if metadata.SnellBinding != "" && metadata.SnellBinding != snellMetadataBinding(*input) {
			return nil
		}
		input.SnellReuse, input.SnellObfsHost = metadata.SnellReuse, metadata.SnellObfsHost
		input.SnellClientFingerprint, input.SnellShadowTLSALPN = metadata.SnellClientFingerprint, metadata.SnellShadowTLSALPN
	case ProtocolSudoku:
		input.SudokuClientKey, input.SudokuHTTPMaskMode = metadata.SudokuClientKey, metadata.SudokuHTTPMaskMode
		input.SudokuHTTPMaskTLS, input.SudokuHTTPMaskHost = metadata.SudokuHTTPMaskTLS, metadata.SudokuHTTPMaskHost
		input.SudokuMultiplex = metadata.SudokuMultiplex
	case ProtocolWireGuard:
		privateKey := func(public string) string {
			private := metadata.WireGuardClientPrivateKeys[public]
			if public == metadata.WireGuardClientPublicKey {
				private = metadata.WireGuardClientPrivateKey
			}
			if private != "" && wireguardServerPublic(private) == public {
				return private
			}
			return ""
		}
		input.WireGuardClientPrivateKey = privateKey(input.WireGuardClientPublicKey)
		for i := range input.WireGuardAdditionalClients {
			client := &input.WireGuardAdditionalClients[i]
			client.PrivateKey = privateKey(client.PublicKey)
		}
		// Source remains authoritative for public keys, PSK, addresses and MTU.
		input.WireGuardAllowedIPs = metadata.WireGuardAllowedIPs
		if metadata.WireGuardKeepalive != nil {
			input.WireGuardKeepalive = *metadata.WireGuardKeepalive
		}
	}
	return nil
}

func snellMetadataBinding(input Input) string {
	fields := []any{clientConnectionBinding(input), input.SnellVersion, input.SnellMode, input.SnellObfsMode,
		input.SnellShadowTLSVersion, input.SnellShadowTLSPassword, input.SnellShadowTLSUser, input.SnellShadowTLSHandshake, input.SnellShadowTLSProxy}
	encoded, _ := json.Marshal(fields)
	return fmt.Sprintf("%x", sha256.Sum256(encoded))
}
