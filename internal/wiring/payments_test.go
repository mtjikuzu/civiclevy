package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const paymentBody = `{"message":"payment_cleared","payment_reference":"PAY-12","amount":"125.25","currency":"example","value_date":"2026-12-12","channel":"bank_transfer","bank_account":"collections","payer_text":"Example remittance","target":{"registration_reference":"CLREG-0000000000000099","tax_type":"vat"}}`

func TestPaymentsIntakeAndAccountingDelivery(t *testing.T) {
	t.Parallel()
	base, registry, filing, accounting := openAccountingModuleStores(t)
	st, err := OpenPaymentsStore(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	stores := &Stores{Registry: registry, Filing: filing, Accounting: accounting, Payments: st}
	t.Cleanup(st.Close)
	if err := stores.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	c, pack := wiringPack(t)
	seedAccountingOwner(t, registry, c.Now())
	start := func(mode string) (*Services, http.Handler) {
		t.Helper()
		env := map[string]string{"CIVICLEVY_PAYMENTS_MODE": mode}
		svc, err := Build(registry, pack, c, func(key string) string { return env[key] }, slog.New(slog.DiscardHandler),
			WithFilingStore(filing), WithAccountingStore(accounting), WithPaymentsStore(st))
		if err != nil {
			t.Fatal(err)
		}
		return svc, server.New(c, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, svc)...)
	}
	_, disabled := start("real")
	rec := postPayment(t, disabled)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "simulated_sender_disabled") {
		t.Fatalf("disabled intake = %d %s", rec.Code, rec.Body)
	}
	svc, enabled := start("simulated")
	assertTouristRefund(t, enabled, svc.Dispatcher, accounting)
	assertInstructionDelivery(t, enabled, svc.Dispatcher)
	// The termination of a plan that was never booked is refused to Payments.
	if countRows(t, accounting, `SELECT count(*) FROM outbox WHERE subject='PLAN-1'
		AND data->>'message'='plan_terminated' AND data->>'reason'='plan_unknown'`) != 1 {
		t.Fatal("plan_terminated for an unknown plan was not refused")
	}
	assertReceiptIntake(t, enabled, svc.Dispatcher, accounting)
	assertRefundReservation(t, enabled, svc.Dispatcher, accounting)
	drainPaymentAnswers(t, svc.Dispatcher)
	first := postPayment(t, enabled)
	if first.Code != http.StatusCreated {
		t.Fatalf("intake = %d %s", first.Code, first.Body)
	}
	replay := postPayment(t, enabled)
	if replay.Code != first.Code || replay.Body.String() != first.Body.String() {
		t.Fatalf("replay = %d %s", replay.Code, replay.Body)
	}
	var id, source, subject string
	if err := st.QueryRow(t.Context(), `SELECT event_id,envelope->>'source',subject FROM payments.outbox WHERE subject='CLREG-0000000000000099'`).Scan(&id, &source, &subject); err != nil {
		t.Fatal(err)
	}
	if source != "urn:civiclevy:payments" || subject != "CLREG-0000000000000099" || !strings.Contains(first.Body.String(), id) {
		t.Fatalf("event %q from %q for %q", id, source, subject)
	}
	assertAccountingDispatch(t, svc.Dispatcher, 1, 0)
	assertAccountingDispatch(t, svc.Dispatcher, 1, 0)
	assertAccountingDispatch(t, svc.Dispatcher, 0, 0)
	assertAccountingDelivery(t, svc.Dispatcher, id, delivery.StateAcknowledged, 1, "")
	// Replay the unknown registration with a distinct delivery ID.
	deliverInstruction(t, enabled, svc.Dispatcher, paymentBody)
	assertSuspenseIntake(t, enabled, accounting)
	t.Run("JL40 problem payments", func(t *testing.T) { assertProblemPayments(t, enabled, svc.Dispatcher, accounting) })
	assertFXReceipts(t, enabled, svc.Dispatcher, accounting)
	assertRefundReady(t, enabled, svc.Dispatcher, accounting)
	assertRefundInterest(t, enabled, svc.Dispatcher, accounting)
	seedWiringQueuedClaimForSettlement(t, st, pack)
	assertRefundSettled(t, enabled, svc.Dispatcher, accounting)
	drainPaymentAnswers(t, svc.Dispatcher)
	assertWiringStatusSettlementPaid(t, st, accounting)
	assertRefundRecalled(t, enabled, svc.Dispatcher, accounting)
	drainPaymentAnswers(t, svc.Dispatcher)
	assertWiringReturnSettled(t, st)
	assertPayoutReversals(t, enabled, svc.Dispatcher, accounting)
	assertAccountingJournalRows(t, accounting, 0)
	if rec := postPayment(t, disabled); rec.Code != http.StatusForbidden {
		t.Fatalf("replay after disabling sender = %d", rec.Code)
	}
}

