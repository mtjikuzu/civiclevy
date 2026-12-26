package paper

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

const (
	f7iCaptureA = "principal-capture-a"
	f7iCaptureB = "principal-capture-b"
	f7iReason   = "Conflict of interest"
)

func f7iOfficer(id, office string, roles ...auth.Role) auth.Principal {
	if len(roles) == 0 {
		roles = []auth.Role{auth.Role(RoleCaptureOfficer)}
	}
	return auth.Principal{
		ID:       domain.PrincipalID(id),
		Roles:    roles,
		Office:   auth.Office(office),
		Offices:  []auth.Office{auth.Office(office)},
		Segments: []string{"small"},
	}
}

func f7iOfficers() []auth.Principal {
	return []auth.Principal{f7iOfficer(f7iCaptureA, "A"), f7iOfficer(f7iCaptureB, "A")}
}

func f7iNewEnv(t *testing.T, officers []auth.Principal) *f7bEnv {
	t.Helper()
	return newF7bEnv(t, nil, WithReceiptSigner(f7bFakeSigner{}),
		WithCaptureOfficers(officers))
}

func f7iSnapshot(t *testing.T, env *f7bEnv) string {
	t.Helper()
	var exclusions string
	if err := env.st.QueryRow(t.Context(),
		`SELECT COALESCE(string_agg(to_jsonb(e)::text, ',' ORDER BY e.batch, e.officer), '')
		 FROM paper_batch_exclusion e`).Scan(&exclusions); err != nil {
		t.Fatalf("read F7i exclusion snapshot: %v", err)
	}
	return f7fSnapshot(t, env.st) + "|" + exclusions
}

func f7iSeedLoad(t *testing.T, env *f7bEnv, label, officer string, count int) {
	t.Helper()
	batchRef := "paper-batch-" + label
	if _, err := env.st.Exec(t.Context(),
		`INSERT INTO paper_batch
		 (reference, office, return_type, state, system_count, allocated_to, revision)
		 VALUES ($1, 'A', 'vat_monthly', 'allocated', $2, $3, 5)`,
		batchRef, count, officer); err != nil {
		t.Fatalf("insert load batch %s: %v", batchRef, err)
	}
	registration := "typereg-" + label
	for i := 0; i < count; i++ {
		obligation := fmt.Sprintf("ob-%s-%02d", label, i)
		periodStart := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC).
			AddDate(0, i, 0).Format(time.DateOnly)
		f7fSeedObligation(t, env.st, obligation, registration, "vat_monthly", periodStart)
		docRef, _ := f7fSeedRawDocument(t, env, f7fRawDoc{
			label: fmt.Sprintf("%s-%02d", label, i), reg: registration,
			obligation: obligation, returnType: "vat_monthly", office: "A",
			captureMode: "double", state: documentStateBatched,
			issuedAt: f7bInstant.Add(time.Duration(i) * time.Second),
		})
		if _, err := env.st.Exec(t.Context(),
			`UPDATE paper_document SET batch = $1 WHERE reference = $2`,
			batchRef, docRef); err != nil {
			t.Fatalf("assign load document %s: %v", docRef, err)
		}
	}
}

func f7iReceivedBatch(t *testing.T, env *f7bEnv, count int) BatchView {
	t.Helper()
	tin := f7bValidTIN(t, env.pack)
	f7fSeedVATReceipts(t, env, "typereg-f7i", tin, count)
	assembly := f7fDecodeAssembly(t, f7fRequest(t, env.handler, f7fDispatch("A"),
		http.MethodPost, PaperBatchesPath, ""))
	if len(assembly.Batches) != 1 || assembly.Batches[0].SystemCount != count {
		t.Fatalf("assembly = %+v, want one batch of %d", assembly, count)
	}
	batch := assembly.Batches[0]
	f7fDecodeBatch(t, f7fRequest(t, env.handler, f7fDispatch("A"),
		http.MethodPost, f7fConfirmationPath(batch.Reference), ""))
	f7fDecodeBatch(t, f7fRequest(t, env.handler, f7fDispatch("A"),
		http.MethodPost, f7fBatchPath(batch.Reference)+"/dispatch",
		f7gCountBody(count)))
	received := f7fDecodeBatch(t, f7fRequest(t, env.handler, f7gSecondDispatchOfficer(),
		http.MethodPost, f7fBatchPath(batch.Reference)+"/receipt", f7gCountBody(count)))
	if received.State != BatchStateReceived || received.AllocatedTo != "" {
		t.Fatalf("received batch = %+v, want received unallocated", received)
	}
	return received
}

