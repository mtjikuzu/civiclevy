package payments

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

type touristPayoutRuntime struct {
	store    *Store
	pack     *countrypack.Pack
	clock    clock.Clock
	claims   http.Handler
	border   http.Handler
	payouts  http.Handler
	batch    *PayoutBatchService
	accounts *PayoutAccountService
}

func newTouristPayoutRuntime(t *testing.T) touristPayoutRuntime {
	t.Helper()
	st, pack, c := payoutTestRuntime(t)
	return touristPayoutRuntime{
		store: st, pack: pack, clock: c,
		claims:  NewTouristClaimHandler(st, pack, c, claimRegistry{}),
		border:  NewBorderCheckHandler(st, pack, c),
		payouts: NewTouristPayoutHandler(st, pack, c),
		batch:   NewPayoutBatchService(PayoutBatchDeps{Store: st, Pack: pack, Clock: c}),
		accounts: NewPayoutAccountService(PayoutAccountDeps{
			Store: st, Pack: pack, Clock: c, Registry: payoutRegistry(),
			StepUp: payoutTestStepUp{valid: payoutTestCode},
		}),
	}
}

func payoutOfficerPrincipal() auth.Principal {
	return auth.Principal{ID: "officer-1", Roles: []auth.Role{auth.Role(RolePaymentsOfficer)}}
}

func customsPrincipal(id string) auth.Principal {
	return auth.Principal{ID: domain.PrincipalID(id), Roles: []auth.Role{auth.Role(RoleCustomsOfficer)}}
}

func (rt touristPayoutRuntime) issueClaim(t *testing.T, mode, number, spend, vat string) TouristClaim {
	t.Helper()
	body := fmt.Sprintf(`{"traveller_document":"TRAVEL-1234","planned_departure":"2026-12-20","payout_mode":%q,
		"invoices":[{"seller_registration":"VAT-SHOP","invoice_number":%q,"invoice_day":"2026-12-10","spend":%q,"vat":%q}]}`,
		mode, number, spend, vat)
	rec := payoutHTTP(t, rt.claims, claimOperator("issuer"), http.MethodPost, TouristClaimsPath, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("issue claim = %d %s", rec.Code, rec.Body)
	}
	var claim TouristClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &claim); err != nil {
		t.Fatal(err)
	}
	return claim
}

