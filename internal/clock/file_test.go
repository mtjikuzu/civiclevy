package clock

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeClockFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatalf("write clock file: %v", err)
	}
}

func TestFileClockStartsAtTheFileInstantAndTicks(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "clock")
	writeClockFile(t, path, "2026-12-15T12:00:00Z\n")
	c, err := NewFileClock(path)
	if err != nil {
		t.Fatalf("NewFileClock: %v", err)
	}

	first := c.Now()
	want := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if first.Before(want) || first.After(want.Add(time.Minute)) {
		t.Fatalf("Now() = %v, want shortly after %v", first, want)
	}
	time.Sleep(5 * time.Millisecond)
	if second := c.Now(); !second.After(first) {
		t.Fatalf("Now() did not advance: %v then %v", first, second)
	}
}

func TestFileClockFollowsRewrites(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "clock")
	writeClockFile(t, path, "2026-12-15T12:00:00Z")
	c, err := NewFileClock(path)
	if err != nil {
		t.Fatalf("NewFileClock: %v", err)
	}

	forward := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	writeClockFile(t, path, forward.Format(time.RFC3339))
	if got := c.Now(); got.Before(forward) || got.After(forward.Add(time.Minute)) {
		t.Fatalf("Now() after moving forward = %v, want shortly after %v", got, forward)
	}

	back := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	writeClockFile(t, path, back.Format(time.RFC3339))
	if got := c.Now(); got.Before(back) || got.After(back.Add(time.Minute)) {
		t.Fatalf("Now() after moving back = %v, want shortly after %v", got, back)
	}
}

func TestFileClockKeepsTickingWhenTheFileGoesBad(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "clock")
	writeClockFile(t, path, "2026-12-15T12:00:00Z")
	c, err := NewFileClock(path)
	if err != nil {
		t.Fatalf("NewFileClock: %v", err)
	}
	want := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

	writeClockFile(t, path, "not a time")
	if got := c.Now(); got.Before(want) || got.After(want.Add(time.Minute)) {
		t.Fatalf("Now() with an invalid file = %v, want the last good instant %v", got, want)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove clock file: %v", err)
	}
	if got := c.Now(); got.Before(want) || got.After(want.Add(time.Minute)) {
		t.Fatalf("Now() with a missing file = %v, want the last good instant %v", got, want)
	}
}

func TestNewFileClockRefusesAMissingOrInvalidFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if _, err := NewFileClock(filepath.Join(dir, "absent")); err == nil {
		t.Fatal("NewFileClock accepted a missing file")
	}
	bad := filepath.Join(dir, "bad")
	writeClockFile(t, bad, "yesterday")
	if _, err := NewFileClock(bad); err == nil {
		t.Fatal("NewFileClock accepted a file that holds no instant")
	}
}
