// Package trafficwire transfers complete traffic snapshots over one ordered WSS
// session. A reader publishes a snapshot only with its final control envelope.
package trafficwire

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/qimaoww/qcontrolhub/internal/core"
)

const (
	Legacy   = "qcontrolhub.agent.v1"
	Batched  = "qcontrolhub.agent.traffic-batch.v1"
	partType = "traffic_part"
	// Apply the existing per-frame byte budget to each group in the full port space.
	maxSnapshotBytes = ((core.MaxTrafficPorts + core.LegacyTrafficPorts - 1) / core.LegacyTrafficPorts) * core.MaxCoreLogWireBytes
)

func Write(ctx context.Context, conn *websocket.Conn, msg core.WireMessage) error {
	usage := msg.TrafficUsage
	if msg.Heartbeat != nil {
		if len(usage) > 0 {
			return errors.New("ambiguous heartbeat traffic usage")
		}
		usage = msg.Heartbeat.TrafficUsage
	}
	if len(msg.TrafficPolicies) > 0 && len(usage) > 0 {
		return errors.New("ambiguous traffic snapshot")
	}
	count := len(msg.TrafficPolicies) + len(usage)
	if count == 0 {
		return wsjson.Write(ctx, conn, msg)
	}
	if conn.Subprotocol() != Batched {
		if count > core.LegacyTrafficPorts {
			if msg.Type == core.WireHello {
				if err := wsjson.Write(ctx, conn, core.WireMessage{Type: core.WireError, Error: core.TrafficUpgradeRequired}); err != nil {
					return err
				}
			}
			return errors.New(core.TrafficUpgradeRequired)
		}
		return wsjson.Write(ctx, conn, msg)
	}
	if count > core.MaxTrafficPorts {
		return errors.New("invalid traffic snapshot count")
	}
	if count <= core.LegacyTrafficPorts {
		data, err := json.Marshal(msg)
		if err != nil {
			return err
		}
		if len(data) <= core.MaxCoreLogWireBytes {
			return conn.Write(ctx, websocket.MessageText, data)
		}
	}
	id, err := core.NewID("trf")
	if err != nil {
		return err
	}
	msg.BatchID = id
	policies := msg.TrafficPolicies
	msg.TrafficPolicies, msg.TrafficUsage = nil, nil
	if msg.Heartbeat != nil {
		hb := *msg.Heartbeat
		hb.TrafficUsage = nil
		msg.Heartbeat = &hb
	}
	sentBytes := 0
	for offset := 0; offset < count; {
		n := min(core.LegacyTrafficPorts, count-offset)
		for {
			part := core.WireMessage{Type: partType, BatchID: id, TrafficOffset: offset, TrafficTotal: count}
			if len(policies) > 0 {
				part.TrafficPolicies = policies[offset : offset+n]
			} else {
				part.TrafficUsage = usage[offset : offset+n]
			}
			data, err := json.Marshal(part)
			if err != nil {
				return err
			}
			if len(data) <= core.MaxCoreLogWireBytes {
				sentBytes += len(data)
				if sentBytes > maxSnapshotBytes {
					return errors.New("traffic snapshot exceeds byte budget")
				}
				if err = conn.Write(ctx, websocket.MessageText, data); err != nil {
					return err
				}
				break
			}
			if n == 1 {
				return errors.New("traffic record exceeds frame size")
			}
			n = (n + 1) / 2
		}
		offset += n
	}
	return wsjson.Write(ctx, conn, msg)
}

// Read receives policies on the Agent and usage on the control plane. Parts
// cannot carry tasks, imply an empty policy set, or be reused by a new session.
func Read(ctx context.Context, conn *websocket.Conn, policies bool, out *core.WireMessage) error {
	var msg core.WireMessage
	_, data, err := conn.Read(ctx)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, &msg); err != nil {
		return err
	}
	if msg.Type != partType {
		if len(msg.TrafficPolicies) > core.LegacyTrafficPorts || len(msg.TrafficUsage) > core.LegacyTrafficPorts ||
			msg.Heartbeat != nil && len(msg.Heartbeat.TrafficUsage) > core.LegacyTrafficPorts {
			return errors.New("large traffic snapshot requires batched transfer")
		}
		if msg.BatchID != "" && (msg.Type == core.WireHello || msg.Type == core.WireHeartbeat || msg.Type == core.WireMetrics || msg.Type == core.WireResult) {
			return errors.New("missing traffic snapshot parts")
		}
		*out = msg
		return nil
	}
	if conn.Subprotocol() != Batched || !core.ValidPortTrafficPolicyID(msg.BatchID) || msg.TrafficTotal < 1 || msg.TrafficTotal > core.MaxTrafficPorts {
		return errors.New("invalid traffic snapshot header")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	id, total := msg.BatchID, msg.TrafficTotal
	bytesRead := 0
	var collectedPolicies []core.PortTrafficPolicy
	var collectedUsage []core.PortTrafficUsage
	for offset := 0; offset < total; {
		bytesRead += len(data)
		if len(data) > core.MaxCoreLogWireBytes || bytesRead > maxSnapshotBytes {
			return errors.New("traffic snapshot exceeds byte budget")
		}
		n := len(msg.TrafficPolicies) + len(msg.TrafficUsage)
		if msg.Type != partType || msg.BatchID != id || msg.TrafficTotal != total || msg.TrafficOffset != offset ||
			n == 0 || n > core.LegacyTrafficPorts || n > total-offset || (policies && n != len(msg.TrafficPolicies)) || (!policies && n != len(msg.TrafficUsage)) {
			return errors.New("incomplete or out-of-order traffic snapshot")
		}
		collectedPolicies = append(collectedPolicies, msg.TrafficPolicies...)
		collectedUsage = append(collectedUsage, msg.TrafficUsage...)
		offset += n
		msg = core.WireMessage{}
		_, data, err = conn.Read(ctx)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &msg); err != nil {
			return err
		}
	}
	if msg.BatchID != id || len(msg.TrafficPolicies) != 0 || len(msg.TrafficUsage) != 0 {
		return errors.New("invalid traffic snapshot commit")
	}
	switch {
	case policies && msg.Type == core.WireHello:
		msg.TrafficPolicies = collectedPolicies
	case !policies && msg.Type == core.WireHeartbeat && msg.Heartbeat != nil && len(msg.Heartbeat.TrafficUsage) == 0:
		msg.Heartbeat.TrafficUsage = collectedUsage
	case !policies && (msg.Type == core.WireMetrics || msg.Type == core.WireResult):
		msg.TrafficUsage = collectedUsage
	default:
		return fmt.Errorf("unexpected traffic snapshot commit %q", msg.Type)
	}
	msg.BatchID = ""
	*out = msg
	return nil
}
