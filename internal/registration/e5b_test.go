package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
)

// E5b evidence runs through POST /api/v1/transfers/{reference}/approve, the
// route production mounts, with real synthetic principals and PostgreSQL. The
// whole handover story, from a blocked approval to the former office losing
// access, is TestE5TransferJourneyThroughHTTP. This file holds the approval
// route's refusals and fail-closed paths, and the HTTP fixtures that the other
// transfer tests start from.

func e5ApprovePath(reference string) string { return "/api/v1/transfers/" + reference + "/approve" }

func e5ApproveBody(t *testing.T, revision int) string {
	t.Helper()
	return mustJSON(t, map[string]any{"revision": revision})
}

func e5DossierPath(tin string) string { return dossierURL + tin }

// e5bFixture is one taxpayer in office A with a pending relocation to office
// B that the owner opened through the relocation route.
type e5bFixture struct {
	s        *testServer
	app      Application
	open     *LocalOpenCasesAdapter
	filing   *LocalSuspensionFilingAdapter
	transfer TransferCase
	taxpayer string
	tin      string
}

func newE5bFixture(t *testing.T) *e5bFixture {
	t.Helper()
	open := NewLocalOpenCasesAdapter()
	filing := NewLocalSuspensionFilingAdapter()
	s := newTestServerWith(t, WithOpenCasesPort(open), WithSuspensionFilingPort(filing))
	return openE5bFixture(t, s, open, filing, approveIndividual(t, s))
}

func openE5bFixture(t *testing.T, s *testServer, open *LocalOpenCasesAdapter,
	filing *LocalSuspensionFilingAdapter, app Application) *e5bFixture {
	t.Helper()
	transfer := e5OpenRelocation(t, s, app.Taxpayer.TIN, relocationAddress("HOME"))
	requireEqual(t, "opened transfer", transfer.State+":"+transfer.FromOffice+">"+transfer.ToOffice,
		TransferStatePending+":A>B")
	return &e5bFixture{
		s: s, app: app, open: open, filing: filing, transfer: transfer,
		taxpayer: app.TaxpayerRef, tin: app.Taxpayer.TIN,
	}
}

