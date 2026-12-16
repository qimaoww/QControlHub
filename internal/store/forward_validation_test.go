package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/qimaoww/qcontrolhub/internal/serverconfig"
)

func TestForwardChainHasNoDepthCutoff(t *testing.T) {
	const depth = 10000
	hops := make([]forwardHop, depth)
	for i := range hops {
		id := fmt.Sprint(i)
		target := serverconfig.ForwardTarget{AgentID: id, ConfigID: id, Tag: "same", Port: 8080, Protocol: serverconfig.ProtocolPortForward}
		hops[i] = forwardHop{option: ForwardOption{Target: target, Address: "relay.example.test", Port: 8080, Network: "tcp"}, version: 1}
		if i > 0 {
			hops[i-1].next = &hops[i].option.Target
			hops[i-1].nextAddress, hops[i-1].nextPort = hops[i].option.Address, hops[i].option.Port
		}
	}
	check := func() (map[string]int, error) {
		graph, err := newForwardGraph(t.Context(), hops)
		if err != nil {
			return nil, err
		}
		return graph.dependencies(t.Context(), map[string]int{"0": 1})
	}
	if versions, err := check(); err != nil || len(versions) != depth {
		t.Fatalf("resolved %d hops: %v", len(versions), err)
	}
	hops[depth-1].next = &hops[depth/2].option.Target
	hops[depth-1].nextAddress, hops[depth-1].nextPort = "relay.example.test", 8080
	if _, err := check(); err == nil || !strings.Contains(err.Error(), "循环") {
		t.Fatalf("indirect cycle accepted: %v", err)
	}
}

func TestManualLoopbackUsesLocalTransportAndNativePort(t *testing.T) {
	hop := func(agent, tag, network string, port, to int) forwardHop {
		target := serverconfig.ForwardTarget{AgentID: agent, ConfigID: agent, Tag: tag, Port: port, Protocol: serverconfig.ProtocolPortForward}
		return forwardHop{listen: "::", option: ForwardOption{Target: target, Address: "gateway.example.test", Port: port + 100, Network: network},
			version: 1, nextAddress: "[::1]", nextPort: to}
	}
	for _, test := range []struct {
		name, agent, network string
		cycle                bool
	}{
		{"same host", "a", "tcp", true},
		{"other host", "b", "tcp", false},
		{"other protocol", "a", "udp", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			g, err := newForwardGraph(t.Context(), []forwardHop{hop("a", "one", "tcp", 2000, 3000), hop(test.agent, "two", test.network, 3000, 2000)})
			if err != nil {
				t.Fatal(err)
			}
			_, err = g.dependencies(t.Context(), map[string]int{"a": 1})
			if test.cycle && !errors.Is(err, ErrInvalid) || !test.cycle && err != nil {
				t.Fatalf("cycle=%v, error=%v", test.cycle, err)
			}
		})
	}
}
