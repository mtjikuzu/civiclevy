package payments

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

type operatorReimbursementRuntime struct {
	store       *Store
	url         string
	pack        *countrypack.Pack
	clock       clock.Clock
	account     PayoutAccount
	operator    RefundOperator
	claims      http.Handler
	border      http.Handler
	handler     http.Handler
	svc         *OperatorReimbursementService
	batches     *PayoutBatchService
	operatorAct auth.Principal
}

func newOperatorReimbursementRuntime(t *testing.T) *operatorReimbursementRuntime {
	t.Helper()
	st, url := jobTestStore(t)
	pack, c := paymentTestPack(t)
	accounts := NewPayoutAccountService(PayoutAccountDeps{
		Store: st, Pack: pack, Clock: c, Registry: payoutRegistry(),
		StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
	account := createPayoutTestAccount(t, accounts)
	verifyRefundDestination(t, accounts, account.Reference)
	operators := refundOpService(st, pack, c, nil)
	operator := createRefundOp(t, operators, refundOpValidRequest())
	svc := NewOperatorReimbursementService(OperatorReimbursementDeps{
		Store: st, Pack: pack, Clock: c,
	})
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = 0x33
	}
	signer := &releaseTestSigner{
		keyID: payoutReleaseTestKeyID,
		key:   ed25519.NewKeyFromSeed(seed),
	}
	channel := &releaseTestChannel{}
	batches := NewPayoutBatchService(PayoutBatchDeps{
		Store: st, Pack: pack, Clock: c, Signer: signer, Channel: channel,
	})
	return &operatorReimbursementRuntime{
		store: st, url: url, pack: pack, clock: c, account: account, operator: operator,
		claims:  NewTouristClaimHandler(st, pack, c, claimRegistry{}),
		border:  NewBorderCheckHandler(st, pack, c),
		handler: NewOperatorReimbursementHandler(st, pack, c),
		svc:     svc, batches: batches,
		operatorAct: auth.Principal{
			ID:    domain.PrincipalID(refundOpTestPrincipal),
			Roles: []auth.Role{RoleRefundOperator},
		},
	}
}

func (rt *operatorReimbursementRuntime) issueClaim(t *testing.T, invoice, amount string) TouristClaim {
	t.Helper()
	return rt.issueClaimAmounts(t, invoice, amount, amount)
}

func (rt *operatorReimbursementRuntime) issueClaimAmounts(t *testing.T, invoice,
	spend, vat string,
) TouristClaim {
	t.Helper()
	return rt.issueClaimMode(t, countrypack.TouristRefundPayoutOperator, invoice, spend, vat)
}

func (rt *operatorReimbursementRuntime) issueClaimMode(t *testing.T, mode, invoice, spend, vat string) TouristClaim {
	t.Helper()
	body := fmt.Sprintf(`{"traveller_document":"TRAVEL-1234","planned_departure":"2026-12-20",
		"payout_mode":%q,
		"invoices":[{"seller_registration":"VAT-SHOP","invoice_number":%q,
		"invoice_day":"2026-12-10","spend":%q,"vat":%q}]}`, mode, invoice, spend, vat)
	rec := payoutHTTP(t, rt.claims, rt.operatorAct, http.MethodPost, TouristClaimsPath, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("issue claim %s = %d %s", invoice, rec.Code, rec.Body)
	}
	var claim TouristClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &claim); err != nil {
		t.Fatal(err)
	}
	return claim
}

