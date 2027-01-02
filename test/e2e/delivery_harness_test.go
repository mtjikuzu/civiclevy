package e2e

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	simaccounting "github.com/mtjikuzu/civiclevy/internal/simulated/accounting"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// syncFiling delivers pending registry events through one production pass
// when the app runs stepped delivery, so real Filing projects a registration
// view before a registry check asks it to prepare returns. Apps that run
// without a dispatcher have no pending deliveries to apply.
func (a *app) syncFiling(t *testing.T) {
	t.Helper()
	if a.delivery == deliveryStepped {
		a.dispatchPass(t)
	}
}

func (a *app) drainDelivery(t *testing.T, limit int) {
	t.Helper()
	for range limit {
		if a.dispatchPass(t).Acknowledged == 0 {
			return
		}
	}
	t.Fatal("delivery did not become quiet")
}

func (a *app) checkDrained(ctx context.Context, t *testing.T) {
	t.Helper()
	if err := a.services.Dispatcher.CheckDrained(ctx); err != nil {
		t.Errorf("unfinished deliveries: %v", err)
	}
	checkInstructions(ctx, t, a.store, `
		SELECT 'Filing ' || instruction || ' ' || reference
		FROM deregistration_filing_instruction WHERE delivered_at IS NULL
		UNION ALL
		SELECT 'customs hold ' || target FROM customs_hold WHERE delivered_at IS NULL
		UNION ALL
		SELECT 'owner notice ' || channel || ' ' || event_id FROM owner_notice
		WHERE channel IN ('email','sms') AND state IN ('pending','failed')
		UNION ALL
		SELECT 'risk alert ' || event_reference || ' ' || state FROM review_delivery
		WHERE state IN ('pending','withheld')
		UNION ALL
		SELECT 'verification ' || c.application || ' ' || c.provider FROM verification_check c
		JOIN party_application p ON p.reference=c.application AND p.revision=c.revision
		WHERE p.state IN ('held','submitted')
		  AND (c.next_retry IS NOT NULL OR (c.outcome='pending' AND c.deadline IS NOT NULL))
		UNION ALL
		SELECT 'company lookup ' || c.application FROM company_entry_attempt c
		JOIN party_application p ON p.reference=c.application AND p.revision=c.revision
		WHERE p.state='draft' AND c.retry_at IS NOT NULL AND NOT EXISTS (
		  SELECT 1 FROM company_entry_attempt n
		  WHERE n.application=c.application AND n.revision=c.revision AND n.attempt>c.attempt)`)
	// A disbursement stays sent. Its answer is the paid claim's settlement
	// notice, committed in the same transaction as the paid transition.
	checkInstructions(ctx, t, a.services.PaymentsStore, `
		SELECT 'payout handoff ' || batch_reference FROM payments.payout_handoff WHERE state='pending'
		UNION ALL
		SELECT 'Payments ' || message || ' ' || reference FROM payments.instruction i
		WHERE state='sent' AND NOT (message='refund_disbursed' AND EXISTS (
		  SELECT 1 FROM payments.outbox o WHERE o.subject=i.reference
		    AND o.event_type=$1 AND o.event_id='refund_settled_notified:' || i.reference))`,
		paymentsmodule.RefundSettledNotifiedType)
	a.checkOperatorPayouts(ctx, t)
	a.checkTouristRoutes(ctx, t)
}

// A pending reimbursement whose payout the bank rejected or returned waits
// for an officer to close it. Closing releases its claims and leaves the
// bank outcome and any reversal as they were.
func (a *app) unreconciledOperatorRejections(ctx context.Context, t *testing.T) []string {
	t.Helper()
	rows, err := a.services.PaymentsStore.Query(ctx, `
		SELECT r.reference FROM payments.operator_reimbursement r
		WHERE r.state='pending' AND EXISTS (SELECT FROM payments.payout_instruction i
		    WHERE i.operator_reimbursement_reference=r.reference AND i.state IN ('failed','recalled','unclaimed'))
		ORDER BY r.reference`)
	if err != nil {
		t.Errorf("check rejected operator reimbursements: %v", err)
		return nil
	}
	references, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Errorf("read rejected operator reimbursements: %v", err)
	}
	return references
}

