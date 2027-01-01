package payments

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func agencyTestPack(t *testing.T, enabled bool) *countrypack.Pack {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.Refunds.AgencyOffsets.Enabled = enabled
	return pack
}

func agencyTestService(t *testing.T, enabled bool) (*AgencyClaimService, *Store) {
	t.Helper()
	ctx := t.Context()
	st, err := OpenStore(ctx, storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	svc := NewAgencyClaimService(AgencyClaimDeps{
		Store: st, Pack: agencyTestPack(t, enabled), Clock: c, Writer: audit.NewWriter(c),
	})
	return svc, st
}

func agencyTestPrincipal(id string, roles ...auth.Role) auth.Principal {
	return auth.Principal{ID: domain.PrincipalID(id), Roles: roles,
		Office: "A", Offices: []auth.Office{"A"}}
}

func agencyRequest(t *testing.T, h http.Handler, method, path, body string,
	actor auth.Principal,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := t.Context()
	if actor.ID != "" {
		ctx = auth.WithPrincipal(ctx, actor)
	}
	req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func agencyClaimBody() string {
	return `{"agency":"` + agencyClaimTestAgency + `","taxpayer_reference":"` +
		agencyClaimTestTaxpayer + `","amount_outstanding":"` + agencyClaimTestAmount +
		`","basis":"` + agencyClaimTestBasis + `","evidence_sha256":"` +
		agencyClaimTestEvidence + `"}`
}

func decodeAgencyClaim(t *testing.T, rec *httptest.ResponseRecorder) AgencyClaim {
	t.Helper()
	var claim AgencyClaim
	if err := json.Unmarshal(rec.Body.Bytes(), &claim); err != nil {
		t.Fatalf("decode claim %s: %v", rec.Body, err)
	}
	return claim
}

func TestAgencyClaimRoutesDisabledReturnNotFoundAndWriteNoRow(t *testing.T) {
	t.Parallel()
	svc, st := agencyTestService(t, false)
	h := NewAgencyClaimHandler(svc)
	officer := agencyTestPrincipal("officer-1", auth.Role(RoleRefundOfficer))
	paths := []struct{ method, path, body string }{
		{http.MethodPost, AgencyClaimsPath, agencyClaimBody()},
		{http.MethodGet, "/api/v1/agency-claims/agencyclaim-1", ""},
		{http.MethodPost, "/api/v1/agency-claims/agencyclaim-1/decision", `{"decision":"approve"}`},
	}
	for _, tc := range paths {
		rec := agencyRequest(t, h, tc.method, tc.path, tc.body, officer)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s %s = %d %s, want 404", tc.method, tc.path, rec.Code, rec.Body)
		}
		if _, err := svc.Create(t.Context(), officer, "req", validAgencyClaimRequest()); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("disabled service create = %v", err)
		}
		if _, err := svc.Get(t.Context(), officer, "req", "agencyclaim-1"); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("disabled service get = %v", err)
		}
		if _, err := svc.Decide(t.Context(), officer, "req", "agencyclaim-1",
			AgencyClaimDecisionRequest{Decision: AgencyClaimDecisionApprove}); !errors.Is(err, domain.ErrNotFound) {
			t.Fatalf("disabled service decide = %v", err)
		}
	}
	if rows := agencyClaimRows(t, st); rows != 0 {
		t.Fatalf("disabled agency claims wrote %d rows", rows)
	}
}

