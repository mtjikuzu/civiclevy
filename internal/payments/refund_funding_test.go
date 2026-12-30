package payments

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	fundingTestTreasuryRole = "treasury_officer"
	fundingTestPayer        = "principal-owner"
	fundingClaimA           = "RFC-F1"
	fundingClaimB           = "RFC-F2"
	fundingClaimC           = "RFC-F3"
	fundingOtherClaim       = "RFC-OTHER"
	fundingTaxpayerA        = "taxpayer-a"
	fundingTaxpayerB        = "taxpayer-b"
	fundingTaxpayerC        = "taxpayer-c"
	fundingVoucherPrefix    = "VOUCHER-"
	fundingTestClaimPointer = "/claims/0"
)

type fundingClaimSeed struct {
	Reference string
	Taxpayer  string
	Payout    string
	Minor     int64
	CreatedAt time.Time
}

type fundingClaimStateRow struct {
	reference string
	state     string
	revision  int
}

func fundingOfficer(id string) auth.Principal {
	return auth.Principal{ID: domain.PrincipalID(id), Roles: []auth.Role{fundingTestTreasuryRole}}
}

func fundingTestRuntime(t *testing.T) (*Store, *countrypack.Pack, clock.Clock, PayoutAccount) {
	t.Helper()
	st, pack, c := payoutTestRuntime(t)
	accounts := NewPayoutAccountService(PayoutAccountDeps{
		Store: st, Pack: pack, Clock: c, Registry: payoutRegistry(), StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
	return st, pack, c, createPayoutTestAccount(t, accounts)
}

func seedFundingClaim(t *testing.T, st *Store, pack *countrypack.Pack, seed fundingClaimSeed) {
	t.Helper()
	_, err := st.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference,taxpayer,account_reference,tax_type,payout_account_reference,amount_minor,currency,
		 fractional_digits,intake,state,refund_reference,requested_by,created_at,pack_version,
		 net_residual_minor,voucher_number)
		VALUES ($1,$2,'ACC-1','vat',$3,$4,$5,$6,'claim','awaiting_funding',$1,$7,$8,$9,$4,$10)`,
		seed.Reference, seed.Taxpayer, seed.Payout, seed.Minor, pack.Currency, pack.FractionalDigits,
		fundingTestPayer, seed.CreatedAt, pack.Edition, fundingVoucherPrefix+seed.Reference)
	if err != nil {
		t.Fatalf("insert awaiting funding claim %s: %v", seed.Reference, err)
	}
}

func seedSubmittedClaim(t *testing.T, st *Store, pack *countrypack.Pack, ref, taxpayer, payout string,
	createdAt time.Time,
) {
	t.Helper()
	_, err := st.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference,taxpayer,account_reference,tax_type,payout_account_reference,amount_minor,currency,
		 fractional_digits,intake,state,refund_reference,requested_by,created_at,pack_version)
		VALUES ($1,$2,'ACC-1','vat',$3,$4,$5,$6,'claim','submitted',$1,$7,$8,$9)`,
		ref, taxpayer, payout, int64(10000), pack.Currency, pack.FractionalDigits,
		fundingTestPayer, createdAt, pack.Edition)
	if err != nil {
		t.Fatalf("insert submitted claim %s: %v", ref, err)
	}
}

func TestRefundFundingQueuesFundedClaimsAndLeavesPendingClaimWithAge(t *testing.T) {
	t.Parallel()
	st, pack, c, payout := fundingTestRuntime(t)
	now := c.Now().UTC()
	created := now.AddDate(0, 0, -2)
	seedFundingClaim(t, st, pack, fundingClaimSeed{Reference: fundingClaimA, Taxpayer: fundingTaxpayerA,
		Payout: payout.Reference, Minor: 10000, CreatedAt: created})
	seedFundingClaim(t, st, pack, fundingClaimSeed{Reference: fundingClaimB, Taxpayer: fundingTaxpayerB,
		Payout: payout.Reference, Minor: 25000, CreatedAt: created})
	seedFundingClaim(t, st, pack, fundingClaimSeed{Reference: fundingClaimC, Taxpayer: fundingTaxpayerC,
		Payout: payout.Reference, Minor: 40000, CreatedAt: created})
	handler := NewRefundFundingHandler(NewRefundFundingService(RefundFundingDeps{Store: st, Pack: pack, Clock: c}))
	officer := fundingOfficer("treasury-1")
	rec := payoutHTTP(t, handler, officer, http.MethodPost, RefundFundingsPath,
		fmt.Sprintf(`{"claims":[%q,%q],"total":"350.00"}`, fundingClaimA, fundingClaimB))
	if rec.Code != http.StatusCreated {
		t.Fatalf("record funding = %d %s", rec.Code, rec.Body)
	}
	var funding RefundFunding
	if err := json.Unmarshal(rec.Body.Bytes(), &funding); err != nil {
		t.Fatal(err)
	}
	assertCreatedFunding(t, funding, now, pack)
	assertFundingClaimStates(t, st)
	assertFundingHistory(t, st)
	assertFundingListed(t, handler, officer, funding)
	assertClaimListStates(t, st, pack, c)
}

