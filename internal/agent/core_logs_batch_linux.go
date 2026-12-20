//go:build linux

package agent

import (
	"encoding/json"
	"log/slog"
	"strconv"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func (collector *CoreLogCollector) append(entry core.CoreLogEntry) {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	collector.appendLocked(entry)
}

func (collector *CoreLogCollector) appendJournal(entry core.CoreLogEntry, cursor string) {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	if cursor != "" {
		cursor = entry.Service + "/" + entry.InstanceID + "/" + cursor
		if _, duplicate := collector.seenCursors[cursor]; duplicate {
			return
		}
		if collector.seenCursors == nil {
			collector.seenCursors = make(map[string]struct{})
		}
		collector.seenCursors[cursor] = struct{}{}
		if len(collector.cursorOrder) < coreLogQueueLimit*2 {
			collector.cursorOrder = append(collector.cursorOrder, cursor)
		} else {
			delete(collector.seenCursors, collector.cursorOrder[collector.cursorNext])
			collector.cursorOrder[collector.cursorNext] = cursor
			collector.cursorNext = (collector.cursorNext + 1) % len(collector.cursorOrder)
		}
	}
	collector.appendLocked(entry)
}

type coreLogQueueSource struct {
	engine   core.Engine
	instance string
}

// Entries are ordered both globally and within their source. Eviction always
// removes the oldest entry of a source, even when the global limit wins.
// This keeps hot instances from scanning and shifting the entire backlog.
type coreLogSlot struct {
	entry                    core.CoreLogEntry
	prev, next, nextInSource *coreLogSlot
}

type coreLogFIFO struct {
	first, last *coreLogSlot
	size        int
}

type coreLogQueue struct {
	coreLogFIFO
	sources map[coreLogQueueSource]*coreLogFIFO
}

func (q *coreLogQueue) remove(slot *coreLogSlot) {
	if slot.prev == nil {
		q.first = slot.next
	} else {
		slot.prev.next = slot.next
	}
	if slot.next == nil {
		q.last = slot.prev
	} else {
		slot.next.prev = slot.prev
	}
	q.size--
	key := coreLogQueueSource{slot.entry.Engine, slot.entry.InstanceID}
	if source := q.sources[key]; source != nil {
		source.first = slot.nextInSource
		source.size--
		if source.size == 0 {
			delete(q.sources, key)
		}
	}
}

func (q *coreLogQueue) push(entry core.CoreLogEntry, capacity, sourceLimit int) (dropped bool) {
	key := coreLogQueueSource{entry.Engine, entry.InstanceID}
	source := q.sources[key]
	var slot *coreLogSlot
	if source != nil && source.size >= sourceLimit {
		slot = source.first
	} else if q.size >= capacity {
		slot = q.first
	}
	if slot != nil {
		q.remove(slot)
		dropped = true
	} else {
		slot = new(coreLogSlot)
	}
	*slot = coreLogSlot{entry: entry, prev: q.last}
	if q.last == nil {
		q.first = slot
	} else {
		q.last.next = slot
	}
	q.last = slot
	q.size++
	if sourceLimit > 0 {
		if q.sources == nil {
			q.sources = make(map[coreLogQueueSource]*coreLogFIFO)
		}
		if source == nil {
			source = new(coreLogFIFO)
		}
		if source.size == 0 {
			q.sources[key] = source
			source.first = slot
		} else {
			source.last.nextInSource = slot
		}
		source.last = slot
		source.size++
	}
	return dropped
}

func (collector *CoreLogCollector) appendLocked(entry core.CoreLogEntry) {
	if collector.instanceID != "" {
		entry.InstanceID = collector.instanceID
		entry.Service = collector.instanceService
	}
	if collector.parent != nil {
		collector.parent.append(entry)
		return
	}
	capacity := coreLogQueueLimit - pendingCoreLogCount(collector.pending)
	if capacity <= 0 {
		collector.dropped++
		return
	}
	limit := 0
	if collector.executor != nil {
		limit = max(1, coreLogQueueLimit/max(32, collector.fileBudgetInstances+3))
	}
	if collector.queued.push(entry, capacity, limit) {
		collector.dropped++
	}
	collector.signalReady()
}

// Ready returns a signal channel notified whenever new log entries arrive or
// an acknowledged batch frees subsequent queued entries for immediate upload.
func (collector *CoreLogCollector) Ready() <-chan struct{} {
	if collector == nil {
		return nil
	}
	return collector.ready
}

func (collector *CoreLogCollector) signalReady() {
	if collector.ready == nil {
		return
	}
	select {
	case collector.ready <- struct{}{}:
	default:
	}
}

func (collector *CoreLogCollector) NextBatch() *core.CoreLogBatch {
	return cloneCoreLogBatch(collector.pendingBatch())
}

// The wire writer only reads this snapshot. Neither overflow nor an ACK may
// recycle its backing array: a previous connection may still be encoding it.
func (collector *CoreLogCollector) pendingBatch() *core.CoreLogBatch {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	if collector.pending != nil {
		return collector.pending
	}
	if collector.dropped > 0 {
		slog.Warn("managed core log lines dropped from full in-memory queue", "count", collector.dropped)
		collector.dropped = 0
	}
	if collector.queued.size == 0 {
		return nil
	}
	batchID, err := core.NewID("log")
	if err != nil {
		return nil
	}
	count := min(collector.queued.size, core.MaxCoreLogBatchEntries)
	entries := make([]core.CoreLogEntry, count)
	for i := range entries {
		oldest := collector.queued.first
		entries[i] = oldest.entry
		collector.queued.remove(oldest)
	}
	collector.pending = &core.CoreLogBatch{ID: batchID, Entries: entries}
	return collector.pending
}

func (collector *CoreLogCollector) Acknowledge(batchID string) bool {
	collector.mu.Lock()
	defer collector.mu.Unlock()
	if collector.pending == nil || collector.pending.ID != batchID {
		return false
	}
	collector.pending = nil
	if collector.queued.size > 0 {
		collector.signalReady()
	}
	return true
}

func pendingCoreLogCount(batch *core.CoreLogBatch) int {
	if batch == nil {
		return 0
	}
	return len(batch.Entries)
}

func cloneCoreLogBatch(batch *core.CoreLogBatch) *core.CoreLogBatch {
	if batch == nil {
		return nil
	}
	return &core.CoreLogBatch{ID: batch.ID, Entries: append([]core.CoreLogEntry(nil), batch.Entries...)}
}

func decodeJournalCoreLog(value []byte, unitEngines map[string]core.Engine) (core.CoreLogEntry, string, bool) {
	var record map[string]any
	if json.Unmarshal(value, &record) != nil {
		return core.CoreLogEntry{}, "", false
	}
	cursor := stringField(record["__CURSOR"])
	engine, ok := coreLogEngineForUnit(stringField(record["_SYSTEMD_UNIT"]), unitEngines)
	if !ok {
		return core.CoreLogEntry{}, cursor, false
	}
	messageValue, ok := journalMessageField(record["MESSAGE"])
	if !ok {
		return core.CoreLogEntry{}, cursor, false
	}
	message := sanitizeCoreLogMessage(messageValue)
	if message == "" {
		return core.CoreLogEntry{}, cursor, false
	}
	loggedAt := time.Now().UTC()
	if microseconds, err := strconv.ParseInt(stringField(record["__REALTIME_TIMESTAMP"]), 10, 64); err == nil && microseconds > 0 {
		loggedAt = time.UnixMicro(microseconds).UTC()
	}
	priority, err := strconv.Atoi(stringField(record["PRIORITY"]))
	if err != nil {
		priority = 6
	}
	level := coreLogLevelForPriority(priority)
	if engine == core.EngineShadowsocksRust {
		level = ssRustLogLevel(message, level)
	}
	service := stringField(record["_SYSTEMD_UNIT"])
	instance, _ := core.CoreLogInstance(engine, service)
	if instance == "" {
		instance = "main"
	}
	return core.CoreLogEntry{Engine: engine, Level: level, Message: message, LoggedAt: loggedAt, InstanceID: instance, Service: service}, cursor, true
}

func stringField(value any) string {
	result, _ := value.(string)
	return result
}

// journalMessageField accepts both normal JSON strings and the byte-array
// representation journald uses when MESSAGE contains control bytes (for
// example sing-box ANSI color escapes). Every element must be an integral byte;
// malformed or oversized arrays fail closed before allocation or enqueue.
func journalMessageField(value any) (string, bool) {
	if result, ok := value.(string); ok {
		return result, true
	}
	values, ok := value.([]any)
	if !ok || len(values) > coreLogFileMaxLine {
		return "", false
	}
	bytes := make([]byte, len(values))
	for index, value := range values {
		number, ok := value.(float64)
		if !ok || number < 0 || number > 255 || number != float64(byte(number)) {
			return "", false
		}
		bytes[index] = byte(number)
	}
	return string(bytes), true
}

func coreLogEngineForUnit(unit string, unitEngines map[string]core.Engine) (core.Engine, bool) {
	engine, ok := unitEngines[unit]
	return engine, ok
}

func coreLogLevelForPriority(priority int) string {
	switch {
	case priority <= 2:
		return "critical"
	case priority == 3:
		return "error"
	case priority == 4:
		return "warning"
	case priority >= 7:
		return "debug"
	default:
		return "info"
	}
}
