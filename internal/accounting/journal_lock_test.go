package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type pendingLockRequest struct {
	id        int64
	reference string
}

func insertPendingLockRequest(t *testing.T, st *Store, kind, taxpayer string) pendingLockRequest {
	t.Helper()
	var pending pendingLockRequest
	err := st.QueryRow(t.Context(), `INSERT INTO request
		(kind, taxpayer_reference, office, payload, amount_minor, maker, locks_taxpayer)
		VALUES ($1, $2, 'A', '{}', 0, 'other-officer', true)
		RETURNING id, request_reference`, kind, taxpayer).Scan(&pending.id, &pending.reference)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(t.Context(), `UPDATE request SET state='pending_approval', revision=2 WHERE id=$1`, pending.id); err != nil {
		t.Fatal(err)
	}
	return pending
}

func insertSystemChildRequest(t *testing.T, st *Store, parent int64, kind, taxpayer string) {
	t.Helper()
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO request
			(kind, taxpayer_reference, office, payload, amount_minor, maker, parent_request_id, locks_taxpayer, state, revision)
			VALUES ($1, $2, 'A', '{}', 0, 'accounting-system', $3, true, 'pending_approval', 2)`,
			kind, taxpayer, parent); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "SET ROLE civiclevy_accounting_runtime")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestJournalLockRefusesSecondSubmissionAndPaymentStillPosts(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	ctx := t.Context()
	p.post(t, p.Handoff("LOCK-SOURCE-CREDIT", -80000))
	p.targetDebt(t, p.Registration, "LOCK-TARGET-DEBT", februaryStart, marchStart, 50000)
	account, _ := accountByRegistration(t, p, p.Registration)
	route := reallocationRouteFor(account)
	reallocation := saveReallocation(t, f, route, acctest.Payload{
		"amount": reallocationAmount, "target_period_start": februaryStart, "target_period_end": marchStart,
	})
	openPath := RequestsPath + reallocation.Reference
	f.submitVoucher(t, openPath, revOne, firstReallocationVoucher)

	adjustmentRoute := "/api/v1/taxpayer-accounts/" + account + "/adjustments"
	raw := f.call(t, f.maker, adjustmentRoute, adjustmentJSON(t, acctest.New(t).OfficerRequest("LIAB-1", 1000)), 200, "")
	var draft Request
	if err := json.Unmarshal([]byte(raw), &draft); err != nil || draft.Kind != adjustmentKind || draft.State != draftState {
		t.Fatalf("adjustment draft = %s, %v", raw, err)
	}
	path := RequestsPath + draft.Reference
	got := f.call(t, f.maker, path+submitPath, revOne, 409, "journal_lock_active")
	if !strings.Contains(got, reallocation.Reference) {
		t.Fatalf("lock refusal did not name %q: %s", reallocation.Reference, got)
	}
	var problem api.Problem
	if err := json.Unmarshal([]byte(got), &problem); err != nil || len(problem.Errors) != 1 ||
		problem.Errors[0].Reason != string(domain.ReasonJournalLockActive) {
		t.Fatalf("lock problem = %s, %v", got, err)
	}
	f.assertRequest(t, f.maker, path, draftState, 1, "10.00")
	var vouchers int
	if err := p.store.QueryRow(ctx, `SELECT count(*) FROM voucher_counter WHERE type='AD'`).Scan(&vouchers); err != nil || vouchers != 0 {
		t.Fatalf("refused submission consumed an adjustment voucher: %d, %v", vouchers, err)
	}

	paySweepCredit(t, p, p.Registration, "LOCK-PAYMENT", 5_000)
	var payments int
	if err := p.store.QueryRow(ctx, `SELECT count(*) FROM ledger_entry WHERE kind='payment'`).Scan(&payments); err != nil || payments != 1 {
		t.Fatalf("payment blocked by journal lock: %d, %v", payments, err)
	}

	f.call(t, checker(firstSigner, supervisorRole), openPath+decisionPath, approveTwo, 200, "")
	f.submitVoucher(t, path, revOne, firstVoucher)
}

func TestJournalLockIgnoresSystemChildRequest(t *testing.T) {
	t.Parallel()
	f, p, route := adjustmentSetup(t)
	root := insertPendingLockRequest(t, p.store, "credit_reallocation", "tp-1")
	if _, err := p.store.Exec(t.Context(), `UPDATE request SET state='completed', revision=3 WHERE id=$1`, root.id); err != nil {
		t.Fatal(err)
	}
	insertSystemChildRequest(t, p.store, root.id, "set_off", "tp-1")
	draft := adjustmentDraft(t, f, route, acctest.New(t).OfficerRequest("LIAB-42", 1000))
	f.submitVoucher(t, RequestsPath+draft.Reference, revOne, firstVoucher)
}

func TestJournalLockConcurrentSubmissionsAllowOne(t *testing.T) {
	t.Parallel()
	f, _, route := adjustmentSetup(t)
	payload := acctest.New(t).OfficerRequest("LIAB-42", 1000)
	first := adjustmentDraft(t, f, route, payload)
	second := adjustmentDraft(t, f, route, payload)
	responses := concurrentSubmissions(t, f,
		[]string{RequestsPath + first.Reference + submitPath, RequestsPath + second.Reference + submitPath})
	winner := classifyJournalLockResponses(t, responses)
	var open, drafts int
	err := f.service.store.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE state='pending_approval'),
		count(*) FILTER (WHERE state='draft')
		FROM request`).Scan(&open, &drafts)
	if err != nil || open != 1 || drafts != 1 || winner.Reference == "" {
		t.Fatalf("states open=%d drafts=%d winner=%+v: %v", open, drafts, winner, err)
	}
}