func (rt touristPayoutRuntime) validateExit(t *testing.T, claim TouristClaim) {
	t.Helper()
	rec := payoutHTTP(t, rt.border, customsPrincipal("customs-1"), http.MethodPost,
		exitCheckPath(claim.Reference), exitCheckBody(t, claim.VerificationCode, "non_resident"))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"exit_validated"`) {
		t.Fatalf("exit check = %d %s", rec.Code, rec.Body)
	}
}

func (rt touristPayoutRuntime) postPayout(t *testing.T, actor auth.Principal,
	claim, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	return payoutHTTP(t, rt.payouts, actor, http.MethodPost,
		TouristClaimsPath+"/"+claim+"/payout", body)
}

func evidencePayoutBody() string {
	return `{"evidence_sha256":"` + strings.ToUpper(payoutTestDigest) + `"}`
}

func bankAccountPayoutBody(reference string) string {
	return fmt.Sprintf(`{"payout_account_reference":%q}`, reference)
}

func TestTouristClaimPayoutCardConfirmsAndSendsLedgerInstruction(t *testing.T) {
	t.Parallel()
	rt := newTouristPayoutRuntime(t)
	claim := rt.issueClaim(t, countrypack.TouristRefundPayoutCard, "INV-1", "240.00", "240.00")
	rt.validateExit(t, claim)
	rec := rt.postPayout(t, payoutOfficerPrincipal(), claim.Reference, evidencePayoutBody())
	if rec.Code != http.StatusOK {
		t.Fatalf("payout = %d %s", rec.Code, rec.Body)
	}
	var paid TouristClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &paid); err != nil ||
		paid.State != TouristClaimStatePaid || paid.Revision != 5 || paid.Reason != "" {
		t.Fatalf("paid claim = %+v, %v", paid, err)
	}
	assertStoredTouristPayout(t, rt, claim.Reference)
	assertTouristPayoutInstruction(t, rt, claim.Reference)
	assertTouristClaimPaidEvent(t, rt, claim.Reference)
	assertTouristPayoutHistory(t, rt, claim.Reference)
}

func TestTouristCardReceiptPaysOnlyOneClaim(t *testing.T) {
	t.Parallel()
	rt := newTouristPayoutRuntime(t)
	claims := []TouristClaim{
		rt.issueClaim(t, "card", "INV-1", "240.00", "240.00"),
		rt.issueClaim(t, "card", "INV-2", "240.00", "240.00"),
	}
	for _, claim := range claims {
		rt.validateExit(t, claim)
	}
	bodies := []string{evidencePayoutBody(), strings.ToLower(evidencePayoutBody())}
	var results [2]*httptest.ResponseRecorder
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i, claim := range claims {
		wg.Go(func() {
			<-start
			results[i] = rt.postPayout(t, payoutOfficerPrincipal(), claim.Reference, bodies[i])
		})
	}
	close(start)
	wg.Wait()
	winner := 0
	if results[1].Code == http.StatusOK {
		winner = 1
	}
	if rec := results[winner]; rec.Code != http.StatusOK {
		t.Fatalf("card payout = %d %s", rec.Code, rec.Body)
	}
	assertBatchProblem(t, results[1-winner], http.StatusConflict, "/evidence_sha256", "evidence_conflict")
	assertStoredTouristPayout(t, rt, claims[winner].Reference)
	assertTouristPayoutInstruction(t, rt, claims[winner].Reference)
	assertTouristClaimPaidEvent(t, rt, claims[winner].Reference)

	other := claims[1-winner].Reference
	var state string
	var payouts, instructions, events int
	err := rt.store.QueryRow(t.Context(), `SELECT state,
		(SELECT count(*) FROM payments.tourist_payout WHERE claim=$1),
		(SELECT count(*) FROM payments.instruction WHERE reference=$1 AND message=$2),
		(SELECT count(*) FROM payments.outbox WHERE subject=$1 AND event_type=$3)
		FROM payments.tourist_claim WHERE reference=$1`, other, touristRefundPaidMessage, TouristClaimPaidType).
		Scan(&state, &payouts, &instructions, &events)
	if err != nil || state != TouristClaimStateExitValidated || payouts != 0 || instructions != 0 || events != 0 {
		t.Fatalf("refused claim = %s, payouts=%d instructions=%d events=%d, %v", state, payouts, instructions, events, err)
	}
	fresh := `{"evidence_sha256":"` + strings.Repeat("a", 64) + `"}`
	if rec := rt.postPayout(t, payoutOfficerPrincipal(), other, fresh); rec.Code != http.StatusOK {
		t.Fatalf("fresh receipt = %d %s", rec.Code, rec.Body)
	}
}

func assertStoredTouristPayout(t *testing.T, rt touristPayoutRuntime, claim string) {
	t.Helper()
	var mode, paying, evidence, state, recordedBy string
	var amount int64
	var confirmed *time.Time
	err := rt.store.QueryRow(t.Context(), `SELECT mode,amount_minor,paying_account,
		evidence_sha256,state,recorded_by,confirmed_at FROM payments.tourist_payout WHERE claim=$1`, claim).
		Scan(&mode, &amount, &paying, &evidence, &state, &recordedBy, &confirmed)
	if err != nil || mode != countrypack.TouristRefundPayoutCard || amount != 24000 ||
		paying != "refunds" || evidence != payoutTestDigest || state != touristPayoutStatePaid ||
		recordedBy != "officer-1" || confirmed == nil {
		t.Fatalf("stored payout = %s %d %s %s %s %s %v, err %v",
			mode, amount, paying, evidence, state, recordedBy, confirmed, err)
	}
}

func assertTouristPayoutInstruction(t *testing.T, rt touristPayoutRuntime, claim string) {
	t.Helper()
	var state, message, reference string
	err := rt.store.QueryRow(t.Context(), `SELECT state,message,reference FROM payments.instruction
		WHERE message=$2 AND reference=$1`, claim, touristRefundPaidMessage).Scan(&state, &message, &reference)
	if err != nil || state != InstructionStateSent || message != touristRefundPaidMessage {
		t.Fatalf("instruction = %s %s %s, err %v", state, message, reference, err)
	}
	var schema, claimReference, amount, bank string
	err = rt.store.QueryRow(t.Context(), `SELECT data->>'schema_id',data->>'claim_reference',
		data->>'amount',data->>'bank_account' FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`,
		paymentcontract.TypePrefix+touristRefundPaidMessage, claim).
		Scan(&schema, &claimReference, &amount, &bank)
	if err != nil || schema != touristRefundPaidSchema || claimReference != claim ||
		amount != "240.00" || bank != "refunds" {
		t.Fatalf("instruction event = %s %s %s %s, err %v", schema, claimReference, amount, bank, err)
	}
}

func assertTouristClaimPaidEvent(t *testing.T, rt touristPayoutRuntime, claim string) {
	t.Helper()
	var schema, claimReference, amount, mode, paying string
	err := rt.store.QueryRow(t.Context(), `SELECT data->>'schema_id',data->>'claim_reference',
		data->>'amount',data->>'payout_mode',data->>'paying_account' FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, TouristClaimPaidType, claim).
		Scan(&schema, &claimReference, &amount, &mode, &paying)
	if err != nil || schema != SchemaTouristClaimPaid || claimReference != claim ||
		amount != "240.00" || mode != countrypack.TouristRefundPayoutCard || paying != "refunds" {
		t.Fatalf("paid event = %s %s %s %s %s, err %v", schema, claimReference, amount, mode, paying, err)
	}
}

