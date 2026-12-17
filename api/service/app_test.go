package service

import (
	"sync"
	"testing"
	"time"
)

// TestGetAppVersion
func TestGetAppVersion(t *testing.T) {
	s := &AppService{}
	v := s.GetAppVersion()

	t.Logf("App Version: %s", v)
}

func TestMultipleGetAppVersion(t *testing.T) {
	s := &AppService{}

	//  WaitGroup  goroutine 
	wg := sync.WaitGroup{}
	wg.Add(10) //  10  goroutine
	//  10  goroutine
	for i := 0; i < 10; i++ {
		go func() {
			defer wg.Done() // 
			v := s.GetAppVersion()

			t.Logf("App Version: %s", v)
		}()
	}
	//  goroutine 
	wg.Wait()
}

// A backward clock step must not surface as negative uptime.
func TestUptimeClampsBackwardClock(t *testing.T) {
	previous := startedAt
	t.Cleanup(func() { startedAt = previous })
	startedAt = time.Now().Add(time.Hour)
	if got := (&AppService{}).Uptime(); got != 0 {
		t.Fatalf("Uptime() = %v, want 0 for a start time in the future", got)
	}
}