func (rt *operatorReimbursementRuntime) validateExit(t *testing.T, claim TouristClaim) TouristClaim {
	t.Helper()
	rec := payoutHTTP(t, rt.border, customsPrincipal("customs-1"), http.MethodPost,
		exitCheckPath(claim.Reference), exitCheckBody(t, claim.VerificationCode, "non_resident"))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"exit_validated"`) {
		t.Fatalf("exit check = %d %s", rec.Code, rec.Body)
	}
	var validated TouristClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &validated); err != nil {
		t.Fatal(err)
	}
	return validated
}

func (rt *operatorReimbursementRuntime) validatedClaim(t *testing.T, invoice, amount string) TouristClaim {
	t.Helper()
	return rt.validateExit(t, rt.issueClaim(t, invoice, amount))
}

func operatorReimbursementBody(account string, claims ...string) string {
	raw, _ := json.Marshal(CreateOperatorReimbursementRequest{
		PayoutAccountReference: account, Claims: claims,
	})
	return string(raw)
}

func (rt *operatorReimbursementRuntime) post(t *testing.T, actor auth.Principal,
	body string,
) *httptest.ResponseRecorder {
	t.Helper()
	return payoutHTTP(t, rt.handler, actor, http.MethodPost, OperatorReimbursementsPath, body)
}

func (rt *operatorReimbursementRuntime) create(t *testing.T,
	claims ...string,
) OperatorReimbursement {
	t.Helper()
	rec := rt.post(t, rt.operatorAct, operatorReimbursementBody(rt.account.Reference, claims...))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create reimbursement = %d %s", rec.Code, rec.Body)
	}
	var view OperatorReimbursement
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view
}

func TestOperatorReimbursementReimbursesValidatedClaimsInOneInstruction(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	first := rt.validatedClaim(t, "INV-1", "100.00")
	second := rt.validatedClaim(t, "INV-2", "200.00")
	third := rt.validatedClaim(t, "INV-3", "300.00")
	view := rt.create(t, first.Reference, second.Reference, third.Reference)
	assertCreatedOperatorReimbursement(t, rt, view, first, second, third)
	assertSingleQueuedReimbursementInstruction(t, rt, view)
	if countClaimsPaid(t, rt, first.Reference, second.Reference, third.Reference) != 0 {
		t.Fatal("claims paid before reimbursement confirmation")
	}
	if countTouristRefundInstructions(t, rt, first.Reference, second.Reference, third.Reference) != 0 {
		t.Fatal("ledger instructions sent before confirmation")
	}
	released, err := rt.batches.Release(t.Context(), fundingOfficer("treasury-1"),
		"req-release", view.PayoutBatchReference)
	if err != nil || released.State != PayoutBatchStateReleased ||
		len(released.Instructions) != 1 || released.Instructions[0].State != PayoutInstructionStateSent {
		t.Fatalf("released batch = %+v, %v", released, err)
	}
	assertReimbursementConfirmed(t, rt, view.Reference, first.Reference, second.Reference, third.Reference)
	assertOperatorRefundsSent(t, rt, first, second, third)
	read := payoutHTTP(t, rt.handler, rt.operatorAct, http.MethodGet,
		OperatorReimbursementsPath+"/"+view.Reference, "")
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), `"state":"confirmed"`) {
		t.Fatalf("read reimbursement = %d %s", read.Code, read.Body)
	}
	rec := rt.post(t, rt.operatorAct, operatorReimbursementBody(rt.account.Reference,
		first.Reference))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"reason":"claim_already_paid"`) {
		t.Fatalf("repeat reimbursement = %d %s", rec.Code, rec.Body)
	}
}

func assertCreatedOperatorReimbursement(t *testing.T, rt *operatorReimbursementRuntime,
	view OperatorReimbursement, claims ...TouristClaim,
) {
	t.Helper()
	if !strings.HasPrefix(view.Reference, "ORR-") ||
		view.State != OperatorReimbursementStatePending ||
		view.Operator != rt.operator.Reference || view.Total != "600.00" ||
		view.Currency != rt.pack.Currency || view.PayoutAccountReference != rt.account.Reference ||
		!strings.HasPrefix(view.PayoutBatchReference, "PBT-") ||
		view.Revision != 1 || view.ConfirmedAt != nil || len(view.Claims) != len(claims) {
		t.Fatalf("created reimbursement = %+v", view)
	}
	wantAmounts := []string{"100.00", "200.00", "300.00"}
	for i, claim := range claims {
		if view.Claims[i].ClaimReference != claim.Reference || view.Claims[i].Amount != wantAmounts[i] {
			t.Fatalf("claim line %d = %+v", i, view.Claims[i])
		}
	}
}

func assertSingleQueuedReimbursementInstruction(t *testing.T,
	rt *operatorReimbursementRuntime, view OperatorReimbursement,
) {
	t.Helper()
	var count int
	var amount int64
	var state, batch string
	err := rt.store.QueryRow(t.Context(), `SELECT count(*), min(amount_minor),
		min(state), min(batch_reference)
		FROM payments.payout_instruction
		WHERE operator_reimbursement_reference = $1`, view.Reference).
		Scan(&count, &amount, &state, &batch)
	if err != nil || count != 1 || amount != 60000 || state != PayoutInstructionStateQueued ||
		batch != view.PayoutBatchReference {
		t.Fatalf("payout instruction count=%d amount=%d state=%s batch=%s err=%v",
			count, amount, state, batch, err)
	}
	var total int64
	err = rt.store.QueryRow(t.Context(), `SELECT total_minor FROM payments.payout_batch
		WHERE reference = $1`, view.PayoutBatchReference).Scan(&total)
	if err != nil || total != 60000 {
		t.Fatalf("payout batch total = %d, %v", total, err)
	}
}

