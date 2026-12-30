package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const refundInformationBody = `{"description":"Supply the bank statement."}`

func refundInformationPath(claim string) string {
	return "/api/v1/refund-claims/" + claim + "/information-requests"
}

func refundInformationResponsePath(number string) string {
	return refundInformationPath(clockTestClaim) + "/" + number + "/response"
}

func readRefundClaimViaHTTP(t *testing.T, h http.Handler, actor auth.Principal, claim string) RefundClaim {
	t.Helper()
	rec := payoutHTTP(t, h, actor, http.MethodGet, "/api/v1/refund-claims/"+claim, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read claim = %d %s", rec.Code, rec.Body.String())
	}
	var view RefundClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view
}

func assertRefundInformationPaused(t *testing.T, claim RefundClaim, at time.Time) {
	t.Helper()
	if len(claim.Pauses) != 1 {
		t.Fatalf("pauses = %+v, want one", claim.Pauses)
	}
	pause := claim.Pauses[0]
	if pause.Reason != refundInformationRequestPauseReason || !pause.OpenedAt.Equal(at) || pause.ClosedAt != nil {
		t.Fatalf("open pause = %+v, want opened at %v", pause, at)
	}
	if claim.NetAgeDays != 4 {
		t.Fatalf("paused net age = %d, want 4", claim.NetAgeDays)
	}
}

func assertRefundInformationClosed(t *testing.T, claim RefundClaim, opened, closed time.Time) {
	t.Helper()
	if len(claim.Pauses) != 1 {
		t.Fatalf("pauses = %+v, want one", claim.Pauses)
	}
	pause := claim.Pauses[0]
	if !pause.OpenedAt.Equal(opened) || pause.ClosedAt == nil || !pause.ClosedAt.Equal(closed) {
		t.Fatalf("closed pause = %+v, want %v to %v", pause, opened, closed)
	}
	if claim.NetAgeDays != 6 {
		t.Fatalf("running net age = %d, want 6", claim.NetAgeDays)
	}
}

