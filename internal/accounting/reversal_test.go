package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func reversalRoute(journal string) string {
	return strings.Replace(ReversalsPath, "{journal_reference}", journal, 1)
}

func saveReversalDraft(t *testing.T, f requestFixture, journal, business string) Request {
	t.Helper()
	body, err := json.Marshal(map[string]string{"business_reference": business})
	if err != nil {
		t.Fatal(err)
	}
	raw := f.call(t, f.maker, reversalRoute(journal), string(body), 200, "")
	var draft Request
	if err := json.Unmarshal([]byte(raw), &draft); err != nil || draft.Kind != reversalKind ||
		draft.State != draftState || draft.VoucherNumber != "" || draft.Amount == "" {
		t.Fatalf("reversal draft = %s, %v", raw, err)
	}
	return draft
}

func entryJournal(t *testing.T, st *Store, kind, business string) (string, int64) {
	t.Helper()
	var journal string
	var id int64
	err := st.QueryRow(t.Context(), `SELECT j.journal_reference,e.id FROM ledger_entry e
		JOIN ledger_journal j ON j.id=e.journal_id
		WHERE e.kind=$1 AND e.business_reference=$2`, kind, business).Scan(&journal, &id)
	if err != nil {
		t.Fatal(err)
	}
	return journal, id
}

func postAdjustmentEntry(t *testing.T, f requestFixture, p postingFixture, route string, minor int64) (Request, string, int64) {
	t.Helper()
	draft := adjustmentDraft(t, f, route, acctest.New(t).OfficerRequest("LIAB-42", minor))
	path := RequestsPath + draft.Reference
	f.submitVoucher(t, path, revOne, firstVoucher)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
	journal, id := entryJournal(t, p.store, adjustmentKind, draft.Reference)
	return draft, journal, id
}

func completeReversal(t *testing.T, f requestFixture, st *Store, journal, business, voucher string) (Request, int64, string) {
	t.Helper()
	draft := saveReversalDraft(t, f, journal, business)
	path := RequestsPath + draft.Reference
	f.submitVoucher(t, path, revOne, voucher)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
	f.assertRequest(t, f.maker, path, completedState, 4, draft.Amount)
	var entryID int64
	var reversalJournal string
	err := st.QueryRow(t.Context(), `SELECT e.id,j.journal_reference FROM ledger_entry e
		JOIN ledger_journal j ON j.id=e.journal_id
		WHERE e.source=$1 AND e.business_reference=$2 AND e.reverses_entry_id IS NOT NULL`,
		accountingSource, draft.Reference).Scan(&entryID, &reversalJournal)
	if err != nil {
		t.Fatal(err)
	}
	return draft, entryID, reversalJournal
}

