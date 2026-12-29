package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	borderTwentyDayAgo = "2026-11-25"
	borderOldDay       = "2026-09-11"
	borderYear2027     = 2027
	borderCustomsOne   = "customs-1"
	borderCustomsTwo   = "customs-2"
	borderSpendSmall   = "240.00"
	borderSpendLarge   = "8000.00"
	borderMissingClaim = "missing"
	borderGoodsReason  = "goods not presented"
)

type borderRuntime struct {
	store  *Store
	pack   *countrypack.Pack
	clock  clock.Clock
	claims http.Handler
	border http.Handler
}

func newBorderRuntime(t *testing.T) borderRuntime {
	t.Helper()
	st, pack, c := payoutTestRuntime(t)
	return borderRuntime{
		store: st, pack: pack, clock: c,
		claims: NewTouristClaimHandler(st, pack, c, claimRegistry{}),
		border: NewBorderCheckHandler(st, pack, c),
	}
}

func (rt borderRuntime) issue(t *testing.T, number, day, spend string) TouristClaim {
	t.Helper()
	body := fmt.Sprintf(`{"traveller_document":"TRAVEL-1234","planned_departure":"2026-12-20","payout_mode":"card",
		"invoices":[{"seller_registration":"VAT-SHOP","invoice_number":%q,"invoice_day":%q,"spend":%q,"vat":"0.00"}]}`,
		number, day, spend)
	rec := payoutHTTP(t, rt.claims, claimOperator("issuer"), http.MethodPost, TouristClaimsPath, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("issue claim = %d %s", rec.Code, rec.Body)
	}
	var claim TouristClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &claim); err != nil {
		t.Fatalf("decode issued claim: %v", err)
	}
	return claim
}

func exitCheckPath(claim string) string {
	return TouristClaimsPath + "/" + claim + "/exit-checks"
}

func inspectionPath(claim string) string {
	return TouristClaimsPath + "/" + claim + "/inspection"
}

func exitCheckBody(t *testing.T, code, rule string) string {
	t.Helper()
	data, err := json.Marshal(TouristExitCheckRequest{VerificationCode: code, ResidencyRule: rule})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func inspectionBody(t *testing.T, req TouristInspectionRequest) string {
	t.Helper()
	data, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (rt borderRuntime) checkExit(t *testing.T, actor auth.Principal, claim, code, rule string) *httptest.ResponseRecorder {
	t.Helper()
	return payoutHTTP(t, rt.border, actor, http.MethodPost, exitCheckPath(claim),
		exitCheckBody(t, code, rule))
}

func (rt borderRuntime) inspect(t *testing.T, actor auth.Principal, claim string,
	req TouristInspectionRequest,
) *httptest.ResponseRecorder {
	t.Helper()
	return payoutHTTP(t, rt.border, actor, http.MethodPost, inspectionPath(claim), inspectionBody(t, req))
}

func decodeClaimResponse(t *testing.T, rec *httptest.ResponseRecorder) TouristClaim {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("response = %d %s; want %d", rec.Code, rec.Body, http.StatusOK)
	}
	var claim TouristClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &claim); err != nil {
		t.Fatalf("decode claim: %v", err)
	}
	return claim
}