func f7iAllocate(t *testing.T, env *f7bEnv) {
	t.Helper()
	f7fDecodeAssembly(t, f7fRequest(t, env.handler, f7fDispatch("A"),
		http.MethodPost, PaperBatchesPath, ""))
}

func f7iReadBatch(t *testing.T, env *f7bEnv, ref string) BatchView {
	t.Helper()
	return f7fDecodeBatch(t, f7fRequest(t, env.handler, f7fCaptureReader(),
		http.MethodGet, f7fBatchPath(ref), ""))
}

func f7iRejectionPath(batch string) string {
	return f7fBatchPath(batch) + "/allocation-rejections"
}

func f7iReject(t *testing.T, env *f7bEnv, actor auth.Principal, batch,
	body string,
) *httptest.ResponseRecorder {
	t.Helper()
	return f7fRequest(t, env.handler, actor, http.MethodPost,
		f7iRejectionPath(batch), body)
}

func f7iDecodeRejected(t *testing.T, rec *httptest.ResponseRecorder) BatchView {
	t.Helper()
	return f7fDecodeBatch(t, rec)
}

func f7iAssertRejectionRow(t *testing.T, env *f7bEnv, batch, officer, reason string) {
	t.Helper()
	var gotOfficer, gotReason string
	if err := env.st.QueryRow(t.Context(),
		`SELECT officer, reason FROM paper_batch_exclusion
		 WHERE batch = $1 AND officer = $2`, batch, officer).
		Scan(&gotOfficer, &gotReason); err != nil {
		t.Fatalf("read exclusion for %s/%s: %v", batch, officer, err)
	}
	if gotOfficer != officer || gotReason != reason {
		t.Fatalf("exclusion = %q/%q, want %q/%q",
			gotOfficer, gotReason, officer, reason)
	}
}

func f7iAssertState(t *testing.T, env *f7bEnv, ref, state, officer string, revision int) {
	t.Helper()
	var gotState, gotOfficer string
	var gotRevision int
	if err := env.st.QueryRow(t.Context(),
		`SELECT state, allocated_to, revision FROM paper_batch WHERE reference = $1`,
		ref).Scan(&gotState, &gotOfficer, &gotRevision); err != nil {
		t.Fatalf("read batch %s: %v", ref, err)
	}
	if gotState != state || gotOfficer != officer || gotRevision != revision {
		t.Fatalf("batch %s = %s/%q/%d, want %s/%q/%d", ref,
			gotState, gotOfficer, gotRevision, state, officer, revision)
	}
}

func f7iWorkList(t *testing.T, env *f7bEnv, actor auth.Principal,
	query string,
) []filing.WorkItem {
	t.Helper()
	handler := filing.NewRequestHandler(env.st, env.pack, env.clock)
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodGet, filing.FilingWorkPath+query, http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("work list status = %d; body=%s", rec.Code, rec.Body.String())
	}
	var items []filing.WorkItem
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("decode work list: %v; body=%s", err, rec.Body.String())
	}
	return items
}

