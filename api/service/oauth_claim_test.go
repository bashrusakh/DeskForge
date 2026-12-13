package service

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func TestClaimOauthLoginOnce(t *testing.T) {
	os := &OauthService{}
	const key = "test-claim-ready-login"
	t.Cleanup(func() { os.DeleteOauthCache(key) })
	pending := &OauthCacheItem{Action: OauthActionTypeLogin}
	os.SetOauthCache(key, pending, 0)
	if item, claimed := os.ClaimOauthLogin(key); item == nil || claimed {
		t.Fatal("pending login consumed")
	}
	ready := *pending
	ready.UserId = 42
	if !os.UpdatePendingOauthLogin(key, &ready) {
		t.Fatal("could not publish completed login")
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if item, claimed := os.ClaimOauthLogin(key); claimed && item.UserId == 42 {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 || os.GetOauthCache(key) != nil {
		t.Fatalf("state claimed %d times", wins.Load())
	}
	if os.UpdatePendingOauthLogin(key, &ready) {
		t.Fatal("late callback resurrected claimed state")
	}
	os.SetOauthCache(key, &OauthCacheItem{Action: OauthActionTypeBind, UserId: 42}, 0)
	if _, claimed := os.ClaimOauthLogin(key); claimed {
		t.Fatal("binding state issued a login")
	}
}

func TestPendingOauthBindingReservation(t *testing.T) {
	os := &OauthService{}
	const key = "test-bind-reservation"
	t.Cleanup(func() { os.DeleteOauthCache(key) })
	pending := &OauthCacheItem{Action: OauthActionTypeLogin, Op: "oidc", OpenId: "provider-verified"}
	os.SetOauthCache(key, pending, 0)
	entered, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := os.bindPendingOauthLogin(key, 42, 123, 1, func(*OauthCacheItem) error {
			close(entered)
			<-release
			return nil
		})
		done <- err
	}()
	<-entered
	if _, err := os.bindPendingOauthLogin(key, 43, 456, 1, func(*OauthCacheItem) error {
		t.Error("second binding reached database write")
		return nil
	}); !errors.Is(err, ErrOauthHandoffExpired) {
		t.Error("concurrent binding was not rejected")
	}
	if _, claimed := os.ClaimOauthLogin(key); claimed {
		t.Error("login claimed before binding completed")
	}
	ready := *pending
	ready.UserId = 99
	if os.UpdatePendingOauthLogin(key, &ready) {
		t.Error("callback overwrote reserved state")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	item, claimed := os.ClaimOauthLogin(key)
	if !claimed || item.UserId != 42 || item.InheritedAuthenticatedAt == nil || *item.InheritedAuthenticatedAt != 123 {
		t.Fatal("completed binding lost account or authentication provenance")
	}
}

func TestPendingOauthBindingFailureAndExpiry(t *testing.T) {
	os := &OauthService{}
	const key = "test-bind-failure"
	t.Cleanup(func() { os.DeleteOauthCache(key) })
	pending := &OauthCacheItem{Action: OauthActionTypeLogin, Op: "oidc", OpenId: "provider-verified"}
	os.SetOauthCache(key, pending, 0)
	failure := errors.New("database failure")
	if _, err := os.bindPendingOauthLogin(key, 42, 0, 1, func(*OauthCacheItem) error {
		return failure
	}); !errors.Is(err, failure) {
		t.Fatal("database error not returned")
	}
	if item := os.GetOauthCache(key); item == nil || item.binding || item.UserId != 0 {
		t.Fatal("failed write did not restore pending state")
	}
	if item, err := os.bindPendingOauthLogin(key, 42, 0, 1, func(*OauthCacheItem) error {
		os.DeleteOauthCache(key)
		return nil
	}); err != nil || item == nil || item.UserId != 42 {
		t.Fatal("committed binding incorrectly reported failure on expiry")
	}
	if os.GetOauthCache(key) != nil {
		t.Fatal("expired state was resurrected")
	}
	if _, err := os.bindPendingOauthLogin(key, 42, 0, 1, func(*OauthCacheItem) error {
		t.Error("expired state reached database write")
		return nil
	}); !errors.Is(err, ErrOauthHandoffExpired) {
		t.Fatal("expired binding was accepted")
	}
}