func TestTouristPayoutRecordsOneLedgerJournal(t *testing.T) {
	t.Parallel()
	base, registry, filing, accounting := openAccountingModuleStores(t)
	st, err := OpenPaymentsStore(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	stores := &Stores{Registry: registry, Filing: filing, Accounting: accounting, Payments: st}
	t.Cleanup(st.Close)
	if err := stores.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	c, pack := wiringPack(t)
	env := map[string]string{"CIVICLEVY_PAYMENTS_MODE": "simulated"}
	svc, err := Build(registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filing), WithAccountingStore(accounting),
		WithPaymentsStore(st))
	if err != nil {
		t.Fatal(err)
	}
	h := server.New(c, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, svc)...)
	issuedAt := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if _, err := st.Exec(t.Context(), `INSERT INTO payments.tourist_claim
		(reference,state,traveller_document_cipher,traveller_document_index,planned_departure,
		 payout_mode,verification_code_hash,invoice_count,currency,fractional_digits,pack_version,issued_at,revision)
		VALUES ('CLM-1','exit_validated','\\x01','index','2026-12-20','card','hash',1,$1,$2,$3,$4,3)`,
		pack.Currency, pack.FractionalDigits, pack.Edition, issuedAt); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(t.Context(), `INSERT INTO payments.tourist_invoice
		(claim,line_number,seller_registration,invoice_number,invoice_day,spend_minor,vat_minor)
		VALUES ('CLM-1',1,'VAT-SHOP','INV-1','2026-12-10',24000,24000)`); err != nil {
		t.Fatal(err)
	}
	body := `{"evidence_sha256":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/tourist-claims/CLM-1/payout", strings.NewReader(body))
	req.Header.Set(auth.SyntheticPrincipalHeader, "payments-maker")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"paid"`) {
		t.Fatalf("payout = %d %s", rec.Code, rec.Body)
	}
	drainPaymentAnswers(t, svc.Dispatcher)
	assertTouristJournal(t, accounting)
}

func TestOperatorReimbursementPostsThreeTouristRefundJournals(t *testing.T) {
	t.Parallel()
	base, registry, filing, accounting := openAccountingModuleStores(t)
	st, err := OpenPaymentsStore(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	stores := &Stores{Registry: registry, Filing: filing, Accounting: accounting, Payments: st}
	if err := stores.Ready(t.Context()); err != nil {
		t.Fatal(err)
	}
	c, pack := wiringPack(t)
	env := map[string]string{
		"CIVICLEVY_PAYMENTS_MODE": "simulated",
		PayoutChannelDirEnv:       t.TempDir(),
	}
	svc, err := Build(registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filing), WithAccountingStore(accounting),
		WithPaymentsStore(st))
	if err != nil {
		t.Fatal(err)
	}
	const (
		operatorToken = "operator-reimb-token"
		treasuryToken = "treasury-reimb-token"
		principal     = "principal-operator-reimb"
	)
	tokens := map[string]auth.Principal{
		operatorToken: {
			ID: domain.PrincipalID(principal), Roles: []auth.Role{"refund_operator"},
			Office: "A", Offices: []auth.Office{"A"},
		},
		treasuryToken: {
			ID: "principal-treasury-reimb", Roles: []auth.Role{"treasury_officer"},
			Office: "A", Offices: []auth.Office{"A"},
		},
	}
	h := server.New(c, registry, nil, auth.NewSyntheticResolver(tokens), Routes(pack, svc)...)
	at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	seedOperatorReimbursement(t, st, pack, at, principal)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/operator-reimbursements",
		strings.NewReader(`{"payout_account_reference":"payout-history","claims":["CLM-R1","CLM-R2","CLM-R3"]}`))
	req.Header.Set(auth.SyntheticPrincipalHeader, operatorToken)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create reimbursement = %d %s", rec.Code, rec.Body)
	}
	var view paymentsmodule.OperatorReimbursement
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || view.Total != "600.00" {
		t.Fatalf("reimbursement = %+v, %v", view, err)
	}
	release := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/payout-batches/"+view.PayoutBatchReference+"/signature", nil)
	release.Header.Set(auth.SyntheticPrincipalHeader, treasuryToken)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, release)
	if rec.Code != http.StatusOK {
		t.Fatalf("release reimbursement batch = %d %s", rec.Code, rec.Body)
	}
	drainPaymentAnswers(t, svc.Dispatcher)
	var instructions int
	var amount int64
	var state string
	if err := st.QueryRow(t.Context(), `SELECT count(*), min(amount_minor), min(state)
		FROM payments.payout_instruction WHERE operator_reimbursement_reference = $1`,
		view.Reference).Scan(&instructions, &amount, &state); err != nil ||
		instructions != 1 || amount != 60000 || state != paymentsmodule.PayoutInstructionStateSent {
		t.Fatalf("payout instruction count=%d amount=%d state=%s err=%v",
			instructions, amount, state, err)
	}
	assertThreeTouristJournals(t, accounting)
}