func assertTouristPayoutHistory(t *testing.T, rt touristPayoutRuntime, claim string) {
	t.Helper()
	var queued, paid int
	err := rt.store.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE action=$2), count(*) FILTER (WHERE action=$3)
		FROM history_record WHERE target_kind='tourist_claim' AND target=$1`,
		claim, touristPayoutQueuedAction, touristPayoutPaidAction).Scan(&queued, &paid)
	if err != nil || queued != 1 || paid != 1 {
		t.Fatalf("history queued=%d paid=%d, err %v", queued, paid, err)
	}
}

func TestTouristClaimPayoutRefusesUnvalidatedAndOverCap(t *testing.T) {
	t.Parallel()
	rt := newTouristPayoutRuntime(t)
	issued := rt.issueClaim(t, countrypack.TouristRefundPayoutCard, "INV-1", "240.00", "240.00")
	rec := rt.postPayout(t, payoutOfficerPrincipal(), issued.Reference, evidencePayoutBody())
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"reason":"exit_not_validated"`) {
		t.Fatalf("unvalidated payout = %d %s", rec.Code, rec.Body)
	}
	cash := rt.issueClaim(t, countrypack.TouristRefundPayoutCashDesk, "INV-2", "600.00", "600.00")
	rt.validateExit(t, cash)
	rec = rt.postPayout(t, payoutOfficerPrincipal(), cash.Reference, evidencePayoutBody())
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"reason":"cash_cap_exceeded"`) {
		t.Fatalf("over cap payout = %d %s", rec.Code, rec.Body)
	}
	var payouts, instructions int
	err := rt.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.tourist_payout),
		(SELECT count(*) FROM payments.instruction WHERE message=$1)`,
		touristRefundPaidMessage).Scan(&payouts, &instructions)
	if err != nil || payouts != 0 || instructions != 0 {
		t.Fatalf("refused payouts=%d instructions=%d, err %v", payouts, instructions, err)
	}
}

