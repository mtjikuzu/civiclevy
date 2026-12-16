package clock

import (
	"testing"
	"time"
)

func TestFixedClockReturnsFixedTime(t *testing.T) {
	want := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	c := NewFixedClock(want)

	if got := c.Now(); !got.Equal(want) {
		t.Fatalf("FixedClock.Now() = %v, want %v", got, want)
	}
}

func TestRealClockReportsCurrentTime(t *testing.T) {
	var c Clock = RealClock{}
	before := time.Now()
	got := c.Now()
	after := time.Now()

	if got.Before(before) || got.After(after) {
		t.Fatalf("RealClock.Now() = %v, want between %v and %v", got, before, after)
	}
}