func assertCreatedFunding(t *testing.T, funding RefundFunding, now time.Time, pack *countrypack.Pack) {
	t.Helper()
	if !strings.HasPrefix(funding.Reference, "FND-") || funding.Total != "350.00" ||
		funding.Currency != pack.Currency || !slices.Equal(funding.Claims, []string{fundingClaimA, fundingClaimB}) ||
		funding.RecordedBy != "treasury-1" || !funding.RecordedAt.Equal(now.Truncate(time.Microsecond)) {
		t.Fatalf("funding = %+v", funding)
	}
}

func assertFundingClaimStates(t *testing.T, st *Store) {
	t.Helper()
	rows, err := st.Query(t.Context(), `SELECT reference, state, revision FROM payments.refund_claim
		WHERE reference IN ($1,$2,$3) ORDER BY reference`, fundingClaimA, fundingClaimB, fundingClaimC)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := []fundingClaimStateRow{
		{fundingClaimA, RefundClaimStateQueued, 2},
		{fundingClaimB, RefundClaimStateQueued, 2},
		{fundingClaimC, RefundClaimStateAwaitingFunding, 1},
	}
	var got []fundingClaimStateRow
	for rows.Next() {
		var item fundingClaimStateRow
		if err := rows.Scan(&item.reference, &item.state, &item.revision); err != nil {
			t.Fatal(err)
		}
		got = append(got, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if !slices.Equal(got, want) {
		t.Fatalf("claims = %+v, want %+v", got, want)
	}
	var fundings, lines, queued int
	err = st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.refund_funding),
		(SELECT count(*) FROM payments.refund_funding_claim),
		(SELECT count(*) FROM payments.refund_claim WHERE state=$1)`, RefundClaimStateQueued).
		Scan(&fundings, &lines, &queued)
	if err != nil || fundings != 1 || lines != 2 || queued != 2 {
		t.Fatalf("funding rows = %d lines = %d queued = %d, %v", fundings, lines, queued, err)
	}
}

func assertFundingHistory(t *testing.T, st *Store) {
	t.Helper()
	var recorded, queued int
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM history_record WHERE target_kind=$1 AND action=$2),
		(SELECT count(*) FROM history_record WHERE target_kind=$3 AND action=$4)`,
		refundFundingTargetKind, refundFundingRecorded, refundClaimKind, refundClaimQueuedAction).
		Scan(&recorded, &queued)
	if err != nil || recorded != 1 || queued != 2 {
		t.Fatalf("history recorded = %d queued = %d, %v", recorded, queued, err)
	}
}

func assertFundingListed(t *testing.T, handler http.Handler, officer auth.Principal, want RefundFunding) {
	t.Helper()
	rec := payoutHTTP(t, handler, officer, http.MethodGet, RefundFundingsPath, "")
	if rec.Code != http.StatusOK || rec.Header().Get(refundCacheControl) != refundCacheControlNoStore {
		t.Fatalf("list fundings = %d %s", rec.Code, rec.Body)
	}
	var list []RefundFunding
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list) != 1 {
		t.Fatalf("list fundings = %s, %v", rec.Body, err)
	}
	if list[0].Reference != want.Reference || list[0].Total != want.Total ||
		!slices.Equal(list[0].Claims, want.Claims) || list[0].RecordedBy != want.RecordedBy {
		t.Fatalf("listed funding = %+v, want %+v", list[0], want)
	}
}

