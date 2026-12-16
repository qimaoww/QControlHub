// Package serverconfig generates complete server configurations from a
// focused inbound definition. Each core encoder is kept in its own file.
package serverconfig

import (
	"maps"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

const (
	ProtocolShadowsocks              = "shadowsocks"
	ProtocolSocks                    = "socks"
	ProtocolSS2022                   = "ss2022"
	ProtocolVLESS                    = "vless"
	ProtocolVLESSXHTTP               = "vless-xhttp-reality"
	ProtocolXHTTPTLS                 = "vless-xhttp-tls"
	ProtocolXHTTPTLSReality          = "vless-xhttp-tls-reality"
	ProtocolXHTTPRealityTLS          = "vless-xhttp-reality-tls"
	ProtocolXHTTPFive                = "vless-xhttp-five"
	ProtocolVLESSEncTCP              = "vless-enc-tcp-reality-vision"
	ProtocolVLESSEncXHTTP            = "vless-enc-xhttp-reality-vision"
	ProtocolVLESSEncPlain            = "vless-enc-tcp"
	ProtocolVMess                    = "vmess"
	ProtocolTrojan                   = "trojan"
	ProtocolHy2                      = "hysteria2"
	ProtocolTUIC                     = "tuic"
	ProtocolAnyTLS                   = "anytls"
	ProtocolSnell                    = "snell"
	ProtocolSnellShadowTLS           = "snell-shadow-tls-v3"
	ProtocolSnellV6                  = "snell-v6"
	ProtocolSnellV6Unshaped          = "snell-v6-unshaped"
	ProtocolSnellV6ShadowTLS         = "snell-v6-shadow-tls-v3"
	ProtocolSnellV6UnshapedShadowTLS = "snell-v6-unshaped-shadow-tls-v3"
	ProtocolMieru                    = "mieru"
	ProtocolSudoku                   = "sudoku"
	ProtocolPortForward              = "port-forward"
	ProtocolWireGuard                = "wireguard"
	ProtocolTailscale                = "tailscale"
	ProtocolOpenVPNServer            = "openvpn-server"
)

var portForwardNetworks = []string{"tcp", "udp", "tcp,udp"}

type Protocol struct {
	SnellVersion         int          `json:"snell_version,omitempty"`
	SnellMode            string       `json:"snell_mode,omitempty"`
	SnellShadowTLS       bool         `json:"snell_shadow_tls,omitempty"`
	SupportsUDP443Block  bool         `json:"supports_udp_443_block,omitempty"`
	StaticPages          []StaticPage `json:"static_pages,omitempty"`
	SupportsManagedTLS   bool         `json:"supports_managed_tls,omitempty"`
	Key                  string       `json:"key"`
	Group                string       `json:"group,omitempty"`
	Name                 string       `json:"name"`
	Badge                string       `json:"badge"`
	Description          string       `json:"description"`
	Docs                 string       `json:"docs"`
	DefaultPort          int          `json:"default_port"`
	Credential           string       `json:"credential_label"`
	CredentialHint       string       `json:"credential_hint,omitempty"`
	SecondaryCredential  string       `json:"secondary_credential_label"`
	IgnoresUsername      bool         `json:"ignores_username"`
	RequiresUsername     bool         `json:"requires_username,omitempty"`
	Methods              []string     `json:"methods"`
	Transports           []string     `json:"transports"`
	SupportsTLS          bool         `json:"supports_tls"`
	RequiresTLS          bool         `json:"requires_tls"`
	DefaultTLS           bool         `json:"default_tls"`
	TransportConfig      bool         `json:"transport_config"`
	UsesReality          bool         `json:"uses_reality"`
	SupportsRealityMLDSA bool         `json:"supports_reality_mldsa"`
	UsesVLESSEncryption  bool         `json:"uses_vless_encryption"`
	ForwardNetworks      []string     `json:"forward_networks,omitempty"`
	PortForward          bool         `json:"port_forward"`
	DefaultListen        string       `json:"default_listen,omitempty"`
	UsesWireGuard        bool         `json:"uses_wireguard,omitempty"`
	UsesEndpoint         bool         `json:"uses_endpoint,omitempty"`

	MethodKeyBytes map[string]int `json:"method_key_bytes,omitempty"`
}

type WireGuardClient struct {
	PublicKey    string `json:"public_key"`
	PrivateKey   string `json:"private_key,omitempty"`
	PresharedKey string `json:"preshared_key,omitempty"`
	Address      string `json:"address"`
	Email        string `json:"email,omitempty"`
}

// ForwardTarget identifies one listener, never the entire downstream chain.
// Port is the native listener port, not a public TLS or NAT override.
type ForwardTarget struct {
	AgentID    string      `json:"agent_id"`
	Engine     core.Engine `json:"engine"`
	InstanceID string      `json:"instance_id"`
	ConfigID   string      `json:"config_id"`
	Tag        string      `json:"tag"`
	Port       int         `json:"port"`
	Protocol   string      `json:"protocol"`
}

type Input struct {
	ForwardTarget              *ForwardTarget    `json:"forward_target,omitempty"`
	WireGuardAdditionalClients []WireGuardClient `json:"wireguard_additional_clients,omitempty"`

	ProjectionSection string `json:"-"`
	ProjectionIndex   int    `json:"-"`
	// SourceOnly marks a native projection that has no safe catalog preset.
	// Protocol remains the internal protocol key for bound client metadata.
	SourceOnly                   bool `json:"source_only,omitempty"`
	parsedEngine                 core.Engine
	realityFormDefaults          *realityFormDefaults
	presetUnsupported            bool
	clientUnsupported            bool
	BlockUDP443                  *bool  `json:"block_udp_443,omitempty"`
	PanelCertificateID           string `json:"panel_certificate_id,omitempty"`
	XHTTPMode                    string `json:"xhttp_mode,omitempty"`
	XHTTPExtra                   string `json:"xhttp_extra,omitempty"`
	XHTTPServerExtra             string `json:"xhttp_server_extra,omitempty"`
	ClientAddress                string `json:"client_address,omitempty"`
	ClientPort                   int    `json:"client_port,omitempty"`
	ClientHost                   string `json:"client_host,omitempty"`
	TLSClientALPN                string `json:"tls_client_alpn,omitempty"`
	RealityTarget                string `json:"reality_target,omitempty"`
	RealityServerNames           string `json:"reality_server_names,omitempty"`
	XHTTPTLSAddress              string `json:"xhttp_tls_address,omitempty"`
	XHTTPTLSClientPort           int    `json:"xhttp_tls_client_port,omitempty"`
	XHTTPTLSHost                 string `json:"xhttp_tls_host,omitempty"`
	XHTTPBackendPort             int    `json:"xhttp_backend_port,omitempty"`
	XHTTPTLSPort                 int    `json:"xhttp_tls_port,omitempty"`
	XHTTPCDN                     string `json:"xhttp_cdn,omitempty"`
	TLSMode                      string `json:"tls_mode,omitempty"`
	TLSStaticHTML                string `json:"tls_static_html,omitempty"`
	TLSACMEEmail                 string `json:"tls_acme_email,omitempty"`
	TLSPublicPort                int    `json:"tls_public_port,omitempty"`
	Protocol                     string `json:"protocol"`
	Tag                          string `json:"tag"`
	Listen                       string `json:"listen"`
	Port                         int    `json:"port"`
	Username                     string `json:"username"`
	Credential                   string `json:"credential"`
	SecondaryCredential          string `json:"secondary_credential"`
	Method                       string `json:"method"`
	Flow                         string `json:"flow"`
	Transport                    string `json:"transport"`
	TransportPath                string `json:"transport_path"`
	TransportHost                string `json:"transport_host"`
	TransportHTTPMethod          string `json:"transport_http_method"`
	TLSServerName                string `json:"tls_server_name"`
	TLSALPN                      string `json:"tls_alpn"`
	TLSClientCertificate         string `json:"tls_client_certificate,omitempty"`
	TLSEnabled                   bool   `json:"tls_enabled"`
	CertificatePath              string `json:"certificate_path"`
	PrivateKeyPath               string `json:"private_key_path"`
	RealityEnabled               bool   `json:"reality_enabled"`
	RealityPrivateKey            string `json:"reality_private_key"`
	RealityPublicKey             string `json:"reality_public_key"`
	RealityShortID               string `json:"reality_short_id"`
	RealityServerName            string `json:"reality_server_name"`
	RealityMinClientVer          string `json:"reality_min_client_ver"`
	RealityMLDSA65Seed           string `json:"reality_mldsa65_seed"`
	RealityMLDSA65Verify         string `json:"reality_mldsa65_verify"`
	VLESSDecryption              string `json:"vless_decryption"`
	VLESSEncryption              string `json:"vless_encryption"`
	ListenerRoutingMark          int    `json:"listener_routing_mark"`
	ListenerRule                 string `json:"listener_rule"`
	ListenerProxy                string `json:"listener_proxy"`
	MieruTransport               string `json:"mieru_transport,omitempty"`
	MieruTrafficPattern          string `json:"mieru_traffic_pattern,omitempty"`
	SnellMode                    string `json:"snell_mode"`
	SnellVersion                 int    `json:"snell_version"`
	SnellUDP                     bool   `json:"snell_udp"`
	SnellReuse                   bool   `json:"snell_reuse"`
	SnellObfsMode                string `json:"snell_obfs_mode"`
	SnellObfsHost                string `json:"snell_obfs_host"`
	SnellClientFingerprint       string `json:"snell_client_fingerprint"`
	SnellShadowTLSVersion        int    `json:"snell_shadow_tls_version"`
	SnellShadowTLSPassword       string `json:"snell_shadow_tls_password"`
	SnellShadowTLSUser           string `json:"snell_shadow_tls_user"`
	SnellShadowTLSHandshake      string `json:"snell_shadow_tls_handshake"`
	SnellShadowTLSProxy          string `json:"snell_shadow_tls_proxy"`
	SnellShadowTLSALPN           string `json:"snell_shadow_tls_alpn"`
	SudokuClientKey              string `json:"sudoku_client_key"`
	SudokuPaddingMin             int    `json:"sudoku_padding_min"`
	SudokuPaddingMax             int    `json:"sudoku_padding_max"`
	SudokuTableType              string `json:"sudoku_table_type"`
	SudokuHandshakeTimeout       int    `json:"sudoku_handshake_timeout"`
	SudokuEnablePureDownlink     bool   `json:"sudoku_enable_pure_downlink"`
	SudokuHTTPMaskEnabled        bool   `json:"sudoku_httpmask_enabled"`
	SudokuHTTPMaskMode           string `json:"sudoku_httpmask_mode"`
	SudokuHTTPMaskTLS            bool   `json:"sudoku_httpmask_tls"`
	SudokuHTTPMaskHost           string `json:"sudoku_httpmask_host"`
	SudokuHTTPMaskPathRoot       string `json:"sudoku_httpmask_path_root"`
	SudokuMultiplex              string `json:"sudoku_multiplex"`
	SudokuFallback               string `json:"sudoku_fallback"`
	TargetAddress                string `json:"target_address"`
	TargetPort                   int    `json:"target_port"`
	Network                      string `json:"network"`
	SSRustDNS                    string `json:"ss_rust_dns"`
	SSRustOutboundBindAddr       string `json:"ss_rust_outbound_bind_addr"`
	SSRustIPv6First              bool   `json:"ss_rust_ipv6_first"`
	BlockMainlandDestination     bool   `json:"block_mainland_destination"`
	BlockMainlandSource          bool   `json:"block_mainland_source"`
	WireGuardServerPrivateKey    string `json:"wireguard_server_private_key,omitempty"`
	WireGuardServerPublicKey     string `json:"wireguard_server_public_key,omitempty"`
	WireGuardClientPrivateKey    string `json:"wireguard_client_private_key,omitempty"`
	WireGuardClientPublicKey     string `json:"wireguard_client_public_key,omitempty"`
	WireGuardPresharedKey        string `json:"wireguard_preshared_key,omitempty"`
	WireGuardServerAddress       string `json:"wireguard_server_address,omitempty"`
	WireGuardClientAddress       string `json:"wireguard_client_address,omitempty"`
	WireGuardAllowedIPs          string `json:"wireguard_allowed_ips,omitempty"`
	WireGuardMTU                 int    `json:"wireguard_mtu,omitempty"`
	WireGuardKeepalive           int    `json:"wireguard_keepalive"`
	TailscaleStateDirectory      string `json:"tailscale_state_directory,omitempty"`
	TailscaleAuthKey             string `json:"tailscale_auth_key,omitempty"`
	TailscaleControlURL          string `json:"tailscale_control_url,omitempty"`
	TailscaleHostname            string `json:"tailscale_hostname,omitempty"`
	OpenVPNServerCertificatePath string `json:"openvpn_server_certificate_path,omitempty"`
	OpenVPNServerKeyPath         string `json:"openvpn_server_key_path,omitempty"`
	OpenVPNClientCAPath          string `json:"openvpn_client_ca_path,omitempty"`
	OpenVPNUsername              string `json:"openvpn_username,omitempty"`
	OpenVPNPassword              string `json:"openvpn_password,omitempty"`
	OpenVPNAddress               string `json:"openvpn_address,omitempty"`

	MieruCustomPattern *MieruCustomPattern `json:"mieru_custom_pattern,omitempty"`
}

func Protocols(engine core.Engine) []Protocol {
	if engine == core.EngineShadowsocksRust {
		protocols := []Protocol{
			{
				Key: ProtocolShadowsocks, Group: "Shadowsocks", Name: "Shadowsocks", Badge: "SS",
				Description: "Shadowsocks Rust 标准 AEAD 服务端，默认同时监听 TCP 与 UDP。",
				Docs:        "https://shadowsocks.org/doc/configs.html", DefaultPort: 8388, Credential: "服务端密码",
				Methods:    []string{"chacha20-ietf-poly1305", "aes-256-gcm", "aes-128-gcm"},
				Transports: []string{"raw"}, IgnoresUsername: true, DefaultListen: "::",
			},
			{
				Key: ProtocolSS2022, Group: "Shadowsocks", Name: "Shadowsocks 2022", Badge: "SS2022",
				Description: "Shadowsocks Rust 的 AEAD-2022 服务端，使用标准 Base64 PSK。",
				Docs:        "https://shadowsocks.org/doc/configs.html", DefaultPort: 8388, Credential: "Base64 PSK",
				Methods:        []string{ss2022AES128, ss2022AES256, ss2022ChaCha20},
				MethodKeyBytes: maps.Clone(ss2022MethodKeyBytes),
				Transports:     []string{"raw"}, IgnoresUsername: true, DefaultListen: "::",
			},
		}
		return []Protocol{protocols[1], protocols[0]}
	}
	base := ""
	switch engine {
	case core.EngineMihomo:
		base = "https://wiki.metacubex.one/config/inbound/listeners/"
	case core.EngineXray:
		base = "https://xtls.github.io/config/inbounds/"
	case core.EngineSingBox:
		base = "https://sing-box.sagernet.org/configuration/inbound/"
	default:
		return nil
	}
	ssPath := "shadowsocks/"
	vlessPath := "vless/"
	vmessPath := "vmess/"
	trojanPath := "trojan/"
	hy2Path := "hysteria2/"
	portForwardPath := "direct/"
	socksPath := "socks/"
	if engine == core.EngineMihomo {
		ssPath = "ss/"
		portForwardPath = "tunnel/"
	}
	if engine == core.EngineXray {
		ssPath = "shadowsocks.html"
		vlessPath = "vless.html"
		vmessPath = "vmess.html"
		trojanPath = "trojan.html"
		hy2Path = "hysteria.html"
		portForwardPath = "tunnel.html"
		socksPath = "socks.html"
	}
	protocols := []Protocol{
		{
			Key: ProtocolSS2022, Group: "SS 2022", Name: "Shadowsocks 2022", Badge: "SS2022",
			Description: "基于 BLAKE3 的现代 Shadowsocks 服务端，默认同时监听 TCP 与 UDP。",
			Docs:        base + ssPath, DefaultPort: 8388, Credential: "Base64 PSK",
			Methods:        []string{ss2022AES256, ss2022AES128, ss2022ChaCha20},
			MethodKeyBytes: maps.Clone(ss2022MethodKeyBytes),
			Transports:     []string{"raw"}, IgnoresUsername: true,
		},
		{
			Key: ProtocolVLESS, Name: "VLESS-Vision-uTLS-REALITY", Badge: "VLESS",
			Description: "自动生成 UUID、X25519 密钥对与 Short ID 的 VLESS Vision + Reality 方案；客户端分享链接固定使用 uTLS chrome 指纹。",
			Docs:        base + vlessPath, DefaultPort: 443, Credential: "用户 UUID",
			Transports: []string{"raw"}, UsesReality: true, SupportsRealityMLDSA: engine == core.EngineXray, SupportsUDP443Block: engine == core.EngineMihomo,
		},
		{
			Key: ProtocolVMess, Name: "VMess", Badge: "VMESS",
			Description: "UUID 用户认证的 VMess 服务端，可配置 TLS 与 WebSocket/gRPC 传输。",
			Docs:        base + vmessPath, DefaultPort: 443, Credential: "用户 UUID",
			Transports: []string{"raw", "websocket", "grpc"}, SupportsTLS: true, DefaultTLS: true, TransportConfig: true,
		},
		{
			Key: ProtocolTrojan, Name: "Trojan", Badge: "TROJAN",
			Description: "基于 TLS 的密码认证服务端，可使用 Raw、WebSocket 或 gRPC。",
			Docs:        base + trojanPath, DefaultPort: 443, Credential: "用户密码",
			Transports: []string{"raw", "websocket", "grpc"}, SupportsTLS: true, RequiresTLS: true, DefaultTLS: true, TransportConfig: true,
		},
		{
			Key: ProtocolHy2, Name: "Hysteria 2", Badge: "HY2",
			Description: "基于 QUIC 的高性能入站，可承载 TCP 与 UDP 流量，默认带宽为双向 100 Mbps。",
			Docs:        base + hy2Path, DefaultPort: 8443, Credential: "用户密码",
			Transports: []string{"raw"}, SupportsTLS: true, RequiresTLS: true, DefaultTLS: true,
		},
		{
			Key: ProtocolPortForward, Name: "端口转发", Badge: "FORWARD",
			Description: "将本机监听端口收到的 TCP、UDP 或双协议流量转发到指定目标地址与端口。",
			Docs:        base + portForwardPath, DefaultPort: 8080,
			Transports: []string{"raw"}, IgnoresUsername: true, PortForward: true, ForwardNetworks: portForwardNetworks,
		},
		{
			Key: ProtocolSocks, Name: "SOCKS5", Badge: "SOCKS5",
			RequiresUsername: true,
			Description:      "用户名与密码认证，支持 TCP 与 UDP 转发。",
			Docs:             base + socksPath, DefaultPort: 1080, Credential: "用户密码",
			Transports: []string{"raw"},
		},
	}
	// VLESS Encryption 可以直接跑在原生 TCP 上：Xray 允许在启用 VLESS Encryption 时
	// 使用 security: none，Mihomo 的 vless listener 也把 decryption 视为与证书、Reality
	// 同级的必要项，因此两者都不生成 TLS/Reality，也不使用 Vision Flow。
	// sing-box 官方内核不支持 VLESS Encryption，不提供该预设。
	if engine == core.EngineMihomo || engine == core.EngineXray {
		plain := Protocol{
			Key: ProtocolVLESSEncPlain, Name: "VLESS+ENC+TCP", Badge: "VLESS ENC",
			Description: "VLESS Encryption 直接运行在原生 TCP 上，不启用 TLS 或 Reality；客户端分享链接通过 encryption 参数携带加密值。",
			Docs:        base + vlessPath, DefaultPort: 443, Credential: "用户 UUID",
			Transports: []string{"raw"}, UsesVLESSEncryption: true,
		}
		for index, item := range protocols {
			if item.Key == ProtocolVLESS {
				protocols = append(protocols[:index+1], append([]Protocol{plain}, protocols[index+1:]...)...)
				break
			}
		}
	}
	if engine == core.EngineMihomo || engine == core.EngineXray {
		protocols = append(protocols, Protocol{
			Key: ProtocolVLESSXHTTP, Name: "VLESS-XHTTP-uTLS-REALITY", Badge: "VLESS XHTTP",
			Description: "独立的 VLESS XHTTP + Reality 方案；自动生成 UUID、X25519 密钥、Short ID 与随机路径。",
			Docs:        "https://github.com/XTLS/Xray-examples/tree/main/VLESS-XHTTP-Reality/minimal-steal_others",
			DefaultPort: 443, Credential: "用户 UUID", Transports: []string{"xhttp"},
			UsesReality: true, SupportsRealityMLDSA: engine == core.EngineXray, TransportConfig: true,
		})
	}
	if engine == core.EngineMihomo || engine == core.EngineXray {
		protocols = append(protocols,
			Protocol{
				Key: ProtocolVLESSEncTCP, Name: "VLESS-ENC-TCP-Vision-uTLS-REALITY", Badge: "VLESS ENC TCP",
				Description: "VLESS Encryption + Raw/TCP + Reality + Vision；自动生成独立的服务端 Decryption 与客户端 Encryption。",
				Docs:        base + vlessPath, DefaultPort: 443, Credential: "用户 UUID",
				Transports: []string{"raw"}, UsesReality: true, SupportsRealityMLDSA: engine == core.EngineXray, UsesVLESSEncryption: true,
			},
			Protocol{
				Key: ProtocolVLESSEncXHTTP, Name: "VLESS-ENC-XHTTP-Vision-uTLS-REALITY", Badge: "VLESS ENC XHTTP",
				Description: "VLESS Encryption + XHTTP + Reality + Vision；Vision 穿透 VLESS Encryption，不依赖 XHTTP 底层直拷。",
				Docs:        base + vlessPath, DefaultPort: 443, Credential: "用户 UUID",
				Transports: []string{"xhttp"}, UsesReality: true, SupportsRealityMLDSA: engine == core.EngineXray, UsesVLESSEncryption: true, TransportConfig: true,
			},
		)
	}
	if engine == core.EngineMihomo {
		protocols = append(protocols,
			mieruProtocol(base),
			Protocol{
				Key: ProtocolSudoku, Name: "Sudoku", Badge: "SUDOKU",
				Description: "按 SUDOKU-ASCII 上游生成 Ed25519 公私钥、AEAD、低熵字节表、HTTPMask 与原生复用。",
				Docs:        base + "sudoku/", DefaultPort: 8443, Credential: "Master Public Key（服务端）",
				Methods: []string{"chacha20-poly1305", "aes-128-gcm"}, Transports: []string{"raw"}, IgnoresUsername: true,
			},
		)
	}
	if engine == core.EngineMihomo {
		protocols = append(protocols, snellProtocols(base)...)
	}
	if engine != core.EngineXray {
		tuicPath, anyTLSPath := "tuic/", "anytls/"
		if engine == core.EngineMihomo {
			tuicPath = "tuic-v5/"
		}
		protocols = append(protocols,
			Protocol{
				Key: ProtocolTUIC, Name: "TUIC v5", Badge: "TUIC",
				Description: "采用 UUID 与密码双重认证的 QUIC 入站，默认凭据均由系统随机生成。",
				Docs:        base + tuicPath, DefaultPort: 8443, Credential: "用户 UUID", SecondaryCredential: "用户密码",
				Transports: []string{"raw"}, SupportsTLS: true, RequiresTLS: true, DefaultTLS: true, IgnoresUsername: engine == core.EngineMihomo,
			},
			Protocol{
				Key: ProtocolAnyTLS, Name: "AnyTLS", Badge: "ANYTLS",
				Description: "基于 TLS 的轻量密码认证入站，默认生成随机用户名和密码。",
				Docs:        base + anyTLSPath, DefaultPort: 443, Credential: "用户密码",
				Transports: []string{"raw"}, SupportsTLS: true, RequiresTLS: true, DefaultTLS: true,
			},
		)
	}
	if engine == core.EngineMihomo {
		protocols = append(protocols, xhttpProtocols()[0])
	}
	if engine == core.EngineXray {
		protocols = append(protocols, xhttpProtocols()...)
		protocols = append(protocols, Protocol{Key: ProtocolWireGuard, Name: "WireGuard", Badge: "WG", Description: "Xray 用户态 WireGuard 服务端，可添加多个客户端。客户端私钥仅保存在加密元数据中。", Docs: base + "wireguard.html", DefaultPort: 51820, Credential: "客户端公钥", Transports: []string{"raw"}, UsesWireGuard: true, IgnoresUsername: true})
	}
	if engine == core.EngineSingBox {
		protocols = append(protocols, Protocol{Key: ProtocolWireGuard, Name: "WireGuard 端点", Badge: "WG", Description: "sing-box 1.11+ 用户态 WireGuard 端点，监听所有接口；需要 with_wireguard 与 with_gvisor。客户端私钥仅保存在加密元数据中。", Docs: base + "endpoint/wireguard/", DefaultPort: 51820, DefaultListen: "::", Credential: "客户端公钥", Transports: []string{"raw"}, UsesWireGuard: true, UsesEndpoint: true, IgnoresUsername: true})
		for index := range protocols {
			if protocols[index].Key == ProtocolVMess || protocols[index].Key == ProtocolTrojan {
				protocols[index].Transports = []string{"raw", "websocket", "grpc", "http", "httpupgrade", "quic"}
			}
		}
		protocols = append(protocols, singBoxPresetProtocols()...)
		protocols = append(protocols, Protocol{Key: ProtocolVLESSTLS, Name: "VLESS-TLS · 自定义传输", Badge: "VLESS", Description: "兼容已有 VLESS 原生 TLS 配置；TCP、WebSocket、gRPC、HTTP/H2、HTTPUpgrade、QUIC。", Docs: base + vlessPath, DefaultPort: 443, Credential: "用户 UUID", Transports: []string{"raw", "websocket", "grpc", "http", "httpupgrade", "quic"}, TransportConfig: true, SupportsTLS: true, RequiresTLS: true, DefaultTLS: true})
		protocols = append(protocols, Protocol{Key: ProtocolShadowsocks, Name: "Shadowsocks AEAD", Badge: "SS", Description: "传统 AEAD，TCP 与 UDP；与 Shadowsocks 2022 分别生成密码。", Docs: base + ssPath, DefaultPort: 8388, Credential: "用户密码", Methods: []string{"aes-128-gcm", "aes-256-gcm", "chacha20-ietf-poly1305", "xchacha20-ietf-poly1305"}, Transports: []string{"raw"}, IgnoresUsername: true})
		// Tailscale login/state and OpenVPN certificate lifecycle are not
		// implemented yet. Keep their native source opaque, not preset-editable.
	}
	for i := range protocols {
		p := &protocols[i]
		switch nativeProtocol(p.Key) {
		case ProtocolVLESS, ProtocolVLESSHTTP2Reality, ProtocolVLESSXHTTP, ProtocolVLESSEncPlain, ProtocolVLESSEncTCP, ProtocolVLESSEncXHTTP:
			p.Group = "VLESS"
		case ProtocolVMess:
			p.Group = "VMess"
		case ProtocolTrojan:
			p.Group = "Trojan"
		case ProtocolSS2022, ProtocolShadowsocks:
			if engine == core.EngineSingBox {
				p.Group = "Shadowsocks"
			}
		}
		if p.Group == "" {
			p.Group = p.Name
		}
	}
	return protocols
}

func FindProtocol(engine core.Engine, key string) (Protocol, bool) {
	for _, protocol := range Protocols(engine) {
		if protocol.Key == key {
			return protocol, true
		}
	}
	return Protocol{}, false
}