func TestF7iAllocatesToLeastLoadedOfficer(t *testing.T) {
	t.Parallel()
	env := f7iNewEnv(t, f7iOfficers())
	f7iSeedLoad(t, env, "load-a", f7iCaptureA, 40)
	f7iSeedLoad(t, env, "load-b", f7iCaptureB, 15)
	batch := f7iReceivedBatch(t, env, 2)

	svc := NewService(env.st, env.pack, env.clock, WithCaptureOfficers(f7iOfficers()))
	if err := svc.RunDaily(t.Context(), "f7i-daily"); err != nil {
		t.Fatalf("daily paper batch allocation: %v", err)
	}
	allocated := f7iReadBatch(t, env, batch.Reference)
	if allocated.State != BatchStateAllocated ||
		allocated.AllocatedTo != f7iCaptureB ||
		allocated.Revision != batch.Revision+1 {
		t.Fatalf("allocated batch = %+v, want %s holding it at revision %d",
			allocated, f7iCaptureB, batch.Revision+1)
	}
	f7iAssertState(t, env, batch.Reference, BatchStateAllocated,
		f7iCaptureB, batch.Revision+1)
}

func TestF7iTieBreaksByOfficerIDAndSkipsIneligibleOfficers(t *testing.T) {
	t.Parallel()
	officers := []auth.Principal{
		f7iOfficer("principal-capture-other-office", "B"),
		f7iOfficer(f7iCaptureB, "A", auth.RoleMaker),
		f7iOfficer(f7iCaptureA, "A"),
		f7iOfficer(f7iCaptureB, "A"),
		{ID: "principal-unassigned", Roles: []auth.Role{auth.Role(RoleCaptureOfficer)},
			Office: "C", Offices: []auth.Office{"A"}, Segments: []string{"small"}},
	}
	env := f7iNewEnv(t, officers)
	batch := f7iReceivedBatch(t, env, 1)
	f7iAllocate(t, env)
	allocated := f7iReadBatch(t, env, batch.Reference)
	if allocated.State != BatchStateAllocated ||
		allocated.AllocatedTo != f7iCaptureA {
		t.Fatalf("tie allocation = %+v, want lower capture officer id %s",
			allocated, f7iCaptureA)
	}
}

func TestF7iRejectedOfficerIsExcludedAndReallocationPicksNext(t *testing.T) {
	t.Parallel()
	env := f7iNewEnv(t, f7iOfficers())
	f7iSeedLoad(t, env, "load-a", f7iCaptureA, 40)
	f7iSeedLoad(t, env, "load-b", f7iCaptureB, 15)
	batch := f7iReceivedBatch(t, env, 1)
	f7iAllocate(t, env)
	allocated := f7iReadBatch(t, env, batch.Reference)
	if allocated.State != BatchStateAllocated ||
		allocated.AllocatedTo != f7iCaptureB {
		t.Fatalf("first allocation = %+v, want %s", allocated, f7iCaptureB)
	}

	rejected := f7iDecodeRejected(t, f7iReject(t, env,
		f7iOfficer(f7iCaptureB, "A"), batch.Reference,
		`{"reason":"  `+f7iReason+`  "}`))
	if rejected.State != BatchStatePendingReallocation ||
		rejected.AllocatedTo != "" ||
		rejected.Revision != allocated.Revision+1 {
		t.Fatalf("rejected batch = %+v, want pending_reallocation revision %d",
			rejected, allocated.Revision+1)
	}
	f7iAssertState(t, env, batch.Reference, BatchStatePendingReallocation, "",
		rejected.Revision)
	f7iAssertRejectionRow(t, env, batch.Reference, f7iCaptureB, f7iReason)

	f7iAllocate(t, env)
	reallocated := f7iReadBatch(t, env, batch.Reference)
	if reallocated.State != BatchStateAllocated ||
		reallocated.AllocatedTo != f7iCaptureA ||
		reallocated.Revision != rejected.Revision+1 {
		t.Fatalf("reallocated batch = %+v, want %s ignoring excluded %s",
			reallocated, f7iCaptureA, f7iCaptureB)
	}
	var exclusions int
	if err := env.st.QueryRow(t.Context(),
		`SELECT count(*) FROM paper_batch_exclusion WHERE batch = $1`,
		batch.Reference).Scan(&exclusions); err != nil {
		t.Fatalf("count exclusions: %v", err)
	}
	if exclusions != 1 {
		t.Fatalf("exclusions for %s = %d, want 1", batch.Reference, exclusions)
	}
}