func assertClaimListStates(t *testing.T, st *Store, pack *countrypack.Pack, c clock.Clock) {
	t.Helper()
	pending := refundClaimSummaries(t, st, pack, c, fundingTaxpayerC)
	if len(pending) != 1 || pending[0].Reference != fundingClaimC ||
		pending[0].State != RefundClaimStateAwaitingFunding || pending[0].AgeDays != 2 {
		t.Fatalf("pending claim = %+v", pending)
	}
	queued := refundClaimSummaries(t, st, pack, c, fundingTaxpayerA)
	if len(queued) != 1 || queued[0].Reference != fundingClaimA ||
		queued[0].State != RefundClaimStateQueued || queued[0].AgeDays != 2 {
		t.Fatalf("queued claim = %+v", queued)
	}
}

func refundClaimSummaries(t *testing.T, st *Store, pack *countrypack.Pack, c clock.Clock,
	taxpayer string,
) []RefundClaimSummary {
	t.Helper()
	registry := &payoutTestRegistry{owner: domain.PrincipalID(fundingTestPayer)}
	ledger := refundLedger(pack.Currency)
	ledger.refundLedger = RefundLedger{}
	handler := NewRefundClaimHandler(st, pack, c, registry, ledger)
	owner := auth.Principal{ID: domain.PrincipalID(fundingTestPayer), Roles: []auth.Role{auth.RoleApplicant}}
	rec := payoutHTTP(t, handler, owner, http.MethodGet, refundListPath(taxpayer), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("claim list %s = %d %s", taxpayer, rec.Code, rec.Body)
	}
	var items []RefundClaimSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	return items
}

func TestRefundFundingRefusesMakerOrApproverAsFunder(t *testing.T) {
	t.Parallel()
	dualApprover := auth.Principal{ID: "dual-approver",
		Roles: []auth.Role{RoleRefundApprover, fundingTestTreasuryRole}}
	dualMaker := auth.Principal{ID: "dual-maker",
		Roles: []auth.Role{RoleRefundOfficer, fundingTestTreasuryRole}}
	for _, tc := range []struct {
		name                    string
		maker, approver, funder auth.Principal
	}{
		{"approver funds", refundOfficer("maker-1"), dualApprover, dualApprover},
		{"maker funds", dualMaker, refundApprover("approver-2"), dualMaker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			claim, rt := awaitingFundingRefundClaim(t, tc.maker, tc.approver)
			handler := NewRefundFundingHandler(NewRefundFundingService(RefundFundingDeps{
				Store: rt.store, Pack: rt.pack, Clock: rt.clock,
			}))
			rec := payoutHTTP(t, handler, tc.funder, http.MethodPost, RefundFundingsPath,
				fmt.Sprintf(`{"claims":[%q]}`, claim.Reference))
			if rec.Code != http.StatusForbidden ||
				!strings.Contains(rec.Body.String(), string(domain.ReasonApproverIsFunder)) {
				t.Fatalf("funder refusal = %d %s", rec.Code, rec.Body)
			}
			if read := rt.readClaim(t, refundOfficer("reader"), claim.Reference); read.State != RefundClaimStateAwaitingFunding {
				t.Fatalf("claim after refusal = %+v", read)
			}
		})
	}
}

func awaitingFundingRefundClaim(t *testing.T, maker, approver auth.Principal) (RefundClaim, *refundApprovalRuntime) {
	t.Helper()
	rt := newRefundApprovalRuntime(t, refundApprovalTestAmount, false)
	claim := rt.reserve(t, rt.open(t, payoutOwner(), refundApprovalTestAmount))
	rt.recommend(t, maker, claim.Reference, refundRecommendationWhy)
	approved := rt.decide(t, approver, claim.Reference,
		RefundDecisionRequest{Decision: RefundDecisionApprove, Rationale: refundApprovalReason})
	ready := answerTestEvent(RefundReadyAction, "ready-funding",
		strings.Replace(readyJSON, readyReference, approved.Reference, 1))
	ready.Subject = approved.Reference
	if err := rt.consumer.Consume(t.Context(), ready); err != nil {
		t.Fatalf("refund ready: %v", err)
	}
	awaiting := rt.readClaim(t, refundOfficer("reader"), approved.Reference)
	if awaiting.State != RefundClaimStateAwaitingFunding {
		t.Fatalf("claim awaiting funding = %+v", awaiting)
	}
	return awaiting, rt
}

