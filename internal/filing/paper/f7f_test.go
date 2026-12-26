package paper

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
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const f7fDigest = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"

func f7fDispatch(office string) auth.Principal {
	return auth.Principal{
		ID:       "principal-dispatch-a",
		Roles:    []auth.Role{auth.Role(RoleDispatchOfficer)},
		Office:   auth.Office(office),
		Offices:  []auth.Office{auth.Office(office)},
		Segments: []string{"small"},
	}
}

func f7fDispatchUnassigned() auth.Principal {
	return auth.Principal{
		ID:       "principal-dispatch-unassigned",
		Roles:    []auth.Role{auth.Role(RoleDispatchOfficer)},
		Office:   "C",
		Offices:  []auth.Office{"A"},
		Segments: []string{"small"},
	}
}

func f7fCaptureReader() auth.Principal {
	return auth.Principal{
		ID:       "principal-capture-a",
		Roles:    []auth.Role{auth.Role(RoleCaptureOfficer)},
		Office:   "A",
		Offices:  []auth.Office{"A"},
		Segments: []string{"small"},
	}
}

func f7fRequest(t *testing.T, handler http.Handler, actor auth.Principal,
	method, path, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		method, path, strings.NewReader(body))
	if body == "" {
		req.Body = http.NoBody
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7fRequestNoPrincipal(t *testing.T, handler http.Handler,
	method, path string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7fDecodeAssembly(t *testing.T, rec *httptest.ResponseRecorder) BatchAssemblyView {
	t.Helper()
	f7fAssertJSON(t, rec, http.StatusCreated)
	var view BatchAssemblyView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode paper batch assembly: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f7fDecodeBatch(t *testing.T, rec *httptest.ResponseRecorder,
	want int,
) BatchView {
	t.Helper()
	f7fAssertJSON(t, rec, want)
	var view BatchView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode paper batch: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f7fAssertJSON(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
}

func f7fBatchPath(batch string) string {
	return "/api/v1/paper-batches/" + batch
}

func f7fConfirmationPath(batch string) string {
	return f7fBatchPath(batch) + "/confirmation"
}

func f7fSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var batches string
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE(string_agg(to_jsonb(b)::text, ',' ORDER BY b.reference), '')
		 FROM paper_batch b`).Scan(&batches); err != nil {
		t.Fatalf("read F7f batch snapshot: %v", err)
	}
	return f7bSnapshot(t, st) + "|" + batches
}

type f7fRawDoc struct {
	label, reg, obligation, returnType, office, captureMode, state string
	issuedAt                                                       time.Time
}

func f7fSeedRawDocument(t *testing.T, env *f7bEnv, doc f7fRawDoc) (string, string) {
	t.Helper()
	var receipt string
	if err := env.st.QueryRow(t.Context(),
		`INSERT INTO filing_receipt
		 (kind, serial, digest, issued_at, credential_reference, credential)
		 VALUES ('fact_of_filing', $1, $2, $3, $4, $5)
		 RETURNING reference`,
		"F7F-"+doc.label, f7fDigest, doc.issuedAt.UTC(), "cred-F7F-"+doc.label,
		"credential-F7F-"+doc.label).Scan(&receipt); err != nil {
		t.Fatalf("insert fact receipt %s: %v", doc.label, err)
	}
	reference := "paper-f7f-" + doc.label
	if _, err := env.st.Exec(t.Context(),
		`INSERT INTO paper_document
		 (reference, receipt, registration_reference, return_type, obligation,
		  stamp_date, office, capture_mode, state, received_by, revision)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'principal-intake-a', 1)`,
		reference, receipt, doc.reg, doc.returnType, doc.obligation, f7bStampDate,
		doc.office, doc.captureMode, doc.state); err != nil {
		t.Fatalf("insert paper document %s: %v", reference, err)
	}
	return reference, receipt
}

func f7fSeedObligation(t *testing.T, st *store.Store, ref, reg, returnType, periodStart string) {
	t.Helper()
	start, err := time.Parse(time.DateOnly, periodStart)
	if err != nil {
		t.Fatalf("parse period start %q: %v", periodStart, err)
	}
	periodEnd := start.AddDate(0, 1, 0).Format(time.DateOnly)
	_, err = st.Exec(t.Context(),
		`INSERT INTO obligation
		 (reference, registration_reference, return_type, period_start, period_end,
		  opens_on, statutory_due_date, effective_due_date, state, revision)
		 VALUES ($1, $2, $3, $4, $5, '2027-01-01', '2027-02-20', '2027-02-20', 'open', 1)`,
		ref, reg, returnType, periodStart, periodEnd)
	if err != nil {
		t.Fatalf("insert obligation %s: %v", ref, err)
	}
}

func f7fSeedVATReceipts(t *testing.T, env *f7bEnv, reg, tin string, count int) []DocumentView {
	t.Helper()
	f7bSeedRegistration(t, env.st, reg, tin, "principal-owner", "A", "small")
	base := f7bInstant
	docs := make([]DocumentView, 0, count)
	for i := 0; i < count; i++ {
		periodStart := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).
			AddDate(0, i, 0).Format(time.DateOnly)
		obligation := fmt.Sprintf("%s-ob-%02d", reg, i)
		f7fSeedObligation(t, env.st, obligation, reg, "vat_monthly", periodStart)
		env.clock.at = base.Add(time.Duration(i) * time.Minute)
		rec := f7bPost(t, env.handler, f7bIntake(),
			f7bBody(t, tin, "vat_monthly", periodStart, f7bStampDate, "A"),
			fmt.Sprintf("%s-key-%02d", reg, i))
		docs = append(docs, f7bDecodeDocument(t, rec, http.StatusCreated))
	}
	return docs
}

func f7fAssertRefusal(t *testing.T, env *f7bEnv, before string,
	rec *httptest.ResponseRecorder, status int, pointer, reason string,
) {
	t.Helper()
	f7bAssertProblem(t, rec, status, pointer, reason)
	if got := f7fSnapshot(t, env.st); got != before {
		t.Fatalf("refusal changed paper state: before=%s after=%s", before, got)
	}
}

func TestF7fAssemblesOldestFirstUpToPackSize(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	docs := f7fSeedVATReceipts(t, env, "typereg-f7f", tin, 25)
	before := f7fSnapshot(t, env.st)

	assembly := f7fDecodeAssembly(t, f7fRequest(t, env.handler,
		f7fDispatch("A"), http.MethodPost, PaperBatchesPath, ""))
	if assembly.Office != "A" || len(assembly.Batches) != 2 {
		t.Fatalf("assembly = %+v, want office A with 2 batches", assembly)
	}
	f7fAssertBatch(t, assembly.Batches[0], "vat_monthly", 20, docs[0:20])
	f7fAssertBatch(t, assembly.Batches[1], "vat_monthly", 5, docs[20:25])
	if f7fSnapshot(t, env.st) == before {
		t.Fatal("assembly did not change the paper state")
	}
	f7fAssertStoredMembership(t, env, 2)
	f7fAssertJobCompleted(t, env, "A")

	read := f7fDecodeBatch(t, f7fRequest(t, env.handler, f7fDispatch("A"),
		http.MethodGet, f7fBatchPath(assembly.Batches[0].Reference), ""),
		http.StatusOK)
	f7fAssertBatchView(t, read, assembly.Batches[0])
}

func TestF7fRepeatAssemblyKeepsSingleMembership(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	docs := f7fSeedVATReceipts(t, env, "typereg-f7f", tin, 5)
	first := f7fDecodeAssembly(t, f7fRequest(t, env.handler, f7fDispatch("A"),
		http.MethodPost, PaperBatchesPath, ""))
	if len(first.Batches) != 1 || first.Batches[0].SystemCount != 5 ||
		len(first.Batches[0].Documents) != 5 {
		t.Fatalf("first assembly = %+v, want one batch of 5", first)
	}
	afterFirst := f7fSnapshot(t, env.st)

	second := f7fDecodeAssembly(t, f7fRequest(t, env.handler, f7fDispatch("A"),
		http.MethodPost, PaperBatchesPath, ""))
	if second.Office != "A" || len(second.Batches) != 0 {
		t.Fatalf("second assembly = %+v, want office A with no new batches", second)
	}
	if got := f7fSnapshot(t, env.st); got != afterFirst {
		t.Fatalf("second assembly changed paper state: before=%s after=%s",
			afterFirst, got)
	}
	f7fAssertStoredMembership(t, env, 1)
	for _, doc := range docs {
		var batch string
		if err := env.st.QueryRow(t.Context(),
			`SELECT batch FROM paper_document WHERE reference = $1`,
			doc.Reference).Scan(&batch); err != nil {
			t.Fatalf("read document batch %s: %v", doc.Reference, err)
		}
		if batch != first.Batches[0].Reference {
			t.Fatalf("document %s batch = %q, want %q", doc.Reference, batch,
				first.Batches[0].Reference)
		}
	}
}

func TestF7fBatchesStaySplitByReturnTypeAndOffice(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tinA := f7bValidTIN(t, env.pack)
	tinB := f7bValidTIN(t, env.pack)
	f7bSeedRegistration(t, env.st, "typereg-a", tinA, "principal-owner", "A", "small")
	f7bSeedRegistration(t, env.st, "typereg-b", tinB, "principal-owner-b", "B", "small")
	for i, spec := range []struct{ ref, reg, returnType string }{
		{"ob-a-vat-1", "typereg-a", "vat_monthly"},
		{"ob-a-vat-2", "typereg-a", "vat_monthly"},
		{"ob-a-paye-1", "typereg-a", "paye_monthly"},
		{"ob-a-paye-2", "typereg-a", "paye_monthly"},
		{"ob-a-vat-barcode", "typereg-a", "vat_monthly"},
		{"ob-a-income-front", "typereg-a", "income_annual"},
		{"ob-b-vat-1", "typereg-b", "vat_monthly"},
	} {
		periodStart := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).
			AddDate(0, i, 0).Format(time.DateOnly)
		f7fSeedObligation(t, env.st, spec.ref, spec.reg, spec.returnType, periodStart)
	}
	issued := f7bInstant
	vatA1, _ := f7fSeedRawDocument(t, env, f7fRawDoc{label: "a-vat-1",
		reg: "typereg-a", obligation: "ob-a-vat-1", returnType: "vat_monthly",
		office: "A", captureMode: "double", state: DocumentStateReceived,
		issuedAt: issued})
	issued = issued.Add(time.Minute)
	vatA2, _ := f7fSeedRawDocument(t, env, f7fRawDoc{label: "a-vat-2",
		reg: "typereg-a", obligation: "ob-a-vat-2", returnType: "vat_monthly",
		office: "A", captureMode: "double", state: DocumentStateReceived,
		issuedAt: issued})
	issued = issued.Add(time.Minute)
	paye1, _ := f7fSeedRawDocument(t, env, f7fRawDoc{label: "a-paye-1",
		reg: "typereg-a", obligation: "ob-a-paye-1", returnType: "paye_monthly",
		office: "A", captureMode: "single", state: DocumentStateReceived,
		issuedAt: issued})
	issued = issued.Add(time.Minute)
	paye2, _ := f7fSeedRawDocument(t, env, f7fRawDoc{label: "a-paye-2",
		reg: "typereg-a", obligation: "ob-a-paye-2", returnType: "paye_monthly",
		office: "A", captureMode: "single", state: DocumentStateReceived,
		issuedAt: issued})
	issued = issued.Add(time.Minute)
	barcode, _ := f7fSeedRawDocument(t, env, f7fRawDoc{label: "a-barcode",
		reg: "typereg-a", obligation: "ob-a-vat-barcode", returnType: "vat_monthly",
		office: "A", captureMode: "barcode", state: DocumentStateReceived,
		issuedAt: issued})
	issued = issued.Add(time.Minute)
	front, _ := f7fSeedRawDocument(t, env, f7fRawDoc{label: "a-front",
		reg: "typereg-a", obligation: "ob-a-income-front", returnType: "income_annual",
		office: "A", captureMode: "front", state: DocumentStateInCapture,
		issuedAt: issued})
	issued = issued.Add(time.Minute)
	officeB, _ := f7fSeedRawDocument(t, env, f7fRawDoc{label: "b-vat-1",
		reg: "typereg-b", obligation: "ob-b-vat-1", returnType: "vat_monthly",
		office: "B", captureMode: "double", state: DocumentStateReceived,
		issuedAt: issued})
	env.clock.at = issued.Add(time.Minute)

	assembly := f7fDecodeAssembly(t, f7fRequest(t, env.handler, f7fDispatch("A"),
		http.MethodPost, PaperBatchesPath, ""))
	if assembly.Office != "A" || len(assembly.Batches) != 2 {
		t.Fatalf("office A assembly = %+v, want 2 batches", assembly)
	}
	byType := map[string]BatchView{}
	for _, batch := range assembly.Batches {
		if batch.Office != "A" {
			t.Fatalf("office A batch has office %q", batch.Office)
		}
		if _, seen := byType[batch.ReturnType]; seen {
			t.Fatalf("two office A batches share return type %q", batch.ReturnType)
		}
		byType[batch.ReturnType] = batch
	}
	f7fAssertBatch(t, byType["vat_monthly"], "vat_monthly", 2,
		[]DocumentView{{Reference: vatA1}, {Reference: vatA2}})
	f7fAssertBatch(t, byType["paye_monthly"], "paye_monthly", 2,
		[]DocumentView{{Reference: paye1}, {Reference: paye2}})
	f7fAssertDocumentState(t, env, barcode, DocumentStateReceived)
	f7fAssertDocumentState(t, env, front, DocumentStateInCapture)
	f7fAssertDocumentState(t, env, officeB, DocumentStateReceived)

	officeBView := f7fDecodeAssembly(t, f7fRequest(t, env.handler, f7fDispatch("B"),
		http.MethodPost, PaperBatchesPath, ""))
	if officeBView.Office != "B" || len(officeBView.Batches) != 1 ||
		officeBView.Batches[0].ReturnType != "vat_monthly" ||
		officeBView.Batches[0].SystemCount != 1 ||
		officeBView.Batches[0].Documents[0].Reference != officeB {
		t.Fatalf("office B assembly = %+v, want one vat_monthly batch of %s",
			officeBView, officeB)
	}
}

func TestF7fDailyJobClaimsPerOfficeAndOnRequestRunsAgain(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tinA := f7bValidTIN(t, env.pack)
	tinB := f7bValidTIN(t, env.pack)
	f7bSeedRegistration(t, env.st, "typereg-a", tinA, "principal-owner", "A", "small")
	f7bSeedRegistration(t, env.st, "typereg-b", tinB, "principal-owner-b", "B", "small")
	f7fSeedObligation(t, env.st, "ob-a-1", "typereg-a", "vat_monthly", "2026-12-01")
	f7fSeedObligation(t, env.st, "ob-a-2", "typereg-a", "vat_monthly", "2026-11-01")
	f7fSeedObligation(t, env.st, "ob-a-3", "typereg-a", "vat_monthly", "2026-10-01")
	f7fSeedObligation(t, env.st, "ob-b-1", "typereg-b", "vat_monthly", "2026-12-01")
	a1, _ := f7fSeedRawDocument(t, env, f7fRawDoc{label: "a-1", reg: "typereg-a",
		obligation: "ob-a-1", returnType: "vat_monthly", office: "A",
		captureMode: "double", state: DocumentStateReceived, issuedAt: f7bInstant})
	a2, _ := f7fSeedRawDocument(t, env, f7fRawDoc{label: "a-2", reg: "typereg-a",
		obligation: "ob-a-2", returnType: "vat_monthly", office: "A",
		captureMode: "double", state: DocumentStateReceived,
		issuedAt: f7bInstant.Add(time.Minute)})
	b1, _ := f7fSeedRawDocument(t, env, f7fRawDoc{label: "b-1", reg: "typereg-b",
		obligation: "ob-b-1", returnType: "vat_monthly", office: "B",
		captureMode: "double", state: DocumentStateReceived, issuedAt: f7bInstant})
	env.clock.at = f7bInstant.Add(3 * time.Minute)
	svc := NewService(env.st, env.pack, env.clock)
	if svc.Name() != PaperBatchJob {
		t.Fatalf("job name = %q, want %q", svc.Name(), PaperBatchJob)
	}
	if err := svc.RunDaily(t.Context(), "f7f-daily-1"); err != nil {
		t.Fatalf("daily paper batch job: %v", err)
	}
	f7fAssertJobCompleted(t, env, "A")
	f7fAssertJobCompleted(t, env, "B")
	f7fAssertDocumentState(t, env, a1, documentStateBatched)
	f7fAssertDocumentState(t, env, a2, documentStateBatched)
	f7fAssertDocumentState(t, env, b1, documentStateBatched)
	f7fAssertStoredMembership(t, env, 2)
	afterDaily := f7fSnapshot(t, env.st)

	if err := svc.RunDaily(t.Context(), "f7f-daily-2"); err != nil {
		t.Fatalf("repeat daily paper batch job: %v", err)
	}
	if got := f7fSnapshot(t, env.st); got != afterDaily {
		t.Fatalf("repeat daily job changed paper state: before=%s after=%s",
			afterDaily, got)
	}

	a3, _ := f7fSeedRawDocument(t, env, f7fRawDoc{label: "a-3", reg: "typereg-a",
		obligation: "ob-a-3", returnType: "vat_monthly", office: "A",
		captureMode: "double", state: DocumentStateReceived,
		issuedAt: f7bInstant.Add(2 * time.Minute)})
	if err := svc.RunDaily(t.Context(), "f7f-daily-3"); err != nil {
		t.Fatalf("same-day daily paper batch job: %v", err)
	}
	f7fAssertDocumentState(t, env, a3, DocumentStateReceived)
	f7fAssertStoredMembership(t, env, 2)

	assembly := f7fDecodeAssembly(t, f7fRequest(t, env.handler, f7fDispatch("A"),
		http.MethodPost, PaperBatchesPath, `{"office":"A"}`))
	if len(assembly.Batches) != 1 || assembly.Batches[0].SystemCount != 1 ||
		assembly.Batches[0].Documents[0].Reference != a3 {
		t.Fatalf("on-request assembly = %+v, want one batch holding %s",
			assembly, a3)
	}
	f7fAssertDocumentState(t, env, a3, documentStateBatched)
	f7fAssertStoredMembership(t, env, 3)
}

func TestF7fConcurrentAssemblyAssignsEachDocumentOnce(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedRegistration(t, env.st, "typereg-f7f", tin, "principal-owner", "A", "small")
	var seeded []string
	for i := 0; i < 6; i++ {
		obligation := fmt.Sprintf("ob-race-%02d", i)
		f7fSeedObligation(t, env.st, obligation, "typereg-f7f", "vat_monthly",
			time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).AddDate(0, i, 0).Format(time.DateOnly))
		ref, _ := f7fSeedRawDocument(t, env, f7fRawDoc{
			label: fmt.Sprintf("race-%02d", i), reg: "typereg-f7f",
			obligation: obligation, returnType: "vat_monthly", office: "A",
			captureMode: "double", state: DocumentStateReceived,
			issuedAt: f7bInstant.Add(time.Duration(i) * time.Minute)})
		seeded = append(seeded, ref)
	}
	env.clock.at = f7bInstant.Add(10 * time.Minute)
	recs := f7fConcurrentAssemble(t, env)
	f7fAssertConcurrentAssembled(t, env, recs, seeded)
}

func f7fConcurrentAssemble(t *testing.T, env *f7bEnv) []*httptest.ResponseRecorder {
	t.Helper()
	ctx := auth.WithPrincipal(t.Context(), f7fDispatch("A"))
	start := make(chan struct{})
	recs := make([]*httptest.ResponseRecorder, 2)
	var wg sync.WaitGroup
	for i := range recs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			req := httptest.NewRequestWithContext(ctx, http.MethodPost,
				PaperBatchesPath, http.NoBody)
			rec := httptest.NewRecorder()
			env.handler.ServeHTTP(rec, req)
			recs[i] = rec
		}(i)
	}
	close(start)
	wg.Wait()
	return recs
}

func f7fAssertConcurrentAssembled(t *testing.T, env *f7bEnv,
	recs []*httptest.ResponseRecorder, seeded []string,
) {
	t.Helper()
	totalBatches := 0
	batchRef := ""
	for _, rec := range recs {
		view := f7fDecodeAssembly(t, rec)
		if view.Office != "A" {
			t.Fatalf("concurrent assembly office = %q, want A", view.Office)
		}
		totalBatches += len(view.Batches)
		for _, batch := range view.Batches {
			if batchRef != "" && batchRef != batch.Reference {
				t.Fatalf("concurrent assembly created two batches %q and %q",
					batchRef, batch.Reference)
			}
			batchRef = batch.Reference
		}
	}
	if totalBatches != 1 {
		t.Fatalf("concurrent assembly created %d batches, want 1", totalBatches)
	}
	f7fAssertStoredMembership(t, env, 1)
	for _, ref := range seeded {
		var assigned string
		if err := env.st.QueryRow(t.Context(),
			`SELECT batch FROM paper_document WHERE reference = $1`, ref).
			Scan(&assigned); err != nil {
			t.Fatalf("read document batch %s: %v", ref, err)
		}
		if assigned != batchRef {
			t.Fatalf("document %s batch = %q, want %q", ref, assigned, batchRef)
		}
	}
}

func TestF7fConfirmsBatchContentsToPrepared(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	env.clock.at = f7bInstant.Add(time.Minute)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedRegistration(t, env.st, "typereg-conf", tin, "principal-owner", "A", "small")
	f7fSeedObligation(t, env.st, "ob-conf", "typereg-conf", "vat_monthly", "2026-12-01")
	doc, receipt := f7fSeedRawDocument(t, env, f7fRawDoc{label: "conf-1",
		reg: "typereg-conf", obligation: "ob-conf", returnType: "vat_monthly",
		office: "A", captureMode: "double", state: DocumentStateReceived,
		issuedAt: f7bInstant})
	assembly := f7fDecodeAssembly(t, f7fRequest(t, env.handler, f7fDispatch("A"),
		http.MethodPost, PaperBatchesPath, ""))
	if len(assembly.Batches) != 1 {
		t.Fatalf("assembly = %+v, want one batch", assembly)
	}
	created := assembly.Batches[0]
	afterAssembly := f7fSnapshot(t, env.st)

	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7bApplicant(), http.MethodPost, PaperBatchesPath, ""),
		http.StatusForbidden, "/roles", "role_missing")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7fDispatchUnassigned(), http.MethodPost, PaperBatchesPath, ""),
		http.StatusForbidden, "/office", "office_scope")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7fDispatch("A"), http.MethodPost, PaperBatchesPath, `{"office":"B"}`),
		http.StatusForbidden, "/office", "office_scope")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7fDispatch("A"), http.MethodPost, PaperBatchesPath, `{"unknown":1}`),
		http.StatusBadRequest, "", "")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7fDispatch("A"), http.MethodPost, PaperBatchesPath, "{"),
		http.StatusBadRequest, "", "")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequestNoPrincipal(t, env.handler,
		http.MethodPost, PaperBatchesPath),
		http.StatusUnauthorized, "", "")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7fDispatch("A"), http.MethodGet, PaperBatchesPath, ""),
		http.StatusMethodNotAllowed, "", "")

	confirmPath := f7fConfirmationPath(created.Reference)
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7bApplicant(), http.MethodPost, confirmPath, ""),
		http.StatusForbidden, "/roles", "role_missing")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7fDispatch("B"), http.MethodPost, confirmPath, ""),
		http.StatusForbidden, "/office", "office_scope")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7fDispatchUnassigned(), http.MethodPost, confirmPath, ""),
		http.StatusForbidden, "/office", "office_scope")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7fDispatch("A"), http.MethodPost, confirmPath, "{"),
		http.StatusBadRequest, "", "")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequestNoPrincipal(t, env.handler,
		http.MethodPost, confirmPath),
		http.StatusUnauthorized, "", "")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7fDispatch("A"), http.MethodPost, f7fConfirmationPath("paper-batch-missing"), ""),
		http.StatusNotFound, "", "")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7fDispatch("A"), http.MethodGet, confirmPath, ""),
		http.StatusMethodNotAllowed, "", "")

	readPath := f7fBatchPath(created.Reference)
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7bApplicant(), http.MethodGet, readPath, ""),
		http.StatusForbidden, "/roles", "role_missing")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7fDispatch("B"), http.MethodGet, readPath, ""),
		http.StatusForbidden, "/office", "office_scope")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequestNoPrincipal(t, env.handler,
		http.MethodGet, readPath),
		http.StatusUnauthorized, "", "")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7fDispatch("A"), http.MethodGet, f7fBatchPath("paper-batch-missing"), ""),
		http.StatusNotFound, "", "")
	f7fAssertRefusal(t, env, afterAssembly, f7fRequest(t, env.handler,
		f7fDispatch("A"), http.MethodPost, readPath, ""),
		http.StatusMethodNotAllowed, "", "")

	prepared := f7fDecodeBatch(t, f7fRequest(t, env.handler, f7fDispatch("A"),
		http.MethodPost, confirmPath, ""), http.StatusOK)
	if prepared.State != BatchStatePrepared || prepared.Revision != 2 ||
		prepared.Reference != created.Reference || prepared.SystemCount != 1 ||
		len(prepared.Documents) != 1 {
		t.Fatalf("prepared batch = %+v, want prepared revision 2 with one document",
			prepared)
	}
	document := prepared.Documents[0]
	if document.Reference != doc || document.Receipt != receipt ||
		document.Obligation != "ob-conf" || document.StampDate != f7bStampDate ||
		document.State != documentStateBatched || document.Revision != 2 {
		t.Fatalf("prepared batch document = %+v", document)
	}
	f7fAssertStoredBatchState(t, env, created.Reference, BatchStatePrepared, 2)
	read := f7fDecodeBatch(t, f7fRequest(t, env.handler, f7fCaptureReader(),
		http.MethodGet, readPath, ""), http.StatusOK)
	f7fAssertBatchView(t, read, prepared)

	afterPrepare := f7fSnapshot(t, env.st)
	f7fAssertRefusal(t, env, afterPrepare, f7fRequest(t, env.handler,
		f7fDispatch("A"), http.MethodPost, confirmPath, ""),
		http.StatusConflict, "/state", "invalid_state")
}

func TestF7fServiceUnavailableRefuses(t *testing.T) {
	t.Parallel()
	var nilService *Service
	if _, err := nilService.Assemble(t.Context(), f7fDispatch("A"), BatchAssemblyInput{}); err == nil {
		t.Fatal("nil service Assemble succeeded, want error")
	}
	if _, err := nilService.GetBatch(t.Context(), f7fDispatch("A"), "paper-batch-1"); err == nil {
		t.Fatal("nil service GetBatch succeeded, want error")
	}
	if _, err := nilService.PrepareBatch(t.Context(), f7fDispatch("A"), "paper-batch-1"); err == nil {
		t.Fatal("nil service PrepareBatch succeeded, want error")
	}
	if err := nilService.RunDaily(t.Context(), "req"); err == nil {
		t.Fatal("nil service RunDaily succeeded, want error")
	}
	svc := NewService(nil, f7bPack(t), nil)
	if _, err := svc.Assemble(t.Context(), f7fDispatch("A"), BatchAssemblyInput{}); err == nil {
		t.Fatal("unavailable store Assemble succeeded, want error")
	}
	if _, err := svc.GetBatch(t.Context(), f7fDispatch("A"), "paper-batch-1"); err == nil {
		t.Fatal("unavailable store GetBatch succeeded, want error")
	}
	if _, err := svc.PrepareBatch(t.Context(), f7fDispatch("A"), "paper-batch-1"); err == nil {
		t.Fatal("unavailable store PrepareBatch succeeded, want error")
	}
	if err := svc.RunDaily(t.Context(), "req"); err == nil {
		t.Fatal("unavailable store RunDaily succeeded, want error")
	}
}

func f7fAssertBatch(t *testing.T, batch BatchView, returnType string,
	count int, docs []DocumentView,
) {
	t.Helper()
	if batch.Office != "A" || batch.ReturnType != returnType ||
		batch.State != BatchStateCreated || batch.SystemCount != count ||
		batch.SentCount != 0 || batch.ReceivedCount != 0 ||
		batch.AllocatedTo != "" || batch.Revision != 1 ||
		len(batch.Documents) != count || len(docs) != count {
		t.Fatalf("batch = %+v, want office A type %q count %d revision 1",
			batch, returnType, count)
	}
	if !strings.HasPrefix(batch.Reference, batchReferencePrefix) {
		t.Fatalf("batch reference = %q, want prefix %q", batch.Reference,
			batchReferencePrefix)
	}
	for i, document := range batch.Documents {
		if document.Reference != docs[i].Reference ||
			document.State != documentStateBatched || document.Revision != 2 {
			t.Fatalf("batch document %d = %+v, want %s batched at revision 2",
				i, document, docs[i].Reference)
		}
	}
}

func f7fAssertBatchView(t *testing.T, got, want BatchView) {
	t.Helper()
	if got.Reference != want.Reference || got.Office != want.Office ||
		got.ReturnType != want.ReturnType || got.State != want.State ||
		got.SystemCount != want.SystemCount || got.SentCount != want.SentCount ||
		got.ReceivedCount != want.ReceivedCount ||
		got.AllocatedTo != want.AllocatedTo || got.Revision != want.Revision ||
		len(got.Documents) != len(want.Documents) {
		t.Fatalf("batch view = %+v, want %+v", got, want)
	}
	for i := range got.Documents {
		if got.Documents[i] != want.Documents[i] {
			t.Fatalf("batch document %d = %+v, want %+v",
				i, got.Documents[i], want.Documents[i])
		}
	}
}

func f7fAssertStoredMembership(t *testing.T, env *f7bEnv, wantBatches int) {
	t.Helper()
	var batches, assigned, batched, orphaned, stateMismatch, countMismatch int
	if err := env.st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM paper_batch),
		(SELECT count(*) FROM paper_document WHERE batch <> ''),
		(SELECT count(*) FROM paper_document WHERE state = 'batched'),
		(SELECT count(*) FROM paper_document d
		  WHERE d.batch <> '' AND NOT EXISTS
		    (SELECT 1 FROM paper_batch b WHERE b.reference = d.batch)),
		(SELECT count(*) FROM paper_document
		  WHERE batch <> '' AND state <> 'batched'),
		(SELECT count(*) FROM paper_batch b
		  WHERE b.system_count <> (SELECT count(*) FROM paper_document d
		                            WHERE d.batch = b.reference))`).
		Scan(&batches, &assigned, &batched, &orphaned, &stateMismatch,
			&countMismatch); err != nil {
		t.Fatalf("read stored batch membership: %v", err)
	}
	if batches != wantBatches || assigned != batched || orphaned != 0 ||
		stateMismatch != 0 || countMismatch != 0 {
		t.Fatalf("stored membership = batches %d assigned %d batched %d orphaned %d stateMismatch %d countMismatch %d, want %d batches",
			batches, assigned, batched, orphaned, stateMismatch, countMismatch,
			wantBatches)
	}
}

func f7fAssertDocumentState(t *testing.T, env *f7bEnv, ref, want string) {
	t.Helper()
	var state, batch string
	if err := env.st.QueryRow(t.Context(),
		`SELECT state, batch FROM paper_document WHERE reference = $1`, ref).
		Scan(&state, &batch); err != nil {
		t.Fatalf("read document %s state: %v", ref, err)
	}
	if state != want {
		t.Fatalf("document %s state = %q, want %q", ref, state, want)
	}
	if want != documentStateBatched && batch != "" {
		t.Fatalf("document %s batch = %q, want empty while %s", ref, batch, want)
	}
	if want == documentStateBatched && batch == "" {
		t.Fatalf("document %s is batched without a batch reference", ref)
	}
}

func f7fAssertJobCompleted(t *testing.T, env *f7bEnv, office string) {
	t.Helper()
	var completed int
	if err := env.st.QueryRow(t.Context(),
		`SELECT count(*) FROM job_run
		 WHERE job = $1 AND scope = $2 AND completed_at IS NOT NULL`,
		PaperBatchJob, office).Scan(&completed); err != nil {
		t.Fatalf("read paper batch job row for office %s: %v", office, err)
	}
	if completed < 1 {
		t.Fatalf("paper batch job rows for office %s = %d, want at least 1 completed",
			office, completed)
	}
}

func f7fAssertStoredBatchState(t *testing.T, env *f7bEnv, ref, wantState string,
	wantRevision int,
) {
	t.Helper()
	var state string
	var revision int
	if err := env.st.QueryRow(t.Context(),
		`SELECT state, revision FROM paper_batch WHERE reference = $1`, ref).
		Scan(&state, &revision); err != nil {
		t.Fatalf("read batch %s state: %v", ref, err)
	}
	if state != wantState || revision != wantRevision {
		t.Fatalf("batch %s state/revision = %q/%d, want %q/%d",
			ref, state, revision, wantState, wantRevision)
	}
}