func seedOperatorReimbursement(t *testing.T, st *store.Store, pack *countrypack.Pack,
	at time.Time, principal string,
) {
	t.Helper()
	if _, err := st.Exec(t.Context(), `INSERT INTO payments.refund_operator
		(reference,principal,licence_number,licence_valid_until,bond_amount_minor,
		 bond_expires_on,commission,pack_version,revision,created_at,updated_at)
		VALUES ('operator-history',$1,'OP-HISTORY','2027-01-01',100000,'2027-01-01',
		 '0.10',$2,1,$3,$3)`, principal, pack.Edition, at); err != nil {
		t.Fatal(err)
	}
	cipher, err := store.ProfileKey(st).Seal([]byte("PAYOUTHISTORY0001"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(t.Context(), `INSERT INTO payments.payout_account
		(reference,taxpayer,holder_name,account_identifier_cipher,account_identifier_index,
		 account_identifier_last_four,account_identifier_length,state,step_up_reference,
		 pack_version,revision,created_at,updated_at)
		VALUES ('payout-history','taxpayer-history','Operator Example',$1,
		 'index-history','0001',4,'verified','stepup-history',$2,1,$3,$3)`,
		cipher, pack.Edition, at); err != nil {
		t.Fatal(err)
	}
	for i, amount := range []int64{10000, 20000, 30000} {
		claim := "CLM-R" + string(rune('1'+i))
		if _, err := st.Exec(t.Context(), `INSERT INTO payments.tourist_claim
			(reference,state,traveller_document_cipher,traveller_document_index,planned_departure,
			 payout_mode,verification_code_hash,invoice_count,currency,fractional_digits,
			 pack_version,issued_at,revision,reason,operator_principal)
			VALUES ($1,'exit_validated','\x01'::bytea,'doc-'||$1,'2026-12-20',
			 'operator','code-'||$1,1,$2,$3,$4,$5,3,'',$6)`,
			claim, pack.Currency, pack.FractionalDigits, pack.Edition, at, principal); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Exec(t.Context(), `INSERT INTO payments.tourist_invoice
			(claim,line_number,seller_registration,invoice_number,invoice_day,spend_minor,vat_minor)
			VALUES ($1,1,'VAT-HISTORY','INV-'||$1,'2026-12-10',$2,$2)`, claim, amount); err != nil {
			t.Fatal(err)
		}
	}
}

func assertThreeTouristJournals(t *testing.T, st *store.Store) {
	t.Helper()
	var entries int
	var debit int64
	err := st.QueryRow(t.Context(), `SELECT count(DISTINCT e.id),
		COALESCE(sum(CASE WHEN l.side='debit' THEN l.amount_minor ELSE 0 END),0)
		FROM ledger_entry e JOIN ledger_line l ON l.entry_id=e.id
		WHERE e.source=$1 AND e.kind='tourist_refund'
		  AND e.business_reference = ANY($2::text[])`,
		payments.Source, []string{"CLM-R1", "CLM-R2", "CLM-R3"}).Scan(&entries, &debit)
	if err != nil || entries != 3 || debit != 60000 {
		t.Fatalf("tourist refund journals entries=%d debit=%d, err %v", entries, debit, err)
	}
}

func TestPaymentsDeliveryRejectsMalformedEvidence(t *testing.T) {
	t.Parallel()
	if _, err := decodePaymentEnvelope([]byte("{")); err == nil {
		t.Error("invalid envelope decoded")
	}
	event, err := decodePaymentEnvelope([]byte("{}"))
	if err != nil || !errors.Is(event.PayloadError, domain.ErrMalformedPayload) {
		t.Fatalf("invalid envelope: %v, %v", event.PayloadError, err)
	}
	future := delivery.Event{Source: payments.Source, Type: payments.PaymentClearedType, Data: []byte(`{"schema_id":"PaymentCleared","schema_version":3}`)}
	if err := accountingMessages(nil, nil, accounting.ProblemReceiver{}, accounting.Holds{}, accounting.RefundReservations{}, accounting.PlanActivations{}).SendEvent(t.Context(), "accounting", future); !errors.Is(err, domain.ErrUnknownVersion) {
		t.Fatalf("unsupported evidence version = %v", err)
	}
	incomplete := delivery.Event{Source: payments.Source, Type: "io.civiclevy.payments.tourist_refund_paid",
		Data: []byte(`{"schema_id":"TouristRefundPaid","schema_version":1,"claim_reference":"CLM-1"}`)}
	if err := accountingMessages(nil, nil, accounting.ProblemReceiver{}, accounting.Holds{}, accounting.RefundReservations{}, accounting.PlanActivations{}).SendEvent(t.Context(), "accounting", incomplete); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("incomplete paid claim = %v", err)
	}
}

func TestAccountingReceiverRequiresTouristRefundRule(t *testing.T) {
	t.Parallel()
	c, pack := wiringPack(t)
	pack.Accounting.PostingRules = nil
	_, err := newAccountingReceiver(deliveryModuleStores{accounting: &store.Store{}}, c, pack)
	if err == nil || !strings.Contains(err.Error(), accounting.TouristRefundKind) {
		t.Fatalf("missing tourist refund rule = %v", err)
	}
}

func postPayment(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	return postPaymentsMessage(t, h, paymentBody, "test-cleared")
}

func postPaymentsMessage(t *testing.T, h http.Handler, body, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, payments.Path, strings.NewReader(body))
	req.Header.Set("X-Synthetic-Principal", "service")
	req.Header.Set("Idempotency-Key", key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

const (
	reserveRefund = `{"message":"refund_reservation_requested","refund_reference":"REF-1","account_reference":"ACC-1","amount":"3000"}`
	reduceRefund  = `{"message":"refund_reservation_reduced","refund_reference":"REF-1","amount":"2000"}`
	cancelRefund  = `{"message":"refund_cancelled","refund_reference":"REF-1"}`
)

func assertInstructionDelivery(t *testing.T, h http.Handler, dispatcher *delivery.Dispatcher) {
	t.Helper()
	for _, body := range []string{
		reserveRefund, cancelRefund,
		`{"message":"refund_approved","refund_reference":"REF-2","amount":"25.5"}`,
		`{"message":"refund_disbursed","refund_reference":"REF-2","amount":"25.50","bank_account":"BANK-2"}`,
		`{"message":"refund_agency_offset","refund_reference":"REF-5","agency_code":"example_agency","agency_claim_reference":"CLAIM-5","amount":"1.00"}`,
		`{"message":"refund_failed","refund_reference":"REF-3"}`,
		`{"message":"refund_recalled","refund_reference":"REF-2"}`,
		`{"message":"refund_interest_due","refund_reference":"REF-4","days_of_delay":30}`,
		`{"message":"plan_activated","plan_reference":"PLAN-1","account_reference":"ACC-1","covered_liabilities":[{"liability_reference":"LIA-1","amount":"10"}],"instalments":[{"number":1,"due_date":"2027-01-01","capital":"10","interest":"0"}]}`,
		`{"message":"plan_terminated","plan_reference":"PLAN-1"}`,
	} {
		deliverInstruction(t, h, dispatcher, body)
	}
}

// JL41 uses the simulated sender to reserve and release two credits.
func assertRefundReservation(t *testing.T, h http.Handler, dispatcher *delivery.Dispatcher, st *store.Store) {
	t.Helper()
	// Both instructions arrived before the account existed. Retry after two receipts.
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='REF-1' AND
		((data->>'message'='refund_reservation_requested' AND data->>'reason'='account_unknown')
		OR (data->>'message'='refund_cancelled' AND data->>'reason'='reservation_unknown'))`) != 2 {
		t.Fatal("missing refund refusals")
	}
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='REF-2'
		AND data->>'message'='refund_approved' AND data->>'reason'='reservation_unknown'`) != 1 {
		t.Fatal("approval without a reservation was not refused")
	}
	deliverInstruction(t, h, dispatcher, reserveRefund)
	deliverInstruction(t, h, dispatcher, reserveRefund)
	assertAccountingOutboxRows(t, st, "refund_reserved", 1)
	var reply accounting.RefundReserved
	err := st.QueryRow(t.Context(), `SELECT data FROM outbox WHERE subject='REF-1'
		AND event_type='io.civiclevy.accounting.refund_reserved'`).Scan(&reply)
	if err != nil || reply.Schema() != domain.VersionOne("RefundReserved") || reply.RefundReference != "REF-1" ||
		reply.AccountReference != "ACC-1" || reply.Amount != "3000.00" {
		t.Fatalf("refund reply = %+v, %v", reply, err)
	}
	if countRows(t, st, `SELECT count(*) FROM credit_balance WHERE available_minor=0 AND reserved_minor=150000`) != 2 {
		t.Fatal("both credits must be reserved")
	}
	deliverInstruction(t, h, dispatcher, reduceRefund)
	deliverInstruction(t, h, dispatcher, reduceRefund)
	assertAccountingOutboxRows(t, st, "refund_reserved", 2)
	err = st.QueryRow(t.Context(), `SELECT data FROM outbox WHERE subject='REF-1'
		AND event_type='io.civiclevy.accounting.refund_reserved'
		ORDER BY sequence DESC LIMIT 1`).Scan(&reply)
	if err != nil || reply.RefundReference != "REF-1" || reply.AccountReference != "ACC-1" || reply.Amount != "2000.00" {
		t.Fatalf("reduced refund reply = %+v, %v", reply, err)
	}
	var reserved, available int64
	if err := st.QueryRow(t.Context(), `SELECT sum(reserved_minor),sum(available_minor) FROM credit_balance`).
		Scan(&reserved, &available); err != nil || reserved != 200000 || available != 100000 {
		t.Fatalf("credit totals after reduction = %d/%d, %v, want 200000/100000", reserved, available, err)
	}
	deliverInstruction(t, h, dispatcher, cancelRefund)
	deliverInstruction(t, h, dispatcher, cancelRefund)
	if countRows(t, st, `SELECT count(*) FROM credit_reservation WHERE reference='REF-1' AND state='released'`) != 2 {
		t.Fatal("cancellation did not release both credits")
	}
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='REF-1'
		AND event_type='io.civiclevy.accounting.instruction_applied'
		AND data->>'message'='refund_cancelled' AND data->>'reference'='REF-1'
		AND data->>'subject'='REF-1'`) != 1 {
		t.Fatal("refund cancellation must publish one instruction_applied")
	}
}

func assertRefundReady(t *testing.T, h http.Handler, dispatcher *delivery.Dispatcher, st *store.Store) {
	t.Helper()
	deliverInstruction(t, h, dispatcher, strings.Replace(reserveRefund, "REF-1", "REF-41", 1))
	const approval = `{"message":"refund_approved","refund_reference":"REF-41","amount":"3000"}`
	deliverInstruction(t, h, dispatcher, approval)
	deliverInstruction(t, h, dispatcher, approval)
	assertAccountingOutboxRows(t, st, "refund_ready", 1)
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='REF-41'
		AND event_type='io.civiclevy.accounting.instruction_applied'`) != 0 {
		t.Fatal("refund approval must not publish instruction_applied")
	}
	var reply accounting.RefundReady
	err := st.QueryRow(t.Context(), `SELECT data FROM outbox WHERE subject='REF-41'
		AND event_type='io.civiclevy.accounting.refund_ready'`).Scan(&reply)
	if err != nil || reply.Schema() != domain.VersionOne("RefundReady") || reply.RefundReference != "REF-41" ||
		reply.NetResidual != "3000.00" || reply.SetOffs == nil || len(reply.SetOffs) != 0 || reply.VoucherNumber == "" {
		t.Fatalf("refund ready = %+v, %v", reply, err)
	}
}