func agencyClaimRows(t *testing.T, st *Store) int {
	t.Helper()
	var rows int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.agency_claim`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

type agencyClaimFixture struct {
	h         http.Handler
	svc       *AgencyClaimService
	st        *Store
	first     auth.Principal
	second    auth.Principal
	third     auth.Principal
	applicant auth.Principal
}

func newAgencyClaimFixture(t *testing.T) agencyClaimFixture {
	t.Helper()
	svc, st := agencyTestService(t, true)
	return agencyClaimFixture{
		h: NewAgencyClaimHandler(svc), svc: svc, st: st,
		first:     agencyTestPrincipal("officer-1", auth.Role(RoleRefundOfficer)),
		second:    agencyTestPrincipal("officer-2", auth.Role(RoleRefundOfficer)),
		third:     agencyTestPrincipal("officer-3", auth.Role(RoleRefundApprover)),
		applicant: agencyTestPrincipal("applicant-1", auth.RoleApplicant),
	}
}

func (f agencyClaimFixture) decide(t *testing.T, claim AgencyClaim, body string,
	actor auth.Principal,
) *httptest.ResponseRecorder {
	t.Helper()
	path := AgencyClaimsPath + "/" + claim.Reference + "/decision"
	return agencyRequest(t, f.h, http.MethodPost, path, body, actor)
}

func requireAgencyClaimOK(t *testing.T, rec *httptest.ResponseRecorder) AgencyClaim {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("request = %d %s, want 200", rec.Code, rec.Body)
	}
	return decodeAgencyClaim(t, rec)
}

func TestAgencyClaimRecordAndRead(t *testing.T) {
	t.Parallel()
	f := newAgencyClaimFixture(t)
	created := recordAgencyClaim(t, f.h, f.first)
	if !strings.HasPrefix(created.Reference, agencyClaimReferencePrefix) ||
		created.State != AgencyClaimStateProposed || created.Revision != 1 ||
		created.AmountOutstanding != agencyClaimTestAmount || created.Maker != f.first.ID ||
		created.DecidedBy != "" || created.WithdrawalRequestedBy != "" {
		t.Fatalf("created claim = %+v", created)
	}
	if rows := agencyClaimRows(t, f.st); rows != 1 {
		t.Fatalf("agency claims = %d, want 1", rows)
	}
	gotRec := agencyRequest(t, f.h, http.MethodGet, AgencyClaimsPath+"/"+created.Reference, "", f.second)
	got := requireAgencyClaimOK(t, gotRec)
	if got.Reference != created.Reference {
		t.Fatalf("officer read = %+v", got)
	}
	denied := agencyRequest(t, f.h, http.MethodGet, AgencyClaimsPath+"/"+created.Reference, "", f.applicant)
	assertAgencyProblem(t, denied, http.StatusNotFound, "", "")
	if _, err := f.svc.Get(t.Context(), f.applicant, "req", created.Reference); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("applicant service read = %v, want not found", err)
	}
}

func keyedAgencyRequest(t *testing.T, h http.Handler, body, key string,
	actor auth.Principal,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, AgencyClaimsPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(idempotency.HeaderKey, key)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestAgencyClaimRecordReplaysUnderIdempotencyKey(t *testing.T) {
	t.Parallel()
	f := newAgencyClaimFixture(t)
	first := keyedAgencyRequest(t, f.h, agencyClaimBody(), "agency-key-1", f.first)
	if first.Code != http.StatusCreated {
		t.Fatalf("first keyed record = %d %s", first.Code, first.Body)
	}
	replay := keyedAgencyRequest(t, f.h, agencyClaimBody(), "agency-key-1", f.first)
	if replay.Code != http.StatusCreated || replay.Body.String() != first.Body.String() {
		t.Fatalf("replayed record = %d %s, want the first response %s", replay.Code, replay.Body, first.Body)
	}
	if rows := agencyClaimRows(t, f.st); rows != 1 {
		t.Fatalf("agency claims after the replay = %d, want 1", rows)
	}
	other := strings.Replace(agencyClaimBody(), agencyClaimTestAmount, "1.00", 1)
	conflict := keyedAgencyRequest(t, f.h, other, "agency-key-1", f.first)
	assertAgencyProblem(t, conflict, http.StatusConflict, string(domain.ReasonIdempotencyKeyConflict), "/idempotency_key")
	if rows := agencyClaimRows(t, f.st); rows != 1 {
		t.Fatalf("agency claims after the conflicting key = %d, want 1", rows)
	}
}

func TestAgencyClaimMakerForbiddenAndSecondApproves(t *testing.T) {
	t.Parallel()
	f := newAgencyClaimFixture(t)
	claim := recordAgencyClaim(t, f.h, f.first)
	makerRec := f.decide(t, claim, `{"decision":"approve"}`, f.first)
	assertAgencyProblem(t, makerRec, http.StatusForbidden,
		string(domain.ReasonMakerIsApprover), "/maker")
	if got := agencyClaimState(t, f.st, claim.Reference); got != AgencyClaimStateProposed {
		t.Fatalf("state after maker approval = %q", got)
	}
	approved := requireAgencyClaimOK(t, f.decide(t, claim, `{"decision":"approve"}`, f.second))
	if approved.State != AgencyClaimStateActive || approved.DecidedBy != f.second.ID ||
		approved.Revision != 2 {
		t.Fatalf("approved claim = %+v", approved)
	}
	again := f.decide(t, claim, `{"decision":"approve"}`, f.third)
	assertAgencyProblem(t, again, http.StatusConflict, string(domain.ReasonInvalidState), "/state")
}

func TestAgencyClaimActiveWithdrawalNeedsSecondOfficer(t *testing.T) {
	t.Parallel()
	f := newAgencyClaimFixture(t)
	claim := recordAgencyClaim(t, f.h, f.first)
	requireAgencyClaimOK(t, f.decide(t, claim, `{"decision":"approve"}`, f.second))
	pending := requireAgencyClaimOK(t, f.decide(t, claim, `{"decision":"withdraw"}`, f.second))
	if pending.State != AgencyClaimStateActive || pending.WithdrawalRequestedBy != f.second.ID {
		t.Fatalf("active withdrawal pending = %+v", pending)
	}
	done := requireAgencyClaimOK(t, f.decide(t, claim, `{"decision":"withdraw"}`, f.third))
	if done.State != AgencyClaimStateWithdrawn {
		t.Fatalf("active withdrawal done = %+v", done)
	}
}

func TestAgencyClaimReject(t *testing.T) {
	t.Parallel()
	f := newAgencyClaimFixture(t)
	claim := recordAgencyClaim(t, f.h, f.first)
	rejected := requireAgencyClaimOK(t, f.decide(t, claim,
		`{"decision":"reject","reason":"not due"}`, f.second))
	if rejected.State != AgencyClaimStateRejected {
		t.Fatalf("rejected claim = %+v", rejected)
	}
}

func TestAgencyClaimProposedWithdrawalAndHistory(t *testing.T) {
	t.Parallel()
	f := newAgencyClaimFixture(t)
	claim := recordAgencyClaim(t, f.h, f.first)
	pending := requireAgencyClaimOK(t, f.decide(t, claim, `{"decision":"withdraw"}`, f.first))
	if pending.State != AgencyClaimStateProposed ||
		pending.WithdrawalRequestedBy != f.first.ID || pending.Revision != 2 {
		t.Fatalf("pending withdrawal = %+v", pending)
	}
	same := f.decide(t, claim, `{"decision":"withdraw"}`, f.first)
	assertAgencyProblem(t, same, http.StatusForbidden,
		string(domain.ReasonMakerIsApprover), "/maker")
	withdrawn := requireAgencyClaimOK(t, f.decide(t, claim, `{"decision":"withdraw"}`, f.second))
	if withdrawn.State != AgencyClaimStateWithdrawn || withdrawn.DecidedBy != f.second.ID ||
		withdrawn.Revision != 3 {
		t.Fatalf("withdrawn claim = %+v", withdrawn)
	}
	if rows := agencyClaimHistoryRows(t, f.st); rows != 3 {
		t.Fatalf("history rows = %d, want 3", rows)
	}
}

func recordAgencyClaim(t *testing.T, h http.Handler, actor auth.Principal) AgencyClaim {
	t.Helper()
	rec := agencyRequest(t, h, http.MethodPost, AgencyClaimsPath, agencyClaimBody(), actor)
	if rec.Code != http.StatusCreated {
		t.Fatalf("record agency claim = %d %s", rec.Code, rec.Body)
	}
	return decodeAgencyClaim(t, rec)
}

func agencyClaimState(t *testing.T, st *Store, reference string) string {
	t.Helper()
	var state string
	if err := st.QueryRow(t.Context(),
		`SELECT state FROM payments.agency_claim WHERE reference = $1`, reference).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func agencyClaimHistoryRows(t *testing.T, st *Store) int {
	t.Helper()
	var rows int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM history_record WHERE target_kind = 'agency_claim'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func assertAgencyProblem(t *testing.T, rec *httptest.ResponseRecorder, status int,
	reason, pointer string,
) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status = %d %s, want %d", rec.Code, rec.Body, status)
	}
	if reason == "" && pointer == "" {
		return
	}
	var problem struct {
		Errors []api.FieldError `json:"errors"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if len(problem.Errors) == 0 || problem.Errors[0].Reason != reason ||
		problem.Errors[0].Pointer != pointer {
		t.Fatalf("problem = %s, want %s at %s", rec.Body, reason, pointer)
	}
}

