package serverconfig

import (
	"encoding/base64"
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestNewPlanRandomizesSensitiveValues(t *testing.T) {
	t.Parallel()
	protocol, ok := FindProtocol(core.EngineMihomo, ProtocolSS2022)
	if !ok {
		t.Fatal("SS2022 protocol not found")
	}
	first, err := NewPlan(protocol)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewPlan(protocol)
	if err != nil {
		t.Fatal(err)
	}
	if first.Port < 20000 || first.Port > 49151 || second.Port < 20000 || second.Port > 49151 || first.Credential == second.Credential || first.Tag == second.Tag {
		t.Fatalf("plans were not independently randomized: first=%+v second=%+v", first, second)
	}
	if !strings.HasPrefix(first.Username, "qch-") || !strings.HasPrefix(second.Username, "qch-") {
		t.Fatalf("plans use an unexpected username prefix: first=%q second=%q", first.Username, second.Username)
	}
}

func TestRegeneratePlanPreservesCurrentSelections(t *testing.T) {
	t.Parallel()
	protocol, ok := FindProtocol(core.EngineXray, ProtocolVMess)
	if !ok {
		t.Fatal("VMess protocol not found")
	}
	credential, err := NewCredential(ProtocolVMess, "")
	if err != nil {
		t.Fatal(err)
	}
	current := Input{
		Protocol: ProtocolVMess, Tag: "unsaved-tag", Listen: "::", Port: 10443,
		Username: "unsaved-user", Credential: credential, Transport: "grpc", TransportPath: "unsaved-service",
		TLSEnabled: true, CertificatePath: "/custom/certificate.pem", PrivateKeyPath: "/custom/private-key.pem",
	}

	regenerated, err := RegeneratePlan(protocol, current)
	if err != nil {
		t.Fatal(err)
	}
	if regenerated.Listen != current.Listen || regenerated.Transport != current.Transport || !regenerated.TLSEnabled || regenerated.CertificatePath != current.CertificatePath || regenerated.PrivateKeyPath != current.PrivateKeyPath {
		t.Fatalf("regeneration lost current selections: current=%+v regenerated=%+v", current, regenerated)
	}
	if regenerated.Tag == current.Tag || regenerated.Port == current.Port || regenerated.Username == current.Username || regenerated.Credential == current.Credential || regenerated.TransportPath == current.TransportPath {
		t.Fatalf("regeneration did not replace every randomized VMess value: current=%+v regenerated=%+v", current, regenerated)
	}
	if strings.HasPrefix(regenerated.TransportPath, "/") {
		t.Fatalf("gRPC service name used a WebSocket path: %q", regenerated.TransportPath)
	}
	if _, err := Generate(core.EngineXray, regenerated); err != nil {
		t.Fatalf("regenerated current plan is invalid: %v", err)
	}
}

func TestRegeneratePlanUsesCurrentEncryptionMethod(t *testing.T) {
	t.Parallel()
	expected := map[string]int{
		"2022-blake3-aes-128-gcm":       16,
		"2022-blake3-aes-256-gcm":       32,
		"2022-blake3-chacha20-poly1305": 32,
	}
	for _, engine := range []core.Engine{core.EngineMihomo, core.EngineXray, core.EngineSingBox, core.EngineShadowsocksRust} {
		t.Run(string(engine), func(t *testing.T) {
			protocol, ok := FindProtocol(engine, ProtocolSS2022)
			if !ok || !maps.Equal(protocol.MethodCredentialBytes, expected) {
				t.Fatalf("SS2022 method credential bytes = %v, want %v", protocol.MethodCredentialBytes, expected)
			}
			for _, other := range Protocols(engine) {
				if other.Key != ProtocolSS2022 && other.MethodCredentialBytes != nil {
					t.Errorf("%s unexpectedly declares method credential bytes: %v", other.Key, other.MethodCredentialBytes)
				}
			}
			current := Input{Protocol: ProtocolSS2022, Listen: "127.0.0.1", Username: "unsaved-user", Transport: "raw"}
			for method, keyBytes := range expected {
				t.Run(method, func(t *testing.T) {
					current.Method = method
					regenerated, err := RegeneratePlan(protocol, current)
					if err != nil {
						t.Fatal(err)
					}
					decoded, err := base64.StdEncoding.Strict().DecodeString(regenerated.Credential)
					if err != nil || regenerated.Method != method || len(decoded) != keyBytes {
						t.Fatalf("regeneration produced method %q with %d key bytes, want %s with %d: %v", regenerated.Method, len(decoded), method, keyBytes, err)
					}
					if _, err := Generate(engine, regenerated); err != nil {
						t.Fatalf("regenerated plan is invalid: %v", err)
					}
				})
			}
			current.Method = "not-a-method"
			if _, err := RegeneratePlan(protocol, current); !errors.Is(err, ErrInvalidPlanInput) {
				t.Fatalf("invalid current method error = %v", err)
			}
		})
	}
}

func TestRegeneratePlanPreservesFlowSelection(t *testing.T) {
	for _, engine := range []core.Engine{core.EngineXray, core.EngineMihomo, core.EngineSingBox} {
		t.Run(string(engine), func(t *testing.T) {
			key := ProtocolVLESS
			if engine == core.EngineSingBox {
				key = ProtocolVLESSTLS
			}
			protocol, _ := FindProtocol(engine, key)
			input, err := nativeTLSFixturePlan(protocol)
			if err != nil {
				t.Fatal(err)
			}
			input.RealityEnabled, input.Flow = false, ""
			input.TLSEnabled = true
			input.CertificatePath, input.PrivateKeyPath = "/fixture/server.crt", "/fixture/server.key"
			if engine == core.EngineSingBox {
				input.Flow = "xtls-rprx-vision"
			}
			plan, err := RegeneratePlan(protocol, input)
			if err != nil {
				t.Fatal(err)
			}
			if plan.Flow != input.Flow {
				t.Fatal("regeneration replaced the selected Flow")
			}
			if _, err := Generate(engine, plan); err != nil {
				t.Fatal(err)
			}
		})
	}
}
