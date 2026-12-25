package filing_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f4lKnownTINs struct {
	known map[string]bool
	err   error
	calls [][]string
}

func (p *f4lKnownTINs) KnownTINs(_ context.Context,
	tins []string,
) (map[string]bool, error) {
	p.calls = append(p.calls, append([]string(nil), tins...))
	if p.err != nil {
		return nil, p.err
	}
	out := make(map[string]bool, len(tins))
	for _, tin := range tins {
		out[tin] = p.known[tin]
	}
	return out, nil
}

func f4lStateSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(), `
		SELECT
		  COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v."return", v.version_no)
		            FROM return_version v), '') || '|' ||
		  COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.id)
		            FROM return_version_history h), '') || '|' ||
		  COALESCE((SELECT string_agg(to_jsonb(tr)::text, ',' ORDER BY tr.reference)
		            FROM tax_return tr), '') || '|' ||
		  COALESCE((SELECT string_agg(to_jsonb(d)::text, ',' ORDER BY d."return")
		            FROM return_draft d), '') || '|' ||
		  COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		            FROM obligation o), '') || '|' ||
		  COALESCE((SELECT string_agg(to_jsonb(oh)::text, ',' ORDER BY oh.id)
		            FROM obligation_history oh), '') || '|' ||
		  COALESCE((SELECT string_agg(to_jsonb(sr)::text, ','
		              ORDER BY sr."return", sr.version_no, sr.schedule_code, sr.row_no)
		            FROM return_schedule_row sr), '') || '|' ||
		  COALESCE((SELECT string_agg(to_jsonb(a)::text, ',' ORDER BY a."return", a.version_no)
		            FROM assessment a), '') || '|' ||
		  COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		            FROM filing_receipt r), '') || '|' ||
		  COALESCE((SELECT string_agg(checksum || ':' || octet_length(edition), ',' ORDER BY checksum)
		            FROM pack_archive), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F4l state snapshot: %v", err)
	}
	return snapshot
}

func f4lAssertStateUnchanged(t *testing.T, st *store.Store, before, action string) {
	t.Helper()
	if f4lStateSnapshot(t, st) != before {
		t.Fatalf("%s changed stored state: before=%s after=%s", action, before, f4lStateSnapshot(t, st))
	}
}

func f4lFindingEvents(t *testing.T, st *store.Store) []filing.ReturnFindingRecordedPayload {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY sequence`,
		filing.EventType(filing.ActionReturnFindingRecorded))
	if err != nil {
		t.Fatalf("query return_finding_recorded events: %v", err)
	}
	defer rows.Close()
	payloads := make([]filing.ReturnFindingRecordedPayload, 0)
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan return_finding_recorded event: %v", err)
		}
		var payload filing.ReturnFindingRecordedPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode return_finding_recorded payload: %v", err)
		}
		payloads = append(payloads, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate return_finding_recorded events: %v", err)
	}
	return payloads
}

func f4lObligationFiled(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	var state, obligationState string
	if err := st.QueryRow(t.Context(),
		`SELECT v.state, o.state
		 FROM return_version v
		 JOIN tax_return tr ON tr.reference = v."return"
		 JOIN obligation o ON o.reference = tr.obligation
		 WHERE v."return" = $1 AND v.version_no = 1`, ref).Scan(&state, &obligationState); err != nil {
		t.Fatalf("read filed return state: %v", err)
	}
	switch state {
	case filing.ReturnStateSubmitted, filing.ReturnStateAssessed, "handed_over", "posted", "replaced":
	default:
		t.Fatalf("version state = %q, want accepted filed state", state)
	}
	if obligationState != "filed" {
		t.Fatalf("obligation state = %q, want filed", obligationState)
	}
}

