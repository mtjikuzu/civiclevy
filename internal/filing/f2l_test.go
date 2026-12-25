package filing_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f2lComparisonPath(ref string, version int, with string) string {
	return f1lVersionPath(ref, version) + "/comparison?with=" + with
}

func f2lRequestComparison(t *testing.T, handler http.Handler, actor auth.Principal,
	target string,
) filing.ReturnComparison {
	t.Helper()
	rec := f1lRequest(t, handler, actor, http.MethodGet, target, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("comparison status = %d, want 200; body=%s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("comparison Content-Type = %q, want application/json", got)
	}
	var comparison filing.ReturnComparison
	if err := json.Unmarshal(rec.Body.Bytes(), &comparison); err != nil {
		t.Fatalf("decode comparison: %v; body=%s", err, rec.Body.String())
	}
	return comparison
}

type f2lExpectedChange struct {
	pointer    string
	original   string
	revised    string
	difference string
}

func f2lAssertChanges(t *testing.T, changes []filing.ReturnChange,
	want []f2lExpectedChange,
) {
	t.Helper()
	if len(changes) != len(want) {
		t.Fatalf("changes = %+v, want %d entries", changes, len(want))
	}
	for index, expected := range want {
		got := changes[index]
		if got.Pointer != expected.pointer ||
			string(got.Original) != expected.original ||
			string(got.Revised) != expected.revised ||
			got.Difference != expected.difference {
			t.Fatalf("change %d = %+v, want pointer %s original %s revised %s difference %q",
				index, got, expected.pointer, expected.original, expected.revised,
				expected.difference)
		}
	}
}

func TestF2lComparisonReturnsChangedBoxesWithPointersAndSignedDifferences(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2iPostedReturn(t)
	f2iStartAndEdit(t, handler, ref)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), ref,
		`{"acknowledged_warnings":[],"confirm_supersede":true}`, "f2l-amend"),
		http.StatusCreated)
	before := f2iSnapshot(t, st)

	forward := f2lRequestComparison(t, handler, f1eOwner1(),
		f2lComparisonPath(ref, 2, "1"))
	if forward.Return != ref || forward.Version != 2 || forward.With != 1 ||
		forward.Currency != "example" || forward.TaxDueChange != "-3000.00" {
		t.Fatalf("comparison metadata = %+v, want return %s version 2 with 1 tax due -3000.00",
			forward, ref)
	}
	f2lAssertChanges(t, forward.Changes, []f2lExpectedChange{
		{"/fields/box_03_input_vat", `"9000.00"`, `"12000.00"`, "3000.00"},
		{"/fields/box_05_net_tax_due", `"15000.00"`, `"12000.00"`, "-3000.00"},
	})

	reverse := f2lRequestComparison(t, handler, f1eOwner1(),
		f2lComparisonPath(ref, 1, "2"))
	if reverse.Version != 1 || reverse.With != 2 || reverse.TaxDueChange != "3000.00" {
		t.Fatalf("reverse comparison metadata = %+v", reverse)
	}
	f2lAssertChanges(t, reverse.Changes, []f2lExpectedChange{
		{"/fields/box_03_input_vat", `"12000.00"`, `"9000.00"`, "-3000.00"},
		{"/fields/box_05_net_tax_due", `"12000.00"`, `"15000.00"`, "3000.00"},
	})

	if got := f2iSnapshot(t, st); got != before {
		t.Fatalf("comparison read changed state:\nbefore=%s\nafter=%s", before, got)
	}
}

func TestF2lComparisonOfIdenticalVersionsListsNoChanges(t *testing.T) {
	t.Parallel()
	handler, _, ref := f2iPostedReturn(t)
	comparison := f2lRequestComparison(t, handler, f1eOwner1(),
		f2lComparisonPath(ref, 1, "1"))
	if len(comparison.Changes) != 0 || comparison.TaxDueChange != "0.00" ||
		comparison.Version != 1 || comparison.With != 1 {
		t.Fatalf("identical comparison = %+v, want no changes and zero tax due change",
			comparison)
	}
}

func TestF2lComparisonRefusesInvalidWithAndAccessWithoutChangingState(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2iPostedReturn(t)
	before := f2iSnapshot(t, st)
	cases := []struct {
		name    string
		target  string
		actor   auth.Principal
		method  string
		status  int
		pointer string
		reason  string
	}{
		{"missing with", f1lVersionPath(ref, 1) + "/comparison", f1eOwner1(),
			http.MethodGet, http.StatusUnprocessableEntity, "/with", "required"},
		{"empty with", f1lVersionPath(ref, 1) + "/comparison?with=", f1eOwner1(),
			http.MethodGet, http.StatusUnprocessableEntity, "/with", "required"},
		{"zero with", f2lComparisonPath(ref, 1, "0"), f1eOwner1(),
			http.MethodGet, http.StatusUnprocessableEntity, "/with", "invalid_format"},
		{"negative with", f2lComparisonPath(ref, 1, "-1"), f1eOwner1(),
			http.MethodGet, http.StatusUnprocessableEntity, "/with", "invalid_format"},
		{"invalid with", f2lComparisonPath(ref, 1, "x"), f1eOwner1(),
			http.MethodGet, http.StatusUnprocessableEntity, "/with", "invalid_format"},
		{"other applicant", f2lComparisonPath(ref, 1, "1"), f1eOwner2(),
			http.MethodGet, http.StatusNotFound, "", ""},
		{"other office", f2lComparisonPath(ref, 1, "1"), f1iCheckerB(),
			http.MethodGet, http.StatusNotFound, "", ""},
		{"staff without office", f2lComparisonPath(ref, 1, "1"), auth.Principal{
			ID: "principal-nobody", Roles: []auth.Role{auth.RoleChecker},
		}, http.MethodGet, http.StatusForbidden, "/office", "office_scope"},
		{"wrong method", f2lComparisonPath(ref, 1, "1"), f1eOwner1(),
			http.MethodPost, http.StatusMethodNotAllowed, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f1lRequest(t, handler, tc.actor, tc.method, tc.target, "", "")
			f1iAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
			if got := f2iSnapshot(t, st); got != before {
				t.Fatalf("%s changed state:\nbefore=%s\nafter=%s", tc.name, before, got)
			}
		})
	}
	noPrincipal := f1iRequestNoPrincipal(t, handler, http.MethodGet,
		f2lComparisonPath(ref, 1, "1"), "")
	f1iAssertProblem(t, noPrincipal, http.StatusUnauthorized, "", "")
	if got := f2iSnapshot(t, st); got != before {
		t.Fatalf("unauthorized comparison changed state:\nbefore=%s\nafter=%s", before, got)
	}
}