func countClaimsPaid(t *testing.T, rt *operatorReimbursementRuntime, claims ...string) int {
	t.Helper()
	var count int
	err := rt.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.tourist_claim
		WHERE reference = ANY($1::text[]) AND state = $2`, claims,
		TouristClaimStatePaid).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func countTouristRefundInstructions(t *testing.T, rt *operatorReimbursementRuntime,
	claims ...string,
) int {
	t.Helper()
	var count int
	err := rt.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.instruction
		WHERE message = $2 AND reference = ANY($1::text[])`, claims,
		touristRefundPaidMessage).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func assertReimbursementConfirmed(t *testing.T, rt *operatorReimbursementRuntime,
	reference string, claims ...string,
) {
	t.Helper()
	if countClaimsPaid(t, rt, claims...) != len(claims) {
		t.Fatal("claims were not paid on confirmation")
	}
	var state string
	var confirmed *time.Time
	var revision int
	err := rt.store.QueryRow(t.Context(), `SELECT state, confirmed_at, revision
		FROM payments.operator_reimbursement WHERE reference = $1`, reference).
		Scan(&state, &confirmed, &revision)
	if err != nil || state != OperatorReimbursementStateConfirmed ||
		confirmed == nil || revision != 2 {
		t.Fatalf("reimbursement = %s %v rev %d, %v", state, confirmed, revision, err)
	}
	var handoff string
	err = rt.store.QueryRow(t.Context(), `SELECT state FROM payments.payout_handoff
		WHERE batch_reference = (SELECT batch_reference FROM payments.payout_instruction
		WHERE operator_reimbursement_reference = $1)`, reference).Scan(&handoff)
	if err != nil || handoff != payoutHandoffStateConfirmed {
		t.Fatalf("handoff = %s, %v", handoff, err)
	}
}

