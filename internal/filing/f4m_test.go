package filing_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f4mScenario struct {
	registration string
	annualRef    string
	monthlyRefs  map[string]string
}

func TestF4mAnnualPayrollReconciliation(t *testing.T) {
	t.Parallel()
	pack := f1iPack(t)
	st := openFilingTestStore(t)
	clock := &f1lMutableClock{at: f1iInstant.Add(time.Hour)}
	handler := filing.NewReturnHandler(st, pack, clock, f1oTestOptions()...)
	knownTINs := &f4lKnownTINs{known: map[string]bool{"000000012": true}}
	post := filing.NewPostFilingService(st, pack, clock, filing.WithKnownTINs(knownTINs))
	s := f4mScenarioDifference(t, handler, st, post, clock)
	f4mScenarioMissingMonth(t, handler, st, post, clock)
	f4mScenarioStandingAmendment(t, st, post, clock, s)
}

func f4mScenarioDifference(t *testing.T, handler http.Handler, st *store.Store,
	post *filing.PostFilingService, clock *f1lMutableClock,
) f4mScenario {
	t.Helper()
	reg := "typereg-paye-annual"
	f4mSeedRegistration(t, st, reg, "000000001")
	monthly := f4mFileYear(t, handler, st, reg, "")
	annualRef := f4mFileAnnual(t, handler, st, reg, "1440000.00", "150000.00")
	before := f4kStateSnapshot(t, st)
	if err := post.Sweep(t.Context()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if after := f4kStateSnapshot(t, st); after != before {
		t.Fatalf("post-filing reconciliation changed return state:\nbefore=%s\nafter=%s",
			before, after)
	}
	f4mAssertFinding(t, st, annualRef, "paye_annual_mismatch", "150000.00", "144000.00", "6000.00")
	f4mAssertOwnerFinding(t, handler, annualRef, "6000.00")
	if got := f4mFindingEvents(t, st, reg); got != 1 {
		t.Fatalf("return_finding_recorded events = %d, want 1", got)
	}
	clock.at = clock.at.Add(time.Minute)
	return f4mScenario{registration: reg, annualRef: annualRef, monthlyRefs: monthly}
}

func f4mScenarioMissingMonth(t *testing.T, handler http.Handler, st *store.Store,
	post *filing.PostFilingService, clock *f1lMutableClock,
) {
	t.Helper()
	reg := "typereg-paye-missing"
	f4mSeedRegistration(t, st, reg, "000000002")
	f4mFileYear(t, handler, st, reg, "2026-03")
	annualRef := f4mFileAnnual(t, handler, st, reg, "1320000.00", "132000.00")
	if err := post.Sweep(t.Context()); err != nil {
		t.Fatalf("Sweep missing month: %v", err)
	}
	f4mAssertFinding(t, st, annualRef, "paye_annual_mismatch", "matches", "2026-03")
	detail := f4kFindings(t, st, annualRef)[0].Detail
	if strings.Contains(detail, "2026-04") || strings.Contains(detail, "2026-02") {
		t.Fatalf("missing month finding names a filed month: %q", detail)
	}
	clock.at = clock.at.Add(time.Minute)
}

func f4mScenarioStandingAmendment(t *testing.T, st *store.Store,
	post *filing.PostFilingService, clock *f1lMutableClock, s f4mScenario,
) {
	t.Helper()
	monthlyRef := s.monthlyRefs["2026-06"]
	f4mAmendStandingMonthly(t, st, monthlyRef, 1300000, clock.at)
	if err := post.Sweep(t.Context()); err != nil {
		t.Fatalf("Sweep after amendment: %v", err)
	}
	f4mAssertFinding(t, st, s.annualRef, "paye_annual_mismatch", "5000.00")
	detail := f4kFindings(t, st, s.annualRef)[0].Detail
	if strings.Contains(detail, "6000.00") {
		t.Fatalf("finding still shows the superseded monthly total: %q", detail)
	}
	if got := f4mFindingEvents(t, st, s.registration); got != 1 {
		t.Fatalf("return_finding_recorded events after recheck = %d, want 1", got)
	}
}

func f4mSeedRegistration(t *testing.T, st *store.Store, reg, tin string) {
	t.Helper()
	insertFilingView(t, st, reg, tin, "principal-owner", "A", "paye")
}

func f4mFileYear(t *testing.T, handler http.Handler, st *store.Store,
	reg, skipMonth string,
) map[string]string {
	t.Helper()
	refs := make(map[string]string, 12)
	for month := 1; month <= 12; month++ {
		key := fmt.Sprintf("2026-%02d", month)
		if key == skipMonth {
			continue
		}
		periodStart := key + "-01"
		obligation := "ob-" + reg + "-" + key
		insertFilingObligation(t, st, f1eObligation{
			ref: obligation, registration: reg, returnType: "paye_monthly",
			periodStart: periodStart, opensOn: "2027-01-01",
			statutory: "2027-01-15", effective: "2027-01-15", state: "open",
		})
		opened := f1iOpenReturn(t, handler, obligation)
		f4mSubmitReturn(t, handler, opened.Reference, map[string]string{
			"total_remuneration": "120000.00", "total_paye_declared": "12000.00",
		}, []map[string]any{{
			"employee_tin": "000000012", "gross_remuneration": "120000.00",
			"pension_deduction": "0.00", "paye_withheld": "12000.00",
		}}, "f4m-"+reg+"-"+key)
		refs[key] = opened.Reference
	}
	return refs
}

func f4mFileAnnual(t *testing.T, handler http.Handler, st *store.Store,
	reg, remuneration, withheld string,
) string {
	t.Helper()
	obligation := "ob-" + reg + "-annual"
	insertFilingObligation(t, st, f1eObligation{
		ref: obligation, registration: reg, returnType: "paye_annual",
		periodStart: "2026-01-01", periodEnd: "2027-01-01", opensOn: "2027-01-01",
		statutory: "2027-07-30", effective: "2027-07-30", state: "open",
	})
	opened := f1iOpenReturn(t, handler, obligation)
	if opened.ReturnType != "paye_annual" || opened.DefinitionVersion != 1 {
		t.Fatalf("opened paye_annual return = %+v", opened)
	}
	f4mSubmitReturn(t, handler, opened.Reference, map[string]string{
		"total_remuneration": remuneration, "total_paye_declared": withheld,
	}, nil, "f4m-"+reg+"-annual")
	return opened.Reference
}

func f4mSubmitReturn(t *testing.T, handler http.Handler, ref string,
	fields map[string]string, rows []map[string]any, key string,
) {
	t.Helper()
	body := map[string]any{"revision": 1, "fields": fields}
	if rows != nil {
		body["schedules"] = map[string]any{"paye_emp_list": rows}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode draft body: %v", err)
	}
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(ref), string(raw)), http.StatusOK)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), ref, `{}`, key),
		http.StatusCreated)
}

