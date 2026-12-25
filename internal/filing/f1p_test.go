package filing_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/canon"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f1pAssessmentPath(ref string, version int) string {
	return "/api/v1/returns/" + ref + "/versions/" + jsonNumber(version) + "/assessment"
}

func f1pDecodeAssessment(t *testing.T, rec *httptest.ResponseRecorder) filing.AssessmentView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var view filing.AssessmentView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode assessment: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f1pSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(), `SELECT
		COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY "return", version_no)
		          FROM return_version v), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY id)
		          FROM return_version_history h), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(a)::text, ',' ORDER BY "return", version_no)
		          FROM assessment a), '') || '|' ||
		COALESCE((SELECT string_agg(event_id || ':' || event_type, ',' ORDER BY event_id)
		          FROM outbox), '') || '|' ||
		COALESCE((SELECT string_agg(checksum || ':' || octet_length(edition), ',' ORDER BY checksum)
		          FROM pack_archive), '') || '|' ||
		COALESCE((SELECT string_agg(job || ':' || scope || ':' || token || ':' ||
		          COALESCE(completed_at::text, ''), ',' ORDER BY job, scope, due_window)
		          FROM job_run), '') || '|' ||
		COALESCE((SELECT string_agg(job || ':' || item_id || ':' || attempts, ',' ORDER BY job, item_id)
		          FROM job_item_failure), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F1p snapshot: %v", err)
	}
	return snapshot
}

func f1pCount(t *testing.T, st *store.Store, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count query: %v", err)
	}
	return count
}

func f1pExpectedInputsDigest(t *testing.T) string {
	t.Helper()
	digest, err := canon.Digest(map[string]any{
		"evaluation_day": "2026-12-01",
		"fields": map[string]any{
			"box_01_std_sales":   f1lMustMoney(t, 25000000).MinorUnits(),
			"box_02_output_vat":  f1lMustMoney(t, 2500000).MinorUnits(),
			"box_03_input_vat":   f1lMustMoney(t, 900000).MinorUnits(),
			"box_04_import_vat":  f1lMustMoney(t, 100000).MinorUnits(),
			"box_05_net_tax_due": f1lMustMoney(t, 1500000).MinorUnits(),
		},
		"nil": false,
	})
	if err != nil {
		t.Fatalf("digest expected assessment inputs: %v", err)
	}
	return digest
}

func TestF1pAssessesSubmittedVATVersionAndServesPinnedAssessment(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	pack := f1iPack(t)
	handler := filing.NewReturnHandler(st, pack, f1iClock(), f1oTestOptions()...)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)
	submitted := f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f1p-submit"), http.StatusCreated)
	if submitted.State != filing.ReturnStateSubmitted {
		t.Fatalf("submission response state = %q, want submitted", submitted.State)
	}

	view := f1pDecodeAssessment(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1pAssessmentPath(opened.Reference, 1), "", ""))
	f1pAssertAssessmentView(t, view, opened.Reference, pack)
	f1pAssertAssessmentRows(t, st, opened.Reference, pack)
	f1pAssertAssessmentEvent(t, st, opened.Reference)
	f1pAssertVersionAssessed(t, handler, opened.Reference, submitted.Digest)

	before := f1pSnapshot(t, st)
	for _, tc := range []struct {
		name    string
		actor   auth.Principal
		method  string
		target  string
		status  int
		pointer string
		reason  string
	}{
		{"other applicant", f1eOwner2(), http.MethodGet,
			f1pAssessmentPath(opened.Reference, 1), http.StatusNotFound, "", ""},
		{"out of scope staff", f1iCheckerB(), http.MethodGet,
			f1pAssessmentPath(opened.Reference, 1), http.StatusNotFound, "", ""},
		{"caller without role", auth.Principal{ID: "principal-norole"}, http.MethodGet,
			f1pAssessmentPath(opened.Reference, 1), http.StatusForbidden, "/roles", "role_missing"},
		{"staff without office", auth.Principal{
			ID: "principal-staff", Roles: []auth.Role{auth.RoleChecker},
		}, http.MethodGet, f1pAssessmentPath(opened.Reference, 1),
			http.StatusForbidden, "/office", "office_scope"},
		{"missing return", f1eOwner1(), http.MethodGet,
			f1pAssessmentPath("return-missing", 1), http.StatusNotFound, "", ""},
		{"missing version", f1eOwner1(), http.MethodGet,
			f1pAssessmentPath(opened.Reference, 2), http.StatusNotFound, "", ""},
		{"zero version", f1eOwner1(), http.MethodGet,
			"/api/v1/returns/" + opened.Reference + "/versions/0/assessment",
			http.StatusNotFound, "", ""},
		{"invalid version", f1eOwner1(), http.MethodGet,
			"/api/v1/returns/" + opened.Reference + "/versions/x/assessment",
			http.StatusNotFound, "", ""},
		{"wrong method", f1eOwner1(), http.MethodPost,
			f1pAssessmentPath(opened.Reference, 1), http.StatusMethodNotAllowed, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f1lRequest(t, handler, tc.actor, tc.method, tc.target, "", "")
			f1iAssertProblem(t, rec, tc.status, tc.pointer, tc.reason)
			if f1pSnapshot(t, st) != before {
				t.Fatalf("%s changed stored state", tc.name)
			}
		})
	}
	noPrincipal := f1iRequestNoPrincipal(t, handler, http.MethodGet,
		f1pAssessmentPath(opened.Reference, 1), "")
	f1iAssertProblem(t, noPrincipal, http.StatusUnauthorized, "", "")
	if f1pSnapshot(t, st) != before {
		t.Fatal("missing principal changed stored state")
	}
	staffRead := f1pDecodeAssessment(t, f1lRequest(t, handler, f1eCheckerA(), http.MethodGet,
		f1pAssessmentPath(opened.Reference, 1), "", ""))
	if staffRead.Return != opened.Reference || staffRead.AssessedTaxDue != "15000.00" {
		t.Fatalf("staff assessment read = %+v", staffRead)
	}
}

func f1pAssertAssessmentView(t *testing.T, view filing.AssessmentView, ref string,
	pack *countrypack.Pack,
) {
	t.Helper()
	if view.Return != ref || view.Version != 1 ||
		view.Outcome != filing.AssessmentOutcomePassed ||
		view.DefinitionCode != "vat_monthly" || view.DefinitionVersion != 1 ||
		view.PackEdition != "EXAMPLE-1" || view.PackChecksum != pack.Checksum() ||
		view.EngineVersion != formula.EngineVersion ||
		view.InputsDigest != f1pExpectedInputsDigest(t) ||
		view.DeclaredTaxDue != "15000.00" || view.AssessedTaxDue != "15000.00" ||
		view.Currency != "example" || view.DueDate != "2027-02-20" ||
		view.FiledOn != "2027-01-05" {
		t.Fatalf("assessment view = %+v", view)
	}
	if len(view.RuleRows) != 1 ||
		view.RuleRows[0].Table != "standard" ||
		view.RuleRows[0].Kind != formula.RuleRowKindRate ||
		view.RuleRows[0].Target != "box_02_output_vat" ||
		view.RuleRows[0].From != "2026-01-01" ||
		view.RuleRows[0].Until != "" ||
		view.RuleRows[0].Rate != "10" {
		t.Fatalf("assessment rule rows = %+v", view.RuleRows)
	}
	if len(view.Computed) != 2 ||
		view.Computed["box_02_output_vat"] != "25000.00" ||
		view.Computed["box_05_net_tax_due"] != "15000.00" {
		t.Fatalf("assessment computed = %+v", view.Computed)
	}
}

func f1pAssertAssessmentRows(t *testing.T, st *store.Store, ref string,
	pack *countrypack.Pack,
) {
	t.Helper()
	var outcome, definitionCode, packEdition, packChecksum, inputsDigest, currency,
		dueDate, filedOn string
	var definitionVersion, engineVersion int
	var declared, assessed int64
	var ruleRowsRaw, computedRaw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT outcome, definition_code, definition_version, pack_edition, pack_checksum,
		        engine_version, rule_rows, inputs_digest, computed, declared_tax_due,
		        assessed_tax_due, currency, due_date, filed_on
		 FROM assessment WHERE "return" = $1 AND version_no = 1`, ref).
		Scan(&outcome, &definitionCode, &definitionVersion, &packEdition, &packChecksum,
			&engineVersion, &ruleRowsRaw, &inputsDigest, &computedRaw, &declared,
			&assessed, &currency, &dueDate, &filedOn); err != nil {
		t.Fatalf("read assessment row: %v", err)
	}
	if outcome != "passed" || definitionCode != "vat_monthly" || definitionVersion != 1 ||
		packEdition != "EXAMPLE-1" || packChecksum != pack.Checksum() ||
		engineVersion != formula.EngineVersion || declared != 1500000 || assessed != 1500000 ||
		currency != "example" || dueDate != "2027-02-20" || filedOn != "2027-01-05" {
		t.Fatalf("assessment row = %s/%s/%d/%s/%s/%d/%d/%d/%s/%s/%s",
			outcome, definitionCode, definitionVersion, packEdition, packChecksum,
			engineVersion, declared, assessed, currency, dueDate, filedOn)
	}
	var ruleRows []formula.RuleRow
	if err := json.Unmarshal(ruleRowsRaw, &ruleRows); err != nil {
		t.Fatalf("decode stored rule rows: %v", err)
	}
	if len(ruleRows) != 1 || ruleRows[0].Table != "standard" || ruleRows[0].Rate != "10" {
		t.Fatalf("stored rule rows = %+v", ruleRows)
	}
	var computed map[string]json.Number
	if err := json.Unmarshal(computedRaw, &computed); err != nil {
		t.Fatalf("decode stored computed values: %v", err)
	}
	if got := computed["box_02_output_vat"].String(); got != "2500000" {
		t.Fatalf("stored computed output vat = %s, want 2500000", got)
	}
	if got := computed["box_05_net_tax_due"].String(); got != "1500000" {
		t.Fatalf("stored computed net tax = %s, want 1500000", got)
	}
	var archived []byte
	if err := st.QueryRow(t.Context(),
		`SELECT edition FROM pack_archive WHERE checksum = $1`, pack.Checksum()).
		Scan(&archived); err != nil {
		t.Fatalf("read archived pack edition: %v", err)
	}
	wantArchive, err := json.Marshal(pack)
	if err != nil {
		t.Fatalf("marshal pack: %v", err)
	}
	if string(archived) != string(wantArchive) {
		t.Fatal("archived pack edition does not match the pinned pack")
	}
	if got := f1pCount(t, st, `SELECT count(*) FROM pack_archive`); got != 1 {
		t.Fatalf("pack_archive rows = %d, want 1", got)
	}
}

