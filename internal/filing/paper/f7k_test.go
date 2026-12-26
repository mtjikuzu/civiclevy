package paper

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	f7kSupervisor = "reviewer"
	f7kRevision   = "/revision"
	f7kCaptured   = "captured"
	f7kResolution = `{"revision":1,"resolved_value":"1230.00"}`
)

func f7kNewEnv(t *testing.T, pack *countrypack.Pack) *f7bEnv {
	t.Helper()
	return newF7bEnv(t, pack, WithReceiptSigner(f7bFakeSigner{}),
		WithCaptureOfficers(f7iOfficers()), WithCaptureReviewAudit(
			func(_ context.Context, tx pgx.Tx, event CaptureReviewEvent) error {
				if tx == nil || event.Actor.ID == "" || (event.Document == "" && event.Refusal == "") {
					return fmt.Errorf("incomplete capture audit event: %+v", event)
				}
				return nil
			}))
}

func f7kCall(t *testing.T, env *f7bEnv, actor auth.Principal, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor), method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	env.handler.ServeHTTP(rec, req)
	return rec
}

func f7kReview(t *testing.T, env *f7bEnv, path string) []map[string]any {
	t.Helper()
	rec := f7kCall(t, env, f7iOfficer(f7kSupervisor, "A", RoleCaptureSupervisor), path, "")
	var list []map[string]any
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &list) != nil || list == nil {
		t.Fatalf("discrepancies = %d %s", rec.Code, rec.Body.String())
	}
	return list
}

func TestF7kSupervisorResolvesOnlyDifferingBox(t *testing.T) {
	t.Parallel()
	env := f7kNewEnv(t, nil)
	document := f7jAllocatedDoc(t, env)
	fields := f7jFields()
	fields[f7jSalesBox] = "1200.00"
	f7jSave(t, env, f7iOfficer(f7iCaptureA, "A"), document, fields)
	fields[f7jSalesBox] = "1250.00"
	f7jSave(t, env, f7iOfficer(f7iCaptureB, "A"), document, fields)
	path := f7kListPath(document)
	list := f7kReview(t, env, path)
	if len(list) != 1 || len(list[0]) != 5 || list[0]["pointer"] != "/fields/"+f7jSalesBox ||
		list[0]["pass1_value"] != "1200.00" || list[0]["pass2_value"] != "1250.00" {
		t.Fatalf("differences = %+v", list)
	}
	resolve := f7kPath(list[0])
	f7kRefusals(t, env, path, resolve)
	f7kRouteRefusals(t, env, path, resolve)
	f7kDirectRefusal(t, env, document, f7iCaptureA, "own passes")
	supervisor := f7iOfficer(f7kSupervisor, "A", RoleCaptureSupervisor)
	rec := f7kCall(t, env, supervisor, resolve, f7kResolution)
	var result CaptureResolution
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil ||
		string(result.ResolvedValue) != `"1230.00"` || result.DocumentState != f7kCaptured || result.Revision != 2 {
		t.Fatalf("resolution = %d %s", rec.Code, rec.Body.String())
	}
	if got := f7kReview(t, env, path); len(got) != 0 {
		t.Fatalf("pending = %+v", got)
	}
	f7kDirectRefusal(t, env, document, f7kSupervisor, "only be resolved once")
	before := f7kSnapshot(t, env)
	f7bAssertProblem(t, f7kCall(t, env, supervisor, resolve, f7kResolution), http.StatusConflict, f7jPointerState, f7jReasonCaptureComplete)
	f7kUnchanged(t, env, before)
}

func f7kListPath(document string) string {
	return "/api/v1/paper-documents/" + document + "/discrepancies"
}

func f7kPath(entry map[string]any) string {
	return fmt.Sprintf("/api/v1/capture-discrepancies/%s/resolution", entry["id"])
}