func f4mAmendStandingMonthly(t *testing.T, st *store.Store, ref string,
	withheldMinor int64, at time.Time,
) {
	t.Helper()
	content := fmt.Sprintf(
		`{"fields":{"total_remuneration":12000000,"total_paye_declared":%d},"nil":false}`,
		withheldMinor)
	if _, err := st.Exec(t.Context(),
		`INSERT INTO return_version
		 ("return", version_no, kind, prior_version, state, channel, definition_code,
		  definition_version, content, content_digest, nil, reason, acknowledged_warnings,
		  submitted_by, on_behalf_of, filed_at, filed_on, revision)
		 VALUES ($1, 2, 'taxpayer_amendment', 1, 'posted', 'api', 'paye_monthly', 1,
		         $2::jsonb, repeat('b', 64), false, 'amended after reconciliation',
		         '[]'::jsonb, 'principal-owner', '', $3, '2027-01-05', 1)`,
		ref, content, at.UTC()); err != nil {
		t.Fatalf("insert standing amended monthly version: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`UPDATE tax_return
		 SET standing_version = 2, latest_version_no = 2, revision = revision + 1
		 WHERE reference = $1`, ref); err != nil {
		t.Fatalf("move standing pointer to amended monthly version: %v", err)
	}
}

func f4mAssertFinding(t *testing.T, st *store.Store, ref, reason string, want ...string) {
	t.Helper()
	findings := f4kFindings(t, st, ref)
	if len(findings) != 1 {
		t.Fatalf("findings for %s = %+v, want one", ref, findings)
	}
	finding := findings[0]
	if finding.Rule != reason || finding.Reason != reason ||
		finding.Visibility != "taxpayer" {
		t.Fatalf("finding = %+v, want rule %s", finding, reason)
	}
	for _, text := range want {
		if !strings.Contains(finding.Detail, text) {
			t.Fatalf("finding detail %q does not contain %q", finding.Detail, text)
		}
	}
}

func f4mAssertOwnerFinding(t *testing.T, handler http.Handler, ref, want string) {
	t.Helper()
	view := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 1), "", ""), http.StatusOK)
	if len(view.Findings) != 1 || view.Findings[0].Rule != "paye_annual_mismatch" ||
		view.Findings[0].Visibility != "taxpayer" ||
		!strings.Contains(view.Findings[0].Detail, want) {
		t.Fatalf("owner findings = %+v, want one finding showing %s", view.Findings, want)
	}
}

func f4mFindingEvents(t *testing.T, st *store.Store, registration string) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM outbox
		 WHERE event_type = $1 AND subject = $2`,
		filing.EventType(filing.ActionReturnFindingRecorded),
		registration).Scan(&count); err != nil {
		t.Fatalf("count return_finding_recorded events: %v", err)
	}
	return count
}
