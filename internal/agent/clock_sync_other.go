//go:build !linux

package agent

import (
	"context"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
)

func collectClockSync(context.Context) *core.ClockSyncStatus {
	return &core.ClockSyncStatus{Status: "unavailable", CheckedAt: time.Now().UTC()}
}

// Clock snapshots are shared with the session writer. Replace the entire
// snapshot on refresh; never mutate it or its offset after publication.
func (c *Client) cachedClockSync(ctx context.Context) *core.ClockSyncStatus {
	c.clockSyncMu.Lock()
	defer c.clockSyncMu.Unlock()
	if c.clockSync == nil || time.Since(c.clockSync.CheckedAt) >= 30*time.Second {
		c.clockSync = collectClockSync(ctx)
	}
	return c.clockSync
}

func (c *Client) cachedClockSyncSnapshot(ctx context.Context) *core.ClockSyncStatus {
	return c.cachedClockSync(ctx)
}
