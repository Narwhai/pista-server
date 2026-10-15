package api

import (
	"fmt"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestAuthLimiterSourceFixedWindowAndIPv6Aggregation(t *testing.T) {
	for _, tc := range []struct{ name, first, same, different string }{
		{"IPv4", "192.0.2.1", "::ffff:192.0.2.1", "192.0.2.2"},
		{"IPv6-64", "2001:db8:1:2::1", "2001:db8:1:2:ffff:ffff:ffff:ffff", "2001:db8:1:3::1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var limiter redemptionLimiter
			start := time.Unix(1800000000, 0)
			for index := range 10 {
				source := tc.first
				if index%2 == 1 {
					source = tc.same
				}
				if retry, ok := limiter.allow(netip.MustParseAddr(source), start.Add(59*time.Second)); !ok || retry != 1 {
					t.Fatalf("attempt %d allowed=%t retry=%d, want true/1", index+1, ok, retry)
				}
			}
			if retry, ok := limiter.allow(netip.MustParseAddr(tc.same), start.Add(59*time.Second)); ok || retry != 1 {
				t.Fatalf("eleventh source attempt allowed=%t retry=%d", ok, retry)
			}
			if _, ok := limiter.allow(netip.MustParseAddr(tc.different), start.Add(59*time.Second)); !ok {
				t.Error("independent source inherited another source limit")
			}
			if len(limiter.sources) != 2 {
				t.Errorf("source entries=%d, want 2", len(limiter.sources))
			}
			if retry, ok := limiter.allow(netip.MustParseAddr(tc.same), start.Add(60*time.Second)); !ok || retry != 60 {
				t.Fatalf("new fixed window allowed=%t retry=%d, want true/60", ok, retry)
			}
			if len(limiter.sources) != 1 || limiter.total != 1 {
				t.Error("fixed window did not discard prior counters")
			}
		})
	}
}

func TestAuthLimiterGlobalBoundAndConcurrentAdmission(t *testing.T) {
	var limiter redemptionLimiter
	start := time.Unix(1800000000, 0)
	var admitted atomic.Int64
	var group sync.WaitGroup
	for index := range 100 {
		group.Add(1)
		go func() {
			defer group.Done()
			if _, ok := limiter.allow(netip.AddrFrom4([4]byte{192, 0, 2, byte(index)}), start); ok {
				admitted.Add(1)
			}
		}()
	}
	group.Wait()
	if admitted.Load() != 60 || limiter.total != 60 || len(limiter.sources) != 60 {
		t.Fatalf("global admission=%d total=%d sources=%d, want 60 each", admitted.Load(), limiter.total, len(limiter.sources))
	}
	if retry, ok := limiter.allow(netip.MustParseAddr("198.51.100.1"), start.Add(59*time.Second)); ok || retry != 1 {
		t.Fatalf("global limit allowed=%t retry=%d, want false/1", ok, retry)
	}
	if _, ok := limiter.allow(netip.MustParseAddr("198.51.100.1"), start.Add(time.Minute)); !ok {
		t.Error("global limit did not reset at the next fixed minute")
	}
}

func TestAuthLimiterCapacityFailsClosedWithoutEviction(t *testing.T) {
	// The 60/minute global bound normally dominates 1,024 entries. Seed a
	// full current-window table to exercise the independent memory bound.
	start := time.Unix(1800000000, 0)
	limiter := redemptionLimiter{window: start.Unix() / 60, sources: make(map[netip.Prefix]int)}
	for index := range 1024 {
		address := netip.AddrFrom4([4]byte{192, 0, byte(index / 256), byte(index % 256)})
		limiter.sources[netip.PrefixFrom(address, 32)] = 1
	}
	newSource := netip.MustParseAddr("198.51.100.1")
	if _, ok := limiter.allow(newSource, start); ok {
		t.Error("full source table admitted an untracked source")
	}
	if len(limiter.sources) != 1024 {
		t.Fatalf("table grew or evicted entries: %d", len(limiter.sources))
	}
	known := netip.PrefixFrom(netip.MustParseAddr("192.0.0.1"), 32)
	if limiter.sources[known] != 1 {
		t.Error("capacity exhaustion evicted an active source")
	}
	if _, ok := limiter.allow(known.Addr(), start); !ok || limiter.sources[known] != 2 {
		t.Error("capacity exhaustion must not reject already tracked sources below their limit")
	}
	if _, ok := limiter.allow(newSource, start.Add(time.Minute)); !ok || len(limiter.sources) != 1 {
		t.Error("next fixed window did not release bounded source capacity")
	}
}

