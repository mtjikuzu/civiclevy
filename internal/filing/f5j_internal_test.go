package filing

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestF5jCancellationCategoryValidation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		in       CancellationRequestInput
		reason   string
		category string
	}{
		{"no category", CancellationRequestInput{Reason: "  Cancel it  "},
			"Cancel it", ""},
		{"category", CancellationRequestInput{
			Reason: "Wrong TIN", Category: "  wrong_taxpayer  ",
		}, "Wrong TIN", CancellationReasonCategoryWrongTaxpayer},
		{"alias", CancellationRequestInput{
			Reason: "Wrong TIN", ReasonCategory: "wrong_taxpayer",
		}, "Wrong TIN", CancellationReasonCategoryWrongTaxpayer},
		{"both agreeing", CancellationRequestInput{
			Reason: "Wrong TIN", Category: "wrong_taxpayer",
			ReasonCategory: "wrong_taxpayer",
		}, "Wrong TIN", CancellationReasonCategoryWrongTaxpayer},
	} {
		reason, category, err := validateCancellationRequest(tc.in)
		if err != nil || reason != tc.reason || category != tc.category {
			t.Fatalf("%s: validateCancellationRequest = %q %q %v",
				tc.name, reason, category, err)
		}
	}
	for _, tc := range []struct {
		name    string
		in      CancellationRequestInput
		pointer string
		reason  string
	}{
		{"missing reason", CancellationRequestInput{Category: "wrong_taxpayer"},
			"/reason", "reason_required"},
		{"bad category", CancellationRequestInput{
			Reason: "Wrong TIN", Category: "wrong_period",
		}, "/category", "not_a_choice"},
		{"bad alias", CancellationRequestInput{
			Reason: "Wrong TIN", ReasonCategory: "wrong_period",
		}, "/reason_category", "not_a_choice"},
		{"conflicting aliases", CancellationRequestInput{
			Reason: "Wrong TIN", Category: "wrong_taxpayer",
			ReasonCategory: "wrong_period",
		}, "/reason_category", "mismatch"},
	} {
		_, _, err := validateCancellationRequest(tc.in)
		assertF5jIssue(t, tc.name, err, tc.pointer, tc.reason)
	}
}

func assertF5jIssue(t *testing.T, name string, err error, pointer, reason string) {
	t.Helper()
	var validation *RequestValidationError
	if !errors.As(err, &validation) || len(validation.Issues) == 0 {
		t.Fatalf("%s: error = %v, want validation issues", name, err)
	}
	for _, issue := range validation.Issues {
		if issue.Pointer == pointer && issue.Reason == reason && issue.Detail != "" {
			return
		}
	}
	t.Fatalf("%s: validation issues = %+v, want %s %s",
		name, validation.Issues, pointer, reason)
}

func TestF5jCancellationPayloadCategoryAndView(t *testing.T) {
	t.Parallel()
	req := Request{
		Reference: "request-1",
		Payload:   []byte(`{"version":2,"version_revision":5,"category":"wrong_taxpayer"}`),
	}
	payload, err := decodeCancellationPayload(req)
	if err != nil || payload.Category != CancellationReasonCategoryWrongTaxpayer {
		t.Fatalf("decode wrong_taxpayer payload = %+v, %v", payload, err)
	}
	if _, err := decodeCancellationPayload(Request{
		Reference: "request-bad",
		Payload:   []byte(`{"version":2,"version_revision":5,"category":"other"}`),
	}); err == nil {
		t.Fatal("decode cancellation payload with unknown category succeeded")
	}
	aliasPayload, err := decodeCancellationPayload(Request{
		Reference: "request-alias",
		Payload:   []byte(`{"version":2,"version_revision":5,"reason_category":"wrong_taxpayer"}`),
	})
	if err != nil || aliasPayload.Category != CancellationReasonCategoryWrongTaxpayer ||
		aliasPayload.ReasonCategory != CancellationReasonCategoryWrongTaxpayer {
		t.Fatalf("decode reason_category payload = %+v, %v", aliasPayload, err)
	}
	view := RequestView{}
	if err := applyCancellationPayload(&view, req); err != nil {
		t.Fatalf("apply cancellation payload = %v", err)
	}
	if view.Version != 2 || view.VersionRevision != 5 ||
		view.ReasonCategory != CancellationReasonCategoryWrongTaxpayer {
		t.Fatalf("cancellation request view = %+v", view)
	}
	if err := applyCancellationPayload(&RequestView{}, Request{
		Reference: "request-bad", Payload: []byte(`{`),
	}); err == nil {
		t.Fatal("apply malformed cancellation payload succeeded")
	}
}