func f1pAssertAssessmentEvent(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	var eventType, payloadJSON string
	if err := st.QueryRow(t.Context(),
		`SELECT event_type, data::text FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnAssessed)).Scan(&eventType, &payloadJSON); err != nil {
		t.Fatalf("read return_assessed event: %v", err)
	}
	var payload filing.ReturnAssessedPayload
	if err := json.Unmarshal([]byte(payloadJSON), &payload); err != nil {
		t.Fatalf("decode return_assessed payload: %v", err)
	}
	var schema struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal([]byte(payloadJSON), &schema); err != nil {
		t.Fatalf("decode return_assessed schema marker: %v", err)
	}
	if payload.Return != ref || payload.Version != 1 || payload.Outcome != "passed" ||
		payload.TaxDue != "15000.00" || payload.PackEdition != "EXAMPLE-1" ||
		schema.SchemaID != "ReturnAssessed" || schema.SchemaVersion != 1 {
		t.Fatalf("return_assessed payload = %+v marker=%+v", payload, schema)
	}
}

func f1pAssertVersionAssessed(t *testing.T, handler http.Handler, ref, digest string) {
	t.Helper()
	detail := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 1), "", ""), http.StatusOK)
	if detail.State != filing.ReturnStateHandedOver || detail.Digest != digest ||
		len(detail.History) != 3 ||
		detail.History[1].FromState != filing.ReturnStateSubmitted ||
		detail.History[1].ToState != filing.ReturnStateAssessed ||
		detail.History[1].Cause != "assessed" ||
		detail.History[1].Actor != "filing_assessment" ||
		!detail.History[1].RecordedAt.Equal(f1iInstant) ||
		detail.History[2].FromState != filing.ReturnStateAssessed ||
		detail.History[2].ToState != filing.ReturnStateHandedOver ||
		detail.History[2].Cause != "handed_over" ||
		detail.History[2].Actor != "filing_assessment" ||
		!detail.History[2].RecordedAt.Equal(f1iInstant) {
		t.Fatalf("assessed version = %+v", detail)
	}
}

func TestF1pStoredAssessmentRefusesEveryMutation(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	pack := f1iPack(t)
	handler := filing.NewReturnHandler(st, pack, f1iClock(), f1oTestOptions()...)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f1p-immutable"), http.StatusCreated)
	before := f1pSnapshot(t, st)

	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"outcome", `UPDATE assessment SET outcome = 'failed' WHERE "return" = $1`},
		{"pack edition", `UPDATE assessment SET pack_edition = 'OTHER' WHERE "return" = $1`},
		{"pack checksum", `UPDATE assessment SET pack_checksum = repeat('0', 64) WHERE "return" = $1`},
		{"engine version", `UPDATE assessment SET engine_version = 2 WHERE "return" = $1`},
		{"rule rows", `UPDATE assessment SET rule_rows = '[]'::jsonb WHERE "return" = $1`},
		{"inputs digest", `UPDATE assessment SET inputs_digest = repeat('a', 64) WHERE "return" = $1`},
		{"computed", `UPDATE assessment SET computed = '{}'::jsonb WHERE "return" = $1`},
		{"declared tax due", `UPDATE assessment SET declared_tax_due = 0 WHERE "return" = $1`},
		{"assessed tax due", `UPDATE assessment SET assessed_tax_due = 0 WHERE "return" = $1`},
		{"currency", `UPDATE assessment SET currency = 'other' WHERE "return" = $1`},
		{"due date", `UPDATE assessment SET due_date = '2027-02-21' WHERE "return" = $1`},
		{"filed on", `UPDATE assessment SET filed_on = '2027-01-06' WHERE "return" = $1`},
		{"days late", `UPDATE assessment SET days_late = 1 WHERE "return" = $1`},
		{"lateness", `UPDATE assessment SET lateness = '{"days_late":1}'::jsonb WHERE "return" = $1`},
		{"refund flag", `UPDATE assessment SET refund_flag = true WHERE "return" = $1`},
		{"delete", `DELETE FROM assessment WHERE "return" = $1`},
	} {
		if _, err := st.Exec(t.Context(), tc.sql, opened.Reference); err == nil {
			t.Fatalf("%s succeeded, want database refusal", tc.name)
		}
		if f1pSnapshot(t, st) != before {
			t.Fatalf("%s changed stored state", tc.name)
		}
	}
	if got := f1pCount(t, st, `SELECT count(*) FROM assessment`); got != 1 {
		t.Fatalf("assessment rows after refusals = %d, want 1", got)
	}
}

func f1pSeedSubmittedVersion(t *testing.T, st *store.Store, handler http.Handler,
	obligationRef string,
) string {
	t.Helper()
	opened := f1iOpenReturn(t, handler, obligationRef)
	fields := map[string]any{
		"box_01_std_sales":   f1lMustMoney(t, 25000000),
		"box_02_output_vat":  f1lMustMoney(t, 2500000),
		"box_03_input_vat":   f1lMustMoney(t, 900000),
		"box_04_import_vat":  f1lMustMoney(t, 100000),
		"box_05_net_tax_due": f1lMustMoney(t, 1500000),
	}
	content, err := canon.Canonicalise(map[string]any{"fields": fields, "nil": false})
	if err != nil {
		t.Fatalf("canonicalise seeded return content: %v", err)
	}
	digest, err := canon.Digest(map[string]any{"fields": fields, "nil": false})
	if err != nil {
		t.Fatalf("digest seeded return content: %v", err)
	}
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx,
			`INSERT INTO return_version
			 ("return", version_no, kind, prior_version, state, channel, definition_code,
			  definition_version, content, content_digest, nil, reason, acknowledged_warnings,
			  submitted_by, on_behalf_of, filed_at, filed_on, revision)
			 VALUES ($1, 1, 'original', 0, 'submitted', 'api', 'vat_monthly', 1, $2, $3,
			         false, '', '[]'::jsonb, 'principal-owner', '', $4, '2027-01-05', 1)`,
			opened.Reference, content, digest, f1iInstant); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO return_version_history
			 ("return", version_no, sequence, from_state, to_state, cause, actor, recorded_at)
			 VALUES ($1, 1, 1, '', 'submitted', 'submitted', 'principal-owner', $2)`,
			opened.Reference, f1iInstant); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`UPDATE tax_return SET latest_version_no = 1, revision = revision + 1
			 WHERE reference = $1`, opened.Reference); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM return_draft WHERE "return" = $1`, opened.Reference)
		return err
	})
	if err != nil {
		t.Fatalf("seed submitted version: %v", err)
	}
	return opened.Reference
}

func TestF1pMissingRateRowLeavesVersionSubmittedRecordsFailureAndRetries(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	goodPack := f1iPack(t)
	handler := filing.NewReturnHandler(st, goodPack, f1iClock(), f1oTestOptions()...)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	ref := f1pSeedSubmittedVersion(t, st, handler, "ob-1")

	missingPack := f1jPackWithoutRateRow(t)
	missing := filing.NewAssessmentService(st, missingPack, f1iClock())
	missing.AfterSubmission(t.Context(), ref, 1)
	f1pAssertStillSubmittedWithRecordedFailure(t, st, ref, 1, 0)
	notAssessed := f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1pAssessmentPath(ref, 1), "", "")
	f1iAssertProblem(t, notAssessed, http.StatusNotFound, "", "")

	if err := missing.Sweep(t.Context()); err == nil ||
		!errors.Is(err, formula.ErrRuleMissing) {
		t.Fatalf("sweep with missing rate row = %v, want ErrRuleMissing", err)
	}
	f1pAssertStillSubmittedWithRecordedFailure(t, st, ref, 2, 0)

	if err := filing.NewAssessmentService(st, goodPack, f1iClock()).Sweep(t.Context()); err != nil {
		t.Fatalf("retry assessment sweep: %v", err)
	}
	view := f1pDecodeAssessment(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1pAssessmentPath(ref, 1), "", ""))
	f1pAssertAssessmentView(t, view, ref, goodPack)
	if got := f1pCount(t, st,
		`SELECT attempts FROM job_item_failure WHERE job = $1`,
		filing.AssessmentSweepJob); got != 2 {
		t.Fatalf("recorded assessment failure attempts = %d, want 2", got)
	}
	if got := f1pCount(t, st,
		`SELECT count(*) FROM job_run WHERE job = $1 AND completed_at IS NOT NULL`,
		filing.AssessmentSweepJob); got != 1 {
		t.Fatalf("completed assessment sweep runs = %d, want 1", got)
	}

	before := f1pSnapshot(t, st)
	if err := filing.NewAssessmentService(st, goodPack, f1iClock()).Sweep(t.Context()); err != nil {
		t.Fatalf("repeated completed assessment sweep: %v", err)
	}
	if f1pSnapshot(t, st) != before {
		t.Fatal("repeated assessment sweep changed stored state")
	}
}

func f1pAssertStillSubmittedWithRecordedFailure(t *testing.T, st *store.Store,
	ref string, wantAttempts, wantAssessments int,
) {
	t.Helper()
	var state string
	var revision int
	if err := st.QueryRow(t.Context(),
		`SELECT state, revision FROM return_version WHERE "return" = $1 AND version_no = 1`,
		ref).Scan(&state, &revision); err != nil {
		t.Fatalf("read submitted version after failed assessment: %v", err)
	}
	if state != filing.ReturnStateSubmitted || revision != 1 {
		t.Fatalf("version after failed assessment = %s revision %d, want submitted revision 1",
			state, revision)
	}
	if got := f1pCount(t, st, `SELECT count(*) FROM assessment`); int(got) != wantAssessments {
		t.Fatalf("assessments after failed assessment = %d, want %d", got, wantAssessments)
	}
	if got := f1pCount(t, st,
		`SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnAssessed)); got != 0 {
		t.Fatalf("return_assessed events after failed assessment = %d, want 0", got)
	}
	if got := f1pCount(t, st, `SELECT count(*) FROM pack_archive`); got != 0 {
		t.Fatalf("pack archives after failed assessment = %d, want 0", got)
	}
	var attempts, completed int
	if err := st.QueryRow(t.Context(),
		`SELECT COALESCE((SELECT attempts FROM job_item_failure WHERE job = $1), 0),
		        COALESCE((SELECT count(*) FROM job_run
		                  WHERE job = $1 AND completed_at IS NOT NULL), 0)`,
		filing.AssessmentSweepJob).Scan(&attempts, &completed); err != nil {
		t.Fatalf("read assessment job failure: %v", err)
	}
	if attempts != wantAttempts || completed != 0 {
		t.Fatalf("assessment job failures = attempts %d completed %d, want %d and 0",
			attempts, completed, wantAttempts)
	}
	var historyRows int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM return_version_history WHERE "return" = $1`, ref).
		Scan(&historyRows); err != nil {
		t.Fatalf("count version history after failure: %v", err)
	}
	if historyRows != 1 {
		t.Fatalf("version history rows after failure = %d, want 1", historyRows)
	}
}

func TestF1pAssessmentRefusesUnusableAccessAndService(t *testing.T) {
	t.Parallel()
	var nilService *filing.AssessmentService
	if err := nilService.Sweep(t.Context()); err == nil {
		t.Fatal("nil AssessmentService Sweep succeeded")
	}
	if _, err := nilService.Get(t.Context(), f1eOwner1(), "return-1", 1); err == nil {
		t.Fatal("nil AssessmentService Get succeeded")
	}
	if _, err := filing.NewAssessmentService(nil, nil, nil).Get(t.Context(),
		f1eOwner1(), "return-1", 1); err == nil {
		t.Fatal("AssessmentService without store succeeded")
	}
	var nilReturns *filing.ReturnService
	if _, err := nilReturns.GetAssessment(t.Context(), f1eOwner1(), "return-1", 1); err == nil {
		t.Fatal("nil ReturnService GetAssessment succeeded")
	}
	st := openFilingTestStore(t)
	handler := filing.NewReturnHandler(st, f1iPack(t), f1iClock(), f1oTestOptions()...)
	f1iSeedRegistration(t, st, "typereg-stale")
	f1iSeedObligation(t, st, "typereg-stale", "ob-stale", "2026-12-01", "2027-01-01", "open")
	staleRef := f1pSeedSubmittedVersion(t, st, handler, "ob-stale")
	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-stale", filing.ViewBootstrapping); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	before := f1pSnapshot(t, st)
	rec := f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1pAssessmentPath(staleRef, 1), "", "")
	f1iAssertProblem(t, rec, http.StatusConflict, "/registration_reference", "registration_view_not_ready")
	if !strings.Contains(rec.Body.String(), "registration_view_not_ready") {
		t.Fatalf("bootstrapping refusal = %s, want registration_view_not_ready", rec.Body.String())
	}
	if f1pSnapshot(t, st) != before {
		t.Fatal("bootstrapping refusal changed stored state")
	}
}