func TestTouristClaimPayoutConfirmsCashBelowCapAndRefusesPaid(t *testing.T) {
	t.Parallel()
	rt := newTouristPayoutRuntime(t)
	cash := rt.issueClaim(t, countrypack.TouristRefundPayoutCashDesk, "INV-1", "500.00", "500.00")
	rt.validateExit(t, cash)
	rec := rt.postPayout(t, payoutOfficerPrincipal(), cash.Reference, evidencePayoutBody())
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"paid"`) {
		t.Fatalf("cash payout = %d %s", rec.Code, rec.Body)
	}
	rec = rt.postPayout(t, payoutOfficerPrincipal(), cash.Reference, evidencePayoutBody())
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"reason":"claim_already_paid"`) {
		t.Fatalf("repeat payout = %d %s", rec.Code, rec.Body)
	}
}

func TestTouristClaimPayoutRequestGuards(t *testing.T) {
	t.Parallel()
	rt := newTouristPayoutRuntime(t)
	card := rt.issueClaim(t, countrypack.TouristRefundPayoutCard, "INV-1", "240.00", "240.00")
	rt.validateExit(t, card)
	rec := rt.postPayout(t, payoutOfficerPrincipal(), card.Reference, `{}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"evidence_required"`) {
		t.Fatalf("missing evidence = %d %s", rec.Code, rec.Body)
	}
	rec = rt.postPayout(t, auth.Principal{ID: "operator", Roles: []auth.Role{auth.Role(RoleRefundOperator)}},
		card.Reference, evidencePayoutBody())
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"role_missing"`) {
		t.Fatalf("operator payout = %d %s", rec.Code, rec.Body)
	}
	rec = rt.postPayout(t, payoutOfficerPrincipal(), card.Reference, `{`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed payout = %d %s", rec.Code, rec.Body)
	}
	rec = rt.postPayout(t, payoutOfficerPrincipal(), "missing", evidencePayoutBody())
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing payout claim = %d %s", rec.Code, rec.Body)
	}
	zero := rt.issueClaim(t, countrypack.TouristRefundPayoutCard, "INV-2", "100.00", "0.00")
	rt.validateExit(t, zero)
	rec = rt.postPayout(t, payoutOfficerPrincipal(), zero.Reference, evidencePayoutBody())
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `"amount_invalid"`) {
		t.Fatalf("zero VAT payout = %d %s", rec.Code, rec.Body)
	}
	svc := NewTouristPayoutService(TouristPayoutDeps{Store: rt.store, Pack: rt.pack, Clock: rt.clock})
	if _, err := svc.Payout(t.Context(), auth.Principal{}, "req", "missing", TouristPayoutRequest{}); err == nil {
		t.Fatal("anonymous service payout accepted")
	}
	if _, err := (&TouristPayoutService{}).Payout(t.Context(), payoutOfficerPrincipal(), "req", "x", TouristPayoutRequest{}); err == nil {
		t.Fatal("unavailable service payout accepted")
	}
}

func TestTouristClaimPayoutBankTransferWaitsForPayoutBatch(t *testing.T) {
	t.Parallel()
	rt := newTouristPayoutRuntime(t)
	account := createPayoutTestAccount(t, rt.accounts)
	verifyRefundDestination(t, rt.accounts, account.Reference)
	claim := rt.issueClaim(t, countrypack.TouristRefundPayoutBankTransfer, "INV-1", "240.00", "240.00")
	rt.validateExit(t, claim)
	rec := rt.postPayout(t, payoutOfficerPrincipal(), claim.Reference,
		bankAccountPayoutBody(account.Reference))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"payout_queued"`) {
		t.Fatalf("bank payout = %d %s", rec.Code, rec.Body)
	}
	assertQueuedTouristPayout(t, rt, claim.Reference, account.Reference)
	batch, err := rt.batch.Prepare(t.Context(), fundingOfficer("treasury-1"), "req-batch",
		PayoutBatchRequest{Claims: []string{claim.Reference}})
	if err != nil {
		t.Fatal(err)
	}
	assertTouristBatchInstruction(t, batch, claim.Reference, account.Reference)
	assertTouristPayoutFile(t, rt, batch, claim.Reference)
	withdrawn, err := rt.batch.Withdraw(t.Context(), fundingOfficer("treasury-1"), "req-withdraw", batch.Reference)
	if err != nil || withdrawn.State != PayoutBatchStateWithdrawn {
		t.Fatalf("withdraw batch = %+v, %v", withdrawn, err)
	}
	again, err := rt.batch.Prepare(t.Context(), fundingOfficer("treasury-1"), "req-again",
		PayoutBatchRequest{Claims: []string{claim.Reference}})
	if err != nil || again.Instructions[0].TouristClaimReference != claim.Reference {
		t.Fatalf("rebatch tourist claim = %+v, %v", again, err)
	}
}

