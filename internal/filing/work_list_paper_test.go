package filing_test

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f5aSeedPaperReallocation(t *testing.T, st *store.Store, batch, office, state string,
	withDocument bool,
) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`INSERT INTO paper_batch
		 (reference, office, return_type, state, system_count, revision)
		 VALUES ($1, $2, 'vat_monthly', $3, $4, 6)`,
		batch, office, state, boolInt(withDocument)); err != nil {
		t.Fatalf("seed paper batch %s: %v", batch, err)
	}
	if !withDocument {
		return
	}
	receipt := "receipt-" + batch
	if _, err := st.Exec(t.Context(),
		`INSERT INTO filing_receipt
		 (reference, kind, serial, digest, issued_at, credential_reference, credential)
		 VALUES ($1, 'fact_of_filing', $2, $3, '2027-01-19T09:00:00Z', $4, 'credential')`,
		receipt, "SER-"+batch,
		"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"cred-"+batch); err != nil {
		t.Fatalf("seed paper receipt %s: %v", receipt, err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO paper_document
		 (reference, receipt, registration_reference, return_type, obligation,
		  stamp_date, office, capture_mode, state, batch, received_by, revision)
		 VALUES ($1, $2, 'typereg-paper', 'vat_monthly', $3, '2027-01-19', $4,
		         'double', 'batched', $5, 'principal-intake-a', 2)`,
		"paper-"+batch, receipt, "ob-"+batch, office, batch); err != nil {
		t.Fatalf("seed paper document for %s: %v", batch, err)
	}
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func TestF5bWorkListShowsPendingPaperReallocationToSupervisors(t *testing.T) {
	t.Parallel()
	f := newF5aFixture(t)
	f5aSeedRegistration(t, f.st, "typereg-paper", "ob-paper-batch-a", "000000201",
		"principal-owner", "A")
	f5aSeedPaperReallocation(t, f.st, "paper-batch-a", "A", "pending_reallocation", true)
	f5aSeedPaperReallocation(t, f.st, "paper-batch-b", "B", "pending_reallocation", false)
	f5aSeedPaperReallocation(t, f.st, "paper-batch-allocated", "A", "allocated", false)

	items := decodeF5aItems(t, f5aList(t, f,
		f2gSupervisorA(), filing.FilingWorkPath+"?kind="+filing.WorkKindPaperReallocation))
	want := filing.WorkItem{
		Reference: "paper-batch-a", Kind: filing.WorkKindPaperReallocation,
		SubjectKind: "paper_batch", SubjectReference: "paper-batch-a",
		SubjectRevision: 6, Office: "A", MayDecide: false,
		Reason: "pending_reallocation",
	}
	if len(items) != 1 || items[0] != want {
		t.Fatalf("supervisor workflow = %+v, want [%+v]", items, want)
	}
	all := decodeF5aItems(t, f5aList(t, f, f2gSupervisorA(), filing.FilingWorkPath))
	if len(all) != 1 || all[0] != want {
		t.Fatalf("unfiltered supervisor work list = %+v, want [%+v]", all, want)
	}
	if got := decodeF5aItems(t, f5aList(t, f,
		f1eCheckerA(), filing.FilingWorkPath+"?kind="+filing.WorkKindPaperReallocation)); len(got) != 0 {
		t.Fatalf("checker paper work list = %+v, want empty", got)
	}
	wrongSegment := f2gSupervisorA()
	wrongSegment.Segments = []string{"large"}
	if got := decodeF5aItems(t, f5aList(t, f,
		wrongSegment, filing.FilingWorkPath+"?kind="+filing.WorkKindPaperReallocation)); len(got) != 0 {
		t.Fatalf("wrong segment paper work list = %+v, want empty", got)
	}
	officeB := auth.Principal{
		ID: "principal-supervisor-b", Roles: []auth.Role{auth.RoleSupervisor},
		Office: "B", Offices: []auth.Office{"B"},
	}
	gotB := decodeF5aItems(t, f5aList(t, f, officeB,
		filing.FilingWorkPath+"?kind="+filing.WorkKindPaperReallocation))
	if len(gotB) != 1 || gotB[0].Reference != "paper-batch-b" ||
		gotB[0].Office != "B" {
		t.Fatalf("office B supervisor paper work list = %+v", gotB)
	}
	unknown := f2fCall(t, f.handler, f2gSupervisorA(), http.MethodGet,
		filing.FilingWorkPath+"?kind=paper_unknown", "")
	if unknown.Code != http.StatusUnprocessableEntity {
		t.Fatalf("unknown work kind status = %d, want 422; body=%s",
			unknown.Code, unknown.Body.String())
	}
}
