package filing_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const f2iAmendedFields = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
	`"box_03_input_vat":"12000.00","box_04_import_vat":"1000.00","box_05_net_tax_due":"12000.00"}`

func f2iAmendPath(ref string) string {
	return "/api/v1/returns/" + ref + "/amendments"
}

func f2iPostedReturn(t *testing.T) (http.Handler, *store.Store, string) {
	t.Helper()
	handler, st := f1iHandler(t)
	opened := f1sSeedAndOpen(t, handler, st, f1jCleanDraft)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f2i-first"), http.StatusCreated)
	handoffRef, businessRef := f1uHandoff(t, st)
	ackAt := f1iInstant.Add(5 * time.Second)
	ack := f1uAcknowledgement(t, handoffRef, []string{businessRef}, f1uJournalReference, ackAt)
	event := f1uAcknowledgementEvent(t, "f2i-ack", ack, ackAt)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(f1iPack(t)).Apply))
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("post first return version: %v", err)
	}
	return handler, st, opened.Reference
}

func f2iSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(), `SELECT
		COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v."return", v.version_no)
		          FROM return_version v), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(vh)::text, ',' ORDER BY vh.id)
		          FROM return_version_history vh), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(d)::text, ',' ORDER BY d."return")
		          FROM return_draft d), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(tr)::text, ',' ORDER BY tr.reference)
		          FROM tax_return tr), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		          FROM obligation o), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(oh)::text, ',' ORDER BY oh.id)
		          FROM obligation_history oh), '') || '|' ||
		COALESCE((SELECT string_agg(event_id || ':' || event_type || ':' || data::text, ',' ORDER BY event_id)
		          FROM outbox), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		          FROM filing_receipt r), '') || '|' ||
		COALESCE((SELECT last_value::text || ':' || is_called::text
		          FROM filing_receipt_reference_seq), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(a)::text, ',' ORDER BY a."return", a.version_no)
		          FROM assessment a), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.reference)
		          FROM liability_handoff h), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(e)::text, ',' ORDER BY e.handoff, e.sequence)
		          FROM liability_handoff_entry e), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(s)::text, ',' ORDER BY s."return", s.sequence)
		          FROM return_standing s), '') || '|' ||
		COALESCE((SELECT string_agg(source || ':' || event_id, ',' ORDER BY source, event_id)
		          FROM inbox_event), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F2i snapshot: %v", err)
	}
	return snapshot
}

func f2iVersionRow(t *testing.T, st *store.Store, ref string, version int) string {
	t.Helper()
	var row string
	if err := st.QueryRow(t.Context(),
		`SELECT to_jsonb(v)::text FROM return_version v
		 WHERE v."return" = $1 AND v.version_no = $2`, ref, version).Scan(&row); err != nil {
		t.Fatalf("read version row %s/v%d: %v", ref, version, err)
	}
	return row
}

func f2iObligationRow(t *testing.T, st *store.Store) string {
	t.Helper()
	var row string
	if err := st.QueryRow(t.Context(), `SELECT
		to_jsonb(o)::text || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.id)
		          FROM obligation_history h WHERE h.obligation = o.reference), '')
		FROM obligation o WHERE o.reference = 'ob-1'`).Scan(&row); err != nil {
		t.Fatalf("read obligation row: %v", err)
	}
	return row
}

func f2iAssertStartResponse(t *testing.T, view filing.ReturnView, ref string) {
	t.Helper()
	if view.Reference != ref || view.State != filing.ReturnStateDraft ||
		view.Revision != 1 || view.DefinitionVersion != 1 ||
		view.UpdatedBy != "principal-owner" || view.Currency != "example" ||
		string(view.Fields["box_03_input_vat"]) != `"9000.00"` ||
		string(view.Fields["box_05_net_tax_due"]) != `"15000.00"` {
		t.Fatalf("amendment start = %+v, want draft copied from version 1", view)
	}
}

func f2iStartAndEdit(t *testing.T, handler http.Handler, ref string) {
	t.Helper()
	started := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2iAmendPath(ref), `{"reason":"Correct input VAT"}`), http.StatusCreated)
	f2iAssertStartResponse(t, started, ref)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(ref), `{"revision":1,"fields":`+f2iAmendedFields+`}`),
		http.StatusOK)
}

func TestF2iAmendmentCreatesVersionTwoAndLeavesVersionOneAndObligationUnchanged(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2iPostedReturn(t)
	versionOne := f2iVersionRow(t, st, ref, 1)
	obligation := f2iObligationRow(t, st)

	started := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2iAmendPath(ref), `{"reason":"  Correct input VAT  "}`), http.StatusCreated)
	f2iAssertStartResponse(t, started, ref)
	var basedOn int
	var reason string
	if err := st.QueryRow(t.Context(),
		`SELECT based_on_version, reason FROM return_draft WHERE "return" = $1`, ref).
		Scan(&basedOn, &reason); err != nil {
		t.Fatalf("read amendment draft: %v", err)
	}
	if basedOn != 1 || reason != "Correct input VAT" {
		t.Fatalf("amendment draft = based_on %d reason %q, want version 1 with trimmed reason",
			basedOn, reason)
	}

	edited := f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(ref), `{"revision":1,"fields":`+f2iAmendedFields+`}`),
		http.StatusOK)
	if edited.Revision != 2 || string(edited.Fields["box_03_input_vat"]) != `"12000.00"` ||
		string(edited.Fields["box_05_net_tax_due"]) != `"12000.00"` {
		t.Fatalf("edited amendment draft = %+v, want revision 2 with edited boxes", edited)
	}

	submitted := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), ref,
		`{"acknowledged_warnings":[],"confirm_supersede":true}`, "f2i-amend"),
		http.StatusCreated)
	if submitted.Return != ref || submitted.Version != 2 ||
		submitted.Kind != filing.ReturnKindTaxpayerAmendment || submitted.PriorVersion != 1 ||
		submitted.Reason != "Correct input VAT" || submitted.State != filing.ReturnStateSubmitted ||
		submitted.Receipt == nil || submitted.Receipt.Version != 2 ||
		string(submitted.Content.Fields["box_03_input_vat"]) != `"12000.00"` {
		t.Fatalf("amended version = %+v, want version 2 linked to version 1", submitted)
	}
	if submitted.Digest == f1lExpectedDigest(t) {
		t.Fatalf("amended version digest %s equals the original digest", submitted.Digest)
	}

	if got := f2iVersionRow(t, st, ref, 1); got != versionOne {
		t.Fatalf("version 1 changed:\nbefore=%s\nafter=%s", versionOne, got)
	}
	if got := f2iObligationRow(t, st); got != obligation {
		t.Fatalf("obligation changed:\nbefore=%s\nafter=%s", obligation, got)
	}
	detail := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 2), "", ""), http.StatusOK)
	if detail.State != filing.ReturnStateAssessed || detail.PriorVersion != 1 ||
		string(detail.Content.Fields["box_05_net_tax_due"]) != `"12000.00"` {
		t.Fatalf("stored version 2 = %+v, want assessed", detail)
	}
	first := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 1), "", ""), http.StatusOK)
	if first.State != filing.ReturnStatePosted || first.Kind != filing.ReturnKindOriginal ||
		first.Digest != f1lExpectedDigest(t) {
		t.Fatalf("version 1 read = %+v, want the original posted version", first)
	}
	f2iAssertAmendmentCounts(t, st, ref)
}

func f2iAssertAmendmentCounts(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	var versions, receipts, assessments, standing, handoffs, amendedEvents int
	if err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM return_version WHERE "return" = $1),
		(SELECT count(*) FROM filing_receipt WHERE "return" = $1),
		(SELECT count(*) FROM assessment WHERE "return" = $1),
		(SELECT count(*) FROM return_standing WHERE "return" = $1),
		(SELECT count(*) FROM liability_handoff WHERE "return" = $1),
		(SELECT count(*) FROM outbox WHERE event_type = $2
		   AND data->>'kind' = $3)`,
		ref, filing.EventType(filing.ActionReturnSubmitted),
		filing.ReturnKindTaxpayerAmendment).
		Scan(&versions, &receipts, &assessments, &standing, &handoffs, &amendedEvents); err != nil {
		t.Fatalf("read amendment counts: %v", err)
	}
	if versions != 2 || receipts != 2 || assessments != 2 || standing != 1 ||
		handoffs != 1 || amendedEvents != 1 {
		t.Fatalf("amendment counts = versions %d receipts %d assessments %d standing %d "+
			"handoffs %d amended events %d, want 2/2/2/1/1/1",
			versions, receipts, assessments, standing, handoffs, amendedEvents)
	}
	var latest, standingVersion int
	if err := st.QueryRow(t.Context(),
		`SELECT latest_version_no, standing_version FROM tax_return WHERE reference = $1`,
		ref).Scan(&latest, &standingVersion); err != nil {
		t.Fatalf("read return version counters: %v", err)
	}
	if latest != 2 || standingVersion != 1 {
		t.Fatalf("return counters = latest %d standing %d, want 2 and 1 before F2j", latest, standingVersion)
	}
}

