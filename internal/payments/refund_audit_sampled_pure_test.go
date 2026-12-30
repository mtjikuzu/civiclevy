package payments

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestRefundAuditSampleCountsPaidGreenClaims(t *testing.T) {
	t.Parallel()
	const (
		claimCount = 1000
		rate       = "0.03"
	)
	references := make([]string, claimCount)
	for i := range references {
		references[i] = fmt.Sprintf("RFC-%04d", i)
	}
	selected := refundAuditSelection(t, references, rate)
	if len(selected) < 15 || len(selected) > 45 {
		t.Fatalf("sampled %d of %d claims at %s, want 15..45", len(selected), claimCount, rate)
	}
	again := refundAuditSelection(t, references, rate)
	if len(again) != len(selected) {
		t.Fatalf("second run sampled %d, first sampled %d", len(again), len(selected))
	}
	for reference := range selected {
		if !again[reference] {
			t.Fatalf("second run did not sample %s", reference)
		}
	}
}

func refundAuditSelection(t *testing.T, references []string, rate string) map[string]bool {
	t.Helper()
	selected := make(map[string]bool)
	for _, reference := range references {
		sampled, err := refundAuditSample(reference, rate)
		if err != nil {
			t.Fatalf("sample %s: %v", reference, err)
		}
		if sampled {
			selected[reference] = true
		}
	}
	return selected
}

func TestRefundAuditSampleBounds(t *testing.T) {
	t.Parallel()
	const fractionRate = "0.5"
	reference := "RFC-0001"
	cases := []struct {
		name string
		rate string
		want bool
		err  bool
	}{
		{"empty disables sampling", "", false, false},
		{"zero", "0", false, false},
		{"zero decimal", "0.000", false, false},
		{"full sample", "1", true, false},
		{"full decimal sample", "1.0", true, false},
		{"fraction", fractionRate, true, false},
		{"negative", "-0.1", false, true},
		{"above one", "1.5", false, true},
		{"not decimal", "three percent", false, true},
		{"too precise", "0.0000000001", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := refundAuditSample(reference, tc.rate)
			if (err != nil) != tc.err || got != tc.want {
				t.Fatalf("sample(%q, %q) = %v, %v; want %v, err=%t",
					reference, tc.rate, got, err, tc.want, tc.err)
			}
		})
	}
	first, err := refundAuditSample(reference, fractionRate)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if again, err := refundAuditSample(reference, fractionRate); err != nil || again != first {
			t.Fatalf("repeat sample = %v, %v; want %v", again, err, first)
		}
	}
}

func TestDecodeRefundSettledEvent(t *testing.T) {
	t.Parallel()
	validData := `{"schema_id":"RefundSettled","schema_version":1,"refund_reference":"RFC-1","journal_reference":"JRN-1"}`
	event := delivery.Event{
		Source: accountingcontract.Source, Type: accountingcontract.EventType(RefundSettledAction),
		Subject: "RFC-1", Data: []byte(validData),
	}
	if got, err := decodeRefundSettledEvent(event); err != nil || got != "RFC-1" {
		t.Fatalf("decode valid settlement = %q, %v", got, err)
	}
	event.Action = RefundSettledAction
	if got, err := decodeRefundSettledEvent(event); err != nil || got != "RFC-1" {
		t.Fatalf("decode action settlement = %q, %v", got, err)
	}
	bad := []struct {
		name   string
		mutate func(*delivery.Event)
	}{
		{"wrong source", func(e *delivery.Event) { e.Source = "urn:civiclevy:payments" }},
		{"wrong action", func(e *delivery.Event) { e.Type = accountingcontract.EventType("refund_ready") }},
		{"malformed json", func(e *delivery.Event) { e.Data = []byte("{") }},
		{"wrong schema", func(e *delivery.Event) {
			e.Data = []byte(`{"schema_id":"RefundReady","schema_version":1,"refund_reference":"RFC-1","journal_reference":"JRN-1"}`)
		}},
		{"missing version", func(e *delivery.Event) {
			e.Data = []byte(`{"schema_id":"RefundSettled","refund_reference":"RFC-1","journal_reference":"JRN-1"}`)
		}},
		{"missing reference", func(e *delivery.Event) {
			e.Data = []byte(`{"schema_id":"RefundSettled","schema_version":1,"journal_reference":"JRN-1"}`)
		}},
		{"subject mismatch", func(e *delivery.Event) { e.Subject = "RFC-2" }},
		{"missing journal", func(e *delivery.Event) {
			e.Data = []byte(`{"schema_id":"RefundSettled","schema_version":1,"refund_reference":"RFC-1"}`)
		}},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			invalid := event
			invalid.Action = ""
			tc.mutate(&invalid)
			if _, err := decodeRefundSettledEvent(invalid); !errors.Is(err, domain.ErrMalformedPayload) {
				t.Fatalf("decode %s error = %v, want malformed payload", tc.name, err)
			}
		})
	}
}

func TestRefundReleasedForAudit(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"":                        false,
		refundSubmitted:           false,
		refundVerifying:           false,
		refundReserved:            false,
		refundRefused:             false,
		refundPendingApproval:     false,
		RefundClaimStateWithdrawn: false,
		RefundClaimStateRejected:  false,
		refundApproved:            true,
		"disbursed":               true,
	}
	for state, want := range cases {
		if got := refundReleasedForAudit(state); got != want {
			t.Errorf("released %q = %t, want %t", state, got, want)
		}
	}
}

func TestPaidRefundAuditRejectsUnavailable(t *testing.T) {
	t.Parallel()
	if err := (*PaidRefundAudit)(nil).Consume(context.Background(), delivery.Event{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil audit = %v, want unavailable", err)
	}
	if err := NewPaidRefundAudit(nil, nil, nil).Consume(context.Background(), delivery.Event{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty audit = %v, want unavailable", err)
	}
}