func TestReversalOfAdjustmentPostsOppositeLinesAndMarksReversedOnce(t *testing.T) {
	t.Parallel()
	f, p, route := adjustmentSetup(t)
	ctx := t.Context()
	adjustment, journal, targetID := postAdjustmentEntry(t, f, p, route, 500)
	if adjustment.Amount != "5.00" {
		t.Fatalf("adjustment amount = %q", adjustment.Amount)
	}
	reversal, reversalID, reversalJournal := completeReversal(t, f, p.store, journal, adjustment.Reference, "26RJ000001")
	var reversedCount, lineCount, originalCount, orderCount int
	var entryOK, oppositeOK, liabilityOK bool
	err := p.store.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM ledger_entry WHERE reverses_entry_id=$1),
		(SELECT count(*) FROM ledger_line WHERE entry_id=$2),
		(SELECT count(*) FROM ledger_line WHERE entry_id=$1),
		(SELECT count(*) FROM ledger_line r WHERE r.entry_id=$2 AND (r.side='debit')=(r.line_no=1)),
		EXISTS (SELECT FROM ledger_entry r JOIN ledger_journal j ON j.id=r.journal_id
			WHERE r.id=$2 AND r.reverses_entry_id=$1 AND r.kind='adjustment_reversal'
			  AND r.source=$3 AND r.business_reference=$4 AND j.voucher_number=$5
			  AND r.effective_on=(SELECT effective_on FROM ledger_entry WHERE id=$1)),
		NOT EXISTS (
			SELECT FROM ledger_line o WHERE o.entry_id=$1 AND NOT EXISTS (
				SELECT FROM ledger_line r WHERE r.entry_id=$2 AND r.side<>o.side
				  AND r.ledger_account=o.ledger_account AND r.amount_minor=o.amount_minor
				  AND r.account_id IS NOT DISTINCT FROM o.account_id
				  AND r.liability_id IS NOT DISTINCT FROM o.liability_id
				  AND r.credit_id IS NOT DISTINCT FROM o.credit_id
				  AND r.component=o.component AND r.tax_type=o.tax_type)),
		(SELECT debit_minor=500 AND credit_minor=500 FROM liability_balance
			  WHERE liability_id=42 AND component='TAXLB')`,
		targetID, reversalID, accountingSource, reversal.Reference, "26RJ000001").Scan(
		&reversedCount, &lineCount, &originalCount, &orderCount, &entryOK, &oppositeOK, &liabilityOK)
	if err != nil || reversedCount != 1 || lineCount != originalCount || orderCount != 2 ||
		!entryOK || !oppositeOK || !liabilityOK {
		t.Fatalf("reversal entry=%t opposite=%t liability=%t counts=(%d,%d,%d,%d), %v",
			entryOK, oppositeOK, liabilityOK, reversedCount, lineCount, originalCount, orderCount, err)
	}
	if reversalJournal == journal {
		t.Fatal("reversal did not create a new journal")
	}
}

func TestReversalSubmissionRefusals(t *testing.T) {
	t.Parallel()
	f, p, route := adjustmentSetup(t)
	ctx := t.Context()
	if _, err := p.post(ctx, p.entry("RET/v1/post/1")); err != nil {
		t.Fatal(err)
	}
	assessmentJournal, _ := entryJournal(t, p.store, testAssessment, "RET/v1/post/1")
	f.call(t, f.maker, reversalRoute(assessmentJournal), `{"unknown":true}`, 400, "")
	f.call(t, f.maker, reversalRoute(assessmentJournal), `{"revision":1}`, 422, "invalid")
	f.call(t, f.maker, reversalRoute(assessmentJournal), `{"request_reference":"AR-9"}`, 422, "invalid")
	draft := saveReversalDraft(t, f, assessmentJournal, "RET/v1/post/1")
	body := f.call(t, f.maker, RequestsPath+draft.Reference+submitPath, revOne, 422, "kind_not_reversible")
	if !strings.Contains(body, `"pointer":"/business_reference"`) {
		t.Fatal(body)
	}
	unknown := saveReversalDraft(t, f, assessmentJournal, "missing-entry")
	body = f.call(t, f.maker, RequestsPath+unknown.Reference+submitPath, revOne, 422, "entry_unknown")
	if !strings.Contains(body, `"pointer":"/business_reference"`) {
		t.Fatal(body)
	}
	payload, _ := json.Marshal(map[string]string{"business_reference": "RET/v1/post/1"})
	f.call(t, f.maker, reversalRoute("JRN-999999"), string(payload), 404, "")

	adjustment, journal, _ := postAdjustmentEntry(t, f, p, route, 500)
	reversal, _, reversalJournal := completeReversal(t, f, p.store, journal, adjustment.Reference, "26RJ000001")
	second := saveReversalDraft(t, f, journal, adjustment.Reference)
	body = f.call(t, f.maker, RequestsPath+second.Reference+submitPath, revOne, 409, "entry_already_reversed")
	if !strings.Contains(body, `"pointer":"/business_reference"`) {
		t.Fatal(body)
	}
	nested := saveReversalDraft(t, f, reversalJournal, reversal.Reference)
	f.call(t, f.maker, RequestsPath+nested.Reference+submitPath, revOne, 422, "kind_not_reversible")
}

func postSuspenseDebt(t *testing.T, f suspenseClearanceFixture) string {
	t.Helper()
	ctx := t.Context()
	intake := HandoffIntake{Pack: f.fx.Pack, Clock: f.fx.Clock}
	raw := handoffJSON(t, f.fx.Handoff("DEBT", 10000))
	var result HandoffResult
	err := f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		result, err = intake.Apply(ctx, tx, raw, f.service.PostAssessment)
		return err
	})
	if err != nil || result.Refusal != "" || result.JournalID == 0 {
		t.Fatalf("assessment = %+v, %v", result, err)
	}
	var liability string
	if err := f.store.QueryRow(ctx, `SELECT liability_reference FROM liability`).Scan(&liability); err != nil {
		t.Fatal(err)
	}
	return liability
}

func TestReversalReleasesAllocationsAndQueuesRecalculation(t *testing.T) {
	t.Parallel()
	f := newSuspenseClearanceFixture(t)
	liability := postSuspenseDebt(t, f)
	ctx := t.Context()
	clearance := f.saveClearance(t, f.account)
	clearancePath := RequestsPath + clearance.Reference
	f.submit(t, clearancePath, revOne)
	f.call(t, f.approver, clearancePath+decisionPath, approveTwo, 200, "")
	err := f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := f.service.PostCharge(ctx, tx, ChargeRequest{
			LiabilityReference: liability, Component: "INTRES",
			CoversFrom: "2026-02-01", CoversTo: clearanceClearedOn,
			Basis: chargeMoney(t, f.fx.Pack, 10000), Due: chargeMoney(t, f.fx.Pack, 250),
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	journal, targetID := entryJournal(t, f.store, suspenseClearanceKind, clearance.Reference)
	var origAllocs int
	var creditID int64
	if err := f.store.QueryRow(ctx, `SELECT count(*),
		(SELECT credit_id FROM allocation a JOIN ledger_entry ae ON ae.id=a.entry_id
		 WHERE ae.journal_id=(SELECT journal_id FROM ledger_entry WHERE id=$1) LIMIT 1)
		FROM allocation a JOIN ledger_entry ae ON ae.id=a.entry_id
		WHERE ae.journal_id=(SELECT journal_id FROM ledger_entry WHERE id=$1)`, targetID).Scan(&origAllocs, &creditID); err != nil {
		t.Fatal(err)
	}
	if origAllocs == 0 {
		t.Fatal("clearance posted no allocations")
	}
	reversal, reversalID, _ := completeReversal(t, f.requestFixture, f.store, journal, clearance.Reference, "27RJ000001")
	var liabilityID int64
	if err := f.store.QueryRow(ctx, `SELECT id FROM liability WHERE liability_reference=$1`, liability).Scan(&liabilityID); err != nil {
		t.Fatal(err)
	}
	var ok bool
	err = f.store.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM ledger_entry WHERE reverses_entry_id=$1)=1
		AND EXISTS (SELECT FROM ledger_entry r WHERE r.id=$2 AND r.reverses_entry_id=$1
			AND r.kind='suspense_clearance_reversal' AND r.source=$3 AND r.business_reference=$4)
		AND NOT EXISTS (SELECT FROM ledger_line o WHERE o.entry_id=$1 AND NOT EXISTS (
			SELECT FROM ledger_line r WHERE r.entry_id=$2 AND r.side<>o.side
			  AND r.ledger_account=o.ledger_account AND r.amount_minor=o.amount_minor
			  AND r.account_id IS NOT DISTINCT FROM o.account_id
			  AND r.liability_id IS NOT DISTINCT FROM o.liability_id
			  AND r.credit_id IS NOT DISTINCT FROM o.credit_id
			  AND r.component=o.component AND r.tax_type=o.tax_type))
		AND (SELECT count(*) FROM ledger_line WHERE entry_id=$2)=(SELECT count(*) FROM ledger_line WHERE entry_id=$1)
		AND (SELECT count(*) FROM allocation r JOIN ledger_entry re ON re.id=r.entry_id
			WHERE r.reverses_allocation_id IS NOT NULL AND re.kind='allocation_reversal')=$5
		AND (SELECT granted_minor=spent_minor AND granted_minor=22500 FROM credit_balance WHERE credit_id=$6)
		AND (SELECT count(*)=1 AND bool_and(cause='reversal' AND from_day::text='2026-03-10'
			AND done_at IS NULL AND liability_id=$7) FROM recalculation)
		AND (SELECT settlement=$8 FROM liability WHERE id=$7)`,
		targetID, reversalID, accountingSource, reversal.Reference, origAllocs, creditID, liabilityID, "part_settled").Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("released allocations, credit balance and recalculation = %t, %v", ok, err)
	}
}

