package limits

import (
	"testing"
	"time"
)

func TestModelCaps(t *testing.T) {
	l := New(2, 3, time.Hour)
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 2; i++ {
		if ok, _ := l.Model(now); !ok {
			t.Fatal("under the cap")
		}
	}
	if ok, why := l.Model(now); ok || why != "hour" {
		t.Fatalf("hour cap: %v %q", ok, why)
	}
	later := now.Add(61 * time.Minute) // hour window clear, day window not
	if ok, _ := l.Model(later); !ok {
		t.Fatal("third call allowed after the hour")
	}
	if ok, why := l.Model(later); ok || why != "day" {
		t.Fatalf("day cap: %v %q", ok, why)
	}
	if ok, _ := l.Model(now.Add(25 * time.Hour)); !ok {
		t.Fatal("window slides")
	}
}

func TestDedupe(t *testing.T) {
	l := New(1, 1, 30*time.Minute)
	now := time.Now()
	if !l.Open("prod/rollout", now) || l.Open("prod/rollout", now.Add(time.Minute)) {
		t.Fatal("second open within cooldown must be refused")
	}
	if !l.Open("staging/rollout", now) {
		t.Fatal("other key is independent")
	}
	if !l.Open("prod/rollout", now.Add(31*time.Minute)) {
		t.Fatal("after cooldown")
	}
	l.Forget("staging/rollout")
	if !l.Open("staging/rollout", now.Add(time.Second)) {
		t.Fatal("forgotten key reopens")
	}
}