func concurrentSubmissions(t *testing.T, f requestFixture, paths []string) []*httptest.ResponseRecorder {
	t.Helper()
	start := make(chan struct{})
	var workers sync.WaitGroup
	responses := make([]*httptest.ResponseRecorder, len(paths))
	for i, path := range paths {
		workers.Go(func() {
			<-start
			responses[i] = f.serve(t, f.maker, path, revOne)
		})
	}
	close(start)
	workers.Wait()
	return responses
}

func classifyJournalLockResponses(t *testing.T, responses []*httptest.ResponseRecorder) Request {
	t.Helper()
	var accepted, refused int
	var winner Request
	for _, res := range responses {
		switch res.Code {
		case http.StatusOK:
			accepted++
			if err := json.Unmarshal(res.Body.Bytes(), &winner); err != nil {
				t.Fatal(err)
			}
		case http.StatusConflict:
			refused++
			requireJournalLockProblem(t, res)
		default:
			t.Fatalf("concurrent submission = %d %s", res.Code, res.Body)
		}
	}
	if accepted != 1 || refused != 1 || winner.Reference == "" {
		t.Fatalf("accepted=%d refused=%d winner=%+v", accepted, refused, winner)
	}
	for _, res := range responses {
		if res.Code == http.StatusConflict && !strings.Contains(res.Body.String(), winner.Reference) {
			t.Fatalf("lock refusal did not name %q: %s", winner.Reference, res.Body)
		}
	}
	return winner
}

func requireJournalLockProblem(t *testing.T, res *httptest.ResponseRecorder) {
	t.Helper()
	var problem api.Problem
	if err := json.Unmarshal(res.Body.Bytes(), &problem); err != nil || len(problem.Errors) != 1 ||
		problem.Errors[0].Reason != string(domain.ReasonJournalLockActive) {
		t.Fatalf("concurrent refusal = %d %s", res.Code, res.Body)
	}
}

func TestCreditSweepSkipsLockedTaxpayerAndPicksUpNextRun(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	accountWithCreditAndDebt(t, f, 40_000, 60_000)
	pending := insertPendingLockRequest(t, f.store, "credit_reallocation", f.Taxpayer)
	skipped := runCreditSweep(t, f, CreditSweepRequest{})
	if len(skipped.Allocations) != 0 || skipped.JournalLockSkipped != 1 {
		t.Fatalf("locked sweep = %+v", skipped)
	}
	var untouched bool
	err := f.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM allocation)=0
		AND (SELECT sum(spent_minor) FROM credit_balance)=0
		AND (SELECT sum(debit_minor-credit_minor) FROM liability_balance)=60000`).Scan(&untouched)
	if err != nil || !untouched {
		t.Fatalf("locked taxpayer was not skipped = %v, %v", untouched, err)
	}
	if _, err := f.store.Exec(t.Context(), `UPDATE request SET state='completed', revision=3 WHERE id=$1`, pending.id); err != nil {
		t.Fatal(err)
	}
	cleared := runCreditSweep(t, f, CreditSweepRequest{})
	if len(cleared.Allocations) != 1 || cleared.Allocations[0].Amount != "400.00" || cleared.JournalLockSkipped != 0 {
		t.Fatalf("sweep after completion = %+v", cleared)
	}
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT (SELECT spent_minor FROM credit_balance)=40000
		AND (SELECT debit_minor-credit_minor FROM liability_balance)=20000`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("credit after completion not cleared = %v, %v", ok, err)
	}
}

