package filing_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const f2nLimit = "50000.00"

func f2nPack(t *testing.T, verifyAbove string) *countrypack.Pack {
	t.Helper()
	base := f1iPack(t)
	copied := *base
	copied.Filing.Refunds.VerifyAbove = verifyAbove
	return &copied
}

func f2nCreditFields(t *testing.T, creditMinor int64) string {
	t.Helper()
	outputMinor := int64(1000000)
	fields := map[string]string{
		"box_01_std_sales":   f1lMustMoney(t, 10000000).String(),
		"box_02_output_vat":  f1lMustMoney(t, outputMinor).String(),
		"box_03_input_vat":   f1lMustMoney(t, 0).String(),
		"box_04_import_vat":  f1lMustMoney(t, outputMinor+creditMinor).String(),
		"box_05_net_tax_due": f1lMustMoney(t, -creditMinor).String(),
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode F2n credit fields: %v", err)
	}
	return string(encoded)
}

func f2nDebitFields(t *testing.T, dueMinor int64) string {
	t.Helper()
	outputMinor := int64(7000000)
	inputMinor := outputMinor - dueMinor
	fields := map[string]string{
		"box_01_std_sales":   f1lMustMoney(t, 70000000).String(),
		"box_02_output_vat":  f1lMustMoney(t, outputMinor).String(),
		"box_03_input_vat":   f1lMustMoney(t, inputMinor).String(),
		"box_04_import_vat":  f1lMustMoney(t, 0).String(),
		"box_05_net_tax_due": f1lMustMoney(t, dueMinor).String(),
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatalf("encode F2n debit fields: %v", err)
	}
	return string(encoded)
}

type f2nCase struct {
	name        string
	fields      string
	wantMinor   int64
	wantAmount  string
	wantHold    bool
	wantFlagged bool
	wantOutbox  int64
}

func f2nCases(t *testing.T) []f2nCase {
	t.Helper()
	return []f2nCase{
		{
			name:        "credit above the limit",
			fields:      f2nCreditFields(t, 6000000),
			wantMinor:   -6000000,
			wantAmount:  "-60000.00",
			wantHold:    true,
			wantFlagged: true,
			wantOutbox:  5,
		},
		{
			name:        "credit below the limit",
			fields:      f2nCreditFields(t, 4000000),
			wantMinor:   -4000000,
			wantAmount:  "-40000.00",
			wantHold:    false,
			wantFlagged: false,
			wantOutbox:  4,
		},
		{
			name:        "credit equal to the limit",
			fields:      f2nCreditFields(t, 5000000),
			wantMinor:   -5000000,
			wantAmount:  "-50000.00",
			wantHold:    false,
			wantFlagged: false,
			wantOutbox:  4,
		},
		{
			name:        "debit above the limit",
			fields:      f2nDebitFields(t, 6000000),
			wantMinor:   6000000,
			wantAmount:  "60000.00",
			wantHold:    false,
			wantFlagged: false,
			wantOutbox:  4,
		},
	}
}

func TestF2nFlagsRefundClaimAbovePackLimitOnHandoff(t *testing.T) {
	t.Parallel()
	for _, tc := range f2nCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f2nRunCase(t, tc)
		})
	}
}

func f2nRunCase(t *testing.T, tc f2nCase) {
	t.Helper()
	handler, st := f1iHandlerWithPack(t, f2nPack(t, f2nLimit))
	opened := f1sSeedAndOpen(t, handler, st, tc.fields)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f2n-"+tc.name), http.StatusCreated)
	f2nAssertHandedOver(t, handler, opened.Reference, tc.name)
	handoffRef := f2nAssertHandoffRow(t, st, tc.wantHold)
	f1sAssertHandoffEntryRow(t, st, opened.Reference, handoffRef, tc.wantMinor)
	f2nAssertHandoffPayload(t, st, handoffRef, tc)
	f2nAssertAssessmentRefundFlag(t, st, opened.Reference, tc.wantHold)
	f2nAssertOutbox(t, st, opened.Reference, tc)
}

func f2nAssertHandedOver(t *testing.T, handler http.Handler, returnRef, name string) {
	t.Helper()
	detail := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(returnRef, 1), "", ""), http.StatusOK)
	if detail.State != filing.ReturnStateHandedOver {
		t.Fatalf("version after %s = %+v, want handed_over (posting not held)",
			name, detail)
	}
}