func assertOperatorRefundsSent(t *testing.T, rt *operatorReimbursementRuntime,
	claims ...TouristClaim,
) {
	t.Helper()
	if got := countTouristRefundInstructions(t, rt, claimRefs(claims)...); got != len(claims) {
		t.Fatalf("tourist refund instructions = %d, want %d", got, len(claims))
	}
	want := []string{"100.00", "200.00", "300.00"}
	for i, claim := range claims {
		var amount, bank, schema string
		err := rt.store.QueryRow(t.Context(), `SELECT data->>'amount', data->>'bank_account',
			data->>'schema_id' FROM payments.outbox
			WHERE event_type = $1 AND subject = $2`,
			paymentcontract.TypePrefix+touristRefundPaidMessage, claim.Reference).Scan(&amount, &bank, &schema)
		if err != nil || amount != want[i] || bank != "refunds" || schema != touristRefundPaidSchema {
			t.Fatalf("refund event %s = %s %s %s, %v", claim.Reference, amount, bank, schema, err)
		}
		var paidEvents int
		err = rt.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox
			WHERE event_type = $1 AND subject = $2`, TouristClaimPaidType, claim.Reference).
			Scan(&paidEvents)
		if err != nil || paidEvents != 1 {
			t.Fatalf("paid events for %s = %d, %v", claim.Reference, paidEvents, err)
		}
	}
}

func claimRefs(claims []TouristClaim) []string {
	refs := make([]string, len(claims))
	for i, claim := range claims {
		refs[i] = claim.Reference
	}
	return refs
}

func TestOperatorReimbursementRefusesUnvalidatedClaimAndCreatesNothing(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	validated := rt.validatedClaim(t, "INV-1", "100.00")
	pending := rt.issueClaim(t, "INV-2", "100.00")
	if pending.State != TouristClaimStateIssued {
		t.Fatalf("pending claim state = %s", pending.State)
	}
	rec := rt.post(t, rt.operatorAct,
		operatorReimbursementBody(rt.account.Reference, validated.Reference, pending.Reference))
	if rec.Code != http.StatusConflict {
		t.Fatalf("unvalidated reimbursement = %d %s", rec.Code, rec.Body)
	}
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || len(problem.Errors) != 1 ||
		problem.Errors[0].Pointer != "/claims/1" || problem.Errors[0].Reason != "exit_not_validated" {
		t.Fatalf("problem = %+v, %v", problem, err)
	}
	assertNoOperatorReimbursementCreated(t, rt, validated, pending)
}

func TestOperatorReimbursementRequiresOperatorMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"card", "cash_desk", "bank_transfer"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			rt := newOperatorReimbursementRuntime(t)
			first := rt.validatedClaim(t, "INV-1", "100.00")
			second := rt.validateExit(t, rt.issueClaimMode(t, mode, "INV-2", "100.00", "100.00"))
			rec := rt.post(t, rt.operatorAct,
				operatorReimbursementBody(rt.account.Reference, first.Reference, second.Reference))
			assertBatchProblem(t, rec, http.StatusConflict, "/claims/1", "invalid_state")
			assertNoOperatorReimbursementCreated(t, rt, first, second)
		})
	}
}

func TestOperatorReimbursementHoldsLegacyDeskClaim(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	claim := rt.validatedClaim(t, "INV-1", "100.00")
	view := rt.create(t, claim.Reference)
	rt.setLegacyCardMode(t, claim.Reference)
	rec := payoutHTTP(t, NewTouristPayoutHandler(rt.store, rt.pack, rt.clock), payoutOfficerPrincipal(),
		http.MethodPost, TouristClaimsPath+"/"+claim.Reference+"/payout", evidencePayoutBody())
	assertBatchProblem(t, rec, http.StatusConflict, "/state", "invalid_state")

	channel := &releaseTestChannel{}
	rt.batches.channel = channel
	_, err := rt.batches.Release(t.Context(), fundingOfficer(payoutReleaseTestActor), "release", view.PayoutBatchReference)
	if conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("release of card claim = %v", err)
	}
	if calls, _, _ := channel.counts(); calls != 0 || countTouristRefundInstructions(t, rt, claim.Reference) != 0 {
		t.Fatalf("held reimbursement reached payment, channel calls=%d", calls)
	}
}

// Recreate a card claim already reserved by an earlier reimbursement.
func (rt *operatorReimbursementRuntime) setLegacyCardMode(t *testing.T, claim string) {
	t.Helper()
	admin := openPaymentReceiptAdmin(t, rt.url)
	if _, err := admin.Exec(t.Context(), `UPDATE payments.tourist_claim SET payout_mode='card'
		WHERE reference=$1`, claim); err != nil {
		t.Fatal(err)
	}
}

func TestOperatorReimbursementHoldsLegacyDeskHandoff(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	view, claim, channel := rt.interruptRelease(t)
	rt.setLegacyCardMode(t, claim.Reference)
	if err := rt.batches.RetryHandoffs(t.Context()); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("retry of card claim = %v", err)
	}
	svc := NewPayoutStatusService(PayoutStatusDeps{Store: rt.store, Pack: rt.pack, Clock: rt.clock})
	report := payoutStatusTestXML("accepted", view.PayoutBatchReference, "2026-12-20T12:00:00Z", "ACCP")
	_, err := svc.Load(t.Context(), fundingOfficer(payoutReleaseTestActor), "accepted", report)
	if conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("bank acceptance of card claim = %v", err)
	}
	if calls, writes, _ := channel.counts(); calls != 1 || writes != 0 ||
		countClaimsPaid(t, rt, claim.Reference) != 0 || countTouristRefundInstructions(t, rt, claim.Reference) != 0 {
		t.Fatalf("held handoff escaped, calls=%d writes=%d", calls, writes)
	}
}

func assertNoOperatorReimbursementCreated(t *testing.T, rt *operatorReimbursementRuntime,
	claims ...TouristClaim,
) {
	t.Helper()
	var reimbursements, lines, batches, instructions, sent int
	err := rt.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.operator_reimbursement),
		(SELECT count(*) FROM payments.operator_reimbursement_claim),
		(SELECT count(*) FROM payments.payout_batch),
		(SELECT count(*) FROM payments.payout_instruction),
		(SELECT count(*) FROM payments.instruction WHERE message = $1)`,
		touristRefundPaidMessage).Scan(&reimbursements, &lines, &batches, &instructions, &sent)
	if err != nil || reimbursements != 0 || lines != 0 || batches != 0 ||
		instructions != 0 || sent != 0 {
		t.Fatalf("created rows = reimbursements %d lines %d batches %d instructions %d sent %d, %v",
			reimbursements, lines, batches, instructions, sent, err)
	}
	for i, claim := range claims {
		var state string
		if err := rt.store.QueryRow(t.Context(),
			`SELECT state FROM payments.tourist_claim WHERE reference = $1`,
			claim.Reference).Scan(&state); err != nil || state != claim.State {
			t.Fatalf("claim %d state = %s, %v; want %s", i, state, err, claim.State)
		}
	}
}