func TestRefundFundingHandlerValidatesRequestsAndRoles(t *testing.T) {
	t.Parallel()
	st, pack, c, payout := fundingTestRuntime(t)
	seedFundingClaim(t, st, pack, fundingClaimSeed{Reference: fundingClaimA, Taxpayer: fundingTaxpayerA,
		Payout: payout.Reference, Minor: 10000, CreatedAt: c.Now()})
	seedSubmittedClaim(t, st, pack, fundingOtherClaim, fundingTaxpayerB, payout.Reference, c.Now())
	handler := NewRefundFundingHandler(NewRefundFundingService(RefundFundingDeps{Store: st, Pack: pack, Clock: c}))
	officer := fundingOfficer("treasury-2")
	empty := payoutHTTP(t, handler, officer, http.MethodGet, RefundFundingsPath, "")
	if empty.Code != http.StatusOK || strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Fatalf("empty list = %d %s", empty.Code, empty.Body)
	}
	for _, tc := range []struct {
		name, body, pointer, reason string
	}{
		{"no claims", `{}`, "/claims", "claims_required"},
		{"blank claim", fmt.Sprintf(`{"claims":[" ","%s"]}`, fundingClaimA), fundingTestClaimPointer, "claim_required"},
		{"duplicate claim", fmt.Sprintf(`{"claims":["%s","%s"]}`, fundingClaimA, fundingClaimA),
			"/claims/1", "claim_duplicated"},
		{"unknown claim", `{"claims":["RFC-MISSING"]}`, fundingTestClaimPointer, "claim_not_queued"},
		{"not awaiting", fmt.Sprintf(`{"claims":["%s"]}`, fundingOtherClaim), fundingTestClaimPointer, "claim_not_queued"},
		{"total mismatch", fmt.Sprintf(`{"claims":["%s"],"total":"999.00"}`, fundingClaimA),
			"/total", "total_mismatch"},
		{"invalid total", fmt.Sprintf(`{"claims":["%s"],"total":"0.00"}`, fundingClaimA),
			"/total", "invalid_amount"},
	} {
		rec := payoutHTTP(t, handler, officer, http.MethodPost, RefundFundingsPath, tc.body)
		if rec.Code != http.StatusUnprocessableEntity ||
			!strings.Contains(rec.Body.String(), `"pointer":"`+tc.pointer+`"`) ||
			!strings.Contains(rec.Body.String(), tc.reason) {
			t.Errorf("%s: response = %d %s", tc.name, rec.Code, rec.Body)
		}
	}
	refused := payoutHTTP(t, handler,
		auth.Principal{ID: "refund-officer", Roles: []auth.Role{RoleRefundOfficer}},
		http.MethodPost, RefundFundingsPath, fmt.Sprintf(`{"claims":[%q]}`, fundingClaimA))
	if refused.Code != http.StatusForbidden ||
		!strings.Contains(refused.Body.String(), string(domain.ReasonRoleMissing)) {
		t.Fatalf("role refusal = %d %s", refused.Code, refused.Body)
	}
	if rec := payoutHTTP(t, handler, officer, http.MethodPost, RefundFundingsPath, "{"); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON = %d %s", rec.Code, rec.Body)
	}
}

func TestRefundFundingHandlerGuardsMethodsAndWiring(t *testing.T) {
	t.Parallel()
	handler := NewRefundFundingHandler(nil)
	officer := fundingOfficer("treasury-3")
	if rec := payoutHTTP(t, handler, auth.Principal{}, http.MethodGet, RefundFundingsPath, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d %s", rec.Code, rec.Body)
	}
	if rec := payoutHTTP(t, handler, officer, http.MethodGet, RefundFundingsPath, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired = %d %s", rec.Code, rec.Body)
	}
	rec := payoutHTTP(t, handler, officer, http.MethodPut, RefundFundingsPath, "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("method = %d %s allow=%q", rec.Code, rec.Body, rec.Header().Get("Allow"))
	}
}

