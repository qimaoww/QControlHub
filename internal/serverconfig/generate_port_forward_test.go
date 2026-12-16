package serverconfig

import (
	"strings"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestPortForwardPlansGenerateNativeSyntaxAndRoundTrip(t *testing.T) {
	t.Parallel()
	for _, engine := range []core.Engine{core.EngineMihomo, core.EngineXray, core.EngineSingBox} {
		engine := engine
		t.Run(string(engine), func(t *testing.T) {
			t.Parallel()
			input := Input{
				Protocol: ProtocolPortForward, Tag: "forward-in", Listen: "0.0.0.0", Port: 28080,
				Transport: "raw", TargetAddress: "10.20.30.40", TargetPort: 8080, Network: "tcp,udp",
				ForwardTarget: &ForwardTarget{AgentID: "peer", Engine: core.EngineXray, ConfigID: "destination", Tag: "relay", Port: 8080, Protocol: ProtocolPortForward},
			}
			content, err := Generate(engine, input)
			if err != nil {
				t.Fatal(err)
			}
			if err := core.ValidateConfig(engine, content); err != nil {
				t.Fatalf("generated configuration is invalid: %v\n%s", err, content)
			}
			parsed, ok := Parse(engine, content)
			if !ok || parsed.Protocol != ProtocolPortForward || parsed.Tag != input.Tag || parsed.Listen != input.Listen ||
				parsed.Port != input.Port || parsed.TargetAddress != input.TargetAddress || parsed.TargetPort != input.TargetPort || parsed.Network != input.Network {
				t.Fatalf("Parse(%s) = %+v, %v\n%s", engine, parsed, ok, content)
			}
			private, form, err := MarshalPresetMetadata(engine, input, "")
			if err != nil || private != "" || strings.Contains(content, "forward_target") {
				t.Fatalf("reference should only live in form metadata: %v", err)
			}
			updated := parsed
			updated.TargetPort++
			if err := ApplyClientMetadata(&updated, form.String()); err != nil || updated.ForwardTarget != nil {
				t.Fatalf("raw retarget retained a stale reference: %v", err)
			}
			if err := ApplyClientMetadata(&parsed, form.String()); err != nil || parsed.ForwardTarget == nil || *parsed.ForwardTarget != *input.ForwardTarget {
				t.Fatalf("reference lost on hydration: %v", err)
			}
			switch engine {
			case core.EngineMihomo:
				for _, want := range []string{"type: tunnel", "target: 10.20.30.40:8080", "- tcp", "- udp"} {
					if !strings.Contains(content, want) {
						t.Errorf("Mihomo port forward is missing %q:\n%s", want, content)
					}
				}
			case core.EngineXray:
				for _, want := range []string{`"protocol": "tunnel"`, `"network": "tcp,udp"`, `"address": "10.20.30.40"`, `"port": 8080`} {
					if !strings.Contains(content, want) {
						t.Errorf("Xray port forward is missing %q:\n%s", want, content)
					}
				}
			case core.EngineSingBox:
				for _, want := range []string{`"type": "direct"`, `"override_address": "10.20.30.40"`, `"override_port": 8080`} {
					if !strings.Contains(content, want) {
						t.Errorf("sing-box port forward is missing %q:\n%s", want, content)
					}
				}
				if strings.Contains(content, `"network"`) {
					t.Errorf("sing-box must omit network to enable both TCP and UDP:\n%s", content)
				}
			}
		})
	}
}

func TestPortForwardPlanDefaultsRegenerateAndValidate(t *testing.T) {
	t.Parallel()
	protocol, ok := FindProtocol(core.EngineMihomo, ProtocolPortForward)
	if !ok || !protocol.PortForward {
		t.Fatal("Mihomo port-forward preset not found")
	}
	plan, err := NewPlan(protocol)
	if err != nil {
		t.Fatal(err)
	}
	if plan.TargetAddress != "" || plan.TargetPort != 0 || plan.Network != "tcp" || plan.Credential != "" {
		t.Fatalf("port-forward defaults = %+v", plan)
	}
	current := plan
	current.TargetAddress = "backend.example.com"
	current.TargetPort = 9443
	current.Network = "udp"
	current.ForwardTarget = &ForwardTarget{AgentID: "peer", Port: 9443, Protocol: ProtocolPortForward}
	regenerated, err := RegeneratePlan(protocol, current)
	if err != nil {
		t.Fatal(err)
	}
	if regenerated.Tag == current.Tag || regenerated.Port == current.Port {
		t.Fatalf("regeneration did not replace generated values: current=%+v regenerated=%+v", current, regenerated)
	}
	if regenerated.TargetAddress != current.TargetAddress || regenerated.TargetPort != current.TargetPort || regenerated.Network != current.Network ||
		regenerated.ForwardTarget == nil || *regenerated.ForwardTarget != *current.ForwardTarget {
		t.Fatalf("regeneration discarded the selected target: current=%+v regenerated=%+v", current, regenerated)
	}

	for _, test := range []struct {
		name   string
		mutate func(*Input)
		want   string
	}{
		{name: "target", mutate: func(input *Input) { input.TargetAddress = "bad_target" }, want: "有效域名"},
		{name: "target port", mutate: func(input *Input) { input.TargetPort = 0 }, want: "目标端口"},
		{name: "network", mutate: func(input *Input) { input.Network = "icmp" }, want: "转发协议"},
		{name: "transport", mutate: func(input *Input) { input.Transport = "websocket" }, want: "原生 TCP/UDP"},
	} {
		t.Run(test.name, func(t *testing.T) {
			invalid := current
			test.mutate(&invalid)
			if _, err := Generate(core.EngineMihomo, invalid); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("Generate() error = %v, want %q", err, test.want)
			}
		})
	}
}

