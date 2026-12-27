package filing

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestF1xMarkHandoffConcurrencyGuards(t *testing.T) {
	t.Parallel()
	zero := pgconn.NewCommandTag("UPDATE 0")
	failed := errors.New("injected exec failure")
	refusal := LiabilityHandoffRefused{
		HandoffReference: "handoff-1", Reason: "account_closed",
	}
	if err := markHandoffRefused(t.Context(), &f1sStubTx{exec: f1sExecFailingAt(1, failed)},
		refusal); err == nil {
		t.Fatal("markHandoffRefused with failing exec succeeded")
	}
	if err := markHandoffRefused(t.Context(), &f1sStubTx{exec: f1sExecTaggedAt(1, zero)},
		refusal); err == nil {
		t.Fatal("markHandoffRefused with no updated row succeeded")
	}
	record := handoffRecord{
		reference: "handoff-1", attempts: 1, revision: 2,
		requestedAt: time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC),
	}
	if err := markHandoffRequested(t.Context(), &f1sStubTx{exec: f1sExecFailingAt(1, failed)},
		record); err == nil {
		t.Fatal("markHandoffRequested with failing exec succeeded")
	}
	if err := markHandoffRequested(t.Context(), &f1sStubTx{exec: f1sExecTaggedAt(1, zero)},
		record); err == nil {
		t.Fatal("markHandoffRequested with no updated row succeeded")
	}
}

func TestF1xPublishHandoffRetryPropagatesFailures(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	record := handoffRecord{
		reference: "handoff-1", registrationReference: "typereg-1", attempts: 1,
	}
	payload, err := BuildLiabilityHandoffRequested(HandoffRequestInput{
		HandoffReference: "handoff-1", RegistrationReference: "typereg-1",
		TaxpayerReference: "taxpayer-1", TaxType: "vat",
		ReturnReference: "return-1", ReturnType: "vat_monthly",
		PeriodStart: "2026-12-01", PeriodEnd: "2027-01-01",
		Cause: HandoffCauseFirstPosting,
		Entries: []HandoffEntryInput{{
			Kind: HandoffEntryPost, VersionNo: 1, Sequence: 1,
			Amount: "1.00", Currency: "example",
		}},
		DueDate: "2027-01-20", StatutoryDueDate: "2027-01-20",
		FiledAt: now, FiledOn: "2027-01-05", FirstFiledOn: "2027-01-05",
	})
	if err != nil {
		t.Fatalf("build retry payload: %v", err)
	}
	failed := errors.New("injected failure")
	cases := []struct {
		name string
		tx   *f1sStubTx
	}{
		{"revision query fails", &f1sStubTx{queryRow: f1sQueryFailingAt(1, failed)}},
		{"sequence query fails", &f1sStubTx{queryRow: f1sQueryFailingAt(2, failed)}},
		{"append fails", &f1sStubTx{exec: f1sExecFailingAt(1, failed)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := publishHandoffRetry(t.Context(), tc.tx, record, payload, now); err == nil {
				t.Fatalf("%s: publishHandoffRetry succeeded", tc.name)
			}
		})
	}
}

func TestF1xSameBusinessReferencesRejectsChanges(t *testing.T) {
	t.Parallel()
	stored := []retryEntry{{businessReference: "return-1/v1/post/1"}}
	if err := sameBusinessReferences([]LiabilityHandoffEntry{
		{BusinessReference: "return-1/v1/post/1"},
	}, stored); err != nil {
		t.Fatalf("same business references = %v, want nil", err)
	}
	if err := sameBusinessReferences(nil, stored); err == nil {
		t.Fatal("shorter retried entry list succeeded")
	}
	if err := sameBusinessReferences([]LiabilityHandoffEntry{
		{BusinessReference: "return-1/v1/post/2"},
	}, stored); err == nil {
		t.Fatal("changed business reference succeeded")
	}
}

func TestF1xRetryEntryInputsKeepStoredBusinessSequence(t *testing.T) {
	t.Parallel()
	service := &HandoffService{pack: &countrypack.Pack{FractionalDigits: 2}}
	stored := []retryEntry{
		{kind: HandoffEntryReverse, businessReference: "return-1/v1/reverse/2",
			versionNo: 1, amount: 1500, currency: "USD"},
		{kind: HandoffEntryPost, businessReference: "return-1/v3/post/1",
			versionNo: 3, amount: 1400, currency: "USD"},
	}
	inputs, err := service.retryEntryInputs("handoff-1", stored)
	if err != nil {
		t.Fatalf("retry entry inputs: %v", err)
	}
	if len(inputs) != 2 || inputs[0].Sequence != 2 || inputs[1].Sequence != 1 {
		t.Fatalf("retry entry sequences = %+v, want the stored business sequences 2 and 1", inputs)
	}
	stored[1].businessReference = "not-a-business-reference"
	if _, err := service.retryEntryInputs("handoff-1", stored); err == nil {
		t.Fatal("unparseable stored business reference succeeded")
	}
}

func TestF1xHandoffServiceNowFallsBackToRealClock(t *testing.T) {
	t.Parallel()
	var service HandoffService
	if got := service.now(); got.IsZero() {
		t.Fatal("nil clock now = zero time, want real clock instant")
	}
}
