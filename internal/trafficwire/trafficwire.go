// Package trafficwire transfers complete traffic snapshots over one ordered WSS
// session. A reader publishes a snapshot only with its final control envelope.
package trafficwire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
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
	if err := ctx.Err(); err != nil {
		return err
	}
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
	policies := msg.TrafficPolicies
	msg.TrafficPolicies, msg.TrafficUsage = nil, nil
	if msg.Heartbeat != nil {
		hb := *msg.Heartbeat
		hb.TrafficUsage = nil
		msg.Heartbeat = &hb
	}
	if len(policies) > 0 {
		return writeSnapshot(ctx, conn, msg, policies, true)
	}
	return writeSnapshot(ctx, conn, msg, usage, false)
}

func checkPartSize(previous, size int) error {
	if size > core.MaxCoreLogWireBytes || previous > maxSnapshotBytes-size {
		return errors.New("traffic snapshot exceeds byte budget")
	}
	return nil
}

// A normal heartbeat nests its traffic in the heartbeat object. Parts always
// carry a top-level array. Marshal the actual control fields in either case.
func beginFrame(frame *bytes.Buffer, msg core.WireMessage, policies bool) (string, error) {
	heartbeat := msg.Heartbeat
	if !policies {
		msg.Heartbeat = nil
	}
	header, err := json.Marshal(msg)
	if err != nil {
		return "", err
	}
	frame.Reset()
	frame.Write(header[:len(header)-1]) // Extend the object with the array.
	switch {
	case policies:
		frame.WriteString(`,"traffic_policies":[`)
		return `]}`, nil
	case heartbeat == nil:
		frame.WriteString(`,"traffic_usage":[`)
		return `]}`, nil
	default:
		data, err := json.Marshal(heartbeat)
		if err != nil {
			return "", err
		}
		frame.WriteString(`,"heartbeat":`)
		frame.Write(data[:len(data)-1])
		if len(data) > len(`{}`) {
			frame.WriteByte(',')
		}
		frame.WriteString(`"traffic_usage":[`)
		return `]}}`, nil
	}
}

// Encode one record at a time, carrying the first record that didn't fit to
// the next part. Both buffers are local to this transfer. Never marshal a
// speculative array of hundreds of potentially oversized records.
func writeSnapshot[T any](ctx context.Context, conn *websocket.Conn, msg core.WireMessage, rows []T, policies bool) error {
	var frame, row bytes.Buffer
	encoder := json.NewEncoder(&row)
	fill := func(header core.WireMessage, start int) (int, error) {
		end, err := beginFrame(&frame, header, policies)
		if err != nil {
			return 0, err
		}
		offset := start
		for offset < len(rows) && offset-start < core.LegacyTrafficPorts {
			if err := ctx.Err(); err != nil {
				return 0, err
			}
			if row.Len() == 0 {
				if err := encoder.Encode(&rows[offset]); err != nil {
					return 0, err
				}
				row.Truncate(row.Len() - 1) // Encoder's trailing newline.
			}
			length := frame.Len() + row.Len() + len(end)
			if offset != start {
				length++ // comma
			}
			if length > core.MaxCoreLogWireBytes {
				break
			}
			if offset != start {
				frame.WriteByte(',')
			}
			frame.Write(row.Bytes())
			row.Reset()
			offset++
		}
		frame.WriteString(end)
		return offset, nil
	}
	if len(rows) <= core.LegacyTrafficPorts {
		n, err := fill(msg, 0)
		if err != nil {
			return err
		}
		if n == len(rows) {
			return conn.Write(ctx, websocket.MessageText, frame.Bytes())
		}
		row.Reset() // Restart once with part headers instead of the full envelope.
	}
	id, err := core.NewID("trf")
	if err != nil {
		return err
	}
	msg.BatchID = id
	commit, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if len(commit) > core.MaxCoreLogWireBytes {
		return errors.New("traffic snapshot commit exceeds frame size")
	}
	sentBytes := 0
	for offset := 0; offset < len(rows); {
		part := core.WireMessage{Type: partType, BatchID: id, TrafficOffset: offset, TrafficTotal: len(rows)}
		next, err := fill(part, offset)
		if err != nil {
			return err
		}
		if next == offset {
			return errors.New("traffic record exceeds frame size")
		}
		if err := checkPartSize(sentBytes, frame.Len()); err != nil {
			return err
		}
		if err := conn.Write(ctx, websocket.MessageText, frame.Bytes()); err != nil {
			return err
		}
		sentBytes += frame.Len()
		offset = next
	}
	return conn.Write(ctx, websocket.MessageText, commit)
}

// Bound the decoded array itself: tiny objects can fit many more than 256
// entries into a legal frame. Never reserve memory based on traffic_total.
type trafficRows[T any] []T