func TestOperatorReimbursementRefusalsAndGuards(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	claimed := rt.validatedClaim(t, "INV-1", "100.00")
	other := rt.issueClaim(t, "INV-2", "100.00")
	rec := rt.post(t, auth.Principal{ID: "other-operator",
		Roles: []auth.Role{RoleRefundOperator}},
		operatorReimbursementBody(rt.account.Reference, claimed.Reference))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"reason":"not_claim_operator"`) {
		t.Fatalf("unregistered operator = %d %s", rec.Code, rec.Body)
	}
	createRefundOp(t, refundOpService(rt.store, rt.pack, rt.clock, nil),
		refundOpValidRequestWithPrincipal("principal-operator-2"))
	rec = rt.post(t, auth.Principal{ID: "principal-operator-2",
		Roles: []auth.Role{RoleRefundOperator}},
		operatorReimbursementBody(rt.account.Reference, claimed.Reference))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"reason":"not_claim_operator"`) {
		t.Fatalf("other operator claim = %d %s", rec.Code, rec.Body)
	}
	rec = rt.post(t, rt.operatorAct, operatorReimbursementBody(rt.account.Reference, other.Reference))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"reason":"exit_not_validated"`) {
		t.Fatalf("unvalidated claim = %d %s", rec.Code, rec.Body)
	}
	rec = rt.post(t, rt.operatorAct, `{}`)
	if rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), "claims_required") {
		t.Fatalf("empty request = %d %s", rec.Code, rec.Body)
	}
	rec = rt.post(t, rt.operatorAct, `{`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed request = %d %s", rec.Code, rec.Body)
	}
	rec = rt.post(t, auth.Principal{ID: refundOpTestPrincipal,
		Roles: []auth.Role{RolePaymentsOfficer}},
		operatorReimbursementBody(rt.account.Reference, claimed.Reference))
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"reason":"role_missing"`) {
		t.Fatalf("payments officer create = %d %s", rec.Code, rec.Body)
	}
	rec = payoutHTTP(t, rt.handler, auth.Principal{ID: "applicant", Roles: []auth.Role{auth.RoleApplicant}},
		http.MethodGet, OperatorReimbursementsPath+"/missing", "")
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), `"reason":"role_missing"`) {
		t.Fatalf("applicant read = %d %s", rec.Code, rec.Body)
	}
	rec = payoutHTTP(t, rt.handler, rt.operatorAct, http.MethodGet,
		OperatorReimbursementsPath+"/missing", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing read = %d %s", rec.Code, rec.Body)
	}
}

func refundOpValidRequestWithPrincipal(principal string) CreateRefundOperatorRequest {
	req := refundOpValidRequest()
	req.Principal = principal
	return req
}