func readStoredClaim(t *testing.T, st *Store, reference string) storedTouristClaim {
	t.Helper()
	row, err := scanStoredTouristClaim(st.QueryRow(t.Context(),
		`SELECT `+touristClaimColumns+` FROM payments.tourist_claim WHERE reference = $1`, reference))
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func readStoredBorderCheck(t *testing.T, st *Store, claim string) storedBorderCheck {
	t.Helper()
	row, err := scanBorderCheck(st.QueryRow(t.Context(),
		`SELECT `+borderCheckColumns+` FROM payments.border_check WHERE claim = $1`, claim))
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func assertStoredClaim(t *testing.T, st *Store, reference, state, reason string, revision int) {
	t.Helper()
	row := readStoredClaim(t, st, reference)
	if row.State != state || row.Reason != reason || row.Revision != revision {
		t.Fatalf("stored claim = %+v, want %s/%q/%d", row, state, reason, revision)
	}
}

func assertBorderCheckState(t *testing.T, st *Store, claim, state, reason string) storedBorderCheck {
	t.Helper()
	check := readStoredBorderCheck(t, st, claim)
	if check.State != state || check.Reason != reason {
		t.Fatalf("border check = %+v, want %s/%q", check, state, reason)
	}
	return check
}

func assertClaimHistory(t *testing.T, st *Store, reference string, actions ...string) {
	t.Helper()
	rows, err := st.Query(t.Context(), `SELECT action FROM history_record
		WHERE target = $1 AND target_kind = 'tourist_claim' ORDER BY id`, reference)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var action string
		if err := rows.Scan(&action); err != nil {
			t.Fatal(err)
		}
		got = append(got, action)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, action := range actions {
		if !slices.Contains(got, action) {
			t.Fatalf("history for %s = %v, missing %s", reference, got, action)
		}
	}
}

func TestBorderExitCheckStampsUnderInspectionValue(t *testing.T) {
	t.Parallel()
	rt := newBorderRuntime(t)
	claim := rt.issue(t, "A-1", borderTwentyDayAgo, borderSpendSmall)
	rec := rt.checkExit(t, borderOfficer(borderCustomsOne), claim.Reference, claim.VerificationCode, borderTestRule)
	view := decodeClaimResponse(t, rec)
	if view.State != TouristClaimStateExitValidated || view.Reason != "" || view.Revision != 3 {
		t.Fatalf("exit check view = %+v", view)
	}
	if strings.Contains(rec.Body.String(), "verification_code") ||
		strings.Contains(rec.Body.String(), "TRAVEL-1234") {
		t.Fatalf("exit check leaked protected fields: %s", rec.Body)
	}
	assertStoredClaim(t, rt.store, claim.Reference, TouristClaimStateExitValidated, "", 3)
	check := assertBorderCheckState(t, rt.store, claim.Reference, TouristClaimStateExitValidated, "")
	if check.Officer != borderCustomsOne || check.ResidencyRule != borderTestRule ||
		check.DecidedAt == nil || check.InspectionOfficer != "" || check.Revision != 1 {
		t.Fatalf("border check = %+v", check)
	}
	assertClaimHistory(t, rt.store, claim.Reference, TouristClaimIssuedAction,
		touristClaimAtBorderAction, touristClaimExitCheckedAction)
	assertPayoutHTTPProblem(t, rt.border, borderOfficer(borderCustomsTwo), payoutHTTPProblemCase{
		method: http.MethodPost, path: exitCheckPath(claim.Reference),
		body:   exitCheckBody(t, claim.VerificationCode, borderTestRule),
		status: http.StatusConflict, reason: string(domain.ReasonInvalidState),
	})
	if count := borderCheckCount(t, rt.store, claim.Reference); count != 1 {
		t.Fatalf("border checks after repeated check = %d", count)
	}
}

func TestBorderExitCheckPlacesHighValueClaimInInspection(t *testing.T) {
	t.Parallel()
	rt := newBorderRuntime(t)
	claim := rt.issue(t, "B-1", borderTwentyDayAgo, borderSpendLarge)
	view := decodeClaimResponse(t,
		rt.checkExit(t, borderOfficer(borderCustomsOne), claim.Reference, claim.VerificationCode, borderTestRule))
	if view.State != TouristClaimStateInspectionRequired || view.Revision != 3 {
		t.Fatalf("high value view = %+v", view)
	}
	check := assertBorderCheckState(t, rt.store, claim.Reference, TouristClaimStateInspectionRequired, "")
	if check.DecidedAt != nil {
		t.Fatalf("pending border check decided_at = %v", check.DecidedAt)
	}
	assertPayoutHTTPProblem(t, rt.border, borderOfficer(borderCustomsTwo), payoutHTTPProblemCase{
		method: http.MethodPost, path: exitCheckPath(claim.Reference),
		body:   exitCheckBody(t, claim.VerificationCode, borderTestRule),
		status: http.StatusConflict, reason: string(domain.ReasonInspectionPending),
	})
	assertStoredClaim(t, rt.store, claim.Reference, TouristClaimStateInspectionRequired, "", 3)
	passed := decodeClaimResponse(t, rt.inspect(t, borderOfficer(borderCustomsTwo), claim.Reference,
		TouristInspectionRequest{Decision: InspectionDecisionPassed}))
	if passed.State != TouristClaimStateExitValidated || passed.Revision != 4 {
		t.Fatalf("inspected view = %+v", passed)
	}
	check = assertBorderCheckState(t, rt.store, claim.Reference, TouristClaimStateExitValidated, "")
	if check.InspectionOfficer != borderCustomsTwo || check.DecidedAt == nil || check.Revision != 2 {
		t.Fatalf("decided border check = %+v", check)
	}
	assertClaimHistory(t, rt.store, claim.Reference, touristClaimAtBorderAction,
		touristClaimExitCheckedAction, touristClaimInspectionRecordedAction)
}

func TestBorderExitCheckRejectsOutsideWindow(t *testing.T) {
	t.Parallel()
	rt := newBorderRuntime(t)
	claim := rt.issue(t, "C-1", borderOldDay, borderSpendSmall)
	assertPayoutHTTPProblem(t, rt.border, borderOfficer(borderCustomsOne), payoutHTTPProblemCase{
		method: http.MethodPost, path: exitCheckPath(claim.Reference),
		body:   exitCheckBody(t, claim.VerificationCode, borderTestRule),
		status: http.StatusConflict, reason: string(domain.ReasonDepartureOutsideWindow),
	})
	assertStoredClaim(t, rt.store, claim.Reference, TouristClaimStateRejectedBorder,
		string(domain.ReasonDepartureOutsideWindow), 3)
	check := assertBorderCheckState(t, rt.store, claim.Reference, TouristClaimStateRejectedBorder,
		string(domain.ReasonDepartureOutsideWindow))
	if check.DecidedAt == nil {
		t.Fatalf("rejected border check has no decided_at: %+v", check)
	}
	rec := payoutHTTP(t, rt.claims, claimOperator("reviewer"), http.MethodGet,
		TouristClaimsPath+"/"+claim.Reference, "")
	read := decodeClaimResponse(t, rec)
	if read.State != TouristClaimStateRejectedBorder || read.Reason != string(domain.ReasonDepartureOutsideWindow) {
		t.Fatalf("rejected claim read = %+v", read)
	}
}

func TestBorderExitCheckRejectsFailedResidency(t *testing.T) {
	t.Parallel()
	rt := newBorderRuntime(t)
	claim := rt.issue(t, "D-1", borderTwentyDayAgo, borderSpendSmall)
	assertPayoutHTTPProblem(t, rt.border, borderOfficer(borderCustomsOne), payoutHTTPProblemCase{
		method: http.MethodPost, path: exitCheckPath(claim.Reference),
		body:   exitCheckBody(t, claim.VerificationCode, "resident"),
		status: http.StatusConflict, reason: string(domain.ReasonResidencyRuleFailed),
	})
	assertStoredClaim(t, rt.store, claim.Reference, TouristClaimStateRejectedBorder,
		string(domain.ReasonResidencyRuleFailed), 3)
	assertBorderCheckState(t, rt.store, claim.Reference, TouristClaimStateRejectedBorder,
		string(domain.ReasonResidencyRuleFailed))
}

func TestBorderExitCheckRefusesBadCodeAndMissingFields(t *testing.T) {
	t.Parallel()
	rt := newBorderRuntime(t)
	claim := rt.issue(t, "E-1", borderTwentyDayAgo, borderSpendSmall)
	rec := rt.checkExit(t, borderOfficer(borderCustomsOne), claim.Reference, "WRONG", borderTestRule)
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil ||
		rec.Code != http.StatusUnprocessableEntity || len(problem.Errors) != 1 ||
		problem.Errors[0].Pointer != verificationCodePointer ||
		problem.Errors[0].Reason != reasonVerificationCodeError {
		t.Fatalf("bad code = %d %s", rec.Code, rec.Body)
	}
	assertStoredClaim(t, rt.store, claim.Reference, TouristClaimStateIssued, "", 1)
	if count := borderCheckCount(t, rt.store, claim.Reference); count != 0 {
		t.Fatalf("border checks after bad code = %d", count)
	}
	rec = rt.checkExit(t, borderOfficer(borderCustomsOne), claim.Reference, claim.VerificationCode, " ")
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil ||
		rec.Code != http.StatusUnprocessableEntity || len(problem.Errors) != 1 ||
		problem.Errors[0].Pointer != residencyRulePointer ||
		problem.Errors[0].Reason != fieldReasonMissing {
		t.Fatalf("missing residency = %d %s", rec.Code, rec.Body)
	}
}

func borderCheckCount(t *testing.T, st *Store, claim string) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM payments.border_check WHERE claim = $1`, claim).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestBorderExitCheckRefusesOperatorAndOtherRoles(t *testing.T) {
	t.Parallel()
	rt := newBorderRuntime(t)
	claim := rt.issue(t, "F-1", borderTwentyDayAgo, borderSpendSmall)
	for _, path := range []string{exitCheckPath(claim.Reference), inspectionPath(claim.Reference)} {
		assertPayoutHTTPProblem(t, rt.border, claimOperator("operator"), payoutHTTPProblemCase{
			method: http.MethodPost, path: path, body: "{}",
			status: http.StatusForbidden, reason: string(domain.ReasonOperatorCannotValidate),
		})
	}
	officer := auth.Principal{ID: "payments-officer", Roles: []auth.Role{RolePaymentsOfficer}}
	assertPayoutHTTPProblem(t, rt.border, officer, payoutHTTPProblemCase{
		method: http.MethodPost, path: exitCheckPath(claim.Reference),
		body:   exitCheckBody(t, claim.VerificationCode, borderTestRule),
		status: http.StatusForbidden, reason: string(domain.ReasonRoleMissing),
	})
	assertPayoutHTTPProblem(t, rt.border, borderOfficer(borderCustomsOne), payoutHTTPProblemCase{
		method: http.MethodPost, path: exitCheckPath(borderMissingClaim),
		body: exitCheckBody(t, borderTestCode, borderTestRule), status: http.StatusNotFound,
	})
	rec := payoutHTTP(t, rt.border, borderOfficer(borderCustomsOne), http.MethodPost,
		exitCheckPath(claim.Reference), "{")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json exit check = %d", rec.Code)
	}
}

func TestBorderInspectionRejectsWithReason(t *testing.T) {
	t.Parallel()
	rt := newBorderRuntime(t)
	claim := rt.issue(t, "G-1", borderTwentyDayAgo, borderSpendLarge)
	rt.checkExit(t, borderOfficer(borderCustomsOne), claim.Reference, claim.VerificationCode, borderTestRule)
	rec := rt.inspect(t, borderOfficer(borderCustomsTwo), claim.Reference,
		TouristInspectionRequest{Decision: InspectionDecisionRejected, Reason: " " + borderGoodsReason + " "})
	view := decodeClaimResponse(t, rec)
	if view.State != TouristClaimStateRejectedBorder || view.Reason != borderGoodsReason {
		t.Fatalf("rejected inspection view = %+v", view)
	}
	assertStoredClaim(t, rt.store, claim.Reference, TouristClaimStateRejectedBorder, borderGoodsReason, 4)
	check := assertBorderCheckState(t, rt.store, claim.Reference, TouristClaimStateRejectedBorder, borderGoodsReason)
	if check.InspectionOfficer != borderCustomsTwo || check.Revision != 2 || check.DecidedAt == nil {
		t.Fatalf("rejected inspection check = %+v", check)
	}
	assertPayoutHTTPProblem(t, rt.border, borderOfficer(borderCustomsTwo), payoutHTTPProblemCase{
		method: http.MethodPost, path: inspectionPath(claim.Reference),
		body:   inspectionBody(t, TouristInspectionRequest{Decision: InspectionDecisionPassed}),
		status: http.StatusConflict, reason: string(domain.ReasonInvalidState),
	})
}

func TestBorderInspectionRefusalsAndValidation(t *testing.T) {
	t.Parallel()
	rt := newBorderRuntime(t)
	claim := rt.issue(t, "H-1", borderTwentyDayAgo, borderSpendLarge)
	assertPayoutHTTPProblem(t, rt.border, borderOfficer(borderCustomsOne), payoutHTTPProblemCase{
		method: http.MethodPost, path: inspectionPath(claim.Reference),
		body:   inspectionBody(t, TouristInspectionRequest{Decision: InspectionDecisionPassed}),
		status: http.StatusConflict, reason: string(domain.ReasonInvalidState),
	})
	rt.checkExit(t, borderOfficer(borderCustomsOne), claim.Reference, claim.VerificationCode, borderTestRule)
	assertPayoutHTTPProblem(t, rt.border, borderOfficer(borderCustomsOne), payoutHTTPProblemCase{
		method: http.MethodPost, path: inspectionPath(claim.Reference),
		body:   inspectionBody(t, TouristInspectionRequest{Decision: "maybe"}),
		status: http.StatusUnprocessableEntity, reason: fieldReasonInvalid,
	})
	assertPayoutHTTPProblem(t, rt.border, borderOfficer(borderCustomsOne), payoutHTTPProblemCase{
		method: http.MethodPost, path: inspectionPath(claim.Reference),
		body:   inspectionBody(t, TouristInspectionRequest{Decision: InspectionDecisionRejected}),
		status: http.StatusUnprocessableEntity, reason: fieldReasonMissing,
	})
	assertPayoutHTTPProblem(t, rt.border, borderOfficer(borderCustomsOne), payoutHTTPProblemCase{
		method: http.MethodPost, path: inspectionPath(borderMissingClaim),
		body:   inspectionBody(t, TouristInspectionRequest{Decision: InspectionDecisionPassed}),
		status: http.StatusNotFound,
	})
	rec := payoutHTTP(t, rt.border, borderOfficer(borderCustomsOne), http.MethodPost,
		inspectionPath(claim.Reference), "{")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad json inspection = %d", rec.Code)
	}
	rec = payoutHTTP(t, rt.border, borderOfficer(borderCustomsOne), http.MethodGet,
		inspectionPath(claim.Reference), "")
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("get inspection = %d", rec.Code)
	}
}

func TestBorderCheckStoreGuards(t *testing.T) {
	t.Parallel()
	rt := newBorderRuntime(t)
	claim := rt.issue(t, "K-1", borderTwentyDayAgo, borderSpendSmall)
	other := rt.issue(t, "K-2", borderTwentyDayAgo, borderSpendSmall)
	now := rt.clock.Now().UTC()
	err := rt.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		row, err := lockTouristClaim(ctx, tx, claim.Reference)
		if err != nil {
			return err
		}
		if _, err := updateTouristClaim(ctx, tx, row, TouristClaimStateExitValidated, ""); conflictReason(err) != domain.ReasonInvalidState {
			return fmt.Errorf("invalid move error = %w", err)
		}
		stale := row
		stale.Revision++
		if _, err := updateTouristClaim(ctx, tx, stale, TouristClaimStateAtBorder, ""); conflictReason(err) != domain.ReasonStaleRevision {
			return fmt.Errorf("stale claim update error = %w", err)
		}
		if _, err := lockBorderCheck(ctx, tx, claim.Reference); !errors.Is(err, domain.ErrNotFound) {
			return fmt.Errorf("missing border check error = %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.store.Exec(t.Context(),
		`UPDATE payments.tourist_claim SET state = $2 WHERE reference = $1`,
		other.Reference, TouristClaimStateInspectionRequired); err != nil {
		t.Fatal(err)
	}
	assertPayoutHTTPProblem(t, rt.border, borderOfficer(borderCustomsOne), payoutHTTPProblemCase{
		method: http.MethodPost, path: inspectionPath(other.Reference),
		body:   inspectionBody(t, TouristInspectionRequest{Decision: InspectionDecisionPassed}),
		status: http.StatusNotFound,
	})
	err = rt.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return insertBorderCheck(ctx, tx, storedBorderCheck{
			Reference: "bordercheck-guard", Claim: other.Reference, Officer: "officer",
			ResidencyRule: borderTestRule, State: TouristClaimStateExitValidated,
			OpenedAt: now, DecidedAt: &now, Revision: 1,
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	assertPayoutHTTPProblem(t, rt.border, borderOfficer(borderCustomsOne), payoutHTTPProblemCase{
		method: http.MethodPost, path: inspectionPath(other.Reference),
		body:   inspectionBody(t, TouristInspectionRequest{Decision: InspectionDecisionPassed}),
		status: http.StatusConflict, reason: string(domain.ReasonInvalidState),
	})
	err = rt.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		check, err := lockBorderCheck(ctx, tx, other.Reference)
		if err != nil {
			return err
		}
		stale := check
		stale.Revision++
		if err := decideBorderCheck(ctx, tx, stale, TouristClaimStateExitValidated, "", "officer", now); conflictReason(err) != domain.ReasonStaleRevision {
			return fmt.Errorf("stale border check update error = %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTouristExpiryExpiresPastWindowClaims(t *testing.T) {
	t.Parallel()
	rt := newBorderRuntime(t)
	validated := rt.issue(t, "J-1", "2026-11-01", borderSpendSmall)
	rt.checkExit(t, borderOfficer(borderCustomsOne), validated.Reference, validated.VerificationCode, borderTestRule)
	issued := rt.issue(t, "J-2", borderOldDay, borderSpendSmall)
	inspected := rt.issue(t, "J-3", "2026-10-01", borderSpendLarge)
	rt.checkExit(t, borderOfficer(borderCustomsOne), inspected.Reference, inspected.VerificationCode, borderTestRule)
	rejected := rt.issue(t, "J-4", borderOldDay, borderSpendSmall)
	rt.checkExit(t, borderOfficer(borderCustomsOne), rejected.Reference, rejected.VerificationCode, borderTestRule)
	fresh := rt.issue(t, "J-5", "2026-12-14", borderSpendSmall)

	job := TouristExpiry{Store: rt.store, Pack: rt.pack,
		Clock: clock.NewFixedClock(time.Date(borderYear2027, 2, 20, 12, 0, 0, 0, time.UTC))}
	if err := job.RunDaily(t.Context(), "tourist-expiry-1"); err != nil {
		t.Fatal(err)
	}
	assertStoredClaim(t, rt.store, validated.Reference, TouristClaimStateExitValidated, "", 3)
	assertStoredClaim(t, rt.store, issued.Reference, TouristClaimStateExpired, "", 2)
	assertStoredClaim(t, rt.store, inspected.Reference, TouristClaimStateExpired, "", 4)
	assertBorderCheckState(t, rt.store, inspected.Reference, TouristClaimStateExpired, "")
	assertStoredClaim(t, rt.store, rejected.Reference, TouristClaimStateRejectedBorder,
		string(domain.ReasonDepartureOutsideWindow), 3)
	assertStoredClaim(t, rt.store, fresh.Reference, TouristClaimStateIssued, "", 1)
	assertClaimHistory(t, rt.store, issued.Reference, touristClaimExpiredAction)
	if err := job.RunDaily(t.Context(), "tourist-expiry-2"); err != nil {
		t.Fatal(err)
	}
	assertStoredClaim(t, rt.store, issued.Reference, TouristClaimStateExpired, "", 2)
	assertStoredClaim(t, rt.store, inspected.Reference, TouristClaimStateExpired, "", 4)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := job.RunDaily(cancelled, "tourist-expiry-cancelled"); err == nil {
		t.Fatal("cancelled expiry run succeeded")
	}
}
