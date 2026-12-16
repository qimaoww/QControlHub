package serverconfig

import (
	"encoding/json"
	"strings"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func generateXray(input Input) (string, error) {
	inbound := map[string]any{
		"tag": input.Tag, "listen": input.Listen, "port": input.Port,
	}
	switch input.Protocol {
	case ProtocolSocks:
		inbound["protocol"] = ProtocolSocks
		inbound["settings"] = map[string]any{
			"auth": "password", "udp": true, "ip": input.Listen,
			"accounts": []any{map[string]any{"user": input.Username, "pass": input.Credential}},
		}
	case ProtocolWireGuard:
		inbound["protocol"] = "wireguard"
		var peers []any
		for _, client := range input.wireGuardClients() {
			peer := map[string]any{"publicKey": client.PublicKey, "allowedIPs": splitWireGuardList(client.Address), "email": client.Email, "level": 0}
			if client.PresharedKey != "" {
				peer["preSharedKey"] = client.PresharedKey
			}
			peers = append(peers, peer)
		}
		inbound["settings"] = map[string]any{"secretKey": input.WireGuardServerPrivateKey, "peers": peers, "mtu": input.WireGuardMTU}
	case ProtocolSS2022:
		inbound["protocol"] = "shadowsocks"
		inbound["settings"] = map[string]any{
			"network": "tcp,udp", "method": input.Method, "password": input.Credential,
		}
	case ProtocolVLESS, ProtocolVLESSXHTTP, ProtocolVLESSEncTCP, ProtocolVLESSEncXHTTP, ProtocolVLESSEncPlain, ProtocolXHTTPTLS, ProtocolXHTTPTLSReality, ProtocolXHTTPRealityTLS, ProtocolXHTTPFive:
		inbound["protocol"] = "vless"
		user := map[string]any{"id": input.Credential, "level": 0, "email": input.Username}
		if input.Flow != "" {
			user["flow"] = input.Flow
		}
		decryption := "none"
		if isVLESSEncryptionProtocol(input.Protocol) {
			decryption = input.VLESSDecryption
		}
		inbound["settings"] = map[string]any{"clients": []any{user}, "decryption": decryption}
	case ProtocolVMess:
		inbound["protocol"] = "vmess"
		inbound["settings"] = map[string]any{
			"clients": []any{map[string]any{"id": input.Credential, "level": 0, "email": input.Username}},
		}
	case ProtocolTrojan:
		inbound["protocol"] = "trojan"
		inbound["settings"] = map[string]any{"clients": []any{map[string]any{"password": input.Credential, "email": input.Username, "level": 0}}}
	case ProtocolHy2:
		inbound["protocol"] = "hysteria"
		inbound["settings"] = map[string]any{"version": 2, "users": []any{map[string]any{"auth": input.Credential, "email": input.Username, "level": 0}}}
	case ProtocolPortForward:
		inbound["protocol"] = "tunnel"
		// Xray 26.3.27 accepts but ignores rewriteAddress/rewritePort. The
		// original keys also take precedence in cores supporting both forms.
		inbound["settings"] = map[string]any{
			"network": input.Network, "address": input.TargetAddress,
			"port": input.TargetPort, "followRedirect": false, "userLevel": 0,
		}
	}
	if input.Protocol != ProtocolSS2022 && input.Protocol != ProtocolPortForward && input.Protocol != ProtocolWireGuard {
		stream := xrayStream(input)
		if input.Protocol == ProtocolHy2 {
			stream["network"] = "hysteria"
		}
		inbound["streamSettings"] = stream
	}
	outbounds := []any{
		map[string]any{"protocol": "freedom", "tag": "direct"},
		map[string]any{"protocol": "blackhole", "tag": "block"},
	}
	routing := mainlandXrayRouting(input.Tag, input.BlockMainlandDestination, input.BlockMainlandSource)
	if routing != nil {
		outbounds = append(outbounds, map[string]any{"protocol": "blackhole", "tag": mainlandXrayBlockTag})
	}
	inbounds := []any{inbound}
	if isXHTTPGroup(input.Protocol) {
		inbounds = xhttpGroupInbounds(input, inbound)
	}
	root := map[string]any{
		"log":       map[string]any{"loglevel": "info"},
		"inbounds":  inbounds,
		"outbounds": outbounds,
	}
	if routing != nil {
		root["routing"] = routing
		if isXHTTPGroup(input.Protocol) {
			if err := applyMainlandXray(root, input.Tag+".xh", input.BlockMainlandDestination, input.BlockMainlandSource, nil); err != nil {
				return "", err
			}
		}
	}
	value, err := json.MarshalIndent(root, "", "  ")
	return string(value) + "\n", err
}

func xrayStream(input Input) map[string]any {
	network := "raw"
	stream := map[string]any{}
	switch input.Transport {
	case "websocket":
		network = "ws"
		stream["wsSettings"] = map[string]any{"path": input.TransportPath}
	case "grpc":
		network = "grpc"
		stream["grpcSettings"] = map[string]any{"serviceName": input.TransportPath}
	case "xhttp":
		network = "xhttp"
		stream["xhttpSettings"] = xhttpServerSettings(input)
	}
	stream["network"] = network
	if input.TLSEnabled && !proxiedTLS(input) {
		stream["security"] = "tls"
		stream["tlsSettings"] = map[string]any{"serverName": input.TLSServerName, "alpn": xhttpALPN(input.TLSALPN), "minVersion": "1.2", "certificates": []any{map[string]any{
			"certificateFile": input.CertificatePath, "keyFile": input.PrivateKeyPath,
		}}}
	}
	if input.RealityEnabled {
		stream["security"] = "reality"
		reality := map[string]any{
			"show": false, "target": xhttpRealityTarget(input), "xver": 0, "minClientVer": input.RealityMinClientVer,
			"serverNames": xhttpRealityNames(input), "privateKey": input.RealityPrivateKey,
			"shortIds": []string{input.RealityShortID},
		}
		if input.RealityMLDSA65Seed != "" {
			reality["mldsa65Seed"] = input.RealityMLDSA65Seed
		}
		stream["realitySettings"] = reality
	}
	return stream
}

func parseXray(content string) (Input, bool) {
	var root map[string]any
	if json.Unmarshal([]byte(content), &root) != nil {
		return Input{}, false
	}
	inbound := firstSupportedInbound(core.EngineXray, root["inbounds"], "protocol")
	if inbound != nil {
		if _, port := xhttpGroup(root, inbound); port > 0 {
			return parseXHTTPGroup(root, inbound)
		}
	}
	if inbound == nil {
		return Input{}, false
	}
	if stringValue(inbound["protocol"]) == ProtocolWireGuard {
		input, ok := parseXrayWireGuardInbound(inbound)
		input.BlockMainlandDestination, input.BlockMainlandSource = mainlandXrayFlags(root, input.Tag)
		return input, ok
	}
	input := Input{
		Protocol: protocolKey(stringValue(inbound["protocol"])), Tag: stringValue(inbound["tag"]),
		Listen: defaultPresetListen(core.EngineXray, stringValue(inbound["listen"])), Port: xrayInboundPort(inbound), Username: "default", Transport: "raw",
	}
	settings := mapValue(inbound["settings"])
	input.VLESSDecryption = stringValue(settings["decryption"])
	input.Method, input.Credential = stringValue(settings["method"]), stringValue(settings["password"])
	if input.Protocol == ProtocolPortForward {
		input.TargetAddress, input.TargetPort = xrayForwardTarget(settings)
		input.Network = networkListValue(xrayForwardNetwork(settings))
		if input.Network == "" {
			input.Network = "tcp"
		}
		input.presetUnsupported = boolValue(settings["followRedirect"]) || len(mapValue(settings["portMap"])) != 0
	}
	user := firstMap(settings["clients"])
	if _, present := settings["clients"]; !present {
		user = firstMap(settings["users"])
	}
	if user != nil {
		input.Username = stringValue(user["email"])
		input.Credential = stringValue(user["id"])
		input.Flow = stringValue(user["flow"])
		if input.Protocol == ProtocolTrojan {
			input.Credential = stringValue(user["password"])
		}
		if input.Protocol == ProtocolHy2 {
			input.Credential = stringValue(user["auth"])
		}
	}
	if input.Protocol == ProtocolSocks {
		input.Username, input.Credential, _ = socksInboundCredentials(core.EngineXray, inbound)
		input.presetUnsupported = !boolValue(settings["udp"])
		input.clientUnsupported = input.presetUnsupported
	}
	stream := mapValue(inbound["streamSettings"])
	security := strings.ToLower(stringValue(stream["security"]))
	switch xrayStreamNetwork(stream) {
	case "raw", "tcp":
		raw := mapValue(stream["rawSettings"])
		if raw == nil {
			raw = mapValue(stream["tcpSettings"])
		}
		if header := stringValue(mapValue(raw["header"])["type"]); header != "" && header != "none" {
			input.presetUnsupported, input.clientUnsupported = true, true
		}
	case "hysteria":
		if input.Protocol != ProtocolHy2 || intValue(settings["version"]) != 2 {
			return Input{}, false
		}
	case "ws", "websocket":
		input.Transport = "websocket"
		input.TransportPath = stringValue(mapValue(stream["wsSettings"])["path"])
		if input.TransportPath == "" {
			input.TransportPath = "/"
		}
		input.TransportHost = stringValue(mapValue(stream["wsSettings"])["host"])
		if input.TransportHost == "" {
			input.TransportHost = stringValue(mapValue(mapValue(stream["wsSettings"])["headers"])["Host"])
		}
	case "grpc":
		input.Transport = "grpc"
		input.TransportPath = stringValue(mapValue(stream["grpcSettings"])["serviceName"])
	case "xhttp", "splithttp":
		input.Transport = "xhttp"
		parseXHTTPSettings(&input, stream)
	default:
		return Input{}, false
	}
	if security != "" && security != "none" && security != "tls" && security != "reality" {
		return Input{}, false
	}
	if input.Protocol == ProtocolHy2 && intValue(settings["version"]) != 2 {
		return Input{}, false
	}
	if input.Protocol == ProtocolSS2022 {
		users, _ := settings["clients"].([]any)
		if len(users) > 0 || input.Transport != "raw" {
			input.presetUnsupported, input.clientUnsupported = true, true
		}
	}
	if input.Protocol == ProtocolVLESS && input.VLESSDecryption != "" && input.VLESSDecryption != "none" {
		var err error
		input.VLESSEncryption, err = vlessEncryptionFromDecryption(input.VLESSDecryption)
		if err != nil {
			return Input{}, false
		}
		if input.Transport == "xhttp" {
			input.Protocol = ProtocolVLESSEncXHTTP
		} else if security != "tls" && security != "reality" {
			// Xray 允许 VLESS Encryption 在裸 TCP 上运行（security: none）。
			input.Protocol = ProtocolVLESSEncPlain
		} else {
			input.Protocol = ProtocolVLESSEncTCP
		}
	} else if input.Protocol == ProtocolVLESS && input.Transport == "xhttp" {
		input.Protocol = ProtocolVLESSXHTTP
	}
	if security == "tls" {
		input.TLSEnabled = true
		input.TLSServerName = stringValue(mapValue(stream["tlsSettings"])["serverName"])
		input.TLSALPN = strings.Join(stringSliceValue(mapValue(stream["tlsSettings"])["alpn"]), ",")
		if input.Protocol == ProtocolVLESSXHTTP {
			input.Protocol = ProtocolXHTTPTLS
		}
		if certificate := firstMap(mapValue(stream["tlsSettings"])["certificates"]); certificate != nil {
			input.CertificatePath = stringValue(certificate["certificateFile"])
			input.PrivateKeyPath = stringValue(certificate["keyFile"])
		}
	}
	if security == "reality" {
		reality := mapValue(stream["realitySettings"])
		input.RealityEnabled = true
		input.RealityPrivateKey = stringValue(reality["privateKey"])
		input.RealityPublicKey = realityPublicKey(input.RealityPrivateKey)
		input.RealityShortID = firstString(reality["shortIds"])
		input.RealityServerName = firstString(reality["serverNames"])
		input.RealityServerNames = strings.Join(stringSliceValue(reality["serverNames"]), ",")
		input.RealityTarget = stringValue(reality["target"])
		if input.RealityTarget == "" {
			input.RealityTarget = stringValue(reality["dest"])
		}
		input.RealityMinClientVer = stringValue(reality["minClientVer"])
		if input.RealityMinClientVer == "" {
			input.RealityMinClientVer = "0.0.0"
		}
		input.RealityMLDSA65Seed = stringValue(reality["mldsa65Seed"])
		if input.RealityMLDSA65Seed != "" {
			input.RealityMLDSA65Verify, _ = mldsa65VerifyFromSeed(input.RealityMLDSA65Seed)
		}
	}
	input.BlockMainlandDestination, input.BlockMainlandSource = mainlandXrayFlags(root, input.Tag)
	return input, parsedInputValid(input)
}

func xrayStreamNetwork(stream map[string]any) string {
	network := stream["network"]
	if stream["method"] != nil {
		network = stream["method"]
	}
	if network == nil {
		return "raw"
	}
	return strings.ToLower(stringValue(network))
}

func xrayForwardNetwork(settings map[string]any) any {
	if settings["network"] != nil {
		return settings["network"]
	}
	return settings["allowedNetwork"]
}

func xrayForwardTarget(settings map[string]any) (string, int) {
	address, port := stringValue(settings["rewriteAddress"]), intValue(settings["rewritePort"])
	if settings["address"] != nil {
		address = stringValue(settings["address"])
	}
	if legacy := intValue(settings["port"]); legacy != 0 {
		port = legacy
	}
	return address, port
}

// Translate only the runtime copy. Existing revisions and handwritten presets
// retain their native spelling, including explicit overrides in mixed sources.
func xrayForwardRuntime(source string) (string, error) {
	if !strings.Contains(source, "rewriteAddress") && !strings.Contains(source, "rewritePort") && !strings.Contains(source, "allowedNetwork") {
		return source, nil
	}
	root, err := managedDocument(core.EngineXray, source)
	if err != nil {
		return "", err
	}
	changed := false
	inbounds, _ := root["inbounds"].([]any)
	for _, value := range inbounds {
		inbound := mapValue(value)
		if inbound["protocol"] != "tunnel" && inbound["protocol"] != "dokodemo-door" {
			continue
		}
		settings := mapValue(inbound["settings"])
		for _, alias := range xrayForwardAliases {
			if alias.active(settings) {
				settings[alias.key] = settings[alias.name]
				delete(settings, alias.name)
				changed = true
			}
		}
	}
	if !changed {
		return source, nil
	}
	encoded, err := json.Marshal(root)
	return string(encoded), err
}

type xrayForwardAlias struct {
	key, name string
}

var xrayForwardAliases = []xrayForwardAlias{
	{"address", "rewriteAddress"}, {"port", "rewritePort"}, {"network", "allowedNetwork"},
}

func (a xrayForwardAlias) active(settings map[string]any) bool {
	return settings[a.name] != nil && (settings[a.key] == nil || a.key == "port" && intValue(settings[a.key]) == 0)
}