func TestAgencyClaimValidationAndErrors(t *testing.T) {
	t.Parallel()
	svc, st := agencyTestService(t, true)
	h := NewAgencyClaimHandler(svc)
	officer := agencyTestPrincipal("officer-1", auth.Role(RoleRefundOfficer))
	other := agencyTestPrincipal("officer-2", auth.Role(RoleRefundOfficer))
	tests := []struct {
		name    string
		body    string
		pointer string
		reason  string
	}{
		{"unknown agency", strings.Replace(agencyClaimBody(), `"agency":"example_agency"`,
			`"agency":"unknown_agency"`, 1), "/agency", "agency_unknown"},
		{"blank basis", strings.Replace(agencyClaimBody(), `"basis":"`+agencyClaimTestBasis+`"`,
			`"basis":" "`, 1), "/basis", "basis_required"},
		{"bad evidence", strings.Replace(agencyClaimBody(), agencyClaimTestEvidence,
			"bad", 1), "/evidence_sha256", "evidence_required"},
	}
	for _, tc := range tests {
		rec := agencyRequest(t, h, http.MethodPost, AgencyClaimsPath, tc.body, officer)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s status = %d %s, want 422", tc.name, rec.Code, rec.Body)
		}
		assertAgencyProblem(t, rec, http.StatusUnprocessableEntity, tc.reason, tc.pointer)
	}
	if rows := agencyClaimRows(t, st); rows != 0 {
		t.Fatalf("refused claims wrote %d rows", rows)
	}
	assertAgencyProblem(t, agencyRequest(t, h, http.MethodPost, AgencyClaimsPath, "{", officer),
		http.StatusBadRequest, "", "")
	assertAgencyProblem(t, agencyRequest(t, h, http.MethodPost, AgencyClaimsPath, "{}", applicantOf()),
		http.StatusForbidden, string(domain.ReasonRoleMissing), "/roles")
	assertAgencyProblem(t, agencyRequest(t, h, http.MethodPost, AgencyClaimsPath, agencyClaimBody(), auth.Principal{}),
		http.StatusUnauthorized, "", "")
	assertAgencyProblem(t, agencyRequest(t, h, http.MethodGet, AgencyClaimsPath+"/missing", "", other),
		http.StatusNotFound, "", "")
	decisionPath := AgencyClaimsPath + "/missing/decision"
	assertAgencyProblem(t, agencyRequest(t, h, http.MethodPost, decisionPath, `{"decision":"approve"}`, other),
		http.StatusNotFound, "", "")
	claim := recordAgencyClaim(t, h, officer)
	decisionPath = AgencyClaimsPath + "/" + claim.Reference + "/decision"
	assertAgencyProblem(t, agencyRequest(t, h, http.MethodPost, decisionPath,
		`{"decision":"approve","revision":99}`, other), http.StatusConflict,
		string(domain.ReasonRevisionConflict), "/revision")
	assertAgencyProblem(t, agencyRequest(t, h, http.MethodPost, decisionPath,
		`{"decision":"other"}`, other), http.StatusUnprocessableEntity, "invalid", "/decision")
	assertAgencyProblem(t, agencyRequest(t, h, http.MethodPost, decisionPath,
		`{`, other), http.StatusBadRequest, "", "")
	assertAgencyProblem(t, agencyRequest(t, h, http.MethodPost, decisionPath,
		`{"decision":"approve"}`, applicantOf()), http.StatusForbidden,
		string(domain.ReasonRoleMissing), "/roles")
	if read := agencyRequest(t, h, http.MethodGet, AgencyClaimsPath+"/"+claim.Reference, "", other); read.Code != http.StatusOK {
		t.Fatalf("read claim = %d %s", read.Code, read.Body)
	}
	method := agencyRequest(t, h, http.MethodGet, AgencyClaimsPath, "", officer)
	if method.Code != http.StatusMethodNotAllowed {
		t.Fatalf("wrong method = %d, want 405", method.Code)
	}
	if got := agencyClaimState(t, st, claim.Reference); got != AgencyClaimStateProposed {
		t.Fatalf("refused decision changed state to %q", got)
	}
}