func TestJournalLockRaceMappingNamesOpenRequest(t *testing.T) {
	t.Parallel()
	f := requestSetup(t)
	pending := insertPendingLockRequest(t, f.service.store, "adjustment", "tp-1")
	violation := journalLockUpdateError("tp-1", &pgconn.PgError{Code: "23505", ConstraintName: journalLockIndex})
	race, ok := errors.AsType[*journalLockRace](violation)
	if !ok || race.Error() == "" || !errors.Is(violation, race.cause) {
		t.Fatalf("unique violation was not wrapped: %v", violation)
	}
	resolved := f.service.resolveJournalLockError(t.Context(), violation)
	conflict, ok := errors.AsType[*domain.Error](resolved)
	if !ok || conflict.Reason() != domain.ReasonJournalLockActive || !strings.Contains(conflict.Detail(), pending.reference) {
		t.Fatalf("mapped conflict = %v", resolved)
	}
	plain := errors.New("unchanged")
	if !errors.Is(f.service.resolveJournalLockError(t.Context(), plain), plain) ||
		!errors.Is(journalLockUpdateError("tp-1", plain), plain) ||
		journalLockUpdateError("tp-1", &pgconn.PgError{ConstraintName: "other"}) == nil {
		t.Fatal("unrelated error changed")
	}
	missing := f.service.resolveJournalLockError(t.Context(), journalLockUpdateError("tp-2", &pgconn.PgError{Code: "23505", ConstraintName: journalLockIndex}))
	if conflict, ok := errors.AsType[*domain.Error](missing); !ok || conflict.Reason() != domain.ReasonJournalLockActive {
		t.Fatalf("missing open request conflict = %v", missing)
	}
}

func TestJournalLockShownOnAccountReadAndConsolidatedBalance(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	lookup := func(context.Context, string, domain.PrincipalID) (domain.PrincipalID, []AccountMandate, error) {
		return accountOwner, nil, nil
	}
	handler := NewAccountHandler(f.store, f.pack, f.clock, lookup, projectedOffice)
	actor := auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}
	var balance ConsolidatedBalance
	getLedgerResource(t, handler, actor, balanceURL, http.StatusOK, &balance)
	if balance.JournalLockHeld || balance.JournalLockRequest != "" {
		t.Fatalf("unexpected initial lock = %+v", balance)
	}
	var account accountDetail
	getLedgerResource(t, handler, actor, accountURL+f.account.Reference, http.StatusOK, &account)
	if account.JournalLockHeld || account.JournalLockRequest != "" {
		t.Fatalf("unexpected initial account lock = %+v", account)
	}
	pending := insertPendingLockRequest(t, f.store, "credit_reallocation", "tp-1")
	getLedgerResource(t, handler, actor, balanceURL, http.StatusOK, &balance)
	if !balance.JournalLockHeld || balance.JournalLockRequest != pending.reference {
		t.Fatalf("balance lock = %+v, want %q", balance, pending.reference)
	}
	getLedgerResource(t, handler, actor, accountURL+f.account.Reference, http.StatusOK, &account)
	if !account.JournalLockHeld || account.JournalLockRequest != pending.reference {
		t.Fatalf("account lock = %+v, want %q", account, pending.reference)
	}
	if _, err := f.store.Exec(t.Context(), `UPDATE request SET state='cancelled', revision=3 WHERE id=$1`, pending.id); err != nil {
		t.Fatal(err)
	}
	var released ConsolidatedBalance
	getLedgerResource(t, handler, actor, balanceURL, http.StatusOK, &released)
	if released.JournalLockHeld || released.JournalLockRequest != "" {
		t.Fatalf("released balance lock = %+v", released)
	}
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "ALTER TABLE accounting.request RENAME TO request_offline")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	getLedgerResource(t, handler, actor, accountURL+f.account.Reference, http.StatusInternalServerError, nil)
	getLedgerResource(t, handler, actor, balanceURL, http.StatusServiceUnavailable, nil)
}