func TestF4lValidationReportsBadEmployeeTINAtRowAndColumn(t *testing.T) {
	t.Parallel()
	handler, st := f4iShared(t)
	s := f4iScenarioIn(t, handler, st, "ob-f4l-format", "2026-12-01")
	rows := f4iThreeRows()
	rows[1]["employee_tin"] = "12345"
	f1iDecodeReturn(t, s.save(t, "120000.00", "12000.00", rows), http.StatusOK)
	before := f4lStateSnapshot(t, st)
	result := s.validate(t)
	f4iAssertOnlyIssue(t, result, "/schedules/paye_emp_list/rows/2/employee_tin", "tin_format")
	f1jAssertComputed(t, result.Computed, map[string]string{"total_paye_declared": "12000.00"})
	f4lAssertStateUnchanged(t, st, before, "validation")

	f4iAssertProblemIssue(t, s.submit(t, "f4l-format"),
		"/schedules/paye_emp_list/rows/2/employee_tin", "tin_format")
	f4lAssertStateUnchanged(t, st, before, "refused submission")
}

func TestF4lPostFilingRecordsUnknownTINsAsTaxpayerFindings(t *testing.T) {
	t.Parallel()
	handler, st := f4iShared(t)
	s := f4iScenarioIn(t, handler, st, "ob-f4l-unknown", "2026-12-01")
	rows := f4iThreeRows()
	rows[1]["employee_tin"] = "000000024"
	rows[2]["employee_tin"] = "000000036"
	f1iDecodeReturn(t, s.save(t, "120000.00", "12000.00", rows), http.StatusOK)
	clean := s.validate(t)
	if len(clean.Issues) != 0 || len(clean.Warnings) != 0 {
		t.Fatalf("validation = %+v, want clean", clean)
	}
	port := &f4lKnownTINs{known: map[string]bool{"000000012": true}}
	clock := &f1lMutableClock{at: f1iInstant}
	post := filing.NewPostFilingService(st, f1iPack(t), clock, filing.WithKnownTINs(port))
	f1lDecodeVersion(t, s.submit(t, "f4l-unknown"), http.StatusCreated)
	if len(port.calls) != 0 {
		t.Fatalf("submission called registry port %d time(s): %v", len(port.calls), port.calls)
	}
	before := f4lStateSnapshot(t, st)
	if err := post.Sweep(t.Context()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if len(port.calls) != 1 || strings.Join(port.calls[0], ",") !=
		"000000012,000000024,000000036" {
		t.Fatalf("registry port calls = %v, want one bulk call in row order", port.calls)
	}
	f4lAssertUnknownTINFindings(t, st, s.ref)
	f4lAssertStateUnchanged(t, st, before, "post-filing TIN finding")
	f4lObligationFiled(t, st, s.ref)
	f4lAssertOwnerTINFindings(t, handler, s.ref)

	clock.at = clock.at.Add(time.Minute)
	if err := post.Sweep(t.Context()); err != nil {
		t.Fatalf("second Sweep: %v", err)
	}
	if got := f4kFindings(t, st, s.ref); len(got) != 2 {
		t.Fatalf("findings after second run = %+v, want still 2", got)
	}
	if got := f4lFindingEvents(t, st); len(got) != 2 {
		t.Fatalf("events after second run = %+v, want still 2", got)
	}
	f4lAssertStateUnchanged(t, st, before, "second post-filing TIN run")
}

func f4lAssertUnknownTINFindings(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	findings := f4kFindings(t, st, ref)
	if len(findings) != 2 {
		t.Fatalf("findings = %+v, want two unknown TIN findings", findings)
	}
	for i, wantRow := range []string{"2", "3"} {
		f4lAssertTINFinding(t, findings[i], ref, wantRow)
	}
	events := f4lFindingEvents(t, st)
	if len(events) != 2 {
		t.Fatalf("return_finding_recorded events = %+v, want 2", events)
	}
	for i, wantRow := range []string{"2", "3"} {
		wantRule := "tin_unknown:paye_emp_list:" + wantRow + ":employee_tin"
		if events[i].Return != ref || events[i].Version != 1 ||
			events[i].Rule != wantRule || events[i].Visibility != "taxpayer" {
			t.Fatalf("event %d = %+v", i, events[i])
		}
	}
}

func f4lAssertTINFinding(t *testing.T, finding f4kFinding, ref, wantRow string) {
	t.Helper()
	wantRule := "tin_unknown:paye_emp_list:" + wantRow + ":employee_tin"
	wantPointer := "/schedules/paye_emp_list/rows/" + wantRow + "/employee_tin"
	if finding.Return != ref || finding.Version != 1 ||
		finding.Rule != wantRule || finding.Reason != "tin_unknown" ||
		finding.Visibility != "taxpayer" ||
		!strings.Contains(finding.Detail, "row "+wantRow) ||
		!strings.Contains(finding.Detail, wantPointer) {
		t.Fatalf("finding = %+v, want taxpayer tin_unknown naming row %s", finding, wantRow)
	}
}

func f4lAssertOwnerTINFindings(t *testing.T, handler http.Handler, ref string) {
	t.Helper()
	owner := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 1), "", ""), http.StatusOK)
	if len(owner.Findings) != 2 ||
		owner.Findings[0].Rule != "tin_unknown:paye_emp_list:2:employee_tin" ||
		owner.Findings[1].Rule != "tin_unknown:paye_emp_list:3:employee_tin" ||
		owner.Findings[0].Visibility != "taxpayer" || owner.Findings[1].Visibility != "taxpayer" {
		t.Fatalf("owner findings = %+v, want both taxpayer TIN findings", owner.Findings)
	}
}