func TestF7iAllExcludedStaysPendingAndAppearsOnSupervisorWorkList(t *testing.T) {
	t.Parallel()
	env := f7iNewEnv(t, f7iOfficers())
	batch := f7iReceivedBatch(t, env, 1)
	f7iAllocate(t, env)
	first := f7iReadBatch(t, env, batch.Reference)
	if first.AllocatedTo != f7iCaptureA {
		t.Fatalf("first allocation = %+v, want %s on a tie", first, f7iCaptureA)
	}
	f7iDecodeRejected(t, f7iReject(t, env, f7iOfficer(f7iCaptureA, "A"),
		batch.Reference, `{"reason":"`+f7iReason+`"}`))
	f7iAllocate(t, env)
	second := f7iReadBatch(t, env, batch.Reference)
	if second.State != BatchStateAllocated || second.AllocatedTo != f7iCaptureB {
		t.Fatalf("second allocation = %+v, want %s", second, f7iCaptureB)
	}
	f7iDecodeRejected(t, f7iReject(t, env, f7iOfficer(f7iCaptureB, "A"),
		batch.Reference, `{"reason":"Conflict of interest"}`))

	before := f7iSnapshot(t, env)
	f7iAllocate(t, env)
	if got := f7iSnapshot(t, env); got != before {
		t.Fatalf("allocation with every officer excluded changed state: before=%s after=%s",
			before, got)
	}
	f7iAssertState(t, env, batch.Reference, BatchStatePendingReallocation, "",
		second.Revision+1)

	supervisor := f7iOfficer("principal-supervisor-a", "A", auth.RoleSupervisor)
	items := f7iWorkList(t, env, supervisor, "?kind="+filing.WorkKindPaperReallocation)
	want := filing.WorkItem{
		Reference: batch.Reference, Kind: filing.WorkKindPaperReallocation,
		SubjectKind: "paper_batch", SubjectReference: batch.Reference,
		SubjectRevision: second.Revision + 1, Office: "A",
		MayDecide: false, Reason: "pending_reallocation",
	}
	if len(items) != 1 || items[0] != want {
		t.Fatalf("supervisor paper reallocation work list = %+v, want [%+v]",
			items, want)
	}
	all := f7iWorkList(t, env, supervisor, "")
	if len(all) != 1 || all[0] != want {
		t.Fatalf("supervisor unfiltered work list = %+v, want [%+v]", all, want)
	}
	if got := f7iWorkList(t, env, f7iOfficer("principal-supervisor-b", "B",
		auth.RoleSupervisor), ""); len(got) != 0 {
		t.Fatalf("other office supervisor work list = %+v, want empty", got)
	}
	if got := f7iWorkList(t, env, f7iOfficer("principal-checker-a", "A",
		auth.RoleChecker), ""); len(got) != 0 {
		t.Fatalf("non-supervisor work list = %+v, want empty", got)
	}
	if got := f7iSnapshot(t, env); got != before {
		t.Fatalf("reading work list changed state: before=%s after=%s", before, got)
	}
}