func seedWiringQueuedClaimForSettlement(t *testing.T, st *store.Store, pack *countrypack.Pack) {
	t.Helper()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	if _, err := st.Exec(t.Context(), `INSERT INTO payments.payout_account
		(reference,taxpayer,holder_name,account_identifier_cipher,account_identifier_index,
		 account_identifier_last_four,account_identifier_length,state,step_up_reference,
		 pack_version,revision,created_at,updated_at)
		VALUES ('PAYOUT-WIRING-STATUS',$1,'Wiring Taxpayer',$2,
		 'wiring-status-index','0001',4,'verified','step-up-wiring',$3,1,$4,$4)`,
		wiringTaxpayer, []byte{1}, pack.Edition, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference,taxpayer,account_reference,tax_type,payout_account_reference,amount_minor,currency,
		 fractional_digits,intake,state,refund_reference,requested_by,created_at,pack_version,
		 net_residual_minor,voucher_number)
		VALUES ('REF-41',$1,'ACC-WIRING-STATUS','vat','PAYOUT-WIRING-STATUS',
		 300000,$2,$3,'claim','queued','REF-41','principal-owner',$4,$5,300000,'VOUCHER-REF-41')`,
		wiringTaxpayer, pack.Currency, pack.FractionalDigits, now, pack.Edition); err != nil {
		t.Fatal(err)
	}
}

func assertWiringStatusSettlementPaid(t *testing.T, st, accounting *store.Store) {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(), `SELECT state FROM payments.refund_claim
		WHERE reference='REF-41'`).Scan(&state); err != nil || state != "paid" {
		t.Fatalf("claim state after refund_settled = %q, err %v", state, err)
	}
	var payableState string
	var amount, cleared int64
	err := accounting.QueryRow(t.Context(), `SELECT f.state,f.amount_minor,
		COALESCE((SELECT sum(l.amount_minor) FROM ledger_line l
			JOIN ledger_entry e ON e.id=l.entry_id
			WHERE e.kind='refund' AND e.source=$1
			  AND e.business_reference='refund_disbursed:REF-41'
			  AND l.ledger_account='2300' AND l.side='debit'),0)
		FROM refund_payable f WHERE f.refund_reference='REF-41'`, payments.Source).
		Scan(&payableState, &amount, &cleared)
	if err != nil || payableState != "settled" || amount != 302466 || cleared != amount {
		t.Fatalf("settled payable = %s %d cleared %d, err %v", payableState, amount, cleared, err)
	}
}

// JL18 and JL43 use the eligible days sent by Payments, including redelivery.
func assertRefundInterest(t *testing.T, h http.Handler, dispatcher *delivery.Dispatcher, st *store.Store) {
	t.Helper()
	const body = `{"message":"refund_interest_due","refund_reference":"REF-41","days_of_delay":30}`
	deliverInstruction(t, h, dispatcher, body)
	deliverInstruction(t, h, dispatcher, body)
	if countRows(t, st, `SELECT count(*) FROM refund_payable WHERE refund_reference='REF-41'
		AND state='raised' AND amount_minor=302466 AND revision=2`) != 1 {
		t.Fatal("expected 24.66 interest on the raised refund exactly once")
	}
	assertAccountingOutboxRows(t, st, "refund_interest_credited", 1)
	var credit accounting.RefundInterestCredited
	err := st.QueryRow(t.Context(), `SELECT data FROM outbox WHERE subject='REF-41'
		AND event_type='io.civiclevy.accounting.refund_interest_credited'`).Scan(&credit)
	if err != nil || credit.Schema() != domain.VersionOne("RefundInterestCredited") ||
		credit.RefundReference != "REF-41" || credit.DaysOfDelay != 30 ||
		credit.InterestCredited != "24.66" || credit.Payable != "3024.66" {
		t.Fatalf("refund interest credited = %+v, %v", credit, err)
	}
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='REF-4'
		AND data->>'message'='refund_interest_due' AND data->>'reason'='reservation_unknown'`) != 1 {
		t.Fatal("interest without a payable was not refused")
	}
}

