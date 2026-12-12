//go:build linux

package agent

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestCoreLogCollectorKeepsBatchUntilAcknowledged(t *testing.T) {
	t.Parallel()
	collector := NewCoreLogCollector()
	collector.append(core.CoreLogEntry{Engine: core.EngineXray, Level: "info", Message: "first", LoggedAt: time.Now()})
	collector.append(core.CoreLogEntry{Engine: core.EngineMihomo, Level: "debug", Message: "second", LoggedAt: time.Now()})
	first := collector.NextBatch()
	if first == nil || len(first.Entries) != 2 || !strings.HasPrefix(first.ID, "log_") {
		t.Fatalf("first batch = %+v", first)
	}
	retry := collector.NextBatch()
	if retry == nil || retry.ID != first.ID || len(retry.Entries) != 2 {
		t.Fatalf("retry batch = %+v", retry)
	}
	if collector.Acknowledge("log_0000000000000000") {
		t.Fatal("collector accepted an unrelated acknowledgment")
	}
	if !collector.Acknowledge(first.ID) || collector.NextBatch() != nil {
		t.Fatal("acknowledged batch remained queued")
	}
}

func TestCoreLogQueueReclaimsSourcesAndWrapsCursors(t *testing.T) {
	collector := NewCoreLogCollector()
	collector.executor = &Executor{}
	entry := core.CoreLogEntry{Engine: core.EngineXray, InstanceID: "main", Level: "info"}
	for i := range coreLogQueueLimit*2 + 1 {
		entry.Message = strconv.Itoa(i)
		collector.appendJournal(entry, entry.Message)
	}
	for batch := collector.NextBatch(); batch != nil; batch = collector.NextBatch() {
		collector.Acknowledge(batch.ID)
	}
	if len(collector.queuedPerSource) != 0 || len(collector.seenCursors) != coreLogQueueLimit*2 {
		t.Fatal("queue retained empty sources or exceeded its cursor budget")
	}
	collector.appendJournal(entry, "1")
	if collector.NextBatch() != nil {
		t.Fatal("accepted cursor still held in the ring")
	}
	collector.appendJournal(entry, "0")
	if batch := collector.NextBatch(); batch == nil || len(batch.Entries) != 1 {
		t.Fatal("evicted cursor prevented a new delivery")
	}
}
