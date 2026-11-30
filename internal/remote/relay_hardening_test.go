package remote

import (
	"net/http/httptest"
	"testing"
	"time"
)

func TestReplayCacheEvictsWhenFloodedWithValidNonces(t *testing.T) {
	c := NewReplayCache()
	now := time.Now()
	for i := 0; i < 3000; i++ {
		key := string(rune('a'+i%26)) + string(rune('a'+i/26)) + string(rune(i))
		if !c.CheckAndAdd(key, now, time.Minute) {
			t.Fatalf("unexpected replay rejection at iteration %d", i)
		}
	}
	if len(c.entries) > 2048 {
		t.Fatalf("replay cache grew to %d entries", len(c.entries))
	}
}

func TestRelayRateLimitUsesForwardedIPOnlyWhenTrusted(t *testing.T) {
	newReq := func() *httptest.ResponseRecorder { return httptest.NewRecorder() }
	_ = newReq
	req := httptest.NewRequest("GET", "/ws", nil)
	req.RemoteAddr = "198.51.100.1:1234"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")

	direct := &RelayServer{cfg: RelayConfig{RateLimitPerMin: 10}, buckets: make(map[string]*ipRateBucket)}
	if got := clientIPForRateLimit(req, false); got != "198.51.100.1" {
		t.Fatalf("untrusted proxy header used: %q", got)
	}
	if !direct.allowIP(req) {
		t.Fatal("first request should be allowed")
	}
	proxied := &RelayServer{cfg: RelayConfig{RateLimitPerMin: 10, TrustProxyHeaders: true}, buckets: make(map[string]*ipRateBucket)}
	if got := clientIPForRateLimit(req, true); got != "203.0.113.9" {
		t.Fatalf("trusted proxy header ignored: %q", got)
	}
	if !proxied.allowIP(req) {
		t.Fatal("first proxied request should be allowed")
	}
}