func assertRefundSettled(t *testing.T, h http.Handler, dispatcher *delivery.Dispatcher, st *store.Store) {
	t.Helper()
	const paid = `{"message":"refund_disbursed","refund_reference":"REF-41","amount":"3024.66","bank_account":"refunds"}`
	deliverInstruction(t, h, dispatcher, paid)
	deliverInstruction(t, h, dispatcher, paid)
	assertAccountingOutboxRows(t, st, "refund_settled", 1)
	var reply accounting.RefundJournal
	err := st.QueryRow(t.Context(), `SELECT o.data FROM outbox o
		JOIN ledger_journal j ON j.journal_reference=o.data->>'journal_reference'
		JOIN ledger_entry e ON e.journal_id=j.id JOIN ledger_line l ON l.entry_id=e.id
		WHERE o.subject='REF-41' AND o.event_type='io.civiclevy.accounting.refund_settled'
		AND e.kind='refund' AND e.source=$1 AND l.bank_account='refunds' AND l.side='credit'
		AND l.amount_minor=302466`, payments.Source).Scan(&reply)
	if err != nil || reply.Schema() != domain.VersionOne("RefundSettled") || reply.RefundReference != "REF-41" {
		t.Fatalf("refund settlement = %+v, %v", reply, err)
	}
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='REF-2'
		AND data->>'message'='refund_disbursed' AND data->>'reason'='reservation_unknown'`) != 1 {
		t.Fatal("missing refusal for disbursement without a payable")
	}
}

// JL40 and JL41 recall a paid cheque funded by two original credits.
func assertRefundRecalled(t *testing.T, h http.Handler, dispatcher *delivery.Dispatcher, st *store.Store) {
	t.Helper()
	const recall = `{"message":"refund_recalled","refund_reference":"REF-41"}`
	// A prior allocation has spent part of one receipt. Only the amount
	// consumed by this refund should become available again.
	var want []int64
	err := st.QueryRow(t.Context(), `SELECT array_agg(b.available_minor+r.amount_minor ORDER BY r.credit_id)
		FROM credit_reservation r JOIN credit_balance b USING (credit_id)
		WHERE r.reference='REF-41' AND r.state='consumed'`).Scan(&want)
	if err != nil {
		t.Fatal(err)
	}
	deliverInstruction(t, h, dispatcher, recall)
	deliverInstruction(t, h, dispatcher, recall)
	assertAccountingOutboxRows(t, st, "refund_returned", 1)
	var reply accounting.RefundJournal
	err = st.QueryRow(t.Context(), `SELECT o.data FROM outbox o
		JOIN ledger_journal j ON j.journal_reference=o.data->>'journal_reference'
		WHERE o.subject='REF-41' AND o.event_type='io.civiclevy.accounting.refund_returned'
		AND (SELECT count(DISTINCT e.journal_id) FROM ledger_entry e WHERE e.kind='refund_reversal')=1
		AND (SELECT count(*) FROM ledger_entry e JOIN ledger_entry original ON original.id=e.reverses_entry_id
			WHERE e.journal_id=j.id AND original.kind='refund' AND e.kind='refund_reversal'
			AND e.source=$1 AND e.reason='refund_recalled')=3
		AND (SELECT b.available_minor FROM credit c JOIN credit_balance b ON b.credit_id=c.id
			WHERE c.origin='refund_interest' AND c.origin_reference=o.subject)=2466`, payments.Source).Scan(&reply)
	if err != nil || reply.Schema() != domain.VersionOne("RefundReturned") || reply.RefundReference != "REF-41" {
		t.Fatalf("refund recall = %+v, %v", reply, err)
	}
	var cash, available []int64
	err = st.QueryRow(t.Context(), `SELECT array_agg(l.amount_minor),
		(SELECT array_agg(b.available_minor ORDER BY r.credit_id)
			FROM credit_reservation r JOIN credit_balance b USING (credit_id)
			WHERE r.reference='REF-41' AND r.state='consumed' AND b.reserved_minor=0)
		FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
		WHERE e.kind='refund_reversal' AND l.ledger_account='1020' AND l.side='debit'
		AND l.bank_account='refunds'`).Scan(&cash, &available)
	if err != nil || len(cash) != 1 || cash[0] != 302466 || len(available) != 2 || !slices.Equal(available, want) {
		t.Fatalf("cash=%v want [302466], available=%v want %v, %v", cash, available, want, err)
	}
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='REF-41'
		AND data->>'message'='refund_recalled' AND data->>'reason'='refund_already_returned'`) != 1 {
		t.Fatal("second recall was not refused")
	}
}

