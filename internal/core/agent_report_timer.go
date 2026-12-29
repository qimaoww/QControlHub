package core

import (
	"sync"
	"time"
)

// AgentReportTimer measures a reporting interval or a silence timeout from
// the last report (initially session start), never from a policy update.
type AgentReportTimer struct {
	C <-chan time.Time

	// The Agent collects metrics independently of its policy reader.
	mu         sync.Mutex
	timer      *time.Timer
	lastReport time.Time
	interval   time.Duration
}

func NewAgentReportTimer(interval time.Duration) *AgentReportTimer {
	now := time.Now()
	timer := time.NewTimer(interval)
	return &AgentReportTimer{C: timer.C, timer: timer, lastReport: now, interval: interval}
}

func (t *AgentReportTimer) MarkReport() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.timer != nil {
		t.lastReport = time.Now()
		t.timer.Reset(t.interval)
	}
}

func (t *AgentReportTimer) SetInterval(interval time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.timer != nil && interval != t.interval {
		t.interval = interval
		// An already overdue report is due immediately, not one interval later.
		t.timer.Reset(time.Until(t.lastReport.Add(interval)))
	}
}

func (t *AgentReportTimer) Stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
}