func f7kSnapshot(t *testing.T, env *f7bEnv) string {
	t.Helper()
	var state string
	if err := env.st.QueryRow(t.Context(), `SELECT coalesce(jsonb_agg(d ORDER BY id)::text,'') FROM capture_discrepancy d`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return f7jSnapshot(t, env) + "|" + state
}

func f7kUnchanged(t *testing.T, env *f7bEnv, before string) {
	t.Helper()
	if got := f7kSnapshot(t, env); got != before {
		t.Fatalf("refusal changed business state: before %s after %s", before, got)
	}
}

func f7kDirectRefusal(t *testing.T, env *f7bEnv, document, actor, message string) {
	t.Helper()
	before := f7kSnapshot(t, env)
	_, err := env.st.Exec(t.Context(), `UPDATE capture_discrepancy SET resolved_by=$2,resolved_at=$3,
        resolved_value=pass1_value,revision=2 WHERE document=$1`, document, actor, f7bInstant)
	if err == nil || !strings.Contains(err.Error(), message) {
		t.Fatalf("direct resolution = %v, want %s", err, message)
	}
	f7kUnchanged(t, env, before)
}

func f7kRefusals(t *testing.T, env *f7bEnv, path, resolve string) {
	t.Helper()
	before := f7kSnapshot(t, env)
	for _, tc := range []struct {
		actor           auth.Principal
		pointer, reason string
	}{
		{f7iOfficer(f7iCaptureA, "A"), f7jPointerOfficer, f7jReasonSeparation},
		{f7iOfficer(f7iCaptureB, "A", RoleCaptureSupervisor), f7jPointerOfficer, f7jReasonSeparation},
		{f7iOfficer("other", "A"), f7jPointerRoles, f7jReasonRoleMissing},
		{f7iOfficer(f7kSupervisor, "", RoleCaptureSupervisor), f7jPointerOffice, f7jReasonOfficeScope},
		{f7iOfficer(f7kSupervisor, "B", RoleCaptureSupervisor), f7jPointerOffice, f7jReasonOfficeScope},
	} {
		f7bAssertProblem(t, f7kCall(t, env, tc.actor, path, ""), http.StatusForbidden, tc.pointer, tc.reason)
		f7kUnchanged(t, env, before)
		f7bAssertProblem(t, f7kCall(t, env, tc.actor, resolve, f7kResolution), http.StatusForbidden, tc.pointer, tc.reason)
		f7kUnchanged(t, env, before)
	}
	supervisor := f7iOfficer(f7kSupervisor, "A", RoleCaptureSupervisor)
	for _, tc := range []struct {
		body            string
		status          int
		pointer, reason string
	}{
		{"{", http.StatusBadRequest, "", ""},
		{`{"revision":1}`, 422, "/resolved_value", "required"},
		{`{"resolved_value":"1200.00"}`, 422, f7kRevision, "required"},
		{`{"revision":1,"resolved_value":"12.345"}`, 422, "/fields/" + f7jSalesBox, "excess_precision"},
		{`{"revision":1,"resolved_value":null}`, 422, "/fields/" + f7jSalesBox, "required"},
		{`{"revision":2,"resolved_value":"1200.00"}`, 409, f7kRevision, "stale_revision"},
	} {
		f7bAssertProblem(t, f7kCall(t, env, supervisor, resolve, tc.body), tc.status, tc.pointer, tc.reason)
		f7kUnchanged(t, env, before)
	}
	f7bAssertProblem(t, f7kCall(t, env, supervisor, f7kPath(map[string]any{"id": "missing"}), f7kResolution), 404, "", "")
	f7kUnchanged(t, env, before)
}

func TestF7kResolveScheduleCellAndMissingBox(t *testing.T) {
	t.Parallel()
	pack := f7bPack(t)
	for i := range pack.Filing.Definitions {
		def := &pack.Filing.Definitions[i]
		if def.ReturnType == "vat_monthly" {
			def.Schedules = []countrypack.ReturnSchedule{{Code: "items", RowKey: "code", MaxRows: 10, Columns: []countrypack.ReturnColumn{
				{ID: "code", Type: countrypack.FieldTypeText, Required: true}, {ID: "price", Type: countrypack.FieldTypeMoney},
			}}}
		}
	}
	env := f7kNewEnv(t, pack)
	document := f7jAllocatedDoc(t, env)
	f7jDecodeAttempt(t, f7jPost(t, env.handler, f7iOfficer(f7iCaptureA, "A"), document,
		`{"fields":{"box_01_std_sales":"40.00"},"schedules":{"items":[{"code":"a","price":"30.00"}]}}`))
	f7jDecodeAttempt(t, f7jPost(t, env.handler, f7iOfficer(f7iCaptureB, "A"), document,
		`{"fields":{},"schedules":{"items":[{"code":"a","price":"31.00"}]}}`))
	path := f7kListPath(document)
	list := f7kReview(t, env, path)
	if len(list) != 2 || list[0]["pass2_value"] != nil || list[1]["pointer"] != "/schedules/items/rows/1/price" ||
		list[1]["pass1_value"] != "30.00" || list[1]["pass2_value"] != "31.00" {
		t.Fatalf("differences = %+v", list)
	}
	supervisor := f7iOfficer(f7kSupervisor, "A", RoleCaptureSupervisor)
	first := f7kCall(t, env, supervisor, f7kPath(list[0]), `{"revision":1,"resolved_value":null}`)
	if first.Code != 200 || len(f7kReview(t, env, path)) != 1 {
		t.Fatalf("partial = %d %s", first.Code, first.Body.String())
	}
	if state, rev := f7jDocumentState(t, env, document); state != DocumentStateInCapture || rev != 3 {
		t.Fatalf("partial state %s rev %d", state, rev)
	}
	before := f7kSnapshot(t, env)
	f7bAssertProblem(t, f7kCall(t, env, supervisor, f7kPath(list[0]), f7kResolution), 409, f7kRevision, "stale_revision")
	f7kUnchanged(t, env, before)
	last := f7kCall(t, env, supervisor, f7kPath(list[1]), `{"revision":1,"resolved_value":"30.00"}`)
	if last.Code != 200 || len(f7kReview(t, env, path)) != 0 {
		t.Fatalf("last = %d %s", last.Code, last.Body.String())
	}
	if state, rev := f7jDocumentState(t, env, document); state != f7kCaptured || rev != 4 {
		t.Fatalf("final state %s rev %d", state, rev)
	}
	var count int
	err := env.st.QueryRow(t.Context(), `SELECT count(*) FROM return_version
		WHERE content->'fields' = '{}' AND content #>> '{schedules,items,0,price}' = '3000'`).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("versions with removed box and resolved price = %d, want 1: %v", count, err)
	}
}