func TestF7iAllocationRejectionRefusalsLeaveStateUnchanged(t *testing.T) {
	t.Parallel()
	env := f7iNewEnv(t, f7iOfficers())
	batch := f7iReceivedBatch(t, env, 1)
	beforeAllocated := f7iSnapshot(t, env)
	f7iAssertRejectionRefusal(t, env, beforeAllocated, f7bApplicant(),
		http.MethodPost, f7iRejectionPath(batch.Reference), `{"reason":"`+f7iReason+`"}`,
		http.StatusForbidden, "/roles", "role_missing")
	f7iAssertRejectionRefusal(t, env, beforeAllocated, f7fDispatch("A"),
		http.MethodPost, f7iRejectionPath(batch.Reference), `{"reason":"`+f7iReason+`"}`,
		http.StatusForbidden, "/roles", "role_missing")
	f7iAssertRejectionRefusal(t, env, beforeAllocated, f7iOfficer("principal-capture-c", "B"),
		http.MethodPost, f7iRejectionPath(batch.Reference), `{"reason":"`+f7iReason+`"}`,
		http.StatusForbidden, "/office", "office_scope")
	f7iAssertRejectionRefusal(t, env, beforeAllocated, f7iOfficer(f7iCaptureA, "A"),
		http.MethodPost, f7iRejectionPath("paper-batch-missing"),
		`{"reason":"`+f7iReason+`"}`, http.StatusNotFound, "", "")
	f7iAssertRejectionRefusal(t, env, beforeAllocated, f7iOfficer(f7iCaptureA, "A"),
		http.MethodPost, f7iRejectionPath(batch.Reference), `{"reason":"   "}`,
		http.StatusUnprocessableEntity, "/reason", "reason_required")
	f7iAssertRejectionRefusal(t, env, beforeAllocated, f7iOfficer(f7iCaptureA, "A"),
		http.MethodPost, f7iRejectionPath(batch.Reference),
		`{"reason":"`+strings.Repeat("x", 501)+`"}`,
		http.StatusUnprocessableEntity, "/reason", "too_long")
	f7iAssertRejectionRefusal(t, env, beforeAllocated, f7iOfficer(f7iCaptureA, "A"),
		http.MethodPost, f7iRejectionPath(batch.Reference), `{"reason":`,
		http.StatusBadRequest, "", "")
	f7iAssertRejectionRefusal(t, env, beforeAllocated, f7iOfficer(f7iCaptureA, "A"),
		http.MethodGet, f7iRejectionPath(batch.Reference), "",
		http.StatusMethodNotAllowed, "", "")
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		f7iRejectionPath(batch.Reference), strings.NewReader(`{"reason":"`+f7iReason+`"}`))
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	f7iAssertUnchanged(t, env, beforeAllocated, rec,
		http.StatusUnauthorized, "", "")
	f7iAssertRejectionRefusal(t, env, beforeAllocated, f7iOfficer(f7iCaptureA, "A"),
		http.MethodPost, f7iRejectionPath(batch.Reference), `{"reason":"`+f7iReason+`"}`,
		http.StatusConflict, "/state", "invalid_state")

	f7iAllocate(t, env)
	allocated := f7iReadBatch(t, env, batch.Reference)
	if allocated.AllocatedTo != f7iCaptureA {
		t.Fatalf("tie allocation = %+v, want %s", allocated, f7iCaptureA)
	}
	beforeReject := f7iSnapshot(t, env)
	f7iAssertRejectionRefusal(t, env, beforeReject, f7iOfficer(f7iCaptureB, "A"),
		http.MethodPost, f7iRejectionPath(batch.Reference), `{"reason":"`+f7iReason+`"}`,
		http.StatusConflict, "/allocated_to", "invalid_state")
}

func f7iAssertRejectionRefusal(t *testing.T, env *f7bEnv, before string,
	actor auth.Principal, method, path, body string, status int, pointer, reason string,
) {
	t.Helper()
	rec := f7fRequest(t, env.handler, actor, method, path, body)
	f7iAssertUnchanged(t, env, before, rec, status, pointer, reason)
}

func f7iAssertUnchanged(t *testing.T, env *f7bEnv, before string,
	rec *httptest.ResponseRecorder, status int, pointer, reason string,
) {
	t.Helper()
	f7bAssertProblem(t, rec, status, pointer, reason)
	if got := f7iSnapshot(t, env); got != before {
		t.Fatalf("refusal changed paper state: before=%s after=%s", before, got)
	}
}

func TestF7iServiceUnavailableRefuses(t *testing.T) {
	t.Parallel()
	in := AllocationRejectionInput{Reason: f7iReason}
	var nilService *Service
	if _, err := nilService.RejectAllocation(t.Context(), f7iOfficer(f7iCaptureA, "A"),
		"paper-batch-1", in); err == nil {
		t.Fatal("nil service RejectAllocation succeeded, want error")
	}
	svc := NewService(nil, f7bPack(t), nil)
	if _, err := svc.RejectAllocation(t.Context(), f7iOfficer(f7iCaptureA, "A"),
		"paper-batch-1", in); err == nil {
		t.Fatal("unavailable store RejectAllocation succeeded, want error")
	}
}