func (rows *trafficRows[T]) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("null")) {
		*rows = nil
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if token, err := d.Token(); err != nil || token != json.Delim('[') {
		return errors.New("invalid traffic array")
	}
	// Estimate only within this frame. A short frame advertising a large
	// snapshot must not reserve even a full part's worth of records.
	part := make([]T, 0, min(core.LegacyTrafficPorts, len(data)/256))
	for d.More() {
		if len(part) == core.LegacyTrafficPorts {
			return errors.New("too many traffic records in frame")
		}
		var record T
		part = append(part, record)
		if err := d.Decode(&part[len(part)-1]); err != nil {
			return err
		}
	}
	if _, err := d.Token(); err != nil {
		return err
	}
	if len(part)*2 < cap(part) {
		part = slices.Clone(part)
	}
	*rows = part
	return nil
}

func decodeFrame(data []byte) (core.WireMessage, error) {
	var frame struct {
		core.WireMessage
		Policies trafficRows[core.PortTrafficPolicy] `json:"traffic_policies"`
		Usage    trafficRows[core.PortTrafficUsage]  `json:"traffic_usage"`
		Beat     *struct {
			core.HeartbeatRequest
			Usage trafficRows[core.PortTrafficUsage] `json:"traffic_usage"`
		} `json:"heartbeat"`
	}
	if err := json.Unmarshal(data, &frame); err != nil {
		return core.WireMessage{}, err
	}
	frame.TrafficPolicies, frame.TrafficUsage = frame.Policies, frame.Usage
	if frame.Beat != nil {
		frame.Heartbeat = &frame.Beat.HeartbeatRequest
		frame.Heartbeat.TrafficUsage = frame.Beat.Usage
	}
	return frame.WireMessage, nil
}

// Read receives policies on the Agent and usage on the control plane. Parts
// cannot carry tasks, imply an empty policy set, or be reused by a new session.
func Read(ctx context.Context, conn *websocket.Conn, policies bool, out *core.WireMessage) error {
	var data bytes.Buffer
	read := func(ctx context.Context, limit int) (core.WireMessage, error) {
		if err := ctx.Err(); err != nil {
			return core.WireMessage{}, err
		}
		_, r, err := conn.Reader(ctx)
		if err != nil {
			return core.WireMessage{}, err
		}
		data.Reset()
		if _, err := data.ReadFrom(io.LimitReader(r, int64(limit)+1)); err != nil {
			return core.WireMessage{}, err
		}
		if data.Len() > limit {
			return core.WireMessage{}, errors.New("traffic snapshot exceeds byte budget")
		}
		return decodeFrame(data.Bytes())
	}
	// The initial envelope can also be a configuration task, not a part.
	msg, err := read(ctx, core.MaxConfigEnvelopeBytes)
	if err != nil {
		return err
	}
	if msg.Type != partType {
		if conn.Subprotocol() == Batched && data.Len() > core.MaxCoreLogWireBytes &&
			(len(msg.TrafficPolicies) != 0 || len(msg.TrafficUsage) != 0 || msg.Heartbeat != nil && len(msg.Heartbeat.TrafficUsage) != 0) {
			return errors.New("traffic snapshot exceeds byte budget")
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
	var collectedPolicies [][]core.PortTrafficPolicy
	var collectedUsage [][]core.PortTrafficUsage
	for offset := 0; offset < total; {
		if err := checkPartSize(bytesRead, data.Len()); err != nil {
			return err
		}
		bytesRead += data.Len()
		n := len(msg.TrafficPolicies) + len(msg.TrafficUsage)
		if msg.Type != partType || msg.Heartbeat != nil || msg.Task != nil || msg.Result != nil ||
			msg.BatchID != id || msg.TrafficTotal != total || msg.TrafficOffset != offset ||
			n == 0 || n > core.LegacyTrafficPorts || n > total-offset || (policies && n != len(msg.TrafficPolicies)) || (!policies && n != len(msg.TrafficUsage)) {
			return errors.New("incomplete or out-of-order traffic snapshot")
		}
		if policies {
			collectedPolicies = append(collectedPolicies, msg.TrafficPolicies)
		} else {
			collectedUsage = append(collectedUsage, msg.TrafficUsage)
		}
		offset += n
		msg, err = read(ctx, core.MaxCoreLogWireBytes)
		if err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Only now do the validated parts prove the final allocation size.
	if msg.BatchID != id || len(msg.TrafficPolicies) != 0 || len(msg.TrafficUsage) != 0 {
		return errors.New("invalid traffic snapshot commit")
	}
	switch {
	case policies && msg.Type == core.WireHello:
		msg.TrafficPolicies = slices.Concat(collectedPolicies...)
	case !policies && msg.Type == core.WireHeartbeat && msg.Heartbeat != nil && len(msg.Heartbeat.TrafficUsage) == 0:
		msg.Heartbeat.TrafficUsage = slices.Concat(collectedUsage...)
	case !policies && (msg.Type == core.WireMetrics || msg.Type == core.WireResult):
		msg.TrafficUsage = slices.Concat(collectedUsage...)
	default:
		return fmt.Errorf("unexpected traffic snapshot commit %q", msg.Type)
	}
	msg.BatchID = ""
	*out = msg
	return nil
}
