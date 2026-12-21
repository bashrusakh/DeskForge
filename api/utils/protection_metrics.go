package utils

import "sync/atomic"

// Process-lifetime counters for the protective request limits. They exist so
// the admin metrics endpoint can report refusals without exporting any
// per-source label: the only dimensions are the fixed endpoint class and the
// fixed budget scope that rejected the request.
var (
	rateClassOrder = [...]RateClass{
		RateClassPublic, RateClassUser, RateClassAdmin, RateClassSensitive,
	}
	rateScopeOrder = [...]RateScope{
		RateScopeIP, RateScopeUser, RateScopeGlobal,
	}
)

type protectionCounters struct {
	denials   [len(rateClassOrder)][len(rateScopeOrder)]atomic.Uint64
	bodyLimit atomic.Uint64
}

var protectionCounterState protectionCounters

func rateClassIndex(class RateClass) int {
	for i, known := range rateClassOrder {
		if known == class {
			return i
		}
	}
	return -1
}

func rateScopeIndex(scope RateScope) int {
	for i, known := range rateScopeOrder {
		if known == scope {
			return i
		}
	}
	return -1
}

// RecordRateLimitDenial counts one request rejected by the rate limiter for
// the class whose budget denied it and the scope that rejected it. Unknown
// labels are dropped so the exported label set cannot grow.
func RecordRateLimitDenial(class RateClass, scope RateScope) {
	classIndex := rateClassIndex(class)
	scopeIndex := rateScopeIndex(scope)
	if classIndex < 0 || scopeIndex < 0 {
		return
	}
	protectionCounterState.denials[classIndex][scopeIndex].Add(1)
}

// RecordBodyLimitRejection counts one request rejected for an oversized body.
func RecordBodyLimitRejection() {
	protectionCounterState.bodyLimit.Add(1)
}

// RateLimitDenialCount is one class/scope cell of the denial matrix.
type RateLimitDenialCount struct {
	Class RateClass
	Scope RateScope
	Count uint64
}

// ProtectionMetrics is a point-in-time copy of the protection counters.
type ProtectionMetrics struct {
	// RateLimitDenials always holds every class/scope pair in a stable order;
	// a zero is a measured zero, not a missing value.
	RateLimitDenials    []RateLimitDenialCount
	BodyLimitRejections uint64
}

// ProtectionMetricsSnapshot copies the counters. Each cell is read
// independently, so concurrent traffic can advance counters between reads.
func ProtectionMetricsSnapshot() ProtectionMetrics {
	snapshot := ProtectionMetrics{
		RateLimitDenials:    make([]RateLimitDenialCount, 0, len(rateClassOrder)*len(rateScopeOrder)),
		BodyLimitRejections: protectionCounterState.bodyLimit.Load(),
	}
	for _, class := range rateClassOrder {
		for _, scope := range rateScopeOrder {
			snapshot.RateLimitDenials = append(snapshot.RateLimitDenials, RateLimitDenialCount{
				Class: class,
				Scope: scope,
				Count: protectionCounterState.denials[rateClassIndex(class)][rateScopeIndex(scope)].Load(),
			})
		}
	}
	return snapshot
}

// ResetProtectionMetrics zeroes the counters. It exists for tests and
// diagnostics; production never needs to reset process-lifetime counters.
func ResetProtectionMetrics() {
	for i := range protectionCounterState.denials {
		for j := range protectionCounterState.denials[i] {
			protectionCounterState.denials[i][j].Store(0)
		}
	}
	protectionCounterState.bodyLimit.Store(0)
}
