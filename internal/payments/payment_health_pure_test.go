package payments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestPositiveAgeSeconds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		loaded time.Time
		want   int64
	}{
		{"one hour", now.Add(-time.Hour), 3600},
		{"fractional seconds", now.Add(-90*time.Second - 500*time.Millisecond), 90},
		{"future clamps to zero", now.Add(time.Minute), 0},
		{"same instant", now, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := positiveAgeSeconds(now, tc.loaded); got != tc.want {
				t.Fatalf("age = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestPaymentReferenceRefusalReason(t *testing.T) {
	t.Parallel()
	validation := newFieldValidationError(api.FieldError{
		Pointer: paymentReferencePointer, Reason: reasonPaymentReferenceInvalid,
	})
	expired := domain.NewConflict(domain.ReasonPaymentReferenceExpired,
		paymentReferencePointer, paymentReferenceExpiredDetail)
	closed := domain.NewConflict(domain.ReasonOrderClosed,
		paymentReferencePointer, paymentReferenceClosedDetail)
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"validation", validation, reasonPaymentReferenceInvalid},
		{"expired", expired, string(domain.ReasonPaymentReferenceExpired)},
		{"closed", closed, string(domain.ReasonOrderClosed)},
		{"unknown", errors.New("plain"), string(domain.CodeConflict)},
		{"empty conflict", domain.NewConflict("", "", ""), string(domain.CodeConflict)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := paymentReferenceRefusalReason(tc.err); got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPaymentHealthLogsOnlyChangedMetrics(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	ctx := api.WithLogger(t.Context(), slog.New(slog.NewJSONHandler(&buf, nil)))
	svc := &PaymentHealthService{}
	baseline := PaymentHealth{
		ReferenceLookupsRefusedLastHour:     map[string]int64{"not_found": 1},
		OldestUnprocessedBankLineAgeSeconds: 60,
		UndeliveredOutboxMessages:           2,
		UnansweredInstructions:              3,
		PayoutInstructionRejectionShare:     "0.25",
	}
	svc.logChanges(ctx, baseline)
	if buf.Len() != 0 {
		t.Fatalf("first observation logged %s", buf.String())
	}
	svc.logChanges(ctx, baseline)
	if buf.Len() != 0 {
		t.Fatalf("unchanged observation logged %s", buf.String())
	}
	changed := baseline
	changed.ReferenceLookupsRefusedLastHour = map[string]int64{"not_found": 2}
	changed.OldestUnprocessedBankLineAgeSeconds = 120
	changed.UndeliveredOutboxMessages = 4
	changed.UnansweredInstructions = 5
	changed.PayoutInstructionRejectionShare = "0.5"
	svc.logChanges(ctx, changed)
	lines := nonEmptyLines(buf.String())
	if len(lines) != 5 {
		t.Fatalf("changed metrics logged %d lines: %s", len(lines), buf.String())
	}
	wantMessages := []string{
		"payment reference lookups refused changed", "oldest unprocessed bank line age changed",
		"undelivered outbox messages changed", "unanswered instructions changed",
		"payout instruction rejection share changed",
	}
	for _, message := range wantMessages {
		if !loggedMessageExists(t, lines, message) {
			t.Errorf("missing log message %q in %s", message, buf.String())
		}
	}
	buf.Reset()
	svc.logChanges(ctx, changed)
	if buf.Len() != 0 {
		t.Fatalf("second unchanged observation logged %s", buf.String())
	}
}

func nonEmptyLines(text string) []string {
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(text), "\n") {
		if strings.TrimSpace(line) != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func loggedMessageExists(t *testing.T, lines []string, message string) bool {
	t.Helper()
	for _, line := range lines {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		if entry["msg"] == message {
			return true
		}
	}
	return false
}

func TestPaymentHealthUnavailableAndAuthorized(t *testing.T) {
	t.Parallel()
	var nilService *PaymentHealthService
	if _, err := nilService.Read(t.Context(), auth.Principal{}, ""); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil service read = %v", err)
	}
	svc := &PaymentHealthService{}
	if svc.available() {
		t.Fatal("empty service reported available")
	}
	ctx := auth.WithPrincipal(context.Background(), auth.Principal{
		ID: "reader", Roles: []auth.Role{RolePaymentsOfficer},
	})
	if _, err := svc.Read(ctx, auth.Principal{ID: "reader"}, "req"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unavailable read = %v", err)
	}
}