// A rejected file also confirms receipt. Distinguish failed instructions
// awaiting reconciliation from accepted instructions missing their postings.
func (a *app) checkOperatorPayouts(ctx context.Context, t *testing.T) {
	t.Helper()
	for _, reference := range a.unreconciledOperatorRejections(ctx, t) {
		t.Logf("rejected operator reimbursement %s requires closing by a treasury officer", reference)
	}
	rows, err := a.services.PaymentsStore.Query(ctx, `
		SELECT r.reference, c.claim, i.state IN ('failed','recalled','unclaimed'), r.state='confirmed', t.state='paid',
            (SELECT count(*) FROM payments.tourist_payout p
                 WHERE p.claim=c.claim AND p.returned_at IS NOT NULL AND p.confirmed_at IS NOT NULL),
            r.revision - (r.state='cancelled')::int,
            (SELECT count(*) FROM payments.instruction
             WHERE message='tourist_refund_reversed' AND state='answered' AND split_part(reference,':',1)=c.claim),
		    (SELECT count(*) FROM payments.instruction
		         WHERE message='tourist_refund_paid' AND split_part(reference,':',1)=c.claim),
		    (SELECT count(*) FROM payments.outbox
		         WHERE event_type=$1 AND subject=c.claim)
		FROM payments.operator_reimbursement r
		JOIN payments.payout_instruction i ON i.operator_reimbursement_reference=r.reference
		JOIN payments.payout_handoff h ON h.batch_reference=i.batch_reference
		JOIN payments.payout_batch b ON b.reference=h.batch_reference
		JOIN payments.operator_reimbursement_claim c ON c.reimbursement=r.reference
		JOIN payments.tourist_claim t ON t.reference=c.claim
		WHERE h.state='confirmed' AND (r.state='confirmed' OR i.state IN ('settled','failed','recalled','unclaimed')
		    OR (i.state='sent' AND (b.state='accepted' OR (h.attempts>0 AND h.last_error=''))))`, paymentsmodule.TouristClaimPaidType)
	if err != nil {
		t.Errorf("check operator payouts: %v", err)
		return
	}
	defer rows.Close()
	var claims []string
	var entries, reversals []int64
	for rows.Next() {
		var reimbursement, claim string
		var rejected, confirmed, paid bool
		var instructions, events, reversed, prior, revision int64
		if err := rows.Scan(&reimbursement, &claim, &rejected, &confirmed, &paid, &prior, &revision, &reversed, &instructions, &events); err != nil {
			t.Errorf("read operator payout: %v", err)
			return
		}
		want, wantReversed := expectedOperatorPostings(prior, revision, rejected)
		if confirmed != paid || confirmed == rejected || instructions != want || events != want || reversed != wantReversed {
			t.Errorf("incomplete operator reimbursement %s for claim %s", reimbursement, claim)
		}
		reversals = append(reversals, wantReversed)
		claims = append(claims, claim)
		entries = append(entries, want)
	}
	if err := rows.Err(); err != nil {
		t.Errorf("read operator payouts: %v", err)
	}
	if len(claims) > 0 {
		checkInstructions(ctx, t, a.accountingStore, `
			SELECT 'operator claim ' || claim || ' has ' || count(e.business_reference) || ' ledger entries'
			FROM unnest($1::text[], $2::bigint[], $4::bigint[]) AS expected(claim, entries, reversals)
			LEFT JOIN ledger_entry e ON e.source=$3 AND e.kind='tourist_refund' AND split_part(e.business_reference,':',1)=claim
            LEFT JOIN ledger_entry r ON r.reverses_entry_id=e.id AND r.kind='tourist_refund_reversal'
			GROUP BY claim, entries, reversals HAVING count(e.id)<>entries OR count(r.id)<>reversals`, claims, entries, paymentcontract.Source, reversals)
	}
}

