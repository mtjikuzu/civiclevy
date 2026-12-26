package e2e

import (
	"fmt"
	"net/http"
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
