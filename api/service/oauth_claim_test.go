package service

import (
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