func TestRefundInformationRequestPausesClockAndAnswers(t *testing.T) {
	t.Parallel()
	f := newRefundClockFixture(t)
	h := NewRefundClaimHandler(f.store, f.pack, f.clock, payoutRegistry(), refundLedger(f.pack.Currency))
	officer := auth.Principal{ID: "reviewer", Roles: []auth.Role{RoleRefundOfficer}}
	owner := payoutOwner()
	path := refundInformationPath(clockTestClaim)
	openedAt := time.Date(2026, time.January, 5, 8, 0, 0, 0, time.UTC)
	respondedAt := time.Date(2026, time.January, 10, 9, 0, 0, 0, time.UTC)

	assertPayoutHTTPProblem(t, h, owner, payoutHTTPProblemCase{method: http.MethodPost, path: path,
		body: refundInformationBody, status: http.StatusForbidden, reason: string(domain.ReasonRoleMissing)})
	malformed := payoutHTTP(t, h, officer, http.MethodPost, path, "{")
	if malformed.Code != http.StatusBadRequest {
		t.Fatalf("malformed request body = %d %s", malformed.Code, malformed.Body.String())
	}
	blank := payoutHTTP(t, h, officer, http.MethodPost, path, `{"description":"  "}`)
	if blank.Code != http.StatusUnprocessableEntity || !strings.Contains(blank.Body.String(), "/description") ||
		!strings.Contains(blank.Body.String(), "description_required") {
		t.Fatalf("blank description = %d %s", blank.Code, blank.Body.String())
	}

	f.clock.Set(openedAt)
	rec := payoutHTTP(t, h, officer, http.MethodPost, path,
		`{"description":"  Supply the bank statement.  "}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("open request = %d %s", rec.Code, rec.Body.String())
	}
	var request RefundInformationRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &request); err != nil {
		t.Fatal(err)
	}
	if request.ClaimReference != clockTestClaim || request.Number != 1 ||
		request.State != RefundInformationRequestStateOpen ||
		request.Description != "Supply the bank statement." ||
		!request.RequestedAt.Equal(openedAt) || request.RequestedBy != "reviewer" {
		t.Fatalf("created request = %+v", request)
	}
	assertRefundClaimDecided(t, f.store)
	assertRefundInformationPausesClock(t, f, h, officer, owner, openedAt)
	assertRefundInformationSecondRequestRefused(t, f, h, officer, path)
	assertRefundInformationResponse(t, f, h, owner, respondedAt)
	assertRefundInformationReopenedAndClosed(t, f, h, officer, owner)
}

func assertRefundClaimDecided(t *testing.T, st *Store) {
	t.Helper()
	var eventType, schema, outcome, reference string
	var number int
	err := st.QueryRow(t.Context(), `SELECT event_type, data->>'schema_id', data->>'outcome',
		data->>'claim_reference', (data->>'request_number')::int
		FROM payments.outbox WHERE subject=$1 AND event_type=$2`,
		clockTestClaim, RefundClaimDecidedType).Scan(&eventType, &schema, &outcome, &reference, &number)
	if err != nil || schema != SchemaRefundClaimDecided || outcome != RefundInformationRequestedOutcome ||
		reference != clockTestClaim || number != 1 {
		t.Fatalf("decided event = %s/%s/%s/%s/%d, %v",
			eventType, schema, outcome, reference, number, err)
	}
	if !strings.HasSuffix(eventType, "."+RefundClaimDecidedAction) {
		t.Fatalf("event type = %q", eventType)
	}
}

func assertRefundInformationPausesClock(t *testing.T, f refundClockFixture, h http.Handler,
	officer, owner auth.Principal, openedAt time.Time,
) {
	t.Helper()
	f.clock.Set(time.Date(2026, time.January, 6, 12, 0, 0, 0, time.UTC))
	assertRefundInformationPaused(t, readRefundClaimViaHTTP(t, h, officer, clockTestClaim), openedAt)
	if read := readRefundClaimViaHTTP(t, h, owner, clockTestClaim); len(read.Pauses) != 1 ||
		!read.Pauses[0].OpenedAt.Equal(openedAt) {
		t.Fatalf("owner read pauses = %+v", read.Pauses)
	}
}

func assertRefundInformationSecondRequestRefused(t *testing.T, f refundClockFixture, h http.Handler,
	officer auth.Principal, path string,
) {
	t.Helper()
	assertPayoutHTTPProblem(t, h, officer, payoutHTTPProblemCase{method: http.MethodPost, path: path,
		body: refundInformationBody, status: http.StatusConflict,
		reason: string(domain.ReasonInformationOutstanding)})
	var requests, events int
	if err := f.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.refund_information_request),
		(SELECT count(*) FROM payments.outbox)`).Scan(&requests, &events); err != nil ||
		requests != 1 || events != 1 {
		t.Fatalf("after duplicate = %d requests, %d events, %v", requests, events, err)
	}
}

func assertRefundInformationResponse(t *testing.T, f refundClockFixture, h http.Handler,
	owner auth.Principal, respondedAt time.Time,
) {
	t.Helper()
	assertPayoutHTTPProblem(t, h, owner, payoutHTTPProblemCase{method: http.MethodPost,
		path: refundInformationResponsePath("99"),
		body: `{"evidence_sha256":"` + informationTestEvidence + `"}`, status: http.StatusNotFound})
	assertPayoutHTTPProblem(t, h, owner, payoutHTTPProblemCase{method: http.MethodPost,
		path: refundInformationPath(clockTestClaim) + "/abc/response",
		body: `{"evidence_sha256":"` + informationTestEvidence + `"}`, status: http.StatusNotFound})
	badJSON := payoutHTTP(t, h, owner, http.MethodPost, refundInformationResponsePath("1"), "{")
	if badJSON.Code != http.StatusBadRequest {
		t.Fatalf("malformed response body = %d %s", badJSON.Code, badJSON.Body.String())
	}
	assertPayoutHTTPProblem(t, h, owner, payoutHTTPProblemCase{method: http.MethodPost,
		path: refundInformationResponsePath("1"),
		body: `{"evidence_sha256":"0123"}`, status: http.StatusUnprocessableEntity,
		reason: refundInformationEvidenceReason})
	f.clock.Set(respondedAt)
	rec := payoutHTTP(t, h, owner, http.MethodPost, refundInformationResponsePath("1"),
		`{"evidence_sha256":"`+strings.ToUpper(informationTestEvidence)+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("respond request = %d %s", rec.Code, rec.Body.String())
	}
	var request RefundInformationRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &request); err != nil {
		t.Fatal(err)
	}
	if request.State != RefundInformationRequestStateResponded ||
		request.EvidenceSHA256 != informationTestEvidence || request.RespondedBy != payoutTestOwner ||
		request.RespondedAt == nil || !request.RespondedAt.Equal(respondedAt) {
		t.Fatalf("responded request = %+v", request)
	}
	assertPayoutHTTPProblem(t, h, owner, payoutHTTPProblemCase{method: http.MethodPost,
		path:   refundInformationResponsePath("1"),
		body:   `{"evidence_sha256":"` + informationTestEvidence + `"}`,
		status: http.StatusConflict, reason: string(domain.ReasonInvalidState)})
	f.clock.Set(time.Date(2026, time.January, 12, 15, 0, 0, 0, time.UTC))
	claim := readRefundClaimViaHTTP(t, h, owner, clockTestClaim)
	assertRefundInformationClosed(t, claim, time.Date(2026, time.January, 5, 8, 0, 0, 0, time.UTC), respondedAt)
	assertPauseClosedInStore(t, f.store, respondedAt)
}

