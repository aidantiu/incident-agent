// Package limits holds the in-memory caps: model calls per hour and per day, one open incident per key, a cooldown.
package limits

import (
	"sync"
	"time"
)

type Limiter struct {
	mu       sync.Mutex
	HourCap  int
	DayCap   int
	Cooldown time.Duration
	calls    []time.Time
	opened   map[string]time.Time
}

func New(hour, day int, cooldown time.Duration) *Limiter {
	return &Limiter{HourCap: hour, DayCap: day, Cooldown: cooldown, opened: map[string]time.Time{}}
}

// Open registers an incident key. It returns false when the same key was opened less than Cooldown ago
// (the incident is a duplicate and is skipped).
func (l *Limiter) Open(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if t, ok := l.opened[key]; ok && now.Sub(t) < l.Cooldown {
		return false
	}
	l.opened[key] = now
	return true
}

// Forget removes a key (called when the incident is resolved or its issue is closed).
func (l *Limiter) Forget(key string) {
	l.mu.Lock()
	delete(l.opened, key)
	l.mu.Unlock()
}

// Model reserves one model call. reason is "hour" or "day" when a cap is hit.
func (l *Limiter) Model(now time.Time) (ok bool, reason string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var keep []time.Time
	h := 0
	for _, t := range l.calls {
		if now.Sub(t) < 24*time.Hour {
			keep = append(keep, t)
			if now.Sub(t) < time.Hour {
				h++
			}
		}
	}
	l.calls = keep
	if h >= l.HourCap {
		return false, "hour"
	}
	if len(l.calls) >= l.DayCap {
		return false, "day"
	}
	l.calls = append(l.calls, now)
	return true, ""
}