func TestF2lComparisonRefusesUnknownVersionWith404(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2iPostedReturn(t)
	before := f2iSnapshot(t, st)
	cases := []struct {
		name   string
		target string
	}{
		{"missing path version", f2lComparisonPath(ref, 9, "1")},
		{"missing with version", f2lComparisonPath(ref, 1, "9")},
		{"zero path version", f2lComparisonPath(ref, 0, "1")},
		{"invalid path version", f1lVersionsPath(ref) + "/x/comparison?with=1"},
		{"missing return", f2lComparisonPath("return-missing", 1, "1")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f1lRequest(t, handler, f1eOwner1(), http.MethodGet, tc.target, "", "")
			f1iAssertProblem(t, rec, http.StatusNotFound, "", "")
			if got := f2iSnapshot(t, st); got != before {
				t.Fatalf("%s changed state:\nbefore=%s\nafter=%s", tc.name, before, got)
			}
		})
	}
}

func TestF2lComparisonRefusesWhileRegistrationViewIsNotReady(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2iPostedReturn(t)
	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-1", filing.ViewBootstrapping); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	before := f2iSnapshot(t, st)
	rec := f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f2lComparisonPath(ref, 1, "1"), "", "")
	f1iAssertProblem(t, rec, http.StatusConflict,
		"/registration_reference", "registration_view_not_ready")
	if got := f2iSnapshot(t, st); got != before {
		t.Fatalf("not-ready comparison changed state:\nbefore=%s\nafter=%s", before, got)
	}
}

func f2lAcknowledgeFirstHandoff(t *testing.T, st *store.Store) {
	t.Helper()
	handoffRef, businessRef := f1uHandoff(t, st)
	ackAt := f1iInstant.Add(5 * time.Second)
	ack := f1uAcknowledgement(t, handoffRef, []string{businessRef}, f1uJournalReference, ackAt)
	event := f1uAcknowledgementEvent(t, "f2l-ack", ack, ackAt)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(f1iPack(t)).Apply))
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("post first return version: %v", err)
	}
}

func TestF2lComparisonListsChangedScheduleCells(t *testing.T) {
	t.Parallel()
	handler, st := f4iShared(t)
	scenario := f4iScenarioIn(t, handler, st, "ob-cmp-paye", "2026-12-01")
	f1iDecodeReturn(t, scenario.save(t, "120000.00", "12000.00", f4iThreeRows()),
		http.StatusOK)
	f1lDecodeVersion(t, scenario.submit(t, "f2l-paye-v1"), http.StatusCreated)
	f2lAcknowledgeFirstHandoff(t, st)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2iAmendPath(scenario.ref), `{"reason":"Correct withholding"}`),
		http.StatusCreated)
	rows := f4iThreeRows()
	rows[1]["employee_tin"] = "000000048"
	rows[1]["paye_withheld"] = "5000.00"
	f1iDecodeReturn(t, f4iSaveMap(t, handler, scenario.ref,
		f4iPayeBody(1, "130000.00", "13000.00", rows)), http.StatusOK)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), scenario.ref,
		`{"acknowledged_warnings":[],"confirm_supersede":true}`, "f2l-paye-v2"),
		http.StatusCreated)

	comparison := f2lRequestComparison(t, handler, f1eOwner1(),
		f2lComparisonPath(scenario.ref, 2, "1"))
	if comparison.TaxDueChange != "1000.00" {
		t.Fatalf("schedule comparison tax due change = %q, want 1000.00",
			comparison.TaxDueChange)
	}
	f2lAssertChanges(t, comparison.Changes, []f2lExpectedChange{
		{"/fields/total_paye_declared", `"12000.00"`, `"13000.00"`, "1000.00"},
		{"/fields/total_remuneration", `"120000.00"`, `"130000.00"`, "10000.00"},
		{"/schedules/paye_emp_list/rows/2/employee_tin", `"000000024"`, `"000000048"`, ""},
		{"/schedules/paye_emp_list/rows/2/paye_withheld", `"4000.00"`, `"5000.00"`, "1000.00"},
	})
}

func TestF2lComparisonAllowsStaffInOfficeScope(t *testing.T) {
	t.Parallel()
	handler, _, ref := f2iPostedReturn(t)
	comparison := f2lRequestComparison(t, handler, f1eCheckerA(),
		f2lComparisonPath(ref, 1, "1"))
	if comparison.Return != ref || comparison.Version != 1 || comparison.With != 1 {
		t.Fatalf("staff comparison = %+v, want version 1 compared with itself", comparison)
	}
}