func TestF2iRefusesAnUnchangedAmendmentWithoutWriting(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2iPostedReturn(t)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2iAmendPath(ref), `{"reason":"Correct input VAT"}`), http.StatusCreated)
	before := f2iSnapshot(t, st)

	rec := f1lSubmit(t, handler, f1eOwner1(), ref,
		`{"acknowledged_warnings":[],"confirm_supersede":true}`, "f2i-unchanged")
	f1iAssertProblem(t, rec, http.StatusConflict, "/fields", "nothing_changed")
	if got := f2iSnapshot(t, st); got != before {
		t.Fatalf("unchanged amendment changed state:\nbefore=%s\nafter=%s", before, got)
	}
}

func TestF2iRefusesAmendmentSubmissionWithoutConfirmation(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2iPostedReturn(t)
	f2iStartAndEdit(t, handler, ref)
	before := f2iSnapshot(t, st)

	for i, body := range []string{`{}`, `{"confirm_supersede":false}`} {
		rec := f1lSubmit(t, handler, f1eOwner1(), ref, body, "f2i-no-confirm-"+jsonNumber(i))
		f1iAssertProblem(t, rec, http.StatusUnprocessableEntity,
			"/confirm_supersede", "confirmation_required")
		if got := f2iSnapshot(t, st); got != before {
			t.Fatalf("unconfirmed amendment changed state:\nbefore=%s\nafter=%s", before, got)
		}
	}
}

