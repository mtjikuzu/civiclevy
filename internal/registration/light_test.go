package registration

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestPassRangeIsDisjointAndBounded(t *testing.T) {
	t.Parallel()
	pack, err := countrypack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		serial int64
		want   string
	}{{0, ""}, {1, "TEMP00000001"}, {5, "TEMP00000005"}, {99999999, "TEMP99999999"}, {100000000, ""}} {
		id, err := passIdentifier(pack, tc.serial)
		if id != tc.want || (tc.want == "" && !errors.Is(err, ErrPassRange)) || (tc.want != "" && (err != nil || pack.TINRule().ValidTIN(id))) {
			t.Fatalf("serial %d: %s %v", tc.serial, id, err)
		}
	}
}

func TestR10aNonResidentPassportMustCoverLastDayAtApproval(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	req := lightEntry()
	req["pass_reason"] = "non_resident"
	p := req["profile"].(map[string]any)
	p["residence_status"] = "non_resident"
	p["residence_country"] = "AWAY"
	p["identity"] = map[string]any{"document_kind": "passport", "issuing_country": "AWAY", "document_number": "AB123456", "document_expiry": "2027-01-13"}
	rec := s.request(t, tokenOwner, http.MethodPost, lightPath, mustJSON(t, req), "")
	assertStatus(t, rec, http.StatusOK)
	ref := decodeApp(t, rec).Reference
	s.svc.clock = clock.NewFixedClock(fixedInstant.AddDate(0, 0, 1))
	denied := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), "")
	assertStatus(t, denied, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, denied).Errors, "/profile/identity/document_expiry"); !ok || issue.Reason != "insufficient_validity" {
		t.Fatal(denied.Body.String())
	}
	assertNoIssuance(t, s)
}

func TestR10aNonResidentOrganisationCannotSelfReviewOrRenew(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	p := validOrganisation()
	delete(p, "annual_turnover")
	delete(p, "employee_count")
	delete(p, "expected_refund")
	p["residence_status"] = "non_resident"
	p["residence_country"] = "AWAY"
	p["incorporation_country"] = "AWAY"
	body := mustJSON(t, map[string]any{"kind": "organisation", "profile": p, "pass_reason": "non_resident"})
	rec := s.request(t, tokenMakerCheckerA, http.MethodPost, lightPath, body, "")
	assertStatus(t, rec, http.StatusOK)
	path := approvePath(decodeApp(t, rec).Reference)
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, path, approveBody(t, 1), ""), http.StatusForbidden)
	assertNoIssuance(t, s)
	approved := s.request(t, tokenCheckerA, http.MethodPost, path, approveBody(t, 1), "approve-light")
	assertStatus(t, approved, http.StatusOK)
	if p := decodeApp(t, approved).Pass; p == nil || p.Reason != "non_resident" || p.State != passLive {
		t.Fatalf("pass: %+v", p)
	}
	replay := s.request(t, tokenCheckerA, http.MethodPost, path, approveBody(t, 1), "approve-light")
	if approved.Body.String() != replay.Body.String() {
		t.Fatal("different replay")
	}
	s.svc.clock = clock.NewFixedClock(fixedInstant.AddDate(0, 0, 30))
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, lightPath, body, ""), http.StatusConflict)
	if scalarInt(t, s.store, `SELECT next_serial FROM pass_sequence`) != 2 || scalarInt(t, s.store, `SELECT count(*) FROM party_application`) != 1 {
		t.Fatal("issued twice")
	}
}

func TestR10aRejectedApplicationLeavesNoPassOrParty(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	rec := s.request(t, tokenOwner, http.MethodPost, lightPath, mustJSON(t, lightEntry()), "")
	assertStatus(t, rec, http.StatusOK)
	ref := decodeApp(t, rec).Reference
	rejected := s.request(t, tokenCheckerA, http.MethodPost, rejectPath(ref), actionBody(t, 1, "proof insufficient"), "")
	assertStatus(t, rejected, http.StatusOK)
	if decodeApp(t, rejected).State != StateRejected || scalarInt(t, s.store, `SELECT count(*) FROM registration_decision WHERE target=$1 AND action='rejected' AND reason='proof insufficient'`, ref) != 1 {
		t.Fatal("missing rejection")
	}
	assertNoIssuance(t, s)
}

func TestR10aLightDraftGateHoldBlocksIssue(t *testing.T) {
	t.Parallel()
	s := newTestServerWith(t, WithCheckGate(CheckGateFunc(func(context.Context, pgx.Tx, CheckRequest) (CheckResult, error) {
		return CheckResult{Clear: false}, nil
	})))
	draft := createDraft(t, s, tokenOwner, "individual", purposeLight, lightEntry()["profile"].(map[string]any))
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusUnprocessableEntity)
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(draft.Reference), `{"revision":1,"pass_reason":"occasional_trade"}`, "")
	assertStatus(t, rec, http.StatusOK)
	if decodeApp(t, rec).State != StateHeld {
		t.Fatal("not held")
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), approveBody(t, 1), ""), http.StatusConflict)
	assertNoIssuance(t, s)
}

func TestR10aPassHistoryFailureRollsBackSerialAndParty(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	rec := s.request(t, tokenOwner, http.MethodPost, lightPath, mustJSON(t, lightEntry()), "")
	assertStatus(t, rec, http.StatusOK)
	ref := decodeApp(t, rec).Reference
	installTriggerFailure(t, s.store, "fail_pass_history", "pass_issued")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), ""), http.StatusInternalServerError)
	assertNoIssuance(t, s)
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference=$1`, ref); got != StateSubmitted {
		t.Fatalf("state: %s", got)
	}
}

func TestPassWindowInclusiveStartExclusiveEnd(t *testing.T) {
	t.Parallel()
	p := TradingPass{Starts: "2026-12-15", Ends: "2027-01-14", State: passLive}
	start := fixedInstant.Truncate(24 * time.Hour)
	end := start.AddDate(0, 0, 30)
	if p.liveAt(start.Add(-time.Nanosecond)) || !p.liveAt(start) || !p.liveAt(end.Add(-time.Nanosecond)) || p.liveAt(end) {
		t.Fatal("incorrect validity window")
	}
}