func applicantOf() auth.Principal {
	return agencyTestPrincipal("applicant-1", auth.RoleApplicant)
}

func TestAgencyClaimServiceRequiresStore(t *testing.T) {
	t.Parallel()
	svc := NewAgencyClaimService(AgencyClaimDeps{
		Pack: agencyTestPack(t, true), Clock: clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)),
	})
	h := NewAgencyClaimHandler(svc)
	officer := agencyTestPrincipal("officer-1", auth.Role(RoleRefundOfficer))
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, AgencyClaimsPath, agencyClaimBody()},
		{http.MethodGet, AgencyClaimsPath + "/agencyclaim-1", ""},
		{http.MethodPost, AgencyClaimsPath + "/agencyclaim-1/decision", `{"decision":"approve"}`},
	} {
		rec := agencyRequest(t, h, tc.method, tc.path, tc.body, officer)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s %s = %d %s, want 503", tc.method, tc.path, rec.Code, rec.Body)
		}
	}
	var missing *AgencyClaimService
	if _, err := missing.Create(t.Context(), officer, "req", validAgencyClaimRequest()); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("nil service create = %v", err)
	}
	if err := missing.available(); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil service available = %v", err)
	}
	if _, err := svc.Get(t.Context(), applicantOf(), "req", "agencyclaim-1"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("storeless read = %v", err)
	}
	if _, err := svc.Get(t.Context(), officer, "req", " "); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("storeless blank read = %v", err)
	}
}
