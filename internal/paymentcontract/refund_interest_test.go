package paymentcontract

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestRefundIntervalsOverlap(t *testing.T) {
	t.Parallel()
	interval := func(from, to string) RefundInterestInterval {
		return RefundInterestInterval{From: from, To: to}
	}
	for _, tc := range []struct {
		name string
		rows []RefundInterestInterval
		want bool
	}{
		{"empty", nil, false},
		{"single", []RefundInterestInterval{interval("2026-01-01", "2026-01-05")}, false},
		{"disjoint sorted", []RefundInterestInterval{interval("2026-01-01", "2026-01-02"), interval("2026-01-05", "2026-01-06")}, false},
		{"adjacent days do not overlap", []RefundInterestInterval{interval("2026-01-01", "2026-01-02"), interval("2026-01-03", "2026-01-04")}, false},
		{"unsorted disjoint", []RefundInterestInterval{interval("2026-02-01", "2026-02-02"), interval("2026-01-01", "2026-01-02")}, false},
		{"shared endpoint overlaps", []RefundInterestInterval{interval("2026-01-01", "2026-01-03"), interval("2026-01-03", "2026-01-05")}, true},
		{"interior overlaps", []RefundInterestInterval{interval("2026-01-01", "2026-01-05"), interval("2026-01-03", "2026-01-07")}, true},
		{"nested overlaps", []RefundInterestInterval{interval("2026-01-01", "2026-01-10"), interval("2026-01-04", "2026-01-05")}, true},
		{"same start overlaps", []RefundInterestInterval{interval("2026-01-01", "2026-01-02"), interval("2026-01-01", "2026-01-01")}, true},
		{"unsorted later overlap", []RefundInterestInterval{interval("2026-03-01", "2026-03-02"), interval("2026-01-01", "2026-01-03"), interval("2026-01-02", "2026-01-04")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := refundIntervalsOverlap(tc.rows); got != tc.want {
				t.Fatalf("overlap = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestRefundInterestDatedValidation(t *testing.T) {
	t.Parallel()
	valid := &RefundInterestDueV2{
		Refund:    Refund{RefundReference: "REF-1"},
		Intervals: []RefundInterestInterval{{From: "2026-02-06", To: "2026-02-10"}},
	}
	if !Valid(valid) || len(Normalise(valid, 2)) != 0 || valid.Subject() != "REF-1" {
		t.Fatalf("valid dated instruction rejected: %+v", Normalise(valid, 2))
	}
	for _, tc := range []struct {
		name    string
		rows    []RefundInterestInterval
		pointer string
		reason  string
	}{
		{"empty", nil, "/intervals", "positive_required"},
		{"bad from", []RefundInterestInterval{{From: "2026-02-31", To: "2026-02-10"}}, "/intervals/0/from", "date_invalid"},
		{"bad to", []RefundInterestInterval{{From: "2026-02-06", To: "2026-02-30"}}, "/intervals/0/to", "date_invalid"},
		{"reversed", []RefundInterestInterval{{From: "2026-02-10", To: "2026-02-06"}}, "/intervals/0", "interval_reversed"},
		{"overlap", []RefundInterestInterval{
			{From: "2026-02-06", To: "2026-02-10"},
			{From: "2026-02-10", To: "2026-02-12"},
		}, "/intervals", "interval_overlap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			in := &RefundInterestDueV2{Refund: Refund{RefundReference: "REF-1"}, Intervals: tc.rows}
			want := Issue{Pointer: tc.pointer, Reason: tc.reason}
			if Valid(in) || !slices.Contains(Normalise(in, 2), want) {
				t.Fatalf("issues = %+v, want %+v", Normalise(in, 2), want)
			}
		})
	}
}

func TestRefundInterestDueVersionsReadSideBySide(t *testing.T) {
	t.Parallel()
	const v1 = `{"schema_id":"RefundInterestDue","schema_version":1,"refund_reference":"REF-2","days_of_delay":5}`
	first, err := Read("refund_interest_due", []byte(v1))
	if err != nil {
		t.Fatal(err)
	}
	if due, ok := first.(*RefundInterestDue); !ok || due.RefundReference != "REF-2" || due.DaysOfDelay != 5 || due.SchemaVersion != 1 {
		t.Fatalf("version 1 = %T %+v", first, first)
	}
	raw, err := os.ReadFile(filepath.Join("..", "..", "api", "testdata", "payments", "refund_interest_due_v2.json"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := Read("refund_interest_due", raw)
	if err != nil {
		t.Fatal(err)
	}
	due, ok := second.(*RefundInterestDueV2)
	if !ok || due.RefundReference != "REF-2" || due.SchemaVersion != 2 || due.Subject() != "REF-2" ||
		!slices.Equal(due.Intervals, []RefundInterestInterval{{From: "2026-02-06", To: "2026-02-10"}}) {
		t.Fatalf("version 2 = %T %+v", second, second)
	}
	for _, tc := range []struct {
		name, raw string
		want      error
	}{
		{"future version", `{"schema_id":"RefundInterestDue","schema_version":3,"refund_reference":"REF-2","intervals":[{"from":"2026-02-06","to":"2026-02-10"}]}`, domain.ErrUnknownVersion},
		{"missing intervals", `{"schema_id":"RefundInterestDue","schema_version":2,"refund_reference":"REF-2"}`, domain.ErrMalformedPayload},
		{"overlap", `{"schema_id":"RefundInterestDue","schema_version":2,"refund_reference":"REF-2","intervals":[{"from":"2026-02-06","to":"2026-02-10"},{"from":"2026-02-10","to":"2026-02-11"}]}`, domain.ErrMalformedPayload},
		{"reversed", `{"schema_id":"RefundInterestDue","schema_version":2,"refund_reference":"REF-2","intervals":[{"from":"2026-02-10","to":"2026-02-06"}]}`, domain.ErrMalformedPayload},
		{"bad date", `{"schema_id":"RefundInterestDue","schema_version":2,"refund_reference":"REF-2","intervals":[{"from":"2026-02-30","to":"2026-03-01"}]}`, domain.ErrMalformedPayload},
		{"wrong schema id", `{"schema_id":"Other","schema_version":2,"refund_reference":"REF-2","intervals":[{"from":"2026-02-06","to":"2026-02-10"}]}`, domain.ErrMalformedPayload},
		{"version 1 missing days", `{"schema_id":"RefundInterestDue","schema_version":1,"refund_reference":"REF-2"}`, domain.ErrMalformedPayload},
	} {
		if _, err := Read("refund_interest_due", []byte(tc.raw)); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
}