func TestF2iStartRefusalsLeaveStateUnchanged(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2iPostedReturn(t)
	before := f2iSnapshot(t, st)
	cases := []struct {
		name    string
		actor   auth.Principal
		body    string
		status  int
		pointer string
		reason  string
	}{
		{"absent reason", f1eOwner1(), `{}`, http.StatusUnprocessableEntity,
			"/reason", "reason_required"},
		{"blank reason", f1eOwner1(), `{"reason":"   "}`, http.StatusUnprocessableEntity,
			"/reason", "reason_required"},
		{"long reason", f1eOwner1(), `{"reason":"` + strings.Repeat("x", 501) + `"}`,
			http.StatusUnprocessableEntity, "/reason", "too_long"},
		{"other applicant", f1eOwner2(), `{"reason":"Correct input VAT"}`,
			http.StatusNotFound, "", ""},
		{"staff", f1eCheckerA(), `{"reason":"Correct input VAT"}`,
			http.StatusNotFound, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f1iRequest(t, handler, tc.actor, http.MethodPost, f2iAmendPath(ref), tc.body)
			f1iAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
			if got := f2iSnapshot(t, st); got != before {
				t.Fatalf("%s changed state:\nbefore=%s\nafter=%s", tc.name, before, got)
			}
		})
	}
	noPrincipal := f1iRequestNoPrincipal(t, handler, http.MethodPost, f2iAmendPath(ref),
		`{"reason":"Correct input VAT"}`)
	f1iAssertProblem(t, noPrincipal, http.StatusUnauthorized, "", "")
	malformed := f1iRequest(t, handler, f1eOwner1(), http.MethodPost, f2iAmendPath(ref), `{`)
	f1iAssertProblem(t, malformed, http.StatusBadRequest, "", "")
	missing := f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2iAmendPath("return-missing"), `{"reason":"Correct input VAT"}`)
	f1iAssertProblem(t, missing, http.StatusNotFound, "", "")
	wrongMethod := f1iRequest(t, handler, f1eOwner1(), http.MethodGet, f2iAmendPath(ref), "")
	f1iAssertProblem(t, wrongMethod, http.StatusMethodNotAllowed, "", "")
	if got := f2iSnapshot(t, st); got != before {
		t.Fatalf("refused amendment starts changed state:\nbefore=%s\nafter=%s", before, got)
	}
}

