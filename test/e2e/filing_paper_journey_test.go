package e2e

import (
	"bytes"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/paper"
)

const (
	filingJ40Intake     = "intake-a"
	filingJ40DispatchA  = "dispatch-a"
	filingJ40DispatchB  = "dispatch-b"
	filingJ40CaptureA   = "capture-a"
	filingJ40CaptureB   = "capture-b"
	filingJ40Supervisor = "supervisor-a"

	filingJ40PrincipalCaptureA = "principal-capture-a"
	filingJ40PrincipalCaptureB = "principal-capture-b"
)

func filingJ40Pack(pack *countrypack.Pack) {
	pack.Filing.Paper.MaxBatchSize = 1
}

func filingJ40Receipt(t *testing.T, a *app, step, tin, periodStart string, index int) {
	t.Helper()
	body := journeyBody(t, step, map[string]any{
		"tin": tin, "return_type": "vat_monthly", "period_start": periodStart,
		"stamp_date": "2027-04-05", "office": "A",
	})
	resp := a.filingSubmitCall(t, step, http.MethodPost, "/api/v1/paper-receipts",
		filingJ40Intake, body, fmt.Sprintf("filing-j40-receipt-%d", index))
	journeyDecodeResponse[paper.DocumentView](t, step, resp, http.StatusCreated)
}

func filingJ40BatchPath(batch, action string) string {
	path := "/api/v1/paper-batches/" + batch
	if action != "" {
		path += "/" + action
	}
	return path
}

func filingJ40Receive(t *testing.T, a *app, step, batch string) {
	t.Helper()
	confirm := journeyCall(t, a, step+" confirmation", http.MethodPost,
		filingJ40BatchPath(batch, "confirmation"), filingJ40DispatchA, "")
	journeyStatus(t, step+" confirmation", confirm, http.StatusOK)
	dispatch := journeyCall(t, a, step+" dispatch", http.MethodPost,
		filingJ40BatchPath(batch, "dispatch"), filingJ40DispatchA,
		`{"physical_count":1}`)
	journeyStatus(t, step+" dispatch", dispatch, http.StatusOK)
	receipt := journeyCall(t, a, step+" receipt", http.MethodPost,
		filingJ40BatchPath(batch, "receipt"), filingJ40DispatchB,
		`{"physical_count":1}`)
	received := journeyDecodeResponse[paper.BatchView](t, step+" receipt",
		receipt, http.StatusOK)
	if received.State != paper.BatchStateReceived {
		t.Fatalf("%s receipt state = %q, want received", step, received.State)
	}
}

func filingJ40Allocate(t *testing.T, a *app, step string) {
	t.Helper()
	assembly := journeyCall(t, a, step+" allocation run", http.MethodPost,
		"/api/v1/paper-batches", filingJ40DispatchA, "")
	assemblyView := journeyDecodeResponse[paper.BatchAssemblyView](t,
		step+" allocation run", assembly, http.StatusCreated)
	if assemblyView.Office != "A" {
		t.Fatalf("%s allocation run office = %q, want A", step, assemblyView.Office)
	}
}

func filingJ40ReadBatch(t *testing.T, a *app, step, batch string) paper.BatchView {
	t.Helper()
	resp := journeyCall(t, a, step, http.MethodGet,
		filingJ40BatchPath(batch, ""), filingJ40DispatchA, "")
	return journeyDecodeResponse[paper.BatchView](t, step, resp, http.StatusOK)
}

func filingJ40AssertAllocated(t *testing.T, a *app, step, batch, officer string,
	revision int) {
	t.Helper()
	view := filingJ40ReadBatch(t, a, step, batch)
	if view.State != paper.BatchStateAllocated || view.AllocatedTo != officer ||
		view.Revision != revision {
		t.Fatalf("%s = %+v, want allocated to %s at revision %d",
			step, view, officer, revision)
	}
}

func filingJ40Setup(t *testing.T) (*app, []paper.BatchView) {
	t.Helper()
	a := startAppWithDelivery(t, newTestDatabase(t, "filingj40").url,
		filingJ40Pack, deliveryStepped, nil)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)
	clk := newFilingClock(t, a)
	clk.atLocal("2027-04-05", "09:00:00")
	clk.runDailyWork()
	periods := filingJ40OpenPeriods(t, a, vat.Reference)
	for i, period := range periods {
		filingJ40Receipt(t, a, fmt.Sprintf("receipt %d", i), fx.TIN, period, i)
	}
	return a, filingJ40AssemblyBatches(t, a)
}