func assertPauseClosedInStore(t *testing.T, st *Store, closedAt time.Time) {
	t.Helper()
	var stored time.Time
	if err := st.QueryRow(t.Context(), `SELECT closed_at FROM payments.refund_clock_pause
		WHERE claim_reference=$1 AND reason=$2`, clockTestClaim,
		refundInformationRequestPauseReason).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if !stored.Equal(closedAt) {
		t.Fatalf("stored pause closed_at = %v, want %v", stored, closedAt)
	}
}

func assertRefundInformationReopenedAndClosed(t *testing.T, f refundClockFixture, h http.Handler,
	officer, owner auth.Principal,
) {
	t.Helper()
	path := refundInformationPath(clockTestClaim)
	reopened := time.Date(2026, time.January, 12, 16, 0, 0, 0, time.UTC)
	f.clock.Set(reopened)
	rec := payoutHTTP(t, h, officer, http.MethodPost, path,
		`{"description":"Supply the signed declaration."}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("re-open request = %d %s", rec.Code, rec.Body.String())
	}
	var request RefundInformationRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &request); err != nil {
		t.Fatal(err)
	}
	if request.Number != 2 || request.State != RefundInformationRequestStateOpen ||
		!request.RequestedAt.Equal(reopened) {
		t.Fatalf("second request = %+v", request)
	}
	if _, err := f.store.Exec(t.Context(), `UPDATE payments.refund_claim
		SET state='refused', refusal_reason='ledger refused' WHERE reference=$1`, clockTestClaim); err != nil {
		t.Fatal(err)
	}
	assertPayoutHTTPProblem(t, h, officer, payoutHTTPProblemCase{method: http.MethodPost, path: path,
		body: refundInformationBody, status: http.StatusConflict, reason: string(domain.ReasonInvalidState)})
	assertPayoutHTTPProblem(t, h, owner, payoutHTTPProblemCase{method: http.MethodPost,
		path:   refundInformationResponsePath("2"),
		body:   `{"evidence_sha256":"` + informationTestEvidence + `"}`,
		status: http.StatusConflict, reason: string(domain.ReasonInvalidState)})
	assertPayoutHTTPProblem(t, h, officer, payoutHTTPProblemCase{method: http.MethodPost,
		path: refundInformationPath("missing"), body: refundInformationBody, status: http.StatusNotFound})
}

func TestRefundInformationRequestExpiresAtPackWindow(t *testing.T) {
	t.Parallel()
	f := newRefundClockFixture(t)
	h := NewRefundClaimHandler(f.store, f.pack, f.clock, payoutRegistry(), refundLedger(f.pack.Currency))
	officer := auth.Principal{ID: "reviewer", Roles: []auth.Role{RoleRefundOfficer}}
	owner := payoutOwner()
	openedAt := time.Date(2026, time.January, 5, 12, 0, 0, 0, time.UTC)
	f.clock.Set(openedAt)
	rec := payoutHTTP(t, h, officer, http.MethodPost, refundInformationPath(clockTestClaim), refundInformationBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("open request = %d %s", rec.Code, rec.Body.String())
	}
	f.clock.Set(time.Date(2026, time.January, 20, 12, 0, 0, 0, time.UTC))
	job := RefundClock{Store: f.store, Pack: f.pack, Clock: f.clock}
	if err := job.RunDaily(t.Context(), "daily-window"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Date(2026, time.January, 19, 23, 59, 59, 999999000, time.UTC)
	assertPauseClosedInStore(t, f.store, deadline)
	f.clock.Set(time.Date(2026, time.January, 21, 12, 0, 0, 0, time.UTC))
	rec = payoutHTTP(t, h, owner, http.MethodPost, refundInformationResponsePath("1"),
		`{"evidence_sha256":"`+informationTestEvidence+`"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("late response = %d %s", rec.Code, rec.Body.String())
	}
	assertPauseClosedInStore(t, f.store, deadline)
	var responded time.Time
	if err := f.store.QueryRow(t.Context(), `SELECT responded_at FROM payments.refund_information_request
		WHERE claim_reference=$1 AND request_number=1`, clockTestClaim).Scan(&responded); err != nil {
		t.Fatal(err)
	}
	if !responded.Equal(f.clock.Now()) {
		t.Fatalf("responded_at = %v, want %v", responded, f.clock.Now())
	}
}

func TestRefundInformationRequestStoreGuards(t *testing.T) {
	t.Parallel()
	f := newRefundClockFixture(t)
	f.clock.Set(time.Date(2026, time.January, 5, 8, 0, 0, 0, time.UTC))
	probeRefundInformationOpenPauseGuard(t, f)
	id := openRefundInformationForGuard(t, f)
	assertRefundInformationStorePermissions(t, f)
	assertRefundInformationResponseStoreGuard(t, f, id)
}

func probeRefundInformationOpenPauseGuard(t *testing.T, f refundClockFixture) {
	t.Helper()
	rollback := errors.New("rollback pause probe")
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		first, inserted, err := insertRefundClockPauseForRequest(ctx, tx, clockTestClaim,
			refundInformationRequestPauseReason, f.clock.Now())
		if err != nil || !inserted || first == 0 {
			t.Fatalf("first open pause = %d %t %v", first, inserted, err)
		}
		_, inserted, err = insertRefundClockPauseForRequest(ctx, tx, clockTestClaim,
			refundInformationRequestPauseReason, f.clock.Now())
		if err != nil || inserted {
			t.Fatalf("second open pause inserted = %t, %v", inserted, err)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("pause probe transaction error = %v", err)
	}
}

func openRefundInformationForGuard(t *testing.T, f refundClockFixture) int64 {
	t.Helper()
	h := NewRefundClaimHandler(f.store, f.pack, f.clock, payoutRegistry(), refundLedger(f.pack.Currency))
	officer := auth.Principal{ID: "reviewer", Roles: []auth.Role{RoleRefundOfficer}}
	rec := payoutHTTP(t, h, officer, http.MethodPost, refundInformationPath(clockTestClaim), refundInformationBody)
	if rec.Code != http.StatusCreated {
		t.Fatalf("open request = %d %s", rec.Code, rec.Body.String())
	}
	var id int64
	if err := f.store.QueryRow(t.Context(), `SELECT id FROM payments.refund_information_request`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func assertRefundInformationStorePermissions(t *testing.T, f refundClockFixture) {
	t.Helper()
	for _, statement := range []string{
		`UPDATE payments.refund_information_request SET description='changed'`,
		`DELETE FROM payments.refund_information_request`,
	} {
		if _, err := f.store.Exec(t.Context(), statement); err == nil ||
			!strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("statement %q error = %v, want permission denial", statement, err)
		}
	}
}

func assertRefundInformationResponseStoreGuard(t *testing.T, f refundClockFixture, id int64) {
	t.Helper()
	respondedAt := time.Date(2026, time.January, 6, 9, 0, 0, 0, time.UTC)
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := markRefundInformationRequestResponded(ctx, tx, id, informationTestEvidence,
			payoutTestOwner, respondedAt); err != nil {
			return err
		}
		second := markRefundInformationRequestResponded(ctx, tx, id, informationTestEvidence,
			payoutTestOwner, respondedAt)
		if got := conflictReason(second); got != domain.ReasonInvalidState {
			t.Fatalf("second response conflict = %q, %v", got, second)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(t.Context(), `UPDATE payments.refund_information_request
		SET evidence_sha256=$1`, strings.Repeat("f", 64)); err == nil ||
		!strings.Contains(err.Error(), "immutable") {
		t.Fatalf("responded request update error = %v, want immutable refusal", err)
	}
}
