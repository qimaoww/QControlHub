package serverconfig

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
)

var ErrInvalidPlanInput = errors.New("invalid server plan input")

// NewPlan creates a complete server plan. Ports use the dynamic/private
// range except the Mihomo Vision preset, which starts at 443. The remote core
// checks whether the chosen port is actually free before deployment.
func NewPlan(protocol Protocol) (Input, error) {
	if protocol.Key == "" || len(protocol.Transports) == 0 {
		return Input{}, fmt.Errorf("%w: unsupported server protocol", ErrInvalidPlanInput)
	}
	if protocol.Key == ProtocolTailscale || protocol.Key == ProtocolOpenVPNServer {
		return Input{}, fmt.Errorf("%w: endpoint login/certificate lifecycle is not available yet", ErrInvalidPlanInput)
	}
	method := ""
	if len(protocol.Methods) > 0 {
		method = protocol.Methods[0]
	}
	credential := ""
	var err error
	if !protocol.PortForward && !protocol.UsesWireGuard {
		credential, err = NewCredential(protocol.Key, method)
		if err != nil {
			return Input{}, err
		}
	}
	portOffset, err := rand.Int(rand.Reader, big.NewInt(49151-20000+1))
	if err != nil {
		return Input{}, err
	}
	suffixSize := 4
	if protocol.Key == ProtocolXHTTPTLS || isXHTTPGroup(protocol.Key) {
		suffixSize = 16
	}
	suffixBytes := make([]byte, suffixSize)
	if _, err := rand.Read(suffixBytes); err != nil {
		return Input{}, err
	}
	suffix := hex.EncodeToString(suffixBytes)
	transport := protocol.Transports[0]
	transportPath := ""
	if protocol.Key == ProtocolVMess {
		transport = "websocket"
		transportPath = "/" + suffix
	}
	if preset, ok := singBoxPresetFor(protocol.Key); ok && preset.transport != "raw" && preset.transport != "quic" {
		transportPath = "/" + suffix
	}
	if protocol.Key == ProtocolVLESSXHTTP || protocol.Key == ProtocolVLESSEncXHTTP || protocol.Key == ProtocolXHTTPTLS || isXHTTPGroup(protocol.Key) {
		transport = "xhttp"
		transportPath = "/" + suffix
	}
	input := Input{
		Protocol: protocol.Key, Tag: protocol.Key + "-" + suffix[:8], Listen: "0.0.0.0",
		Port: 20000 + int(portOffset.Int64()), Username: "qch-" + suffix,
		Credential: credential, Method: method, Transport: transport, TransportPath: transportPath,
		TLSEnabled: protocol.DefaultTLS,
	}
	if protocol.Key == ProtocolVLESSXHTTP || protocol.Key == ProtocolVLESSEncXHTTP || protocol.Key == ProtocolXHTTPTLS || isXHTTPGroup(protocol.Key) {
		input.BlockMainlandDestination = true
	}
	if protocol.SupportsManagedTLS {
		input.TLSMode = "caddy"
		input.TLSPublicPort = 443
		input.Listen = "127.0.0.1"
		input.CertificatePath, input.PrivateKeyPath = "", ""
	}
	if protocol.DefaultListen != "" {
		input.Listen = protocol.DefaultListen
	}
	if protocol.PortForward {
		input.Username = ""
		input.Network = "tcp"
	}
	if protocol.Key == ProtocolTUIC {
		input.Credential, err = NewCredential(ProtocolVLESS, "")
		if err != nil {
			return Input{}, err
		}
		input.SecondaryCredential, err = NewCredential(ProtocolTrojan, "")
		if err != nil {
			return Input{}, err
		}
	}
	if isSnellProtocol(protocol.Key) {
		normalizeSnellInput(&input)
		input.SnellUDP = true
		input.SnellReuse = true
		if protocol.SnellShadowTLS {
			input.SnellObfsMode = SnellObfsShadowTLS
			input.SnellObfsHost = "www.microsoft.com"
			input.SnellClientFingerprint = "chrome"
			input.SnellShadowTLSVersion = 3
			input.SnellShadowTLSUser = "qch-" + suffix
			input.SnellShadowTLSHandshake = "www.microsoft.com:443"
			input.SnellShadowTLSALPN = "h2,http/1.1"
			input.SnellShadowTLSPassword, err = NewCredential(ProtocolTrojan, "")
			if err != nil {
				return Input{}, err
			}
		}
	}
	if protocol.Key == ProtocolMieru {
		normalizeMieruInput(&input)
	}
	if protocol.Key == ProtocolSudoku {
		input.SudokuClientKey, input.Credential, err = newSudokuKeyPair()
		if err != nil {
			return Input{}, err
		}
		input.SudokuPaddingMin = 5
		input.SudokuPaddingMax = 15
		input.SudokuTableType = "prefer_entropy"
		input.SudokuHandshakeTimeout = 5
		input.SudokuEnablePureDownlink = true
		input.SudokuHTTPMaskEnabled = true
		input.SudokuHTTPMaskMode = "ws"
		input.SudokuMultiplex = "off"
	}
	if protocol.Key == ProtocolWireGuard {
		var err error
		input.WireGuardServerPrivateKey, input.WireGuardServerPublicKey, err = newWireGuardKeyPair()
		if err != nil {
			return Input{}, err
		}
		input.WireGuardClientPrivateKey, input.WireGuardClientPublicKey, err = newWireGuardKeyPair()
		if err != nil {
			return Input{}, err
		}
		input.WireGuardPresharedKey, err = newWireGuardSecret()
		if err != nil {
			return Input{}, err
		}
		input.WireGuardClientAddress = "10.66.66.2/32"
		input.WireGuardServerAddress = defaultWireGuardServerAddress
		input.WireGuardAllowedIPs = "0.0.0.0/0"
		input.WireGuardMTU, input.WireGuardKeepalive = 1420, 25
		input.Username = "qch-" + suffix
	}
	if isVLESSRealityProtocol(protocol.Key) {
		if protocol.Key != ProtocolVLESSXHTTP && protocol.Key != ProtocolVLESSHTTP2Reality {
			input.Flow = "xtls-rprx-vision"
		}
		privateKey, err := ecdh.X25519().GenerateKey(rand.Reader)
		if err != nil {
			return Input{}, err
		}
		shortID := make([]byte, 8)
		if _, err := rand.Read(shortID); err != nil {
			return Input{}, err
		}
		input.TLSEnabled = false
		input.CertificatePath, input.PrivateKeyPath = "", ""
		input.RealityEnabled = true
		input.RealityPrivateKey = base64.RawURLEncoding.EncodeToString(privateKey.Bytes())
		input.RealityPublicKey = base64.RawURLEncoding.EncodeToString(privateKey.PublicKey().Bytes())
		input.RealityShortID = hex.EncodeToString(shortID)
		input.RealityMinClientVer = "0.0.0"
	}
	if protocol.UsesVLESSEncryption {
		input.VLESSDecryption, input.VLESSEncryption, err = newVLESSEncryptionPair()
		if err != nil {
			return Input{}, err
		}
	}
	if err := initializeXHTTPPlan(protocol, &input); err != nil {
		return Input{}, err
	}
	if protocol.SupportsUDP443Block {
		input.Port = 443
		enabled := true
		input.BlockUDP443 = &enabled
	}
	return input, nil
}