func TestAuthLimiterRejectsInvalidInputsWithoutAllocating(t *testing.T) {
	for _, tc := range []struct {
		name    string
		address netip.Addr
		now     time.Time
	}{
		{"invalid-source", netip.Addr{}, time.Unix(1800000000, 0)},
		{"negative-time", netip.MustParseAddr("192.0.2.1"), time.Unix(-1, 0)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var limiter redemptionLimiter
			if _, ok := limiter.allow(tc.address, tc.now); ok {
				t.Error("invalid limiter input admitted")
			}
			if limiter.sources != nil || limiter.total != 0 {
				t.Error("invalid limiter input mutated counters")
			}
		})
	}
}

func TestAuthPairHTTPRateLimitIncludesMalformedRequests(t *testing.T) {
	server := newTestAPIServer(t)
	clock := authTestClock(t, server)
	router := authTestRouter(t, server)
	// No code lookup is possible, but malformed requests still consume limits.
	for range 10 {
		authTestStatus(t, authTestRequest(router, "POST", "/api/auth/pair", "{", nil), 400)
	}
	response := authTestRequest(router, "POST", "/api/auth/pair", "{", nil)
	authTestStatus(t, response, 429)
	authTestNoCredentials(t, response)
	if response.Header().Get("Retry-After") != "60" {
		t.Error("source limiter omitted fixed-window Retry-After")
	}
	clock.Add(59)
	response = authTestRequest(router, "POST", "/api/auth/pair", "{", nil)
	authTestStatus(t, response, 429)
	if response.Header().Get("Retry-After") != "1" {
		t.Error("source limiter Retry-After did not count down")
	}
	clock.Add(1)
	authTestStatus(t, authTestRequest(router, "POST", "/api/auth/pair", "{", nil), 400)
}

func TestAuthPairHTTPGlobalRateLimitAndIPv6Source(t *testing.T) {
	t.Run("global", func(t *testing.T) {
		server := newTestAPIServer(t)
		clock := authTestClock(t, server)
		router := authTestRouter(t, server)
		for index := range 60 {
			response := authTestRequest(router, "POST", "/api/auth/pair", `{}`, func(r *http.Request) { r.Header.Set("X-Forwarded-For", fmt.Sprintf("192.0.2.%d", index+1)) })
			authTestStatus(t, response, 400)
		}
		response := authTestRequest(router, "POST", "/api/auth/pair", `{}`, func(r *http.Request) { r.Header.Set("X-Forwarded-For", "198.51.100.1") })
		authTestStatus(t, response, 429)
		authTestNoCredentials(t, response)
		if response.Header().Get("Retry-After") != "60" {
			t.Error("global limiter omitted Retry-After")
		}
		clock.Add(60)
		authTestStatus(t, authTestRequest(router, "POST", "/api/auth/pair", `{}`, nil), 400)
	})
	t.Run("IPv6-prefix", func(t *testing.T) {
		server := newTestAPIServer(t)
		authTestClock(t, server)
		router := authTestRouter(t, server)
		for index := range 11 {
			response := authTestRequest(router, "POST", "/api/auth/pair", "{", func(r *http.Request) { r.Header.Set("X-Forwarded-For", fmt.Sprintf("2001:db8:1:2::%x", index+1)) })
			want := 400
			if index == 10 {
				want = 429
			}
			authTestStatus(t, response, want)
		}
		authTestStatus(t, authTestRequest(router, "POST", "/api/auth/pair", "{", func(r *http.Request) { r.Header.Set("X-Forwarded-For", "2001:db8:1:3::1") }), 400)
	})
}