func TestXrayForwardRuntimeAliases(t *testing.T) {
	const source = `{"extra":9007199254740993,"inbounds":[
		{"protocol":"tunnel","tag":"legacy","port":20001,"settings":{"allowedNetwork":"udp","rewriteAddress":"relay.test","rewritePort":8080}},
		{"protocol":"dokodemo-door","tag":"mixed","port":20002,"settings":{"address":"peer.test","rewriteAddress":"ignored.test","port":0,"rewritePort":443,"network":"tcp","allowedNetwork":"udp"}},
		{"protocol":"vmess","tag":"unrelated","port":20003,"settings":{"rewritePort":1234}}]}`
	ports := DiscoverTrafficPorts(core.EngineXray, source)
	if len(ports) != 3 || ports[0].Protocol != core.TrafficProtocolUDP || ports[1].Protocol != core.TrafficProtocolTCP {
		t.Fatalf("listener networks do not match Xray precedence: %+v", ports)
	}
	for _, state := range []ManagedState{{}, {Disabled: []ManagedResource{{Section: "inbounds", Tag: "unrelated"}}}} {
		runtime, err := CompileManagedConfig(core.EngineXray, source, state)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(runtime, `"extra":9007199254740993`) || (len(state.Disabled) == 0) != strings.Contains(runtime, `"rewritePort":1234`) {
			t.Fatalf("runtime changed unrelated values: %s", runtime)
		}
		root, err := managedDocument(core.EngineXray, runtime)
		if err != nil {
			t.Fatal(err)
		}
		entries := root["inbounds"].([]any)
		first := mapValue(mapValue(entries[0])["settings"])
		second := mapValue(mapValue(entries[1])["settings"])
		if first["network"] != "udp" || first["address"] != "relay.test" || intValue(first["port"]) != 8080 ||
			second["network"] != "tcp" || second["address"] != "peer.test" || intValue(second["port"]) != 443 {
			t.Fatalf("incorrect runtime forward targets: %s", runtime)
		}
	}
}