func TestReversalDraftEditsReplayAndScope(t *testing.T) {
	t.Parallel()
	f, p, route := adjustmentSetup(t)
	ctx := t.Context()
	if _, err := p.post(ctx, p.entry("RET/v1/post/1")); err != nil {
		t.Fatal(err)
	}
	adjustment, journal, _ := postAdjustmentEntry(t, f, p, route, 500)
	assessmentJournal, _ := entryJournal(t, p.store, testAssessment, "RET/v1/post/1")
	f.key = "reverse-draft"
	first := saveReversalDraft(t, f, journal, adjustment.Reference)
	replay := saveReversalDraft(t, f, journal, adjustment.Reference)
	if replay.Reference != first.Reference {
		t.Fatalf("replay draft = %s, want %s", replay.Reference, first.Reference)
	}
	f.key = ""
	editBody, _ := json.Marshal(map[string]any{
		"business_reference": adjustment.Reference,
		"request_reference":  first.Reference,
		"revision":           1,
	})
	raw := f.call(t, f.maker, reversalRoute(journal), string(editBody), 200, "")
	var edited Request
	if err := json.Unmarshal([]byte(raw), &edited); err != nil || edited.Revision != 2 {
		t.Fatalf("edited draft = %s, %v", raw, err)
	}
	f.call(t, f.maker, reversalRoute(journal), string(editBody), 409, "revision_conflict")
	other := checker("another", officer)
	f.call(t, other, reversalRoute(journal), string(editBody), 404, "")
	wrongJournal, _ := json.Marshal(map[string]any{
		"business_reference": "RET/v1/post/1",
		"request_reference":  first.Reference,
		"revision":           2,
	})
	f.call(t, f.maker, reversalRoute(assessmentJournal), string(wrongJournal), 404, "")
	outside := auth.Principal{ID: "outside", Roles: []auth.Role{officer}, Office: "B", Offices: []auth.Office{"B"}}
	draftBody, _ := json.Marshal(map[string]string{"business_reference": adjustment.Reference})
	f.call(t, outside, reversalRoute(journal), string(draftBody), 404, "")
}

