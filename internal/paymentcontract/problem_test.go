package paymentcontract

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestPaymentProblemReportedVersionsReadSideBySide(t *testing.T) {
	t.Parallel()
	const v1 = `{"schema_id":"PaymentProblemReported","schema_version":1,"payment_reference":"PAY-12","class":"dishonoured","source_party":"taxpayer"}`
	const v2 = `{"schema_id":"PaymentProblemReported","schema_version":2,"payment_reference":"PAY-12","class":"dishonoured","source_party":"taxpayer","statement_line_reference":"41"}`
	first, err := Read(ActionPaymentProblemReported, []byte(v1))
	if err != nil {
		t.Fatal(err)
	}
	one, ok := first.(*PaymentProblemReported)
	if !ok || one.SchemaVersion != 1 || one.PaymentReference != "PAY-12" || one.StatementLineReference != "" || !Valid(one) {
		t.Fatalf("version 1 = %T %+v", first, first)
	}
	second, err := Read(ActionPaymentProblemReported, []byte(v2))
	if err != nil {
		t.Fatal(err)
	}
	two, ok := second.(*PaymentProblemReported)
	if !ok || two.SchemaVersion != 2 || two.Subject() != "PAY-12" || two.StatementLineReference != "41" || !Valid(two) {
		t.Fatalf("version 2 = %T %+v", second, second)
	}
	for _, tc := range []struct {
		name, raw string
		want      error
	}{
		{"future version", strings.Replace(v2, `"schema_version":2`, `"schema_version":3`, 1), domain.ErrUnknownVersion},
		{"v2 missing line", `{"schema_id":"PaymentProblemReported","schema_version":2,"payment_reference":"PAY-12","class":"dishonoured","source_party":"taxpayer"}`, domain.ErrMalformedPayload},
		{"v2 blank line", strings.Replace(v2, `"41"`, `" "`, 1), domain.ErrMalformedPayload},
		{"v1 with line", strings.Replace(v1, "}", `,"statement_line_reference":"41"}`, 1), domain.ErrMalformedPayload},
		{"unknown class", strings.Replace(v2, `"dishonoured"`, `"other"`, 1), domain.ErrMalformedPayload},
	} {
		if _, err := Read(ActionPaymentProblemReported, []byte(tc.raw)); !errors.Is(err, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.name, err, tc.want)
		}
	}
}

func TestPaymentProblemReportedStatementLineIssues(t *testing.T) {
	t.Parallel()
	report := &PaymentProblemReported{PaymentReference: "PAY-7", Problem: Problem{Class: "dishonoured", SourceParty: "taxpayer"}}
	report.SchemaVersion = 1
	report.StatementLineReference = "7"
	if issues := Normalise(report, 2); !slices.Contains(issues, Issue{"/statement_line_reference", "field_not_allowed"}) {
		t.Fatalf("version 1 issues = %v", issues)
	}
	report.SchemaVersion = 2
	report.StatementLineReference = ""
	if issues := Normalise(report, 2); !slices.Contains(issues, Issue{"/statement_line_reference", "required"}) {
		t.Fatalf("version 2 issues = %v", issues)
	}
	report.StatementLineReference = "7"
	if issues := Normalise(report, 2); len(issues) != 0 {
		t.Fatalf("valid version 2 issues = %v", issues)
	}
}
