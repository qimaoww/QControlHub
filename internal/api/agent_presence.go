package api

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/qimaoww/qcontrolhub/internal/core"
	"github.com/qimaoww/qcontrolhub/internal/notify"
)

// MonitorAgentPresence retains the existing durable transitions and runs bounded
// database detection separately from external delivery workers.
func (s *Server) MonitorAgentPresence(ctx context.Context) {
	sender := notify.NewSender()
	defer sender.HTTP.CloseIdleConnections()
	var workers sync.WaitGroup
	defer workers.Wait()
	for range 4 {
		workers.Go(func() { s.notificationDeliveryWorker(ctx, sender) })
	}
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	maintenance := time.NewTicker(time.Minute)
	defer maintenance.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			op, cancel := context.WithTimeout(ctx, 15*time.Second)
			settings, err := s.store.PanelSettings(op)
			if err == nil {
				_, err = s.store.AgentPresenceTransitions(op, time.Now().UTC(), time.Duration(settings.AgentOfflineThresholdSeconds)*time.Second)
			}
			if err == nil {
				_, err = s.store.ClaimTrafficQuotaTransitions(op)
			}
			if err == nil {
				if cached, cacheErr := s.store.NotificationUpdateStatus(op); cacheErr == nil && cached.Version != "" {
					available, _ := imageVersionStatus(s.controlPlaneVersion, cached.Version)
					err = s.store.SetNotificationUpdateComparison(op, cached.Version, available)
				}
			}
			if err == nil {
				err = s.store.ScanNotifications(op)
			}
			if err != nil && ctx.Err() == nil {
				slog.Warn("scan notifications", "error", err)
			}
			cancel()
		case <-maintenance.C:
			op, cancel := context.WithTimeout(ctx, 20*time.Second)
			if s.store.NotificationUpdateDue(op) {
				s.refreshNotificationUpdate(op, false)
			}
			if err := s.store.CleanNotificationRecords(op); err != nil && ctx.Err() == nil {
				slog.Warn("clean notification records", "error", err)
			}
			cancel()
		}
	}
}

func (s *Server) notificationDeliveryWorker(ctx context.Context, sender *notify.Sender) {
	delay := time.Second
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			op, cancel := context.WithTimeout(ctx, 20*time.Second)
			claimed, err := s.store.DeliverNotification(op, sender, s.notifier.Secret, s.notificationRegion)
			cancel()
			if ctx.Err() != nil {
				return
			}
			// The store still enforces channel cooldown and retry leases. Drain
			// unrelated channels promptly, but back off on idle or failed reads.
			if err != nil {
				slog.Warn("process notification delivery", "error", err)
				delay = time.Second
			} else if claimed {
				delay = 250 * time.Millisecond
			} else {
				delay = min(2*time.Second, delay*2)
			}
			timer.Reset(delay)
		}
	}
}

func (s *Server) notificationRegion(ctx context.Context, agent core.Agent) string {
	address := agentGeoIP(agent)
	if !address.IsValid() {
		return ""
	}
	region, err := s.geoip.LookupCountry(ctx, address)
	if err != nil {
		return ""
	}
	return region.ISOCode
}