// Each earlier direct settlement has a matching reversal. A rejection
// at the initial revision predates the operator credit.
func expectedOperatorPostings(prior, revision int64, rejected bool) (credits, reversals int64) {
	if !rejected {
		return prior + 1, prior
	}
	if revision > 1 {
		return prior + 1, prior + 1
	}
	return prior, prior
}

// Count each operator share separately. A direct reservation is live even
// before preparation, and a settled instruction still owns its claim.
func (a *app) checkTouristRoutes(ctx context.Context, t *testing.T) {
	t.Helper()
	rows, err := a.services.PaymentsStore.Query(ctx, `
		WITH routes AS (
			SELECT c.claim, i.batch_reference AS route, i.state, c.amount_minor,
			       false AS queued, sum(c.amount_minor) OVER (PARTITION BY i.batch_reference) <> i.amount_minor AS wrong_total
			FROM payments.operator_reimbursement_claim c
			JOIN payments.payout_instruction i ON i.operator_reimbursement_reference=c.reimbursement
			WHERE i.state IN ('queued','sent','settled')
			UNION ALL
			SELECT coalesce(i.tourist_claim_reference,p.claim), coalesce(i.batch_reference,'direct'),
			       i.state, i.amount_minor, p.state IS DISTINCT FROM 'paid', false
			FROM (SELECT * FROM payments.tourist_payout WHERE returned_at IS NULL) p FULL JOIN payments.payout_instruction i
			     ON i.tourist_claim_reference=p.claim AND i.state IN ('queued','sent','settled')
			WHERE (i.tourist_claim_reference IS NOT NULL AND i.state IN ('queued','sent','settled'))
			   OR (i.batch_reference IS NULL AND p.state='queued')
		)
		SELECT claim, count(DISTINCT route), coalesce(sum(amount_minor) FILTER (WHERE state='settled'),0)::bigint,
		       bool_or(queued AND state IS NOT DISTINCT FROM 'settled'), bool_or(wrong_total)
		FROM routes GROUP BY claim`)
	if err != nil {
		t.Errorf("check tourist payout routes: %v", err)
		return
	}
	defer rows.Close()
	var claims []string
	var amounts []int64
	for rows.Next() {
		var claim string
		var routes, settled int64
		var queued, wrongTotal bool
		if err := rows.Scan(&claim, &routes, &settled, &queued, &wrongTotal); err != nil {
			t.Errorf("read tourist payout routes: %v", err)
			return
		}
		if routes > 1 {
			t.Errorf("claim %s has %d live payout routes", claim, routes)
		}
		if queued {
			t.Errorf("claim %s has a queued direct payout under a settled instruction", claim)
		}
		if wrongTotal {
			t.Errorf("operator instruction total differs from its lines for claim %s", claim)
		}
		if settled > 0 {
			claims = append(claims, claim)
			amounts = append(amounts, settled)
		}
	}
	if err := rows.Err(); err != nil {
		t.Errorf("read tourist payout routes: %v", err)
	}
	if len(claims) > 0 {
		checkInstructions(ctx, t, a.accountingStore, `
			SELECT claim || ' settled ' || amount || ', ledger credits ' || coalesce(sum(CASE WHEN l.side='credit' THEN l.amount_minor ELSE -l.amount_minor END),0)
			FROM unnest($1::text[], $2::bigint[]) AS expected(claim,amount)
			LEFT JOIN ledger_entry e ON e.source=$3 AND e.kind IN ('tourist_refund','tourist_refund_reversal') AND split_part(e.business_reference,':',1)=claim
			LEFT JOIN ledger_line l ON l.entry_id=e.id AND l.bank_account<>''
			GROUP BY claim, amount HAVING coalesce(sum(CASE WHEN l.side='credit' THEN l.amount_minor ELSE -l.amount_minor END),0)<>amount`, claims, amounts, paymentcontract.Source)
	}
}