// RegeneratePlan creates fresh random plan values while retaining the current
// operator-selected settings that are not themselves generated parameters.
func RegeneratePlan(protocol Protocol, current Input) (Input, error) {
	if isSnellProtocol(protocol.Key) {
		current.Protocol = protocol.Key
		if err := validateSnellPresetIdentity(current); err != nil {
			return Input{}, fmt.Errorf("%w: %v", ErrInvalidPlanInput, err)
		}
	}
	plan, err := NewPlan(protocol)
	if err != nil {
		return Input{}, err
	}

	if len(protocol.Methods) > 0 {
		method := strings.TrimSpace(current.Method)
		if method == "" {
			method = plan.Method
		}
		if !slices.Contains(protocol.Methods, method) {
			return Input{}, fmt.Errorf("%w: unsupported method %q for %s", ErrInvalidPlanInput, method, protocol.Key)
		}
		plan.Method = method
		plan.Credential, err = NewCredential(protocol.Key, method)
		if err != nil {
			return Input{}, err
		}
	}

	if protocol.SupportsUDP443Block {
		plan.Port = current.Port
		plan.BlockUDP443 = current.BlockUDP443
	}
	copyXHTTPOptions(&plan, current)
	plan.Listen = current.Listen
	plan.SSRustDNS = current.SSRustDNS
	plan.SSRustOutboundBindAddr = current.SSRustOutboundBindAddr
	plan.SSRustIPv6First = current.SSRustIPv6First
	if protocol.IgnoresUsername {
		plan.Username = current.Username
	}
	randomTransportPath := plan.TransportPath
	plan.Transport = current.Transport
	plan.Flow = current.Flow
	plan.TransportPath = current.TransportPath
	plan.TransportHost = current.TransportHost
	plan.TransportHTTPMethod = current.TransportHTTPMethod
	plan.TLSMode, plan.TLSPublicPort = current.TLSMode, current.TLSPublicPort
	plan.TLSACMEEmail, plan.TLSStaticHTML = current.TLSACMEEmail, current.TLSStaticHTML
	plan.TLSServerName = current.TLSServerName
	plan.TLSALPN = current.TLSALPN
	plan.TLSClientCertificate = current.TLSClientCertificate
	if current.Transport == "websocket" || current.Transport == "grpc" || current.Transport == "xhttp" || current.Transport == "http" || current.Transport == "httpupgrade" {
		pathSuffix := strings.TrimPrefix(randomTransportPath, "/")
		if pathSuffix == "" {
			pathSuffix = strings.TrimPrefix(plan.Tag, protocol.Key+"-")
		}
		if current.Transport != "grpc" {
			plan.TransportPath = "/" + pathSuffix
		} else {
			plan.TransportPath = pathSuffix
		}
	}
	plan.TLSEnabled = current.TLSEnabled
	plan.CertificatePath = current.CertificatePath
	plan.PrivateKeyPath = current.PrivateKeyPath
	plan.RealityEnabled = current.RealityEnabled
	plan.RealityServerName = current.RealityServerName
	plan.RealityMinClientVer = current.RealityMinClientVer
	plan.ListenerRoutingMark = current.ListenerRoutingMark
	plan.ListenerRule = current.ListenerRule
	plan.ListenerProxy = current.ListenerProxy
	plan.BlockMainlandDestination = current.BlockMainlandDestination
	plan.BlockMainlandSource = current.BlockMainlandSource
	if protocol.SupportsRealityMLDSA {
		seed := make([]byte, 32)
		if _, err := rand.Read(seed); err != nil {
			return Input{}, err
		}
		plan.RealityMLDSA65Seed = base64.RawURLEncoding.EncodeToString(seed)
		plan.RealityMLDSA65Verify, err = mldsa65VerifyFromSeed(plan.RealityMLDSA65Seed)
		if err != nil {
			return Input{}, err
		}
	}
	if isSnellProtocol(protocol.Key) {
		plan.SnellUDP = current.SnellUDP
		plan.SnellReuse = current.SnellReuse
		plan.SnellObfsHost = current.SnellObfsHost
		plan.SnellClientFingerprint = current.SnellClientFingerprint
		plan.SnellShadowTLSVersion = current.SnellShadowTLSVersion
		plan.SnellShadowTLSUser = current.SnellShadowTLSUser
		plan.SnellShadowTLSHandshake = current.SnellShadowTLSHandshake
		plan.SnellShadowTLSProxy = current.SnellShadowTLSProxy
		plan.SnellShadowTLSALPN = current.SnellShadowTLSALPN
		if protocol.SnellShadowTLS {
			plan.SnellObfsMode = SnellObfsShadowTLS
			plan.SnellShadowTLSVersion = 3
		}
		normalizeSnellInput(&plan)
	}
	if protocol.Key == ProtocolSudoku {
		plan.SudokuClientKey, plan.Credential, err = newSudokuKeyPair()
		if err != nil {
			return Input{}, err
		}
		plan.SudokuPaddingMin = current.SudokuPaddingMin
		plan.SudokuPaddingMax = current.SudokuPaddingMax
		plan.SudokuTableType = current.SudokuTableType
		plan.SudokuHandshakeTimeout = current.SudokuHandshakeTimeout
		plan.SudokuEnablePureDownlink = current.SudokuEnablePureDownlink
		plan.SudokuHTTPMaskEnabled = current.SudokuHTTPMaskEnabled
		plan.SudokuHTTPMaskMode = current.SudokuHTTPMaskMode
		plan.SudokuHTTPMaskTLS = current.SudokuHTTPMaskTLS
		plan.SudokuHTTPMaskHost = current.SudokuHTTPMaskHost
		plan.SudokuHTTPMaskPathRoot = current.SudokuHTTPMaskPathRoot
		plan.SudokuMultiplex = current.SudokuMultiplex
		plan.SudokuFallback = current.SudokuFallback
	}
	if protocol.Key == ProtocolMieru {
		plan.MieruTransport = current.MieruTransport
		plan.MieruTrafficPattern = current.MieruTrafficPattern
		plan.MieruCustomPattern = current.MieruCustomPattern
		normalizeMieruInput(&plan)
	}
	if protocol.PortForward {
		plan.ForwardTarget = current.ForwardTarget
		plan.TargetAddress = current.TargetAddress
		plan.TargetPort = current.TargetPort
		plan.Network = current.Network
	}
	if protocol.Key == ProtocolWireGuard {
		plan.WireGuardAdditionalClients = current.WireGuardAdditionalClients
		plan.WireGuardServerAddress = current.WireGuardServerAddress
		plan.WireGuardClientAddress, plan.WireGuardAllowedIPs = current.WireGuardClientAddress, current.WireGuardAllowedIPs
		plan.WireGuardMTU, plan.WireGuardKeepalive = current.WireGuardMTU, current.WireGuardKeepalive
	}
	if err := regenerateXHTTPReferences(&plan, current); err != nil {
		return Input{}, err
	}
	return plan, nil
}

// RandomListenPort is used only for an explicit port generation request.
func RandomListenPort() (int, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(49151-20000+1))
	if err != nil {
		return 0, err
	}
	return 20000 + int(n.Int64()), nil
}
