//go:build linux

package agent

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func TestCoreLogQueueEvictsOldestInSourceAndKeepsGlobalOrder(t *testing.T) {
	var queue coreLogQueue
	for i, instance := range []string{"quiet", "hot", "other", "hot", "hot", "new", "hot"} {
		entry := core.CoreLogEntry{Engine: core.EngineXray, InstanceID: instance, Message: strconv.Itoa(i)}
		if dropped := queue.push(entry, 4, 2); dropped != (i >= 4) {
			t.Fatalf("entry %d: dropped=%v size=%d", i, dropped, queue.size)
		}
	}
	// The first hot eviction is in the middle. A new source then evicts the
	// global oldest entry, and the next hot eviction must not touch 'other'.
	var got []string
	for queue.first != nil {
		got = append(got, queue.first.entry.Message)
		queue.remove(queue.first)
	}
	if !slices.Equal(got, []string{"2", "4", "5", "6"}) || queue.size != 0 || queue.last != nil || len(queue.sources) != 0 {
		t.Fatalf("queue order=%v remaining=%+v", got, queue)
	}
	for i := range 3 {
		dropped := queue.push(core.CoreLogEntry{InstanceID: "one", Message: strconv.Itoa(i)}, 4, 1)
		if dropped != (i > 0) || queue.size != 1 || queue.first != queue.last || queue.first.entry.Message != strconv.Itoa(i) {
			t.Fatalf("single-entry source lost its replacement at step %d", i)
		}
	}
}

func TestCoreLogBacklogReservesPendingBatchAcrossOverflow(t *testing.T) {
	collector := NewCoreLogCollector()
	for i := range coreLogQueueLimit {
		collector.append(core.CoreLogEntry{Message: strconv.Itoa(i)})
	}
	first := collector.NextBatch()
	if first == nil || len(first.Entries) != core.MaxCoreLogBatchEntries {
		t.Fatal("missing first batch")
	}
	for i := range coreLogQueueLimit {
		collector.append(core.CoreLogEntry{Message: strconv.Itoa(i + coreLogQueueLimit)})
	}
	if collector.queued.size+len(first.Entries) != coreLogQueueLimit || collector.dropped != coreLogQueueLimit {
		t.Fatalf("queued=%d dropped=%d", collector.queued.size, collector.dropped)
	}
	retry := collector.NextBatch()
	if retry == nil || retry.ID != first.ID || !slices.Equal(retry.Entries, first.Entries) || !collector.Acknowledge(first.ID) {
		t.Fatal("overflow displaced the unacknowledged batch")
	}
	want := coreLogQueueLimit + len(first.Entries)
	for batch := collector.NextBatch(); batch != nil; batch = collector.NextBatch() {
		for _, entry := range batch.Entries {
			if entry.Message != strconv.Itoa(want) {
				t.Fatalf("got %s, expected %d", entry.Message, want)
			}
			want++
		}
		if !collector.Acknowledge(batch.ID) {
			t.Fatal("acknowledgement failed")
		}
	}
	if want != 2*coreLogQueueLimit {
		t.Fatalf("queue stopped at %d", want)
	}
}

func TestCoreLogCollectorKeepsBatchUntilAcknowledged(t *testing.T) {
	t.Parallel()
	collector := NewCoreLogCollector()
	collector.append(core.CoreLogEntry{Engine: core.EngineXray, Level: "info", Message: "first", LoggedAt: time.Now()})
	collector.append(core.CoreLogEntry{Engine: core.EngineMihomo, Level: "debug", Message: "second", LoggedAt: time.Now()})
	first := collector.NextBatch()
	if first == nil || len(first.Entries) != 2 || !strings.HasPrefix(first.ID, "log_") {
		t.Fatalf("first batch = %+v", first)
	}
	snapshot := collector.pendingBatch()
	first.Entries[0].Message = "modified copy"
	if snapshot != collector.pendingBatch() || snapshot.Entries[0].Message != "first" {
		t.Fatal("wire retry must reuse an immutable snapshot")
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
	collector.append(core.CoreLogEntry{Engine: core.EngineXray, Level: "info", Message: "third", LoggedAt: time.Now()})
	if collector.pendingBatch() == snapshot || snapshot.Entries[0].Message != "first" {
		t.Fatal("new batch overwrote an in-flight wire snapshot")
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
	if len(collector.queued.sources) != 0 || len(collector.seenCursors) != coreLogQueueLimit*2 {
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