func filingJ40OpenPeriods(t *testing.T, a *app, registration string) []string {
	t.Helper()
	listed := journeyCall(t, a, "owner lists obligations", http.MethodGet,
		"/api/v1/registrations/"+registration+"/obligations",
		testTokenApplicant1, "")
	page := journeyDecodeResponse[filing.ObligationPage](t,
		"owner lists obligations", listed, http.StatusOK)
	periods := make([]string, 0, 4)
	for _, obligation := range page.Obligations {
		if obligation.PeriodStart >= "2026-12-01" && obligation.PeriodStart <= "2027-03-01" {
			periods = append(periods, obligation.PeriodStart)
		}
	}
	if len(periods) != 4 {
		t.Fatalf("obligation periods Dec-Mar = %v from %+v, want 4", periods, page.Obligations)
	}
	return periods
}

func filingJ40AssemblyBatches(t *testing.T, a *app) []paper.BatchView {
	t.Helper()
	assembled := journeyCall(t, a, "assemble paper batches", http.MethodPost,
		"/api/v1/paper-batches", filingJ40DispatchA, "")
	assembly := journeyDecodeResponse[paper.BatchAssemblyView](t,
		"assemble paper batches", assembled, http.StatusCreated)
	if len(assembly.Batches) != 4 {
		t.Fatalf("assembled batches = %+v, want four one-document batches",
			assembly.Batches)
	}
	return assembly.Batches
}

func filingJ40RunLoadBatches(t *testing.T, a *app, batches []paper.BatchView) {
	t.Helper()
	for i := range batches {
		filingJ40Receive(t, a, fmt.Sprintf("receive load batch %d", i),
			batches[i].Reference)
		filingJ40Allocate(t, a, fmt.Sprintf("allocate load batch %d", i))
		officer := filingJ40PrincipalCaptureA
		if i == 1 {
			officer = filingJ40PrincipalCaptureB
		}
		filingJ40AssertAllocated(t, a, fmt.Sprintf("load batch %d", i),
			batches[i].Reference, officer, 5)
	}
}

func filingJ40Reject(t *testing.T, a *app, step, batch, token string) paper.BatchView {
	t.Helper()
	rejected := journeyCall(t, a, step, http.MethodPost,
		filingJ40BatchPath(batch, "allocation-rejections"), token,
		`{"reason":"Conflict of interest"}`)
	return journeyDecodeResponse[paper.BatchView](t, step, rejected, http.StatusOK)
}

func filingJ40AssertPending(t *testing.T, step string, view paper.BatchView, revision int) {
	t.Helper()
	if view.State != paper.BatchStatePendingReallocation ||
		view.AllocatedTo != "" || view.Revision != revision {
		t.Fatalf("%s = %+v, want pending_reallocation at revision %d",
			step, view, revision)
	}
}