func f2nAssertHandoffRow(t *testing.T, st *store.Store, wantHold bool) string {
	t.Helper()
	if got := f1sCount(t, st, `SELECT count(*) FROM liability_handoff`); got != 1 {
		t.Fatalf("liability_handoff rows = %d, want 1", got)
	}
	var handoffRef, state string
	var hold bool
	if err := st.QueryRow(t.Context(),
		`SELECT reference, state, refund_verify_hold FROM liability_handoff`).
		Scan(&handoffRef, &state, &hold); err != nil {
		t.Fatalf("read liability_handoff: %v", err)
	}
	if state != filing.HandoffStateRequested || hold != wantHold {
		t.Fatalf("liability_handoff = state %s hold %v, want requested/%v",
			state, hold, wantHold)
	}
	return handoffRef
}

func f2nAssertHandoffPayload(t *testing.T, st *store.Store, handoffRef string,
	tc f2nCase,
) {
	t.Helper()
	payload := f1sAssertHandoffEvent(t, st, handoffRef)
	if payload.RefundVerifyHold != tc.wantHold ||
		len(payload.Entries) != 1 ||
		payload.Entries[0].Amount != tc.wantAmount ||
		payload.Entries[0].Kind != filing.HandoffEntryPost {
		t.Fatalf("handoff payload = %+v, want hold %v amount %s",
			payload, tc.wantHold, tc.wantAmount)
	}
}

func f2nAssertAssessmentRefundFlag(t *testing.T, st *store.Store,
	returnRef string, want bool,
) {
	t.Helper()
	var refundFlag bool
	if err := st.QueryRow(t.Context(),
		`SELECT refund_flag FROM assessment
		 WHERE "return" = $1 AND version_no = 1`, returnRef).
		Scan(&refundFlag); err != nil {
		t.Fatalf("read assessment refund_flag: %v", err)
	}
	if refundFlag != want {
		t.Fatalf("assessment refund_flag = %v, want %v", refundFlag, want)
	}
}

func f2nAssertOutbox(t *testing.T, st *store.Store, returnRef string, tc f2nCase) {
	t.Helper()
	if got := f1sCount(t, st, `SELECT count(*) FROM outbox`); got != tc.wantOutbox {
		t.Fatalf("outbox rows = %d, want %d", got, tc.wantOutbox)
	}
	flaggedEvents := f1sCount(t, st,
		`SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionRefundClaimFlagged))
	if !tc.wantFlagged {
		if flaggedEvents != 0 {
			t.Fatalf("refund_claim_flagged events = %d, want 0", flaggedEvents)
		}
		return
	}
	if flaggedEvents != 1 {
		t.Fatalf("refund_claim_flagged events = %d, want 1", flaggedEvents)
	}
	event := f2nAssertFlagEvent(t, st, returnRef)
	want := filing.RefundClaimFlagged{
		SchemaID:      filing.SchemaRefundClaimFlagged,
		SchemaVersion: 1,
		Return:        returnRef,
		Version:       1,
		Amount:        tc.wantAmount,
	}
	if event != want {
		t.Fatalf("refund_claim_flagged payload = %+v, want %+v", event, want)
	}
}

func f2nAssertFlagEvent(t *testing.T, st *store.Store, returnRef string) filing.RefundClaimFlagged {
	t.Helper()
	var eventID, eventType, source, subject, payloadJSON string
	var revision, sequence int
	var eventTime time.Time
	if err := st.QueryRow(t.Context(), `SELECT event_id, event_type, source, subject,
		revision, sequence, event_time, data::text FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionRefundClaimFlagged)).
		Scan(&eventID, &eventType, &source, &subject, &revision, &sequence,
			&eventTime, &payloadJSON); err != nil {
		t.Fatalf("read refund_claim_flagged event: %v", err)
	}
	if eventID != "refund-claim-flagged:"+returnRef+":v1" ||
		eventType != filing.EventType(filing.ActionRefundClaimFlagged) ||
		source != filing.Source || subject != f1sRegistration || revision != 1 ||
		sequence != 5 || !eventTime.Equal(f1iInstant.UTC()) {
		t.Fatalf("flag event envelope = id=%s type=%s source=%s subject=%s rev=%d seq=%d at=%s",
			eventID, eventType, source, subject, revision, sequence,
			eventTime.Format(time.RFC3339))
	}
	var event filing.RefundClaimFlagged
	if err := json.Unmarshal([]byte(payloadJSON), &event); err != nil {
		t.Fatalf("decode refund_claim_flagged payload: %v; body=%s", err, payloadJSON)
	}
	return event
}
