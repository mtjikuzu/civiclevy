package filing_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f5gFieldsWithinTolerance = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
		`"box_03_input_vat":"9000.00","box_04_import_vat":"1000.00","box_05_net_tax_due":"14999.50"}`
	f5gFieldsAmended = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
		`"box_03_input_vat":"12000.00","box_04_import_vat":"1000.00","box_05_net_tax_due":"11999.50"}`
	f5gFieldsOutsideTolerance = `{"box_01_std_sales":"250000.00","box_02_output_vat":"25000.00",` +
		`"box_03_input_vat":"9000.00","box_04_import_vat":"1000.00","box_05_net_tax_due":"14500.00"}`
	f5gAutoRulePointer = "/fields/box_05_net_tax_due"
	f5gAutoRuleReason  = "total_mismatch"
)

type f5gCorrectionItem struct {
	Pointer     string
	ScheduleRef string
	Original    int64
	Corrected   int64
	Difference  int64
}

func f5gSnapshot(t *testing.T, st *store.Store) string {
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
		COALESCE((SELECT string_agg(to_jsonb(c)::text, ',' ORDER BY c."return", c.version_no, c.pointer)
		          FROM correction_item c), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.reference)
		          FROM liability_handoff h), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(e)::text, ',' ORDER BY e.handoff, e.sequence)
		          FROM liability_handoff_entry e), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(s)::text, ',' ORDER BY s."return", s.sequence)
		          FROM return_standing s), '') || '|' ||
		COALESCE((SELECT string_agg(checksum || ':' || edition::text, ',' ORDER BY checksum)
		          FROM pack_archive), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F5g snapshot: %v", err)
	}
	return snapshot
}