func assertWiringReturnSettled(t *testing.T, st *store.Store) {
	t.Helper()
	var claimState, accountState string
	err := st.QueryRow(t.Context(), `SELECT c.state,
		(SELECT a.state FROM payments.payout_account a WHERE a.reference=c.payout_account_reference)
		FROM payments.refund_claim c WHERE c.reference='REF-41'`).Scan(&claimState, &accountState)
	if err != nil || claimState != "returned" || accountState != "suspended" {
		t.Fatalf("returned claim = %s account %s, err %v", claimState, accountState, err)
	}
	var schemaID, reason string
	err = st.QueryRow(t.Context(), `SELECT data->>'schema_id',data->>'reason' FROM payments.outbox
		WHERE event_type=$1 AND subject='REF-41'`, paymentsmodule.RefundReturnedNotifiedType).
		Scan(&schemaID, &reason)
	if err != nil || schemaID != paymentsmodule.SchemaRefundReturnedNotified || reason == "" {
		t.Fatalf("return notice schema = %q reason = %q, err %v", schemaID, reason, err)
	}
}

func deliverInstruction(t *testing.T, h http.Handler, dispatcher *delivery.Dispatcher, body string) {
	t.Helper()
	drainPaymentAnswers(t, dispatcher)
	rec := postPaymentsMessage(t, h, body, "")
	var response struct {
		ID string `json:"event_id"`
	}
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &response) != nil {
		t.Fatalf("intake of %s = %d %s", body, rec.Code, rec.Body)
	}
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("DispatchDue = %+v, %v; want no failures", result, err)
	}
	assertAccountingDelivery(t, dispatcher, response.ID, delivery.StateAcknowledged, 1, "")
}