func TestRefundFundingServiceRequiresWiringAndActor(t *testing.T) {
	t.Parallel()
	svc := NewRefundFundingService(RefundFundingDeps{})
	if _, err := svc.Record(t.Context(), fundingOfficer(fundingTestActorID), "req",
		RefundFundingRequest{Claims: []string{fundingClaimA}}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unwired record = %v", err)
	}
	if _, err := svc.List(t.Context(), fundingOfficer(fundingTestActorID)); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unwired list = %v", err)
	}
	st, pack, c, _ := fundingTestRuntime(t)
	wired := NewRefundFundingService(RefundFundingDeps{Store: st, Pack: pack, Clock: c})
	if _, err := wired.Record(t.Context(), auth.Principal{}, "req",
		RefundFundingRequest{Claims: []string{fundingClaimA}}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("missing actor record = %v", err)
	}
	if _, err := wired.List(t.Context(), auth.Principal{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("missing actor list = %v", err)
	}
	if !wired.permitted(fundingOfficer(fundingTestActorID)) ||
		svc.permitted(fundingOfficer(fundingTestActorID)) {
		t.Fatal("permission check disagreed with the pack")
	}
}

func TestRefundFundingStoreErrorsPropagate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sentinel := errors.New("funding store failed")
	minor := int64(100)
	claim := RefundClaim{Reference: fundingClaimA, residualMinor: &minor}
	if _, err := lockFundingClaims(ctx, riskFailTx{queryRowErr: sentinel},
		[]string{fundingClaimA}); !errors.Is(err, sentinel) {
		t.Fatalf("lock claims = %v", err)
	}
	missing, err := lockFundingClaims(ctx, riskFailTx{queryRowErr: domain.ErrNotFound},
		[]string{fundingClaimA})
	if err != nil || missing[fundingClaimA].Reference != "" {
		t.Fatalf("missing claim = %+v, %v", missing, err)
	}
	if _, err := actorDecidedRefundClaim(ctx, riskFailTx{queryRowErr: sentinel}, fundingTestActorID,
		[]string{fundingClaimA}); !errors.Is(err, sentinel) {
		t.Fatalf("decided claim = %v", err)
	}
	if conflict, err := actorDecidedRefundClaim(ctx, riskFailTx{}, fundingTestActorID,
		[]string{fundingClaimA}); err != nil || conflict {
		t.Fatalf("clear actor = %t, %v", conflict, err)
	}
	if _, err := insertRefundFunding(ctx, riskFailTx{queryRowErr: sentinel},
		storedRefundFunding{}); !errors.Is(err, sentinel) {
		t.Fatalf("insert funding = %v", err)
	}
	if err := insertRefundFundingClaims(ctx, riskFailTx{execErr: sentinel}, fundingTestReference,
		[]RefundClaim{claim}); !errors.Is(err, sentinel) {
		t.Fatalf("insert funding lines = %v", err)
	}
	if err := insertRefundFundingClaims(ctx, riskFailTx{execErr: sentinel}, fundingTestReference, nil); err != nil {
		t.Fatalf("empty funding lines = %v", err)
	}
	if _, err := queueFundedClaim(ctx, riskFailTx{execErr: sentinel}, claim); !errors.Is(err, sentinel) {
		t.Fatalf("queue claim error = %v", err)
	}
	if _, err := queueFundedClaim(ctx, riskFailTx{}, claim); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("queue claim conflict = %v", err)
	}
	if _, err := listRefundFundings(ctx, riskFailTx{queryErr: sentinel}); !errors.Is(err, sentinel) {
		t.Fatalf("list fundings = %v", err)
	}
}

func TestRefundFundingRecordTxPropagatesLockError(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	svc := NewRefundFundingService(RefundFundingDeps{Pack: pack, Clock: c})
	sentinel := errors.New("funding lock failed")
	if _, err := svc.recordTx(t.Context(), riskFailTx{queryRowErr: sentinel},
		fundingOfficer(fundingTestActorID), "req",
		refundFundingInput{claims: []string{fundingClaimA}}); !errors.Is(err, sentinel) {
		t.Fatalf("record tx = %v", err)
	}
}

func TestRefundFundingListRefusesStoredRowWithoutClaims(t *testing.T) {
	t.Parallel()
	st, pack, c, _ := fundingTestRuntime(t)
	if _, err := st.Exec(t.Context(), `INSERT INTO payments.refund_funding
		(reference,total_minor,currency,fractional_digits,recorded_by,recorded_at)
		VALUES ($1,1000,$2,$3,$4,$5)`,
		fundingTestReference, pack.Currency, pack.FractionalDigits,
		fundingTestActorID, c.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	svc := NewRefundFundingService(RefundFundingDeps{Store: st, Pack: pack, Clock: c})
	if _, err := svc.List(t.Context(), fundingOfficer(fundingTestActorID)); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("list empty funding = %v", err)
	}
}