func TestOperatorReimbursementRefusesCommissionAboveCapAndPendingDuplicate(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	claim := rt.validatedClaim(t, "INV-1", "100.00")
	if _, err := rt.store.Exec(t.Context(), `UPDATE payments.refund_operator
		SET commission = '0.20' WHERE reference = $1`, rt.operator.Reference); err != nil {
		t.Fatal(err)
	}
	rec := rt.post(t, rt.operatorAct,
		operatorReimbursementBody(rt.account.Reference, claim.Reference))
	if rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), `"reason":"commission_above_cap"`) ||
		!strings.Contains(rec.Body.String(), `"/commission"`) {
		t.Fatalf("over cap commission = %d %s", rec.Code, rec.Body)
	}
	if _, err := rt.store.Exec(t.Context(), `UPDATE payments.refund_operator
		SET commission = '0.10' WHERE reference = $1`, rt.operator.Reference); err != nil {
		t.Fatal(err)
	}
	view := rt.create(t, claim.Reference)
	rec = rt.post(t, rt.operatorAct,
		operatorReimbursementBody(rt.account.Reference, claim.Reference))
	if rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), `"reason":"invalid_state"`) ||
		!strings.Contains(rec.Body.String(), `"pointer":"/claims"`) {
		t.Fatalf("pending duplicate = %d %s", rec.Code, rec.Body)
	}
	var count int
	if err := rt.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.operator_reimbursement`).
		Scan(&count); err != nil || count != 1 {
		t.Fatalf("reimbursements = %d, %v", count, err)
	}
	_ = view
}

func TestOperatorReimbursementServiceGuards(t *testing.T) {
	t.Parallel()
	if _, err := (&OperatorReimbursementService{}).Create(t.Context(), auth.Principal{},
		"req", CreateOperatorReimbursementRequest{}); err == nil {
		t.Fatal("unavailable service create accepted")
	}
	if _, err := (&OperatorReimbursementService{}).Get(t.Context(), auth.Principal{ID: "x"},
		"x"); err == nil {
		t.Fatal("unavailable service get accepted")
	}
	rt := newOperatorReimbursementRuntime(t)
	if _, err := rt.svc.Create(t.Context(), auth.Principal{}, "req",
		CreateOperatorReimbursementRequest{}); err == nil {
		t.Fatal("anonymous create accepted")
	}
	if _, err := rt.svc.Get(t.Context(), auth.Principal{}, "missing"); err == nil {
		t.Fatal("anonymous get accepted")
	}
	if _, err := rt.svc.Get(t.Context(), auth.Principal{ID: "reader"}, "missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing get = %v", err)
	}
}

func TestOperatorReimbursementOperatorAndClaimRefusals(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	claim := rt.validatedClaim(t, "INV-1", "100.00")
	for _, tc := range []struct {
		column, value, reason string
	}{
		{"licence_valid_until", "2026-12-01", "operator_licence_expired"},
		{"bond_expires_on", "2026-12-01", "operator_bond_expired"},
	} {
		if _, err := rt.store.Exec(t.Context(), `UPDATE payments.refund_operator
			SET licence_valid_until = '2027-01-01', bond_expires_on = '2027-01-01'
			WHERE reference = $1`, rt.operator.Reference); err != nil {
			t.Fatal(err)
		}
		if _, err := rt.store.Exec(t.Context(), `UPDATE payments.refund_operator SET `+tc.column+
			` = $2::date WHERE reference = $1`, rt.operator.Reference, tc.value); err != nil {
			t.Fatal(err)
		}
		rec := rt.post(t, rt.operatorAct,
			operatorReimbursementBody(rt.account.Reference, claim.Reference))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), tc.reason) {
			t.Fatalf("%s refusal = %d %s", tc.column, rec.Code, rec.Body)
		}
	}
	if _, err := rt.store.Exec(t.Context(), `UPDATE payments.refund_operator
		SET licence_valid_until = '2027-01-01', bond_expires_on = '2027-01-01'
		WHERE reference = $1`, rt.operator.Reference); err != nil {
		t.Fatal(err)
	}
	capValue := rt.pack.Payments.TouristRefunds.MaximumOperatorCommission
	rt.pack.Payments.TouristRefunds.MaximumOperatorCommission = domain.Decimal{}
	rec := rt.post(t, rt.operatorAct,
		operatorReimbursementBody(rt.account.Reference, claim.Reference))
	rt.pack.Payments.TouristRefunds.MaximumOperatorCommission = capValue
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("invalid cap commission = %d %s", rec.Code, rec.Body)
	}
	rec = rt.post(t, rt.operatorAct, operatorReimbursementBody("missing-account", claim.Reference))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing payout account = %d %s", rec.Code, rec.Body)
	}
	rec = rt.post(t, rt.operatorAct,
		operatorReimbursementBody(rt.account.Reference, "missing-claim"))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing claim = %d %s", rec.Code, rec.Body)
	}
	zero := rt.validateExit(t, rt.issueClaimAmounts(t, "INV-ZERO", "100.00", "0.00"))
	rec = rt.post(t, rt.operatorAct,
		operatorReimbursementBody(rt.account.Reference, zero.Reference))
	if rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), `"reason":"amount_invalid"`) {
		t.Fatalf("zero VAT claim = %d %s", rec.Code, rec.Body)
	}
}

func TestOperatorReimbursementConfirmationGuards(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	claim := rt.validatedClaim(t, "INV-1", "100.00")
	view := rt.create(t, claim.Reference)
	at := rt.clock.Now().UTC()
	err := rt.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := confirmOperatorReimbursement(ctx, tx, nil, nil, view.Reference, at); !errors.Is(err, domain.ErrUnavailable) {
			return fmt.Errorf("nil pack confirm: %w", err)
		}
		if _, err := confirmOperatorReimbursement(ctx, tx, rt.pack, rt.svc.writer, "missing", at); !errors.Is(err, domain.ErrNotFound) {
			return fmt.Errorf("missing confirm: %w", err)
		}
		badPack := *rt.pack
		badPack.Accounting.BankAccounts = nil
		if _, err := confirmOperatorReimbursement(ctx, tx, &badPack, rt.svc.writer,
			view.Reference, at); !errors.Is(err, domain.ErrUnavailable) {
			return fmt.Errorf("missing paying account confirm: %w", err)
		}
		row, err := loadOperatorReimbursement(ctx, tx, view.Reference, true)
		if err != nil {
			return err
		}
		row.Revision = 0
		if _, err := updateOperatorReimbursementConfirmed(ctx, tx, row, at); !errors.Is(err, domain.ErrConflict) {
			return fmt.Errorf("stale confirm: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.store.Exec(t.Context(), `UPDATE payments.tourist_claim
		SET state = $2 WHERE reference = $1`, claim.Reference, TouristClaimStatePaid); err != nil {
		t.Fatal(err)
	}
	err = rt.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := confirmOperatorReimbursement(ctx, tx, rt.pack, rt.svc.writer, view.Reference, at)
		return err
	})
	if conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("confirm on paid claim = %v", err)
	}
	if _, err := rt.store.Exec(t.Context(), `UPDATE payments.operator_reimbursement
		SET state = $2, confirmed_at = $3, revision = 2 WHERE reference = $1`,
		view.Reference, OperatorReimbursementStateConfirmed, at); err != nil {
		t.Fatal(err)
	}
	err = rt.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := confirmOperatorReimbursement(ctx, tx, nil, nil, view.Reference, at)
		return err
	})
	if err != nil {
		t.Fatalf("idempotent confirm = %v", err)
	}
}

func (rt *operatorReimbursementRuntime) interruptRelease(t *testing.T) (OperatorReimbursement, TouristClaim, *releaseTestChannel) {
	t.Helper()
	claim := rt.validatedClaim(t, "INV-1", "100.00")
	view := rt.create(t, claim.Reference)
	channel := &releaseTestChannel{failRemaining: 1}
	rt.batches.channel = channel
	if _, err := rt.batches.Release(t.Context(), fundingOfficer(payoutReleaseTestActor), "release", view.PayoutBatchReference); err != nil {
		t.Fatal(err)
	}
	return view, claim, channel
}

func (rt *operatorReimbursementRuntime) applyOperatorReports(t *testing.T, view OperatorReimbursement, group, line string) {
	t.Helper()
	svc := NewPayoutStatusService(PayoutStatusDeps{Store: rt.store, Pack: rt.pack, Clock: rt.clock})
	var lines []payoutStatusTestLine
	if line != "" {
		lines = append(lines, payoutStatusTestLine{endToEnd: view.Reference, status: line})
	}
	for _, id := range []string{"first", "second"} {
		report := payoutStatusTestXML(id, view.PayoutBatchReference, "2026-12-20T12:00:00Z", group, lines...)
		file, err := svc.Load(t.Context(), fundingOfficer(payoutReleaseTestActor), id, report)
		if err != nil || file.Applied != (id == "first") {
			t.Fatalf("%s report applied=%t, err=%v", id, file.Applied, err)
		}
	}
}

func (rt *operatorReimbursementRuntime) retryWithoutResend(t *testing.T, channel *releaseTestChannel) {
	t.Helper()
	if err := rt.batches.RetryHandoffs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if calls, _, _ := channel.counts(); calls != 1 {
		t.Fatalf("channel calls = %d", calls)
	}
}

func TestOperatorBankConfirmation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, group, line string
		paid              bool
	}{
		{"group acceptance", "ACCP", "", true},
		{"line settlement", "PDNG", "ACSC", true},
		{"rejected line", "ACCP", "RJCT", false},
		{"rejected group", "RJCT", "", false},
		{"settlement in rejected group", "RJCT", "ACSC", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt := newOperatorReimbursementRuntime(t)
			view, claim, channel := rt.interruptRelease(t)
			rt.applyOperatorReports(t, view, tc.group, tc.line)
			rt.retryWithoutResend(t, channel)
			if tc.paid {
				assertReimbursementConfirmed(t, rt, view.Reference, claim.Reference)
			} else if countClaimsPaid(t, rt, claim.Reference) != 0 || countTouristRefundInstructions(t, rt, claim.Reference) != 0 {
				t.Fatal("rejection paid an operator claim")
			}
		})
	}
}

func (rt *operatorReimbursementRuntime) recordBankOutcome(t *testing.T, ref, batch, instruction, handoff string) {
	t.Helper()
	if _, err := rt.store.Exec(t.Context(), `UPDATE payments.payout_batch SET state=$2 WHERE reference=$1`, ref, batch); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.store.Exec(t.Context(), `UPDATE payments.payout_instruction SET state=$2 WHERE batch_reference=$1`, ref, instruction); err != nil {
		t.Fatal(err)
	}
	if handoff == payoutHandoffStateConfirmed {
		if err := rt.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return reconcilePayoutHandoff(ctx, tx, ref, rt.clock.Now())
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOperatorRecoveryFromBankOutcome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, batch, instruction, handoff string }{
		{"previous acceptance", "accepted", "sent", "confirmed"},
		{"previous settlement", "settled", "settled", "confirmed"},
		{"pending handoff", "accepted", "sent", "pending"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rt := newOperatorReimbursementRuntime(t)
			view, claim, channel := rt.interruptRelease(t)
			rt.recordBankOutcome(t, view.PayoutBatchReference, tc.batch, tc.instruction, tc.handoff)
			rt.retryWithoutResend(t, channel)
			assertReimbursementConfirmed(t, rt, view.Reference, claim.Reference)
		})
	}
}

func TestOperatorBankConfirmationRequiresPayingAccount(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	view, claim, _ := rt.interruptRelease(t)
	pack := *rt.pack
	pack.Accounting.BankAccounts = nil
	svc := NewPayoutStatusService(PayoutStatusDeps{Store: rt.store, Pack: &pack, Clock: rt.clock})
	for _, lines := range [][]payoutStatusTestLine{nil, {{endToEnd: view.Reference, status: "ACSC"}}} {
		report := payoutStatusTestXML("BANK", view.PayoutBatchReference, "2026-12-20T12:00:00Z", "ACCP", lines...)
		if _, err := svc.Load(t.Context(), fundingOfficer(payoutReleaseTestActor), "report", report); !errors.Is(err, domain.ErrUnavailable) {
			t.Fatalf("missing paying account: %v", err)
		}
		handoff, err := loadPayoutHandoff(t.Context(), rt.store, view.PayoutBatchReference)
		if err != nil || handoff.State != payoutHandoffStatePending || countClaimsPaid(t, rt, claim.Reference) != 0 {
			t.Fatalf("incomplete rollback: handoff=%+v, err=%v", handoff, err)
		}
	}
}

func TestOperatorReservationBlocksDirectPayoutAndConflictingRetries(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	view, claim, channel := rt.interruptRelease(t)
	rec := payoutHTTP(t, NewTouristPayoutHandler(rt.store, rt.pack, rt.clock), payoutOfficerPrincipal(),
		http.MethodPost, TouristClaimsPath+"/"+claim.Reference+"/payout", bankAccountPayoutBody(rt.account.Reference))
	if rec.Code != http.StatusConflict {
		t.Fatalf("direct payout after reservation = %d", rec.Code)
	}

	// A legacy payout row is enough to hold the file, even if the claim
	// still shows exit_validated and the direct batch has not been built.
	if _, err := rt.store.Exec(t.Context(), `INSERT INTO payments.tourist_payout
		(claim,mode,amount_minor,paying_account,payout_account_reference,state,recorded_by,recorded_at)
		VALUES ($1,'operator',10000,'refunds',$2,'queued','officer',$3)`, claim.Reference, rt.account.Reference, rt.clock.Now()); err != nil {
		t.Fatal(err)
	}
	other := rt.validatedClaim(t, "INV-2", "200.00")
	otherView := rt.create(t, other.Reference)
	channel.failRemaining = 1
	if _, err := rt.batches.Release(t.Context(), fundingOfficer(payoutReleaseTestActor), "release-other", otherView.PayoutBatchReference); err != nil {
		t.Fatal(err)
	}
	if err := rt.batches.RetryHandoffs(t.Context()); !errors.Is(err, domain.ErrConflict) || !strings.Contains(err.Error(), view.PayoutBatchReference) {
		t.Fatalf("held handoff = %v", err)
	}
	assertReimbursementConfirmed(t, rt, otherView.Reference, other.Reference)
	rt.recordBankOutcome(t, view.PayoutBatchReference, "accepted", "sent", "confirmed")
	if err := rt.batches.RetryHandoffs(t.Context()); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("conflicting repair = %v", err)
	}
	if calls, writes, _ := channel.counts(); calls != 3 || writes != 1 || countTouristRefundInstructions(t, rt, claim.Reference) != 0 {
		t.Fatalf("conflicting payout escaped hold, calls=%d writes=%d", calls, writes)
	}
}

func TestTouristReleaseRechecksFrozenInstruction(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	first := rt.validatedClaim(t, "INV-1", "100.00")
	second := rt.validatedClaim(t, "INV-2", "200.00")
	operator := rt.create(t, first.Reference)
	rec := payoutHTTP(t, NewTouristPayoutHandler(rt.store, rt.pack, rt.clock), payoutOfficerPrincipal(),
		http.MethodPost, TouristClaimsPath+"/"+second.Reference+"/payout", bankAccountPayoutBody(rt.account.Reference))
	if rec.Code != http.StatusOK {
		t.Fatalf("queue direct = %d", rec.Code)
	}
	direct, err := rt.batches.Prepare(t.Context(), fundingOfficer(payoutBatchTestActor), "prepare", PayoutBatchRequest{Claims: []string{second.Reference}})
	if err != nil {
		t.Fatal(err)
	}
	for _, batch := range []string{operator.PayoutBatchReference, direct.Reference} {
		err := rt.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			lines, err := listPayoutInstructions(ctx, tx, batch)
			if err != nil {
				return err
			}
			lines[0].AmountMinor++
			return guardTouristSend(ctx, tx, rt.pack, lines)
		})
		if !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("mismatched instruction %s: %v", batch, err)
		}
	}
}

func TestOperatorReimbursementRefusesClaimQueuedForDirectPayoutAsInvalidState(t *testing.T) {
	t.Parallel()
	rt := newOperatorReimbursementRuntime(t)
	queued := rt.validatedClaim(t, "INV-1", "100.00")
	free := rt.validatedClaim(t, "INV-2", "200.00")
	rec := payoutHTTP(t, NewTouristPayoutHandler(rt.store, rt.pack, rt.clock), payoutOfficerPrincipal(),
		http.MethodPost, TouristClaimsPath+"/"+queued.Reference+"/payout", bankAccountPayoutBody(rt.account.Reference))
	if rec.Code != http.StatusOK {
		t.Fatalf("queue direct payout = %d %s", rec.Code, rec.Body)
	}
	rec = rt.post(t, rt.operatorAct,
		operatorReimbursementBody(rt.account.Reference, free.Reference, queued.Reference))
	if rec.Code != http.StatusConflict {
		t.Fatalf("reimbursement with a queued claim = %d %s", rec.Code, rec.Body)
	}
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || len(problem.Errors) != 1 ||
		problem.Errors[0].Pointer != "/claims/1" || problem.Errors[0].Reason != "invalid_state" ||
		strings.Contains(rec.Body.String(), "exit_not_validated") {
		t.Fatalf("problem = %+v, %v", problem, err)
	}
}