func TestF4lPostFilingRetriesWhenRegistryPortUnavailable(t *testing.T) {
	t.Parallel()
	handler, st := f4iShared(t)
	s := f4iScenarioIn(t, handler, st, "ob-f4l-retry", "2026-12-01")
	rows := f4iThreeRows()
	rows[1]["employee_tin"] = "000000024"
	f1iDecodeReturn(t, s.save(t, "120000.00", "12000.00", rows), http.StatusOK)
	port := &f4lKnownTINs{err: errors.New("registry unavailable")}
	clock := &f1lMutableClock{at: f1iInstant}
	post := filing.NewPostFilingService(st, f1iPack(t), clock, filing.WithKnownTINs(port))
	f1lDecodeVersion(t, s.submit(t, "f4l-retry"), http.StatusCreated)
	before := f4lStateSnapshot(t, st)
	err := post.Sweep(t.Context())
	if err == nil || !strings.Contains(err.Error(), "registry unavailable") {
		t.Fatalf("Sweep error = %v, want registry unavailable", err)
	}
	if len(port.calls) != 1 || strings.Join(port.calls[0], ",") !=
		"000000012,000000024,000000036" {
		t.Fatalf("failed registry port calls = %v, want one bulk call", port.calls)
	}
	if got := f4kFindings(t, st, s.ref); len(got) != 0 {
		t.Fatalf("findings after unavailable port = %+v, want none", got)
	}
	if got := f4lFindingEvents(t, st); len(got) != 0 {
		t.Fatalf("events after unavailable port = %+v, want none", got)
	}
	f4lAssertStateUnchanged(t, st, before, "unavailable registry port")
	var attempts int
	if err := st.QueryRow(t.Context(),
		`SELECT attempts FROM job_item_failure WHERE job = $1`,
		filing.PostFilingChecksJob).Scan(&attempts); err != nil {
		t.Fatalf("read post-filing job failure: %v", err)
	}
	if attempts < 1 {
		t.Fatalf("post-filing failure attempts = %d, want at least 1", attempts)
	}

	clock.at = clock.at.Add(time.Minute)
	port.err = nil
	port.known = map[string]bool{"000000012": true, "000000036": true}
	if err := post.Sweep(t.Context()); err != nil {
		t.Fatalf("retry Sweep: %v", err)
	}
	findings := f4kFindings(t, st, s.ref)
	if len(findings) != 1 || findings[0].Rule != "tin_unknown:paye_emp_list:2:employee_tin" ||
		findings[0].Reason != "tin_unknown" || findings[0].Visibility != "taxpayer" {
		t.Fatalf("retried findings = %+v, want one unknown TIN finding on row 2", findings)
	}
	if got := f4lFindingEvents(t, st); len(got) != 1 {
		t.Fatalf("events after retry = %+v, want one", got)
	}
	f4lAssertStateUnchanged(t, st, before, "retried post-filing TIN check")
	f4lObligationFiled(t, st, s.ref)
}