func f5gReadCorrections(t *testing.T, st *store.Store, ref string,
	version int,
) []f5gCorrectionItem {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT pointer, schedule_ref, original, corrected, difference
		 FROM correction_item
		 WHERE "return" = $1 AND version_no = $2 ORDER BY pointer`, ref, version)
	if err != nil {
		t.Fatalf("read correction items %s/v%d: %v", ref, version, err)
	}
	defer rows.Close()
	items := make([]f5gCorrectionItem, 0)
	for rows.Next() {
		var item f5gCorrectionItem
		if err := rows.Scan(&item.Pointer, &item.ScheduleRef, &item.Original,
			&item.Corrected, &item.Difference); err != nil {
			t.Fatalf("scan correction item %s/v%d: %v", ref, version, err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate correction items %s/v%d: %v", ref, version, err)
	}
	return items
}

func f5gAssertCorrectionItem(t *testing.T, st *store.Store, ref string,
	version int, original, corrected, difference int64,
) {
	t.Helper()
	items := f5gReadCorrections(t, st, ref, version)
	want := []f5gCorrectionItem{{
		Pointer: f5gAutoRulePointer, Original: original,
		Corrected: corrected, Difference: difference,
	}}
	if len(items) != 1 || items[0] != want[0] {
		t.Fatalf("correction items %s/v%d = %+v, want %+v", ref, version, items, want)
	}
}

func f5gCount(t *testing.T, st *store.Store, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count %q: %v", query, err)
	}
	return count
}

func f5gSaveDraft(t *testing.T, handler http.Handler, ref, fields string) {
	t.Helper()
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(ref), `{"revision":1,"fields":`+fields+`}`), http.StatusOK)
}

func f5gVersionByNumber(t *testing.T, versions []filing.ReturnVersionView,
	version int,
) filing.ReturnVersionView {
	t.Helper()
	for _, view := range versions {
		if view.Version == version {
			return view
		}
	}
	t.Fatalf("versions = %+v, want version %d", versions, version)
	return filing.ReturnVersionView{}
}

func TestF5gAutoCorrectionCreatesCorrectedVersionAndReplacesSubmitted(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	f5gSaveDraft(t, handler, opened.Reference, f5gFieldsWithinTolerance)
	submitted := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f5g-within"), http.StatusCreated)
	if submitted.Version != 1 || submitted.State != filing.ReturnStateSubmitted ||
		string(submitted.Content.Fields["box_05_net_tax_due"]) != `"14999.50"` {
		t.Fatalf("submitted version = %+v, want version 1 with the wrong total", submitted)
	}

	versions := f1lDecodeVersions(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionsPath(opened.Reference), "", ""))
	if len(versions) != 2 {
		t.Fatalf("versions = %+v, want 2", versions)
	}
	f5gAssertReplacedOriginal(t, st, f5gVersionByNumber(t, versions, 1), submitted)
	f5gAssertCorrectedVersion(t, f5gVersionByNumber(t, versions, 2), opened.Reference, submitted)
	f5gAssertVersionHistories(t, handler, opened.Reference)
	f5gAssertAssessments(t, handler, opened.Reference)
	f5gAssertCorrectionItem(t, st, opened.Reference, 2, 1499950, 1500000, -50)
	f5gAssertAutoCorrectionRows(t, st, opened.Reference)
}

func f5gAssertReplacedOriginal(t *testing.T, st *store.Store,
	view filing.ReturnVersionView, submitted filing.ReturnVersionView,
) {
	t.Helper()
	if view.Version != 1 || view.Kind != filing.ReturnKindOriginal ||
		view.State != filing.ReturnStateReplaced || view.Digest != submitted.Digest ||
		string(view.Content.Fields["box_05_net_tax_due"]) != `"14999.50"` {
		t.Fatalf("version 1 = %+v, want replaced with submitted content intact", view)
	}
	var digest string
	if err := st.QueryRow(t.Context(),
		`SELECT content_digest FROM return_version WHERE "return" = $1 AND version_no = 1`,
		view.Return).Scan(&digest); err != nil {
		t.Fatalf("read replaced version digest: %v", err)
	}
	if digest != submitted.Digest {
		t.Fatalf("version 1 stored digest = %s, want %s", digest, submitted.Digest)
	}
}

func f5gAssertCorrectedVersion(t *testing.T, view filing.ReturnVersionView,
	ref string, submitted filing.ReturnVersionView,
) {
	t.Helper()
	if view.Return != ref || view.Version != 2 ||
		view.Kind != filing.ReturnKindAutoCorrection || view.PriorVersion != 1 ||
		view.State != filing.ReturnStateHandedOver ||
		string(view.Content.Fields["box_05_net_tax_due"]) != `"15000.00"` ||
		view.Digest == submitted.Digest || view.FiledOn != submitted.FiledOn ||
		!view.FiledAt.Equal(submitted.FiledAt) {
		t.Fatalf("version 2 = %+v, want auto_correction with the computed total", view)
	}
}

func f5gAssertVersionHistories(t *testing.T, handler http.Handler, ref string) {
	t.Helper()
	first := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 1), "", ""), http.StatusOK)
	if len(first.History) != 2 ||
		first.History[1].FromState != filing.ReturnStateSubmitted ||
		first.History[1].ToState != filing.ReturnStateReplaced ||
		first.History[1].Cause != "auto_corrected" ||
		first.History[1].Actor != "filing_assessment" {
		t.Fatalf("version 1 history = %+v, want submitted then replaced", first.History)
	}
	second := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 2), "", ""), http.StatusOK)
	if len(second.History) != 3 ||
		second.History[0].ToState != filing.ReturnStateSubmitted ||
		second.History[1].ToState != filing.ReturnStateAssessed ||
		second.History[2].ToState != filing.ReturnStateHandedOver {
		t.Fatalf("version 2 history = %+v, want submitted, assessed, handed over",
			second.History)
	}
}

func f5gAssertAssessments(t *testing.T, handler http.Handler, ref string) {
	t.Helper()
	first := f1pDecodeAssessment(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1pAssessmentPath(ref, 1), "", ""))
	if first.Outcome != filing.AssessmentOutcomeCorrected ||
		first.DeclaredTaxDue != "14999.50" || first.AssessedTaxDue != "15000.00" ||
		first.Computed["box_05_net_tax_due"] != "15000.00" {
		t.Fatalf("version 1 assessment = %+v, want corrected outcome", first)
	}
	second := f1pDecodeAssessment(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1pAssessmentPath(ref, 2), "", ""))
	if second.Outcome != filing.AssessmentOutcomePassed ||
		second.DeclaredTaxDue != "15000.00" || second.AssessedTaxDue != "15000.00" {
		t.Fatalf("version 2 assessment = %+v, want passed outcome", second)
	}
}

func f5gAssertAutoCorrectionRows(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	type countCase struct {
		query string
		args  []any
		want  int64
	}
	for _, tc := range []countCase{
		{`SELECT count(*) FROM return_version WHERE "return" = $1`, []any{ref}, 2},
		{`SELECT count(*) FROM return_version_history WHERE "return" = $1`, []any{ref}, 5},
		{`SELECT count(*) FROM assessment WHERE "return" = $1`, []any{ref}, 2},
		{`SELECT count(*) FROM correction_item WHERE "return" = $1`, []any{ref}, 1},
		{`SELECT count(*) FROM liability_handoff WHERE "return" = $1`, []any{ref}, 1},
		{`SELECT count(*) FROM return_standing WHERE "return" = $1`, []any{ref}, 1},
		{`SELECT count(*) FROM filing_receipt WHERE "return" = $1`, []any{ref}, 1},
		{`SELECT count(*) FROM outbox WHERE event_type = $1`,
			[]any{filing.EventType(filing.ActionReturnSubmitted)}, 1},
		{`SELECT count(*) FROM outbox WHERE event_type = $1`,
			[]any{filing.EventType(filing.ActionReturnAssessed)}, 2},
		{`SELECT count(*) FROM outbox WHERE event_type = $1`,
			[]any{filing.EventType(filing.ActionLiabilityHandoffRequested)}, 1},
	} {
		if got := f5gCount(t, st, tc.query, tc.args...); got != tc.want {
			t.Fatalf("count %q = %d, want %d", tc.query, got, tc.want)
		}
	}
	var latest, standing int
	if err := st.QueryRow(t.Context(),
		`SELECT latest_version_no, standing_version FROM tax_return WHERE reference = $1`,
		ref).Scan(&latest, &standing); err != nil {
		t.Fatalf("read return counters: %v", err)
	}
	if latest != 2 || standing != 2 {
		t.Fatalf("return counters = latest %d standing %d, want 2/2", latest, standing)
	}
	var kind, business string
	var versionNo int
	var amount int64
	if err := st.QueryRow(t.Context(),
		`SELECT e.kind, e.business_reference, e.version_no, e.amount
		 FROM liability_handoff_entry e JOIN liability_handoff h ON h.reference = e.handoff
		 WHERE h."return" = $1`, ref).Scan(&kind, &business, &versionNo, &amount); err != nil {
		t.Fatalf("read first handoff entry: %v", err)
	}
	if kind != filing.HandoffEntryPost || business != ref+"/v2/post/1" ||
		versionNo != 2 || amount != 1500000 {
		t.Fatalf("first handoff entry = %s/%s/v%d/%d", kind, business, versionNo, amount)
	}
	var standingVersion int
	if err := st.QueryRow(t.Context(),
		`SELECT version_no FROM return_standing WHERE "return" = $1`, ref).
		Scan(&standingVersion); err != nil {
		t.Fatalf("read first standing row: %v", err)
	}
	if standingVersion != 2 {
		t.Fatalf("standing version = %d, want 2", standingVersion)
	}
	if got := f5gCount(t, st,
		`SELECT count(*) FROM outbox WHERE event_type = $1 AND data->>'outcome' = $2`,
		filing.EventType(filing.ActionReturnAssessed), "corrected"); got != 1 {
		t.Fatalf("corrected return_assessed events = %d, want 1", got)
	}
	if got := f5gCount(t, st,
		`SELECT count(*) FROM outbox WHERE event_type = $1 AND data->>'outcome' = $2`,
		filing.EventType(filing.ActionReturnAssessed), "passed"); got != 1 {
		t.Fatalf("passed return_assessed events = %d, want 1", got)
	}
}

func TestF5gAutoCorrectionOutsideToleranceRefusesSubmissionWithoutWriting(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1iOpenReturn(t, handler, "ob-1")
	f5gSaveDraft(t, handler, opened.Reference, f5gFieldsOutsideTolerance)
	before := f5gSnapshot(t, st)

	rec := f1lSubmit(t, handler, f1eOwner1(), opened.Reference, `{}`, "f5g-outside")
	f1iAssertProblem(t, rec, http.StatusUnprocessableEntity, f5gAutoRulePointer, f5gAutoRuleReason)
	if !strings.Contains(rec.Body.String(), f5gAutoRuleReason) {
		t.Fatalf("refusal body = %s, want %s", rec.Body.String(), f5gAutoRuleReason)
	}
	if got := f5gSnapshot(t, st); got != before {
		t.Fatalf("refused submission changed stored state: before=%s after=%s", before, got)
	}
	for _, query := range []string{
		`SELECT count(*) FROM return_version`,
		`SELECT count(*) FROM assessment`,
		`SELECT count(*) FROM correction_item`,
		`SELECT count(*) FROM liability_handoff`,
		`SELECT count(*) FROM filing_receipt`,
	} {
		if got := f5gCount(t, st, query); got != 0 {
			t.Fatalf("count %q after refusal = %d, want 0", query, got)
		}
	}
}

func TestF5gAmendmentAutoCorrectedHandsOverReverseAndCorrectedPosting(t *testing.T) {
	t.Parallel()
	handler, st, ref := f2iPostedReturn(t)
	versionOneBefore := f2iVersionRow(t, st, ref, 1)

	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPost,
		f2iAmendPath(ref), `{"reason":"Increase input VAT"}`), http.StatusCreated)
	f5gSaveDraft(t, handler, ref, f5gFieldsAmended)
	submitted := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), ref,
		`{"acknowledged_warnings":[],"confirm_supersede":true}`, "f5g-amend"),
		http.StatusCreated)
	if submitted.Version != 2 || submitted.Kind != filing.ReturnKindTaxpayerAmendment ||
		submitted.PriorVersion != 1 ||
		string(submitted.Content.Fields["box_05_net_tax_due"]) != `"11999.50"` {
		t.Fatalf("submitted amendment = %+v, want version 2 with wrong total", submitted)
	}

	if got := f2iVersionRow(t, st, ref, 1); got != versionOneBefore {
		t.Fatalf("version 1 changed:\nbefore=%s\nafter=%s", versionOneBefore, got)
	}
	second := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 2), "", ""), http.StatusOK)
	if second.State != filing.ReturnStateReplaced || second.Digest != submitted.Digest ||
		string(second.Content.Fields["box_05_net_tax_due"]) != `"11999.50"` {
		t.Fatalf("version 2 = %+v, want replaced with content intact", second)
	}
	third := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 3), "", ""), http.StatusOK)
	if third.Kind != filing.ReturnKindAutoCorrection || third.PriorVersion != 2 ||
		third.State != filing.ReturnStateHandedOver ||
		string(third.Content.Fields["box_05_net_tax_due"]) != `"12000.00"` ||
		third.FiledOn != submitted.FiledOn || !third.FiledAt.Equal(submitted.FiledAt) {
		t.Fatalf("version 3 = %+v, want auto_correction handed over", third)
	}
	f5gAssertCorrectionItem(t, st, ref, 3, 1199950, 1200000, -50)

	handoffRef, payload, _ := f2jOutboxHandoff(t, st)
	f5gAssertSupersedeHandoff(t, st, ref, handoffRef, payload)
	if got := f5gCount(t, st,
		`SELECT count(*) FROM return_standing WHERE "return" = $1`, ref); got != 2 {
		t.Fatalf("return standing rows = %d, want 2", got)
	}
	var standingVersion, latest int
	if err := st.QueryRow(t.Context(),
		`SELECT standing_version FROM tax_return WHERE reference = $1`, ref).
		Scan(&standingVersion); err != nil {
		t.Fatalf("read standing version: %v", err)
	}
	if err := st.QueryRow(t.Context(),
		`SELECT latest_version_no FROM tax_return WHERE reference = $1`, ref).
		Scan(&latest); err != nil {
		t.Fatalf("read latest version: %v", err)
	}
	if standingVersion != 3 || latest != 3 {
		t.Fatalf("return counters = standing %d latest %d, want 3/3", standingVersion, latest)
	}
}

func f5gAssertSupersedeHandoff(t *testing.T, st *store.Store, ref, handoffRef string,
	payload filing.LiabilityHandoffRequested,
) {
	t.Helper()
	if payload.Cause != filing.HandoffCauseSupersede || len(payload.Entries) != 2 {
		t.Fatalf("supersede handoff = %+v, want reverse version 1 and post version 3", payload)
	}
	reverse, post := payload.Entries[0], payload.Entries[1]
	if reverse.Kind != filing.HandoffEntryReverse || reverse.VersionNo != 1 ||
		reverse.Amount != "15000.00" || reverse.Reverses != ref+"/v1/post/1" ||
		reverse.BusinessReference != ref+"/v1/reverse/1" ||
		post.Kind != filing.HandoffEntryPost || post.VersionNo != 3 ||
		post.Amount != "12000.00" || post.BusinessReference != ref+"/v3/post/1" {
		t.Fatalf("supersede entries = %+v", payload.Entries)
	}
	rows, err := st.Query(t.Context(),
		`SELECT kind, business_reference, version_no, amount, reverses
		 FROM liability_handoff_entry WHERE handoff = $1 ORDER BY sequence`, handoffRef)
	if err != nil {
		t.Fatalf("read supersede entries: %v", err)
	}
	defer rows.Close()
	type entry struct {
		kind, business, reverses string
		version                  int
		amount                   int64
	}
	got := make([]entry, 0)
	for rows.Next() {
		var row entry
		if err := rows.Scan(&row.kind, &row.business, &row.version, &row.amount,
			&row.reverses); err != nil {
			t.Fatalf("scan supersede entry: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate supersede entries: %v", err)
	}
	want := []entry{
		{filing.HandoffEntryReverse, ref + "/v1/reverse/1", ref + "/v1/post/1", 1, 1500000},
		{filing.HandoffEntryPost, ref + "/v3/post/1", "", 3, 1200000},
	}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("supersede entry rows = %+v, want %+v", got, want)
	}
}
