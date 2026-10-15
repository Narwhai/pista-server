package api

import (
	"net/netip"
	"sync"
	"time"
)

// The source comes only from the validated single-hop proxy policy, never
// Gin's implicit ClientIP trust. A full limiter fails closed rather than
// evicting still-active sources. Durable per-code attempts live in SQLite.
type redemptionLimiter struct {
	mu      sync.Mutex
	window  int64
	total   int
	sources map[netip.Prefix]int
}

func (l *redemptionLimiter) allow(source netip.Addr, now time.Time) (int, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	second := now.Unix()
	retry := int(60 - second%60)
	if !source.IsValid() || second < 0 {
		return retry, false
	}
	source = source.Unmap()
	bits := 32
	if source.Is6() {
		bits = 64
	}
	prefix := netip.PrefixFrom(source, bits).Masked()
	window := second / 60
	if l.sources == nil || l.window != window {
		l.window, l.total, l.sources = window, 0, make(map[netip.Prefix]int)
	}
	if l.total >= 60 {
		return retry, false
	}
	l.total++
	count, known := l.sources[prefix]
	if count >= 10 || !known && len(l.sources) >= 1024 {
		return retry, false
	}
	l.sources[prefix] = count + 1
	return retry, true
}