func filingJ40AssertExclusion(t *testing.T, a *app, batch, officer string) {
	t.Helper()
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.paper_batch_exclusion
		 WHERE batch = $1 AND officer = $2 AND reason = $3`,
		batch, officer, "Conflict of interest"); got != 1 {
		t.Fatalf("exclusion rows for %s/%s = %d, want 1", batch, officer, got)
	}
}

func filingJ40AssertWorkList(t *testing.T, a *app, target string) {
	t.Helper()
	work := journeyCall(t, a, "supervisor reads paper work list", http.MethodGet,
		filing.FilingWorkPath+"?kind="+filing.WorkKindPaperReallocation,
		filingJ40Supervisor, "")
	items := journeyDecodeResponse[[]filing.WorkItem](t,
		"supervisor reads paper work list", work, http.StatusOK)
	found := false
	for _, item := range items {
		if item.Reference == target && item.Kind == filing.WorkKindPaperReallocation &&
			item.SubjectKind == "paper_batch" && item.Office == "A" &&
			item.Reason == "pending_reallocation" {
			found = true
		}
	}
	if !found {
		t.Fatalf("supervisor paper work list = %+v, want pending batch %s",
			items, target)
	}
}

func TestFilingJ40AllocationThroughHTTP(t *testing.T) {
	t.Parallel()
	a, batches := filingJ40Setup(t)
	filingJ40RunLoadBatches(t, a, batches[:3])
	target := batches[3].Reference
	filingJ40Receive(t, a, "receive target batch", target)
	filingJ40Allocate(t, a, "allocate target batch")
	filingJ40AssertAllocated(t, a, "target allocation", target,
		filingJ40PrincipalCaptureB, 5)

	rejected := filingJ40Reject(t, a, "capture B rejects target batch",
		target, filingJ40CaptureB)
	filingJ40AssertPending(t, "rejected batch", rejected, 6)
	filingJ40AssertExclusion(t, a, target, filingJ40PrincipalCaptureB)

	filingJ40Allocate(t, a, "reallocate target batch")
	filingJ40AssertAllocated(t, a, "target reallocation", target,
		filingJ40PrincipalCaptureA, 7)

	secondRejected := filingJ40Reject(t, a, "capture A rejects target batch",
		target, filingJ40CaptureA)
	filingJ40AssertPending(t, "second rejected batch", secondRejected, 8)
	filingJ40Allocate(t, a, "allocate with every officer excluded")
	exhausted := filingJ40ReadBatch(t, a, "read exhausted batch", target)
	filingJ40AssertPending(t, "exhausted batch", exhausted, 8)
	filingJ40AssertWorkList(t, a, target)
}

const (
	j14Supervisor = "capture-supervisor-a"
	j14Stamp      = "2027-01-19"
	j14Due        = "2027-01-20"
	j14Discard    = "filing_draft_discarded"
	j14Sales      = "box_01_std_sales"
	j14First      = "240000.00"
	j14Second     = "250000.00"
	j14Fields     = 45
)

func j14Form(pack *countrypack.Pack) {
	for i := range pack.Filing.Definitions {
		def := &pack.Filing.Definitions[i]
		if def.ReturnType != "vat_monthly" {
			continue
		}
		for len(def.Fields) < j14Fields {
			def.Fields = append(def.Fields, countrypack.ReturnField{
				ID: fmt.Sprintf("extra_%02d", len(def.Fields)), Type: countrypack.FieldTypeMoney,
			})
		}
	}
}

func j14Snapshot(t *testing.T, a *app) string {
	t.Helper()
	return readJSONString(t, a.filingStore, `SELECT jsonb_build_array(
        (SELECT jsonb_agg(b ORDER BY reference) FROM paper_batch b),
        (SELECT jsonb_agg(d ORDER BY reference) FROM paper_document d),
        (SELECT jsonb_agg(r ORDER BY reference) FROM filing_receipt r),
        (SELECT jsonb_agg(o ORDER BY reference) FROM obligation o),
        (SELECT jsonb_agg(a ORDER BY pass_no) FROM capture_attempt a),
        (SELECT jsonb_agg(c ORDER BY id) FROM capture_discrepancy c),
        (SELECT jsonb_agg(d ORDER BY "return") FROM return_draft d),
        (SELECT jsonb_agg(v ORDER BY "return", version_no) FROM return_version v),
        (SELECT jsonb_agg(event_id ORDER BY event_id) FROM outbox))::text`)
}

type j14Problem struct {
	status          int
	pointer, reason string
}

func j14Refuse(t *testing.T, a *app, step, path, token, body string, want j14Problem) {
	t.Helper()
	before := j14Snapshot(t, a)
	resp := journeyCall(t, a, step, http.MethodPost, path, token, body)
	problem := journeyProblemResponse(t, step, resp, want.status)
	if len(problem.Errors) != 1 || problem.Errors[0].Pointer != want.pointer ||
		problem.Errors[0].Reason != want.reason || problem.Errors[0].Detail == "" {
		t.Fatalf("%s: refusal = %+v", step, problem)
	}
	if after := j14Snapshot(t, a); after != before {
		t.Fatalf("%s changed business state: %s to %s", step, before, after)
	}
}

func j14Receipt(t *testing.T, a *app, clk *filingClock, stamp string) (paper.DocumentView, string) {
	t.Helper()
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)
	clk.toDay(stamp)
	ob := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	if ob.EffectiveDueDate != j14Due {
		t.Fatalf("due date = %s", ob.EffectiveDueDate)
	}
	var draft string
	if stamp == j14Due {
		draft = filingOpenReturn(t, a, testTokenApplicant1, ob.Reference).Reference
		filingJ30SaveDraft(t, a, draft, "6000.00")
	}
	body := journeyBody(t, "counter", map[string]any{
		"tin": fx.TIN, "return_type": "vat_monthly", "period_start": ob.PeriodStart,
		"stamp_date": stamp, "office": "A",
	})
	resp := a.filingSubmitCall(t, "counter", http.MethodPost, "/api/v1/paper-receipts", filingJ40Intake, body, "j14-paper")
	doc := journeyDecodeResponse[paper.DocumentView](t, "counter", resp, http.StatusCreated)
	if doc.Obligation != ob.Reference || doc.StampDate != stamp || doc.Receipt.FiledOn != stamp ||
		doc.CaptureMode != countrypack.CaptureModeDouble || doc.State != paper.DocumentStateReceived {
		t.Fatalf("counter receipt = %+v", doc)
	}
	if n := readJSONCount(t, a.filingStore, `SELECT count(*) FROM paper_document d JOIN obligation o ON o.reference=d.obligation
        JOIN filing_receipt r ON r.reference=d.receipt WHERE o.state='filed' AND o.first_filed_on=$1`, stamp); n != 1 {
		t.Fatalf("filed obligations with counter receipt = %d, want 1", n)
	}
	return doc, draft
}

func j14Batch(t *testing.T, a *app, document string) {
	t.Helper()
	resp := journeyCall(t, a, "assembly", http.MethodPost, "/api/v1/paper-batches", filingJ40DispatchA, "")
	batches := journeyDecodeResponse[paper.BatchAssemblyView](t, "assembly", resp, http.StatusCreated).Batches
	if len(batches) != 1 || len(batches[0].Documents) != 1 || batches[0].Documents[0].Reference != document {
		t.Fatalf("expected one batch with %s, got %+v", document, batches)
	}
	batch := batches[0].Reference
	for _, move := range []struct{ action, actor, body, state string }{
		{"confirmation", filingJ40DispatchA, "", paper.BatchStatePrepared},
		{"dispatch", filingJ40DispatchA, `{"physical_count":1}`, paper.BatchStateSent},
		{"receipt", filingJ40DispatchB, `{"physical_count":1}`, paper.BatchStateReceived},
	} {
		path := filingJ40BatchPath(batch, move.action)
		if move.state == paper.BatchStateSent {
			j14Refuse(t, a, "wrong count", path, move.actor, `{"physical_count":2}`, j14Problem{http.StatusConflict, "/physical_count", "count_mismatch"})
		}
		reply := journeyCall(t, a, move.action, http.MethodPost, path, move.actor, move.body)
		if view := journeyDecodeResponse[paper.BatchView](t, move.action, reply, http.StatusOK); view.State != move.state {
			t.Fatalf("%s = %+v", move.action, view)
		}
	}
	filingJ40Allocate(t, a, "allocate")
	filingJ40AssertAllocated(t, a, "allocated", batch, filingJ40PrincipalCaptureA, 5)
}

func j14OpenSecondPass(t *testing.T, a *app, path, actor string) {
	t.Helper()
	j14Refuse(t, a, "repeat officer", path, filingJ40CaptureA, "", j14Problem{http.StatusForbidden, "/officer", "separation_of_duties"})
	blank := journeyCall(t, a, "open second", http.MethodPost, path, actor, "")
	view := journeyDecodeResponse[paper.CaptureAttemptView](t, "open second", blank, http.StatusOK)
	if view.PassNo != 2 || view.Fields == nil || len(view.Fields) != 0 || bytes.Contains(blank.Body, []byte(j14First)) {
		t.Fatalf("second workspace = %s", blank.Body)
	}

}

func j14Capture(t *testing.T, a *app, path string) {
	t.Helper()
	def, ok := a.pack.ReturnDefinition("vat_monthly", "2026-12-15")
	if !ok || len(def.Fields) != j14Fields {
		t.Fatalf("expected 45 VAT fields, got %d", len(def.Fields))
	}
	fields := map[string]string{}
	for _, field := range def.Fields {
		fields[field.ID] = "900.00"
	}
	fields["box_02_output_vat"] = "25000.00"
	fields["box_03_input_vat"] = "9000.00"
	fields["box_04_import_vat"] = "1000.00"
	fields["box_05_net_tax_due"] = "15000.00"
	for i, actor := range []string{filingJ40CaptureA, filingJ40CaptureB} {
		if i == 1 {
			j14OpenSecondPass(t, a, path, actor)
		}
		fields[j14Sales] = []string{j14First, j14Second}[i]
		resp := journeyStepRequest(t, a, actor, http.MethodPost, path, actor, map[string]any{"fields": fields})
		saved := journeyDecodeResponse[paper.CaptureAttemptView](t, actor, resp, http.StatusOK)
		if saved.PassNo != i+1 || len(saved.Fields) != j14Fields || saved.DocumentState != paper.DocumentStateInCapture ||
			(i == 1 && bytes.Contains(resp.Body, []byte(j14First))) {
			t.Fatalf("%s capture = %s", actor, resp.Body)
		}
		if count := readJSONCount(t, a.filingStore, `SELECT count(*) FROM capture_attempt`); count != int64(i+1) {
			t.Fatalf("attempts after %s = %d", actor, count)
		}
	}
}

func TestFilingJ14PaperPathThroughHTTP(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stamp, capture string }{
		{"early", j14Stamp, "2027-02-10"},
		{"due_with_draft", j14Due, "2027-01-25"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := startAppWithDelivery(t, newTestDatabase(t, "filingj14").url, j14Form, deliveryStepped, map[string]string{accountingFixtureDir: ""})
			clk := newFilingClock(t, a)
			doc, draft := j14Receipt(t, a, clk, tc.stamp)
			j14Batch(t, a, doc.Reference)
			clk.atLocal(tc.capture, "10:00:00")
			path := "/api/v1/paper-documents/" + doc.Reference
			j14Capture(t, a, path+"/capture-attempts")
			if readJSONCount(t, a.filingStore, `SELECT count(*) FROM return_version`) != 0 {
				t.Fatal("unresolved capture created a version")
			}
			j14Resolve(t, a, path)
			ref := j14CapturedReturn(t, a, doc.Reference)
			j14Post(t, a, ref, tc.stamp)
			j14CheckDraft(t, a, ref, draft)
		})
	}
}

func j14Resolve(t *testing.T, a *app, path string) {
	t.Helper()
	resp := journeyCall(t, a, "only differing fields", http.MethodGet, path+"/discrepancies", j14Supervisor, "")
	list := journeyDecodeResponse[[]map[string]any](t, "only differing fields", resp, http.StatusOK)
	if len(list) != 1 || len(list[0]) != 5 || list[0]["pointer"] != "/fields/"+j14Sales ||
		list[0]["pass1_value"] != j14First || list[0]["pass2_value"] != j14Second || list[0]["revision"] != float64(1) {
		t.Fatalf("review = %s", resp.Body)
	}
	resolve := fmt.Sprintf("/api/v1/capture-discrepancies/%s/resolution", list[0]["id"])
	body := journeyBody(t, "choose second", map[string]any{"revision": 1, "resolved_value": j14Second})
	for _, actor := range []string{filingJ40CaptureA, filingJ40CaptureB} {
		j14Refuse(t, a, "contributor resolves", resolve, actor, body, j14Problem{http.StatusForbidden, "/officer", "separation_of_duties"})
	}
	answer := journeyCall(t, a, "resolve", http.MethodPost, resolve, j14Supervisor, body)
	result := journeyDecodeResponse[paper.CaptureResolution](t, "resolve", answer, http.StatusOK)
	if result.DocumentState != "captured" || result.Revision != 2 || string(result.ResolvedValue) != `"250000.00"` {
		t.Fatalf("resolution = %+v", result)
	}
	if n := readJSONCount(t, a.filingStore, `SELECT count(*) FROM capture_discrepancy c JOIN paper_document d ON d.reference=c.document
        WHERE d.state='captured' AND d.revision=4 AND c.resolved_by='principal-capture-supervisor-a'
        AND c.resolved_value=c.pass2_value AND c.resolved_value='"250000.00"' AND c.revision=2`); n != 1 {
		t.Fatalf("captured with chosen value = %d, want 1", n)
	}
}

func j14CapturedReturn(t *testing.T, a *app, document string) string {
	t.Helper()
	resp := journeyCall(t, a, "read captured document", http.MethodGet, "/api/v1/paper-documents/"+document, filingJ40Intake, "")
	doc := journeyDecodeResponse[paper.DocumentView](t, "captured document", resp, http.StatusOK)
	if doc.State != "captured" || doc.ResultingReturn == "" || doc.ResultingVersion != 1 {
		t.Fatalf("document %s in %s points to %q/v%d, want captured with version 1", document, doc.State, doc.ResultingReturn, doc.ResultingVersion)
	}
	return doc.ResultingReturn
}

func j14Post(t *testing.T, a *app, ref, stamp string) {
	t.Helper()
	path := filingJ19ReturnPath(ref) + "/versions/1"
	resp := journeyCall(t, a, "counter version", http.MethodGet, path, testTokenApplicant1, "")
	v := journeyDecodeResponse[filing.ReturnVersionView](t, "counter version", resp, http.StatusOK)
	if v.Channel != filing.ReturnChannelCounter || v.FiledOn != stamp || !v.FiledAt.Equal(a.clock.Now()) ||
		v.State != filing.ReturnStateHandedOver || len(v.History) != 3 || v.History[0].ToState != filing.ReturnStateSubmitted ||
		len(v.Content.Fields) != j14Fields || string(v.Content.Fields[j14Sales]) != `"250000.00"` {
		t.Fatalf("captured version = %+v", v)
	}
	resp = journeyCall(t, a, "counter assessment", http.MethodGet, path+"/assessment", testTokenApplicant1, "")
	assessment := journeyDecodeResponse[filing.AssessmentView](t, "assessment", resp, http.StatusOK)
	if assessment.FiledOn != stamp || assessment.DueDate != j14Due || assessment.DaysLate != 0 ||
		assessment.Outcome != filing.AssessmentOutcomePassed || assessment.AssessedTaxDue != "15000.00" {
		t.Fatalf("counter assessment = %+v", assessment)
	}
	filingJ30DispatchUntil(t, a, "counter acknowledgement", func() bool {
		return filingJ30VersionState(t, a, ref, 1) == filing.ReturnStatePosted
	})
	if journal := readJSONString(t, a.accountingStore,
		`SELECT string_agg(kind || ':' || version_no || ':' || amount, ',') FROM accounting.journal WHERE return_reference = $1`, ref); journal != "post:1:15000.00" {
		t.Fatalf("counter journal = %q", journal)
	}
	for _, table := range []string{"filing_receipt", "return_version", "assessment", "liability_handoff"} {
		if n := readJSONCount(t, a.filingStore, "SELECT count(*) FROM "+table); n != 1 {
			t.Fatalf("%s rows = %d, want 1", table, n)
		}
	}
}

func j14CheckDraft(t *testing.T, a *app, ref, draft string) {
	t.Helper()
	if n := readJSONCount(t, a.filingStore, `SELECT count(*) FROM return_draft`); n != 0 {
		t.Fatalf("remaining drafts = %d", n)
	}
	n := readJSONCount(t, a.store, `SELECT count(*) FROM owner_notice WHERE family=$1`, j14Discard)
	if draft == "" {
		if n != 0 {
			t.Fatalf("discard notices without draft = %d", n)
		}
		return
	}
	if draft != ref || n != 1 {
		t.Fatalf("return = %s, draft = %s, notices = %d", ref, draft, n)
	}
	body := readJSONString(t, a.store, `SELECT body FROM owner_notice WHERE family=$1`, j14Discard)
	if !strings.Contains(body, "digital draft") || !strings.Contains(body, "discarded") || !strings.Contains(body, "paper return") {
		t.Fatalf("draft discard notice = %q", body)
	}
}