func drainPaymentAnswers(t *testing.T, dispatcher *delivery.Dispatcher) {
	t.Helper()
	result, err := dispatcher.DispatchDue(t.Context())
	if err != nil || result.Failed != 0 || result.DeadLettered != 0 {
		t.Fatalf("drain pending deliveries = %+v, %v", result, err)
	}
}

// JL43 exercises distinct Payments deliveries for one paid claim.
func assertTouristRefund(t *testing.T, h http.Handler, dispatcher *delivery.Dispatcher, st *store.Store) {
	t.Helper()
	const paid = `{"message":"tourist_refund_paid","claim_reference":"CLM-1","amount":"240.00","bank_account":"refunds"}`
	deliverInstruction(t, h, dispatcher, paid)
	assertTouristJournal(t, st)
	t.Run("paid tourist claim posts once on the general chain", func(t *testing.T) {
		deliverInstruction(t, h, dispatcher, paid)
		assertTouristJournal(t, st)
		assertAccountingOutboxRows(t, st, "instruction_refused", 0)
		if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='CLM-1'
			AND event_type='io.civiclevy.accounting.instruction_applied'
			AND data->>'message'='tourist_refund_paid' AND data->>'reference'='CLM-1'
			AND data->>'subject'='CLM-1'`) != 1 {
			t.Fatal("repeat tourist claim must publish one instruction_applied")
		}
	})
	t.Run("changed tourist claim amount is refused without posting", func(t *testing.T) {
		deliverInstruction(t, h, dispatcher, strings.Replace(paid, "240.00", "241.00", 1))
		assertTouristJournal(t, st)
		assertAccountingOutboxRows(t, st, "instruction_refused", 1)
		assertClaimRefusal(t, st)
	})
}

func assertClaimRefusal(t *testing.T, st *store.Store) {
	t.Helper()
	var envelope []byte
	if err := st.QueryRow(t.Context(), `SELECT envelope FROM accounting.outbox
		WHERE event_type='io.civiclevy.accounting.instruction_refused'`).Scan(&envelope); err != nil {
		t.Fatal(err)
	}
	event, err := accountingOutboxSource(st, nil).Decode(envelope)
	if err != nil || event.PayloadError != nil {
		t.Fatalf("refusal envelope = %v, %v", err, event.PayloadError)
	}
	var refusal accounting.InstructionRefused
	if err := json.Unmarshal(event.Data, &refusal); err != nil || refusal.Source != payments.Source ||
		refusal.Message != "tourist_refund_paid" || refusal.Reference != "CLM-1" || refusal.Reason != "instruction_reference_conflict" {
		t.Fatalf("refusal = %+v, %v", refusal, err)
	}
}

func assertTouristJournal(t *testing.T, st *store.Store) {
	t.Helper()
	var journals, entries, lines, accounts, matched int
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM ledger_journal), (SELECT count(*) FROM ledger_entry),
		(SELECT count(*) FROM ledger_line), (SELECT count(*) FROM taxpayer_account), count(*)
		FROM ledger_entry e JOIN ledger_line l ON l.entry_id=e.id
		JOIN account_chain c ON c.journal_id=e.journal_id AND c.account_id=0 AND c.revision=1
		WHERE e.source=$1 AND e.kind='tourist_refund' AND e.business_reference='CLM-1'
		  AND e.currency='example' AND l.amount_minor=24000 AND l.account_id IS NULL
		  AND ((l.line_no=1 AND l.side='debit' AND l.ledger_account='5130' AND l.bank_account='')
		    OR (l.line_no=2 AND l.side='credit' AND l.ledger_account='1020' AND l.bank_account='refunds'))`,
		payments.Source).Scan(&journals, &entries, &lines, &accounts, &matched)
	if err != nil || journals != 1 || entries != 1 || lines != 2 || accounts != 0 || matched != 2 {
		t.Fatalf("journals=%d entries=%d lines=%d accounts=%d matching lines=%d, %v", journals, entries, lines, accounts, matched, err)
	}
}

func TestAccountingRejectsRefundApprovedFromAnotherSource(t *testing.T) {
	t.Parallel()
	event := delivery.Event{
		Source: "urn:civiclevy:filing", Type: "io.civiclevy.payments.refund_approved", Action: "refund_approved",
		Data: []byte(`{"schema_id":"RefundApproved","schema_version":1,"refund_reference":"REF-2","amount":"25.50"}`),
	}
	handoffs := delivery.EventSenderFunc(func(context.Context, string, delivery.Event) error {
		t.Fatal("refund routed to Filing handoffs")
		return nil
	})
	if err := accountingMessages(handoffs, nil, accounting.ProblemReceiver{}, accounting.Holds{}, accounting.RefundReservations{}, accounting.PlanActivations{}).SendEvent(t.Context(), "accounting", event); !errors.Is(err, accounting.ErrSourceNotAuthorised) {
		t.Fatalf("wrong source = %v, want source_not_authorised", err)
	}
}

func TestPaymentsEnvelopeRejectsWrongSourceBeforeDelivery(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"specversion":"1.0","id":"evt-1","source":"urn:civiclevy:filing",
		"type":"io.civiclevy.payments.refund_approved","subject":"REF-2","sequence":1,"time":"2027-02-01T00:00:00Z"}`)
	got, err := decodePaymentEnvelope(raw)
	if err != nil || !errors.Is(got.PayloadError, accounting.ErrSourceNotAuthorised) {
		t.Fatalf("decode = %+v, err=%v", got, err)
	}
}

func TestPublishUnwoundRepliesToPayments(t *testing.T) {
	t.Parallel()
	_, _, _, st := openAccountingModuleStores(t)
	reply := accounting.PlanJournal{PaymentReply: accounting.PaymentReply{PayloadSchema: domain.VersionOne("PlanUnwound")},
		PlanReference: "PLAN-9", JournalReference: "JRN-5", AcceleratedAmount: "8000.00"}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return publishUnwound(ctx, tx, "evt-9", time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC), reply)
	})
	if err != nil {
		t.Fatal(err)
	}
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='PLAN-9' AND event_type='io.civiclevy.accounting.plan_unwound'
		AND data->>'journal_reference'='JRN-5' AND data->>'accelerated_amount'='8000.00'`) != 1 {
		t.Fatal("plan_unwound was not published for the plan")
	}
}

