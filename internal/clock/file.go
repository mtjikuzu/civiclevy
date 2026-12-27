package clock

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// FileClock reports a demonstration time that someone sitting next to the
// service sets by writing an RFC 3339 instant to a file. The clock keeps
// ticking in real time from the instant it last read, so a long-running
// operation still sees time pass. Writing the file again moves the clock to the
// new instant, forwards or backwards.
//
// It exists so a local evaluation can walk a taxpayer through periods that
// would otherwise take weeks to close. It is not a production clock: nothing
// on the network can move it, and the binary refuses to select it unless the
// synthetic principals are on.
type FileClock struct {
	path string

	mu       sync.Mutex
	instant  time.Time // the instant the file named when it was last read
	observed time.Time // the real time at which instant was read
	content  string    // the file text that produced instant
}

// NewFileClock returns a clock driven by the file at path. The file must
// already hold a valid instant, so a misconfigured demonstration fails at
// startup instead of silently running on real time.
func NewFileClock(path string) (*FileClock, error) {
	c := &FileClock{path: path}
	if err := c.refresh(time.Now()); err != nil {
		return nil, err
	}
	return c, nil
}

// Now returns the instant in the file plus the real time elapsed since the
// clock read it. When the file becomes unreadable or invalid the clock keeps
// ticking from the last instant it understood.
func (c *FileClock) Now() time.Time {
	wall := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.refreshLocked(wall)
	return c.instant.Add(wall.Sub(c.observed))
}

func (c *FileClock) refresh(wall time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refreshLocked(wall)
}

// refreshLocked adopts the file's instant when its text has changed.
func (c *FileClock) refreshLocked(wall time.Time) error {
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return fmt.Errorf("read demo clock file: %w", err)
	}
	text := strings.TrimSpace(string(raw))
	if text == c.content && !c.observed.IsZero() {
		return nil
	}
	instant, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return fmt.Errorf("demo clock file must hold an RFC 3339 instant such as 2026-12-15T12:00:00Z: %w", err)
	}
	c.instant, c.observed, c.content = instant.UTC(), wall, text
	return nil
}