func TestF7kConcurrentFinalResolutions(t *testing.T) {
	t.Parallel()
	env := f7kNewEnv(t, nil)
	document := f7jAllocatedDoc(t, env)
	f7jSave(t, env, f7iOfficer(f7iCaptureA, "A"), document, f7jFields())
	f7jSave(t, env, f7iOfficer(f7iCaptureB, "A"), document, map[string]any{f7jNetBox: "15000.00"})
	list := f7kReview(t, env, f7kListPath(document))
	if len(list) != 2 {
		t.Fatalf("differences = %+v", list)
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make([]*httptest.ResponseRecorder, len(list))
	for i, item := range list {
		wg.Go(func() {
			<-start
			actor := f7iOfficer(fmt.Sprintf("reviewer-%d", i), "A", RoleCaptureSupervisor)
			results[i] = f7kCall(t, env, actor, f7kPath(item), f7kResolution)
		})
	}
	close(start)
	wg.Wait()
	states := map[string]int{}
	for _, rec := range results {
		var result CaptureResolution
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &result) != nil {
			t.Fatalf("resolution %d %s", rec.Code, rec.Body.String())
		}
		states[result.DocumentState]++
	}
	if states[DocumentStateInCapture] != 1 || states[f7kCaptured] != 1 {
		t.Fatalf("concurrent results = %+v", states)
	}
	if state, rev := f7jDocumentState(t, env, document); state != f7kCaptured || rev != 4 {
		t.Fatalf("concurrent state %s rev %d", state, rev)
	}
	var versions int
	if err := env.st.QueryRow(t.Context(), `SELECT count(*) FROM return_version`).Scan(&versions); err != nil || versions != 1 {
		t.Fatalf("concurrent resolutions produced %d versions, want 1: %v", versions, err)
	}
}

func f7kRouteRefusals(t *testing.T, env *f7bEnv, path, resolve string) {
	t.Helper()
	before := f7kSnapshot(t, env)
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, path, http.StatusUnauthorized},
		{http.MethodPost, resolve, http.StatusUnauthorized},
		{http.MethodPost, path, http.StatusMethodNotAllowed},
		{http.MethodGet, resolve, http.StatusMethodNotAllowed},
	} {
		rec := httptest.NewRecorder()
		env.handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, http.NoBody))
		f7bAssertProblem(t, rec, tc.status, "", "")
		f7kUnchanged(t, env, before)
	}
}
