package demo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

// idempotencyHeader names the header that makes a write safe to retry.
const idempotencyHeader = "Idempotency-Key"

// maxErrorBody caps how much of an unexpected response is quoted in an error.
const maxErrorBody = 600

// request is one call the walkthrough makes as a synthetic principal.
type request struct {
	method string
	path   string
	as     string // synthetic principal token
	key    string // Idempotency-Key, when the route needs one
	body   any
	want   int
}

// statusError reports a response whose status was not the one expected, so a
// wait can tell "not yet" from a real failure.
type statusError struct {
	method, path string
	got, want    int
	body         string
}

func (e *statusError) Error() string {
	return fmt.Sprintf("%s %s answered %d, want %d: %s", e.method, e.path, e.got, e.want, e.body)
}

// do sends the request and decodes the JSON answer into into, which may be nil.
func (w *walk) do(ctx context.Context, r request, into any) error {
	var reader io.Reader = http.NoBody
	if r.body != nil {
		encoded, err := json.Marshal(r.body)
		if err != nil {
			return fmt.Errorf("encode %s %s body: %w", r.method, r.path, err)
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, r.method, w.baseURL+r.path, reader)
	if err != nil {
		return fmt.Errorf("build %s %s: %w", r.method, r.path, err)
	}
	if r.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if r.as != "" {
		req.Header.Set(auth.SyntheticPrincipalHeader, r.as)
	}
	if r.key != "" {
		req.Header.Set(idempotencyHeader, r.key)
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", r.method, r.path, err)
	}
	data, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		return fmt.Errorf("read %s %s: %w", r.method, r.path, errors.Join(readErr, closeErr))
	}
	if resp.StatusCode != r.want {
		return &statusError{method: r.method, path: r.path, got: resp.StatusCode, want: r.want, body: abbreviate(data)}
	}
	if into == nil {
		return nil
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("decode %s %s answer: %w", r.method, r.path, err)
	}
	return nil
}

func abbreviate(data []byte) string {
	text := strings.TrimSpace(string(data))
	if len(text) > maxErrorBody {
		return text[:maxErrorBody] + "..."
	}
	return text
}

// isStatus reports whether err is a statusError with the given status.
func isStatus(err error, status int) bool {
	var s *statusError
	return errors.As(err, &s) && s.got == status
}

// waitFor calls check until it reports done, fails, or the wait expires. The
// checks look at what the service has already committed; the walkthrough waits
// for background delivery between modules and never sleeps for a fixed time.
func (w *walk) waitFor(ctx context.Context, what string, check func(context.Context) (bool, error)) error {
	ctx, cancel := context.WithTimeout(ctx, w.timeout)
	defer cancel()
	ticker := time.NewTicker(w.poll)
	defer ticker.Stop()
	for {
		done, err := check(ctx)
		if err != nil {
			return fmt.Errorf("wait for %s: %w", what, err)
		}
		if done {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for %s: not ready within %s", what, w.timeout)
		case <-ticker.C:
		}
	}
}
