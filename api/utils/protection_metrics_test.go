package utils

import (
	"sync"
	"testing"
)

func denialCount(t *testing.T, metrics ProtectionMetrics, class RateClass, scope RateScope) uint64 {
	t.Helper()
	for _, denial := range metrics.RateLimitDenials {
		if denial.Class == class && denial.Scope == scope {
			return denial.Count
		}
	}
	t.Fatalf("denial cell %s/%s missing from snapshot", class, scope)
	return 0
}

func TestProtectionMetricsCounters(t *testing.T) {
	ResetProtectionMetrics()
	t.Cleanup(ResetProtectionMetrics)

	RecordRateLimitDenial(RateClassPublic, RateScopeIP)
	RecordRateLimitDenial(RateClassPublic, RateScopeIP)
	RecordRateLimitDenial(RateClassSensitive, RateScopeUser)
	RecordRateLimitDenial(RateClassAdmin, RateScopeGlobal)
	RecordBodyLimitRejection()

	metrics := ProtectionMetricsSnapshot()
	if got := denialCount(t, metrics, RateClassPublic, RateScopeIP); got != 2 {
		t.Fatalf("public/ip = %d, want 2", got)
	}
	if got := denialCount(t, metrics, RateClassSensitive, RateScopeUser); got != 1 {
		t.Fatalf("sensitive/user = %d, want 1", got)
	}
	if got := denialCount(t, metrics, RateClassAdmin, RateScopeGlobal); got != 1 {
		t.Fatalf("admin/global = %d, want 1", got)
	}
	if got := denialCount(t, metrics, RateClassUser, RateScopeIP); got != 0 {
		t.Fatalf("untouched cell user/ip = %d, want measured zero", got)
	}
	if metrics.BodyLimitRejections != 1 {
		t.Fatalf("body limit rejections = %d, want 1", metrics.BodyLimitRejections)
	}

	// The matrix is fixed and complete: every class x scope pair is present.
	if want := len(rateClassOrder) * len(rateScopeOrder); len(metrics.RateLimitDenials) != want {
		t.Fatalf("denial matrix has %d cells, want %d", len(metrics.RateLimitDenials), want)
	}
}

func TestProtectionMetricsIgnoreUnknownLabels(t *testing.T) {
	ResetProtectionMetrics()
	t.Cleanup(ResetProtectionMetrics)

	RecordRateLimitDenial(RateClass("unknown-class"), RateScopeIP)
	RecordRateLimitDenial(RateClassPublic, RateScope("unknown-scope"))
	RecordRateLimitDenial("", "")

	for _, denial := range ProtectionMetricsSnapshot().RateLimitDenials {
		if denial.Count != 0 {
			t.Fatalf("unknown labels leaked into %s/%s: %d", denial.Class, denial.Scope, denial.Count)
		}
	}
}

func TestProtectionMetricsConcurrentIncrements(t *testing.T) {
	ResetProtectionMetrics()
	t.Cleanup(ResetProtectionMetrics)

	const workers = 8
	const perWorker = 100
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				RecordRateLimitDenial(RateClassUser, RateScopeGlobal)
				RecordBodyLimitRejection()
			}
		}()
	}
	wg.Wait()

	metrics := ProtectionMetricsSnapshot()
	if got := denialCount(t, metrics, RateClassUser, RateScopeGlobal); got != workers*perWorker {
		t.Fatalf("user/global = %d, want %d", got, workers*perWorker)
	}
	if metrics.BodyLimitRejections != workers*perWorker {
		t.Fatalf("body limit rejections = %d, want %d", metrics.BodyLimitRejections, workers*perWorker)
	}
}
