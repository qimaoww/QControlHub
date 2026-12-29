package core

import (
	"testing"
	"testing/synctest"
	"time"
)

func TestAgentReportTimerPolicyChangesKeepElapsedTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		timer := NewAgentReportTimer(15 * time.Second)
		defer timer.Stop()
		start := time.Now()
		for _, seconds := range []int{15, 10, 15, 10} {
			time.Sleep(2 * time.Second)
			timer.SetInterval(time.Duration(seconds) * time.Second)
		}
		if elapsed := (<-timer.C).Sub(start); elapsed != 10*time.Second {
			t.Fatalf("first report due after %v, want 10s", elapsed)
		}
		timer.MarkReport()
		time.Sleep(8 * time.Second)
		timer.SetInterval(30 * time.Second)
		if elapsed := (<-timer.C).Sub(start); elapsed != 40*time.Second {
			t.Fatalf("second report due after %v, want 10s + 30s", elapsed)
		}
	})
}

func TestAgentReportTimerShorterDeadlineOnSilentSession(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		timer := NewAgentReportTimer(95 * time.Second)
		time.Sleep(40 * time.Second)
		timer.MarkReport()
		time.Sleep(60 * time.Second)
		timer.SetInterval(50 * time.Second)
		select {
		case <-timer.C:
		default:
			t.Fatal("shortening an expired silence deadline granted a fresh timeout")
		}
		timer.Stop()
		// A racing metrics worker must not rearm a closed session.
		timer.MarkReport()
		timer.SetInterval(time.Second)
		time.Sleep(time.Minute)
		select {
		case <-timer.C:
			t.Fatal("stopped timer was rearmed")
		default:
		}
	})
}
