package service

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestStandaloneConnectionDiagnostics(t *testing.T) {
	expiry := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	lookup := func(ctx context.Context, domain string) ([]string, error) {
		if domain != "desk.example.org" { t.Error("unexpected domain") }
		return []string{"203.0.113.2", "192.0.2.1"}, nil
	}
	cert := func(ctx context.Context, domain string) (time.Time, error) {
		if domain != "desk.example.org" { t.Error("unexpected SNI") }
		return expiry, nil
	}
	got := inspectStandaloneConnection(context.Background(), "Desk.Example.Org", lookup, cert)
	if got.DNSStatus != "resolved" || !reflect.DeepEqual(got.DNSAddresses, []string{"192.0.2.1", "203.0.113.2"}) ||
		got.TLSStatus != "verified" || got.TLSNotAfter == nil || !got.TLSNotAfter.Equal(expiry) {
		t.Fatalf("unexpected diagnostics: %+v", got)
	}
	got = inspectStandaloneConnection(context.Background(), "desk.example.org", lookup, func(context.Context, string) (time.Time, error) {
		return time.Time{}, errors.New("certificate unavailable")
	})
	if got.DNSStatus != "resolved" || got.TLSStatus != "unavailable" || got.TLSNotAfter != nil {
		t.Fatalf("unverified certificate reported as valid: %+v", got)
	}
	got = inspectStandaloneConnection(context.Background(), "", func(context.Context, string) ([]string, error) {
		t.Fatal("external deployment must not trigger DNS lookup")
		return nil, nil
	}, func(context.Context, string) (time.Time, error) {
		t.Fatal("external deployment must not trigger a local TLS probe")
		return time.Time{}, nil
	})
	if got.DNSStatus != "external" || got.TLSStatus != "external" { t.Fatal("wrong external status") }
}