func checkInstructions(ctx context.Context, t *testing.T, st *store.Store, query string, args ...any) {
	t.Helper()
	rows, err := st.Query(ctx, query, args...)
	if err != nil {
		t.Errorf("check instructions: %v", err)
		return
	}
	items, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Errorf("read instructions: %v", err)
	}
	for _, item := range items {
		t.Errorf("pending instruction: %s", item)
	}
}

// Finish in-flight work before cancelling the poll loop. testing cancels
// t.Context before cleanup, which could otherwise strand an active lease.
func (a *app) startBackground(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	finish, done := make(chan struct{}), make(chan struct{})
	a.stopRuntime = func(shutdown context.Context) {
		close(finish)
		select {
		case <-done:
		case <-shutdown.Done():
			t.Errorf("background delivery shutdown: %v", shutdown.Err())
			cancel()
			<-done
		}
	}
	go func() {
		defer close(done)
		defer cancel()
		finishing := false
		observe := func(result delivery.Result, err error) {
			if err != nil || result.Failed != 0 || result.DeadLettered != 0 {
				t.Errorf("background delivery: %+v, error: %v", result, err)
			}
			// Require a complete idle poll that started after the server stopped.
			if finishing && result.Acknowledged == 0 && len(result.InFlightSources) == 0 {
				cancel()
			}
			select {
			case <-finish:
				finishing = true
			default:
			}
		}
		a.services.Dispatcher.RunObserved(ctx, observe, a.services.AfterPollHooks()...)
	}()
}

// finishDelivery runs the remaining work published by a final action and its
// receivers. Never move the clock here. Shutdown independently checks storage.
func (a *app) finishDelivery(t *testing.T) {
	t.Helper()
	a.drainDelivery(t, 20)
}

func (a *app) dispatchPass(t *testing.T) delivery.Result {
	t.Helper()
	result := a.runDispatchPass(t)
	if result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("delivery result = %+v", result)
	}
	return result
}

func (a *app) dispatchWhileAccountingUnavailable(t *testing.T) time.Time {
	t.Helper()
	result := a.runDispatchPass(t)
	_, deadline := a.expectAccountingFailure(t, result, simaccounting.ErrUnavailable)
	return deadline
}

func (a *app) expectAccountingFailure(t *testing.T, result delivery.Result, reason error) (delivery.Outcome, time.Time) {
	t.Helper()
	if result.Failed == 1 && result.DeadLettered == 0 {
		for _, d := range result.Deliveries {
			if d.Outcome == delivery.OutcomeFailed && d.Destination == "accounting" && d.Error == reason.Error() {
				return d, a.retryDeadline(t, d)
			}
		}
	}
	t.Fatalf("expected only Accounting to fail with %v, got %+v", reason, result)
	return delivery.Outcome{}, time.Time{}
}

func (a *app) retryDeadline(t *testing.T, out delivery.Outcome) time.Time {
	t.Helper()
	row, ok, err := a.services.Dispatcher.Delivery(t.Context(), out.Destination, out.EventID)
	if err != nil || !ok || row.State != delivery.StatePending || row.Attempts != out.Attempt ||
		row.NextAttemptAt == nil || out.NextAttemptAt == nil || !row.NextAttemptAt.Equal(*out.NextAttemptAt) ||
		!row.NextAttemptAt.After(a.clock.Now()) || row.LastError != out.Error {
		t.Fatalf("retry for %+v = %+v, %v", out, row, err)
	}
	return *row.NextAttemptAt
}

// runDispatchPass runs exactly one production delivery pass, including the
// after-poll hooks. Each caller must check the expected delivery outcomes.
func (a *app) runDispatchPass(t *testing.T) delivery.Result {
	t.Helper()
	if a.delivery != deliveryStepped {
		t.Fatal("dispatchPass requires stepped delivery mode")
	}
	result, err := a.services.DispatchPass(t.Context())
	if err != nil {
		t.Fatalf("delivery pass: %v, result = %+v", err, result)
	}
	return result
}