func TestF2iRefusesSecondAmendmentWhileDraftOpen(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2iPostedReturn(t)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2iAmendPath(ref), `{"reason":"First amendment"}`), http.StatusCreated)
	before := f2iSnapshot(t, st)
	rec := f1iRequest(t, handler, f1eOwner1(), http.MethodPost, f2iAmendPath(ref),
		`{"reason":"Second amendment"}`)
	f1iAssertProblem(t, rec, http.StatusConflict, "/return", "return_already_exists")
	if got := f2iSnapshot(t, st); got != before {
		t.Fatalf("second amendment start changed state:\nbefore=%s\nafter=%s", before, got)
	}

	openHandler, openStore := f1iHandler(t)
	f1iSeedRegistration(t, openStore, "typereg-open")
	f1iSeedObligation(t, openStore, "typereg-open", "ob-open", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, openHandler, "ob-open")
	before = f2iSnapshot(t, openStore)
	rec = f1iRequest(t, openHandler, f1eOwner1(), http.MethodPost,
		f2iAmendPath(opened.Reference), `{"reason":"Amend an open return"}`)
	f1iAssertProblem(t, rec, http.StatusConflict, "/return", "return_already_exists")
	if got := f2iSnapshot(t, openStore); got != before {
		t.Fatalf("amendment start on open return changed state:\nbefore=%s\nafter=%s", before, got)
	}
}

func TestF2iAmendmentRunsTheSharedValidationPath(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2iPostedReturn(t)
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2iAmendPath(ref), `{"reason":"Correct input VAT"}`), http.StatusCreated)
	fields := `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
		`"box_03_input_vat":"12000.00","box_04_import_vat":"1000.00",` +
		`"box_05_net_tax_due":"15000.00"}`
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(ref), `{"revision":1,"fields":`+fields+`}`), http.StatusOK)
	before := f2iSnapshot(t, st)

	rec := f1lSubmit(t, handler, f1eOwner1(), ref,
		`{"acknowledged_warnings":[],"confirm_supersede":true}`, "f2i-invalid")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid amendment status = %d, want 422; body=%s", rec.Code, rec.Body.String())
	}
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatalf("decode invalid amendment problem: %v; body=%s", err, rec.Body.String())
	}
	found := false
	for _, issue := range problem.Errors {
		if issue.Pointer == "/fields/box_05_net_tax_due" &&
			issue.Reason == "total_mismatch" && issue.Detail != "" {
			found = true
		}
	}
	if !found {
		t.Fatalf("invalid amendment issues = %+v, want total_mismatch at box 5",
			problem.Errors)
	}
	if got := f2iSnapshot(t, st); got != before {
		t.Fatalf("invalid amendment changed state:\nbefore=%s\nafter=%s", before, got)
	}
}