// e5OpenRelocation opens a relocation as the owner through the route.
func e5OpenRelocation(t *testing.T, s *testServer, tin string, address any) TransferCase {
	t.Helper()
	rec := s.request(t, tokenOwner, http.MethodPost, e5RelocationPath(tin),
		mustJSON(t, map[string]any{"address": address, "reason": "move"}), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeTransferCase(t, rec)
}

// e5HandOver approves reference as office A's supervisor through the route.
func e5HandOver(t *testing.T, s *testServer, token, reference string, revision int) TransferCase {
	t.Helper()
	rec := s.request(t, token, http.MethodPost, e5ApprovePath(reference), e5ApproveBody(t, revision), "")
	assertStatus(t, rec, http.StatusOK)
	c := decodeTransferCase(t, rec)
	requireEqual(t, "handed-over state", c.State, TransferStateTransferred)
	return c
}

// e5Accept accepts reference through the route and returns the response.
func e5Accept(t *testing.T, s *testServer, token, reference, key string) *httptest.ResponseRecorder {
	t.Helper()
	return s.request(t, token, http.MethodPost, e5cAcceptPath(reference), "", key)
}

func (f *e5bFixture) approve(t *testing.T, token string, revision int) *httptest.ResponseRecorder {
	t.Helper()
	return f.s.request(t, token, http.MethodPost, e5ApprovePath(f.transfer.Reference), e5ApproveBody(t, revision), "")
}

func (f *e5bFixture) handOver(t *testing.T) TransferCase {
	t.Helper()
	return e5HandOver(t, f.s, tokenSupervisor, f.transfer.Reference, f.transfer.Revision)
}

func (f *e5bFixture) transferState(t *testing.T) string {
	t.Helper()
	return scalarString(t, f.s.store, `SELECT state FROM transfer_case WHERE reference = $1`, f.transfer.Reference)
}

func (f *e5bFixture) acceptanceTaskCount(t *testing.T) int64 {
	t.Helper()
	return scalarInt(t, f.s.store,
		`SELECT count(*) FROM transfer_acceptance_task WHERE transfer = $1`, f.transfer.Reference)
}

func (f *e5bFixture) grantCount(t *testing.T) int64 {
	t.Helper()
	return scalarInt(t, f.s.store,
		`SELECT count(*) FROM transfer_dossier_grant WHERE transfer = $1`, f.transfer.Reference)
}

func (f *e5bFixture) handoverHistory(t *testing.T) int64 {
	t.Helper()
	return scalarInt(t, f.s.store, `SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		f.transfer.Reference, ActionTransferHandedOver)
}

// dossierStatus reads the taxpayer's dossier through the route as token.
func (f *e5bFixture) dossierStatus(t *testing.T, token string) int {
	t.Helper()
	return f.s.request(t, token, http.MethodGet, e5DossierPath(f.tin), "", "").Code
}

// assertStillPending checks that a refused or failed approval changed nothing:
// the case is pending at its opening revision, no acceptance task or dossier
// grant exists, no handover history was written and office B cannot read.
func (f *e5bFixture) assertStillPending(t *testing.T) {
	t.Helper()
	requireEqual(t, "case state and revision", scalarString(t, f.s.store,
		`SELECT state || '@' || revision FROM transfer_case WHERE reference = $1`, f.transfer.Reference),
		TransferStatePending+"@1")
	requireEqual(t, "acceptance tasks", f.acceptanceTaskCount(t), int64(0))
	requireEqual(t, "dossier grants", f.grantCount(t), int64(0))
	requireEqual(t, "handover history", f.handoverHistory(t), int64(0))
	requireEqual(t, "reservations", transferReservationCount(t, f.s, f.taxpayer), int64(1))
	requireEqual(t, "office B dossier read", f.dossierStatus(t, tokenMakerB), http.StatusNotFound)
}

func e5AcceptanceTasks(t *testing.T, s *testServer, token string) []TransferAcceptanceTask {
	t.Helper()
	rec := s.request(t, token, http.MethodGet, "/api/v1/transfers/acceptance-tasks", "", "")
	assertStatus(t, rec, http.StatusOK)
	var tasks []TransferAcceptanceTask
	if err := json.Unmarshal(rec.Body.Bytes(), &tasks); err != nil {
		t.Fatalf("decode acceptance tasks %q: %v", rec.Body.String(), err)
	}
	return tasks
}

// TestE5bApproveRouteRefusalsLeaveTheCasePending sends every main refusal to
// one pending case. None hands it over, and each refusal the service decides
// is audited. A sending-office supervisor can still approve it afterwards, and
// a second approval with a new key conflicts without a second task.
func TestE5bApproveRouteRefusalsLeaveTheCasePending(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	ref := fx.transfer.Reference
	rows := []struct {
		name, token, method, path, body string
		status                          int
		pointer                         string
		audited                         bool
	}{
		{"no principal", "", http.MethodPost, e5ApprovePath(ref), e5ApproveBody(t, 1), http.StatusUnauthorized, "", false},
		{"the owner who requested it", tokenOwner, http.MethodPost, e5ApprovePath(ref), e5ApproveBody(t, 1), http.StatusForbidden, "", true},
		{"a maker in the sending office", tokenMakerA, http.MethodPost, e5ApprovePath(ref), e5ApproveBody(t, 1), http.StatusForbidden, "", true},
		{"a checker in the sending office", tokenCheckerA, http.MethodPost, e5ApprovePath(ref), e5ApproveBody(t, 1), http.StatusForbidden, "", true},
		{"the destination office's supervisor", tokenSupervisorB, http.MethodPost, e5ApprovePath(ref), e5ApproveBody(t, 1), http.StatusNotFound, "", true},
		{"an unknown transfer", tokenSupervisor, http.MethodPost, e5ApprovePath("transfer-absent"), e5ApproveBody(t, 1), http.StatusNotFound, "", true},
		{"a missing revision", tokenSupervisor, http.MethodPost, e5ApprovePath(ref), `{}`, http.StatusUnprocessableEntity, "/revision", true},
		{"a stale revision", tokenSupervisor, http.MethodPost, e5ApprovePath(ref), e5ApproveBody(t, 2), http.StatusConflict, "", true},
		{"an unknown body field", tokenSupervisor, http.MethodPost, e5ApprovePath(ref), `{"revision":1,"reason":"x"}`, http.StatusBadRequest, "", false},
		{"the wrong method", tokenSupervisor, http.MethodGet, e5ApprovePath(ref), "", http.StatusMethodNotAllowed, "", false},
	}
	for _, row := range rows {
		t.Logf("%s", row.name)
		before := e5TransferRefusals(t, fx.s)
		rec := fx.s.request(t, row.token, row.method, row.path, row.body, "")
		assertStatus(t, rec, row.status)
		if row.status == http.StatusMethodNotAllowed {
			requireEqual(t, "Allow header", rec.Header().Get("Allow"), http.MethodPost)
		}
		if row.pointer != "" {
			_, ok := findIssue(decodeProblem(t, rec).Errors, row.pointer)
			requireTrue(t, "problem names "+row.pointer+": "+rec.Body.String(), ok)
		}
		want := before
		if row.audited {
			want++
		}
		requireEqual(t, "refusal audit rows", e5TransferRefusals(t, fx.s), want)
		fx.assertStillPending(t)
	}

	approved := fx.handOver(t)
	requireEqual(t, "approved by", approved.ApprovedBy, "principal-supervisor-a")
	again := fx.approve(t, tokenSupervisor, approved.Revision)
	assertStatus(t, again, http.StatusConflict)
	requireEqual(t, "acceptance tasks after a repeat", fx.acceptanceTaskCount(t), int64(1))
	requireEqual(t, "dossier grants after a repeat", fx.grantCount(t), int64(1))
	requireEqual(t, "handover history after a repeat", fx.handoverHistory(t), int64(1))
	assertStatus(t, fx.approve(t, tokenSupervisorB, approved.Revision), http.StatusNotFound)
}

// TestE5bApprovalFailsClosed shows that an approval whose clearance source is
// unreachable, or whose handover cannot be stored, answers 500 and leaves the
// case pending with nothing handed over.
func TestE5bApprovalFailsClosed(t *testing.T) {
	t.Parallel()
	rows := []struct {
		name  string
		opts  []Option
		fault string
	}{
		{"open cases source unavailable", []Option{WithOpenCasesPort(failingOpenCases{err: errors.New("open cases down")})}, ""},
		{"unposted returns source unavailable", []Option{WithUnpostedReturnsPort(failingUnpostedReturns{err: errors.New("returns down")})}, ""},
		{"acceptance task cannot be stored", nil, "transfer_acceptance_task"},
		{"dossier grant cannot be stored", nil, "transfer_dossier_grant"},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServerWith(t, row.opts...)
			fx := openE5bFixture(t, s, nil, nil, approveIndividual(t, s))
			if row.fault != "" {
				e5aBlockInsert(t, s, row.fault, "block_"+row.fault+"_insert")
			}
			assertStatus(t, fx.approve(t, tokenSupervisor, 1), http.StatusInternalServerError)
			fx.assertStillPending(t)
		})
	}
}

// TestE5bHandoverWithoutEvidenceStillQueuesOneTask covers a dossier with no
// evidence references: the handover still creates one acceptance task, whose
// required evidence list is empty rather than null.
func TestE5bHandoverWithoutEvidenceStillQueuesOneTask(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	e5aExec(t, fx.s, `UPDATE party_profile_version SET profile = profile #- '{evidence}' WHERE party = $1`, fx.app.Party)
	e5aExec(t, fx.s, `DELETE FROM verification_check
WHERE application IN (
    SELECT reference FROM party_application WHERE party_ref = $1 OR reference = $2
)`, fx.app.Party, fx.app.Reference)

	rec := fx.approve(t, tokenSupervisor, 1)
	assertStatus(t, rec, http.StatusOK)
	requireEqual(t, "handed-over state", decodeTransferCase(t, rec).State, TransferStateTransferred)
	requireTrue(t, "case lists no evidence: "+rec.Body.String(), !strings.Contains(rec.Body.String(), `"evidence_references"`))
	requireEqual(t, "acceptance task rows", fx.acceptanceTaskCount(t), int64(1))
	tasks := e5AcceptanceTasks(t, fx.s, tokenSupervisorB)
	requireEqual(t, "acceptance tasks", len(tasks), 1)
	requireTrue(t, "task evidence is an empty list", tasks[0].EvidenceReferences != nil && len(tasks[0].EvidenceReferences) == 0)
}

// TestE5bConcurrentApprovalsHandOverOnce sends two approvals with different
// keys at once. Exactly one hands over; the other conflicts, and one task and
// one grant exist.
func TestE5bConcurrentApprovalsHandOverOnce(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	path := e5ApprovePath(fx.transfer.Reference)
	body := e5ApproveBody(t, 1)
	codes := make(chan int, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, key := range []string{"approve-one", "approve-two"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(body))
			req.Header.Set(auth.SyntheticPrincipalHeader, tokenSupervisor)
			req.Header.Set(idempotency.HeaderKey, key)
			rec := httptest.NewRecorder()
			fx.s.handler.ServeHTTP(rec, req)
			codes <- rec.Code
		}()
	}
	close(start)
	wg.Wait()
	close(codes)
	got := map[int]int{}
	for code := range codes {
		got[code]++
	}
	requireEqual(t, "successful approvals", got[http.StatusOK], 1)
	requireEqual(t, "conflicting approvals", got[http.StatusConflict], 1)
	requireEqual(t, "acceptance tasks", fx.acceptanceTaskCount(t), int64(1))
	requireEqual(t, "dossier grants", fx.grantCount(t), int64(1))
	requireEqual(t, "handover history", fx.handoverHistory(t), int64(1))
}

type failingOpenCases struct{ err error }

func (f failingOpenCases) OpenCases(context.Context, OpenCasesQuery) ([]OpenCase, error) {
	return nil, f.err
}

type failingUnpostedReturns struct{ err error }

func (f failingUnpostedReturns) UnpostedReturns(context.Context, UnpostedReturnsQuery) ([]UnpostedReturn, error) {
	return nil, f.err
}