func assertQueuedTouristPayout(t *testing.T, rt touristPayoutRuntime, claim, account string) {
	t.Helper()
	var state, mode, payoutAccount string
	err := rt.store.QueryRow(t.Context(), `SELECT state,mode,COALESCE(payout_account_reference,'')
		FROM payments.tourist_payout WHERE claim=$1`, claim).Scan(&state, &mode, &payoutAccount)
	if err != nil || state != touristPayoutStateQueued || mode != countrypack.TouristRefundPayoutBankTransfer ||
		payoutAccount != account {
		t.Fatalf("queued payout = %s %s %s, err %v", state, mode, payoutAccount, err)
	}
	var sent int
	err = rt.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.instruction
		WHERE message=$1 AND reference=$2`, touristRefundPaidMessage, claim).Scan(&sent)
	if err != nil || sent != 0 {
		t.Fatalf("queued bank payout sent %d instructions, err %v", sent, err)
	}
}

func assertTouristBatchInstruction(t *testing.T, batch PayoutBatch, claim, account string) {
	t.Helper()
	if batch.State != PayoutBatchStatePrepared || len(batch.Instructions) != 1 {
		t.Fatalf("batch = %+v", batch)
	}
	item := batch.Instructions[0]
	if item.TouristClaimReference != claim || item.ClaimReference != "" ||
		item.PayoutAccountReference != account || item.Amount != "240.00" ||
		item.EndToEndID != touristPayoutEndToEndID(claim) || item.State != PayoutInstructionStateQueued {
		t.Fatalf("instruction = %+v", item)
	}
}

func assertTouristPayoutFile(t *testing.T, rt touristPayoutRuntime, batch PayoutBatch, claim string) {
	t.Helper()
	file, err := rt.batch.File(t.Context(), fundingOfficer("treasury-1"), batch.Reference)
	if err != nil || !strings.Contains(string(file.Bytes), "Tourist refund "+claim) ||
		file.InstructionCount != 1 || file.ControlSum != "240.00" {
		t.Fatalf("file = %d bytes, %v", len(file.Bytes), err)
	}
}

func TestTouristClaimPayoutBankDestinationRefusals(t *testing.T) {
	t.Parallel()
	rt := newTouristPayoutRuntime(t)
	claim := rt.issueClaim(t, countrypack.TouristRefundPayoutBankTransfer, "INV-1", "240.00", "240.00")
	rt.validateExit(t, claim)
	rec := rt.postPayout(t, payoutOfficerPrincipal(), claim.Reference, `{}`)
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `/payout_account_reference`) {
		t.Fatalf("missing account = %d %s", rec.Code, rec.Body)
	}
	if _, err := rt.batch.Prepare(t.Context(), fundingOfficer("treasury-1"), "req-no-payout",
		PayoutBatchRequest{Claims: []string{claim.Reference}}); err == nil {
		t.Fatal("unpaid tourist claim joined a batch")
	}
	rec = rt.postPayout(t, payoutOfficerPrincipal(), claim.Reference,
		bankAccountPayoutBody("missing-account"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown account = %d %s", rec.Code, rec.Body)
	}
	unverified := createPayoutTestAccount(t, rt.accounts)
	rec = rt.postPayout(t, payoutOfficerPrincipal(), claim.Reference,
		bankAccountPayoutBody(unverified.Reference))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"payout_account_unverified"`) {
		t.Fatalf("unverified account = %d %s", rec.Code, rec.Body)
	}
}