func TestPublishBookedRepliesToPayments(t *testing.T) {
	t.Parallel()
	_, _, _, st := openAccountingModuleStores(t)
	reply := accounting.PlanBooked{PaymentReply: accounting.PaymentReply{PayloadSchema: domain.VersionOne("PlanBooked")},
		PlanReference: "PLAN-9", InstalmentLiabilityReferences: []string{"LIAB-3", "LIAB-4"}}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return publishBooked(ctx, tx, "evt-9", time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC), reply)
	})
	if err != nil {
		t.Fatal(err)
	}
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='PLAN-9' AND event_type='io.civiclevy.accounting.plan_booked'
		AND data->'instalment_liability_references'=to_jsonb(ARRAY['LIAB-3','LIAB-4'])`) != 1 {
		t.Fatal("plan_booked was not published for the plan")
	}
}

func TestPublishOffsetAppliedRepliesToPayments(t *testing.T) {
	t.Parallel()
	_, _, _, st := openAccountingModuleStores(t)
	reply := accounting.RefundOffsetApplied{
		PaymentReply:    accounting.PaymentReply{PayloadSchema: domain.VersionOne("RefundOffsetApplied")},
		RefundReference: "REF-42",
		Offsets: []accounting.RefundOffset{{
			AgencyCode: "example_agency", AgencyClaimReference: "CLAIM-1", Amount: "2000.00",
		}},
		Payable: "10500.00",
	}
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return publishOffsetApplied(ctx, tx, "evt-offset", time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC), reply)
	})
	if err != nil {
		t.Fatal(err)
	}
	if countRows(t, st, `SELECT count(*) FROM outbox WHERE subject='REF-42'
		AND event_type='io.civiclevy.accounting.refund_offset_applied'
		AND data->>'payable'='10500.00' AND data->'offsets'->0->>'agency_code'='example_agency'
		AND data->'offsets'->0->>'agency_claim_reference'='CLAIM-1'
		AND data->'offsets'->0->>'amount'='2000.00'`) != 1 {
		t.Fatal("refund_offset_applied was not published for the refund")
	}
}

func assertPayoutReversals(t *testing.T, h http.Handler, dispatcher *delivery.Dispatcher, st *accounting.Store) {
	t.Helper()
	deliverInstruction(t, h, dispatcher, `{"message":"tourist_refund_reversed","payment_reference":"CLM-1","amount":"240.00"}`)
	deliverInstruction(t, h, dispatcher, `{"message":"verification_deposit_paid","deposit_reference":"VD-3","amount":"0.37","bank_account":"refunds"}`)
	deliverInstruction(t, h, dispatcher, `{"message":"verification_deposit_reversed","payment_reference":"VD-3","amount":"0.37"}`)
	if countRows(t, st, `SELECT count(*) FROM ledger_entry WHERE reverses_entry_id IS NOT NULL
		AND kind IN ('tourist_refund_reversal','verification_deposit_reversal')`) != 2 {
		t.Fatal("missing payout reversal")
	}
}