func TestReversalOfGeneralAdjustmentEntry(t *testing.T) {
	t.Parallel()
	f, p, route := adjustmentSetup(t)
	ctx := t.Context()
	payload := acctest.New(t).OfficerRequest("", 200)
	payload["lines"] = []acctest.Payload{
		{"ledger_account": "4100", "side": "debit", "amount": "2.00"},
		{"ledger_account": "5100", "side": "credit", "amount": "2.00"},
	}
	draft := adjustmentDraft(t, f, route, payload)
	path := RequestsPath + draft.Reference
	f.submitVoucher(t, path, revOne, firstVoucher)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
	journal, targetID := entryJournal(t, p.store, adjustmentKind, draft.Reference)
	_, reversalID, _ := completeReversal(t, f, p.store, journal, draft.Reference, "26RJ000001")
	var ok bool
	err := p.store.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM ledger_entry WHERE reverses_entry_id=$1)=1
		AND NOT EXISTS (SELECT FROM ledger_line WHERE entry_id=$2 AND account_id IS NOT NULL)
		AND (SELECT count(*) FROM ledger_line WHERE entry_id=$2)=2
		AND EXISTS (SELECT FROM ledger_line WHERE entry_id=$2 AND line_no=1 AND side='debit'
			AND ledger_account='5100' AND amount_minor=200)
		AND EXISTS (SELECT FROM ledger_line WHERE entry_id=$2 AND line_no=2 AND side='credit'
			AND ledger_account='4100' AND amount_minor=200)`, targetID, reversalID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("general reversal lines = %t, %v", ok, err)
	}
}

func TestReversalOfAllocationEntryRecordsReleaseRow(t *testing.T) {
	t.Parallel()
	f := newSuspenseClearanceFixture(t)
	liability := postSuspenseDebt(t, f)
	ctx := t.Context()
	clearance := f.saveClearance(t, f.account)
	clearancePath := RequestsPath + clearance.Reference
	f.submit(t, clearancePath, revOne)
	f.call(t, f.approver, clearancePath+decisionPath, approveTwo, 200, "")
	var journal, business string
	var targetID, origAllocation int64
	err := f.store.QueryRow(ctx, `SELECT j.journal_reference,e.business_reference,e.id
		FROM ledger_entry e JOIN ledger_journal j ON j.id=e.journal_id
		WHERE e.kind='allocation' AND e.journal_id=(SELECT journal_id FROM ledger_entry WHERE kind='suspense_clearance')
		LIMIT 1`).Scan(&journal, &business, &targetID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.QueryRow(ctx, `SELECT id FROM allocation WHERE entry_id=$1 LIMIT 1`, targetID).
		Scan(&origAllocation); err != nil {
		t.Fatal(err)
	}
	_, reversalID, _ := completeReversal(t, f.requestFixture, f.store, journal, business, "27RJ000001")
	var ok bool
	err = f.store.QueryRow(ctx, `SELECT
		EXISTS (SELECT FROM ledger_entry r WHERE r.id=$2 AND r.reverses_entry_id=$1 AND r.kind='allocation_reversal')
		AND EXISTS (SELECT FROM allocation r WHERE r.reverses_allocation_id=$3 AND r.entry_id=$2)
		AND NOT EXISTS (SELECT FROM ledger_line o WHERE o.entry_id=$1 AND NOT EXISTS (
			SELECT FROM ledger_line r WHERE r.entry_id=$2 AND r.side<>o.side
			  AND r.ledger_account=o.ledger_account AND r.amount_minor=o.amount_minor
			  AND r.account_id IS NOT DISTINCT FROM o.account_id
			  AND r.liability_id IS NOT DISTINCT FROM o.liability_id
			  AND r.credit_id IS NOT DISTINCT FROM o.credit_id
			  AND r.component=o.component AND r.tax_type=o.tax_type))
		AND (SELECT granted_minor=22500 AND spent_minor=10000 FROM credit_balance LIMIT 1)
		AND (SELECT settlement='part_settled' FROM liability WHERE liability_reference=$4)`,
		targetID, reversalID, origAllocation, liability).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("allocation reversal row and balances = %t, %v", ok, err)
	}
}

func TestReversalPostingGuards(t *testing.T) {
	t.Parallel()
	f, p, _ := adjustmentSetup(t)
	ctx := t.Context()
	if _, err := p.post(ctx, p.entry("RET/v1/post/1")); err != nil {
		t.Fatal(err)
	}
	assessmentJournal, _ := entryJournal(t, p.store, testAssessment, "RET/v1/post/1")
	svc, err := f.service.officerService()
	if err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("rollback")
	var postingErr, applyErr error
	err = p.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		postingErr = svc.postReversal(ctx, tx, RequestAction{}, reversal{Journal: "JRN-404", Business: "missing"})
		return rollback
	})
	if !errors.Is(err, rollback) || postingErr == nil || postingErr.Error() != "entry_unknown" {
		t.Fatalf("missing journal post = %v, %v", postingErr, err)
	}
	err = p.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		postingErr = svc.postReversal(ctx, tx, RequestAction{},
			reversal{Journal: assessmentJournal, Business: "RET/v1/post/1"})
		return rollback
	})
	if !errors.Is(err, rollback) || postingErr == nil || postingErr.Error() != "kind_not_reversible" {
		t.Fatalf("assessment post = %v, %v", postingErr, err)
	}
	action := RequestAction{Request: Request{Reference: "AR-x", Taxpayer: "tp-1"}, Actor: f.maker}
	for _, tc := range []struct {
		journal, business string
		want              string
	}{
		{"JRN-404", "missing", string(domain.ErrNotFound.Error())},
		{assessmentJournal, "missing", "entry_unknown"},
	} {
		err = p.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			applyErr = f.service.applyReversal(ctx, MovementInstruction{reverse: &reversalPosting{
				tx: tx, action: action, payload: reversal{Journal: tc.journal, Business: tc.business},
			}})
			return rollback
		})
		if !errors.Is(err, rollback) || applyErr == nil {
			t.Fatalf("apply %s/%s = %v, %v", tc.journal, tc.business, applyErr, err)
		}
		if tc.want == "entry_unknown" && applyErr.Error() != tc.want {
			t.Fatalf("apply %s/%s = %v, want %s", tc.journal, tc.business, applyErr, tc.want)
		}
		if tc.want != "entry_unknown" && !errors.Is(applyErr, domain.ErrNotFound) {
			t.Fatalf("apply %s/%s = %v", tc.journal, tc.business, applyErr)
		}
	}
}

func TestReversalGuards(t *testing.T) {
	t.Parallel()
	if taxpayer, reference := fallbackJournalAccount(nil); taxpayer != "" || reference != "" {
		t.Fatalf("fallback account = %q/%q", taxpayer, reference)
	}
	if _, err := reverseLedgerLines([]reversalLine{{ledgerAccount: "1100", side: "bogus", amountMinor: 1}}); err == nil {
		t.Fatal("invalid side accepted")
	}
	if err := checkReversalTarget(reversalTarget{kind: adjustmentKind, source: accountingSource},
		penaltyKind+"_reversal"); err == nil || err.Error() != "kind_not_reversible" {
		t.Fatalf("mismatched reversal pair = %v", err)
	}
	reversedTarget := checkReversalTarget(reversalTarget{kind: adjustmentKind, source: accountingSource, reversed: true},
		"adjustment_reversal")
	if de, ok := errors.AsType[*domain.Error](reversedTarget); !ok || de.Reason() != domain.ReasonEntryAlreadyReversed {
		t.Fatalf("reversed target = %v", reversedTarget)
	}
	if err := (&Requests{}).applyReversal(t.Context(), MovementInstruction{}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("missing reversal payload = %v", err)
	}
	other := errors.New("other")
	if got := reversalPostingError(other); !errors.Is(got, other) {
		t.Fatalf("other error = %v", got)
	}
	reversedErr := reversalPostingError(&pgconn.PgError{ConstraintName: "ledger_reversed_once"})
	if de, ok := errors.AsType[*domain.Error](reversedErr); !ok || de.Reason() != domain.ReasonEntryAlreadyReversed {
		t.Fatalf("reversed once error = %v", reversedErr)
	}
	conflictErr := reversalPostingError(&pgconn.PgError{ConstraintName: "ledger_movement_key"})
	if de, ok := errors.AsType[*domain.Error](conflictErr); !ok || de.Reason() != domain.ReasonInvalidState {
		t.Fatalf("movement key error = %v", conflictErr)
	}
}