func TestF5jFlagReturnForRecapture(t *testing.T) {
	t.Parallel()
	if err := flagReturnRecapturePending(t.Context(), &f1sStubTx{},
		"return-1", f1sInternalNow); err != nil {
		t.Fatalf("flag return = %v", err)
	}
	failure := errors.New("flag failed")
	if err := flagReturnRecapturePending(t.Context(),
		&f1sStubTx{exec: f1sExecFailingAt(1, failure)},
		"return-1", f1sInternalNow); err == nil {
		t.Fatal("failing flag update succeeded")
	}
	if err := flagReturnRecapturePending(t.Context(),
		&f1sStubTx{exec: f1sExecTaggedAt(1, pgconn.NewCommandTag("UPDATE 0"))},
		"return-1", f1sInternalNow); err == nil {
		t.Fatal("flag update that matched no return succeeded")
	}
}

func TestF5jLinkRecapturedReturnWritesMutualHistory(t *testing.T) {
	t.Parallel()
	cleared := ReviewClearanceView{
		SubjectKind: ReviewClearanceSubjectReturn, SubjectReference: "return-wrong",
		Flag: ReviewFlagRecapturePending, Reason: "Recaptured",
		LinkedReturn: "return-right", Actor: "checker", RecordedAt: f1sInternalNow,
	}
	tx := &f1sStubTx{queryRow: func(int) pgx.Row {
		return f5fBoolRow{value: true}
	}}
	if err := linkRecapturedReturn(t.Context(), tx, cleared); err != nil {
		t.Fatalf("link recaptured return = %v", err)
	}
	if tx.rows != 1 || tx.execs != 2 {
		t.Fatalf("link recaptured return queries/execs = %d/%d, want 1/2",
			tx.rows, tx.execs)
	}
	for _, tc := range []struct {
		name    string
		linked  string
		subject string
	}{
		{"no linked return", "", "return-wrong"},
		{"same return", "return-wrong", "return-wrong"},
	} {
		untouched := ReviewClearanceView{
			SubjectReference: tc.subject, LinkedReturn: tc.linked,
		}
		tx := &f1sStubTx{}
		if err := linkRecapturedReturn(t.Context(), tx, untouched); err != nil {
			t.Fatalf("%s = %v", tc.name, err)
		}
		if tx.rows != 0 || tx.execs != 0 {
			t.Fatalf("%s touched the transaction", tc.name)
		}
	}
	failure := errors.New("link failed")
	missing := &f1sStubTx{queryRow: func(int) pgx.Row {
		return f5fBoolRow{value: false}
	}}
	if err := linkRecapturedReturn(t.Context(), missing, cleared); err != nil {
		t.Fatalf("missing linked return = %v", err)
	}
	if missing.execs != 0 {
		t.Fatal("missing linked return wrote state")
	}
	cases := []struct {
		name string
		tx   *f1sStubTx
	}{
		{"lookup fails", &f1sStubTx{queryRow: func(int) pgx.Row {
			return f5fBoolRow{err: failure}
		}}},
		{"update fails", &f1sStubTx{
			queryRow: func(int) pgx.Row { return f5fBoolRow{value: true} },
			exec:     f1sExecFailingAt(1, failure),
		}},
		{"update misses", &f1sStubTx{
			queryRow: func(int) pgx.Row { return f5fBoolRow{value: true} },
			exec:     f1sExecTaggedAt(1, pgconn.NewCommandTag("UPDATE 0")),
		}},
		{"history fails", &f1sStubTx{
			queryRow: func(int) pgx.Row { return f5fBoolRow{value: true} },
			exec:     f1sExecFailingAt(2, failure),
		}},
	}
	for _, tc := range cases {
		if err := linkRecapturedReturn(t.Context(), tc.tx, cleared); err == nil {
			t.Fatalf("%s succeeded, want error", tc.name)
		}
	}
}
