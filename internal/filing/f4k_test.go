package filing_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f4kFinding struct {
	Return     string
	Version    int
	Rule       string
	Reason     string
	Visibility string
	Detail     string
}

func f4kPack(t *testing.T, rules ...countrypack.ValidationRule) *countrypack.Pack {
	t.Helper()
	base := f1iPack(t)
	copied := *base
	copied.Filing.Definitions = append([]countrypack.ReturnDefinition(nil), base.Filing.Definitions...)
	for i := range copied.Filing.Definitions {
		if copied.Filing.Definitions[i].ReturnType != "vat_monthly" {
			continue
		}
		definition := copied.Filing.Definitions[i]
		definition.Validations = append(append([]countrypack.ValidationRule(nil), rules...),
			definition.Validations...)
		copied.Filing.Definitions[i] = definition
	}
	return &copied
}

func f4kHistoryRule(visibility string) countrypack.ValidationRule {
	return countrypack.ValidationRule{
		Kind: countrypack.ValidationKindHistoryAverage, Tier: countrypack.ValidationTierPostFiling,
		Reason: "sales_above_average", Pointer: "/fields/box_01_std_sales",
		Left: "box_01_std_sales", Operator: "lte", Periods: 3, Visibility: visibility,
	}
}

func f4kFileReturn(t *testing.T, handler http.Handler,
	obligation string, salesMinor int64, key string,
) string {
	t.Helper()
	opened := f1iOpenReturn(t, handler, obligation)
	outputMinor := salesMinor * 10 / 100
	netMinor := outputMinor
	fields := map[string]string{
		"box_01_std_sales":   f1lMustMoney(t, salesMinor).String(),
		"box_02_output_vat":  f1lMustMoney(t, outputMinor).String(),
		"box_03_input_vat":   f1lMustMoney(t, 0).String(),
		"box_04_import_vat":  f1lMustMoney(t, 0).String(),
		"box_05_net_tax_due": f1lMustMoney(t, netMinor).String(),
	}
	body, err := json.Marshal(map[string]any{"revision": 1, "fields": fields})
	if err != nil {
		t.Fatalf("encode draft body: %v", err)
	}
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(opened.Reference), string(body)), http.StatusOK)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, key), http.StatusCreated)
	view := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(opened.Reference, 1), "", ""), http.StatusOK)
	if view.State != filing.ReturnStateHandedOver {
		t.Fatalf("submitted version state = %q, want handed over", view.State)
	}
	return opened.Reference
}

func f4kSeedPeriods(t *testing.T, st *store.Store, handler http.Handler,
	sales []int64,
) []string {
	t.Helper()
	f1iSeedRegistration(t, st, "typereg-1")
	starts := []string{"2026-09-01", "2026-10-01", "2026-11-01", "2026-12-01", "2027-01-01"}
	refs := make([]string, 0, len(sales))
	for i, amount := range sales {
		obligation := fmt.Sprintf("ob-f4k-%d", i)
		f1iSeedObligation(t, st, "typereg-1", obligation, starts[i], "2027-01-01", "open")
		refs = append(refs, f4kFileReturn(t, handler, obligation,
			amount, fmt.Sprintf("f4k-key-%d", i)))
	}
	return refs
}

func f4kFindings(t *testing.T, st *store.Store, ref string) []f4kFinding {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT "return", version_no, rule, reason, visibility, detail
		 FROM post_filing_finding WHERE "return" = $1 ORDER BY rule`, ref)
	if err != nil {
		t.Fatalf("query post-filing findings: %v", err)
	}
	defer rows.Close()
	var out []f4kFinding
	for rows.Next() {
		var f f4kFinding
		if err := rows.Scan(&f.Return, &f.Version, &f.Rule, &f.Reason,
			&f.Visibility, &f.Detail); err != nil {
			t.Fatalf("scan post-filing finding: %v", err)
		}
		out = append(out, f)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate post-filing findings: %v", err)
	}
	return out
}

func f4kStateSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(), `SELECT
		COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v."return", v.version_no)
		          FROM return_version v), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.id)
		          FROM return_version_history h), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(a)::text, ',' ORDER BY a."return", a.version_no)
		          FROM assessment a), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(tr)::text, ',' ORDER BY tr.reference)
		          FROM tax_return tr), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		          FROM obligation o), '') || '|' ||
		COALESCE((SELECT string_agg(to_jsonb(d)::text, ',' ORDER BY d."return")
		          FROM return_draft d), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F4k state snapshot: %v", err)
	}
	return snapshot
}

func f4kFindingEvents(t *testing.T, st *store.Store) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnFindingRecorded)).Scan(&count); err != nil {
		t.Fatalf("count return_finding_recorded events: %v", err)
	}
	return count
}

func TestF4kPostFilingFindingOnSalesAboveHistoryAverageLeavesReturnUnchanged(t *testing.T) {
	t.Parallel()
	pack := f4kPack(t, f4kHistoryRule(countrypack.ValidationVisibilityOfficer))
	st := openFilingTestStore(t)
	clock := &f1lMutableClock{at: f1iInstant.Add(time.Hour)}
	handler := filing.NewReturnHandler(st, pack, clock, f1oTestOptions()...)
	refs := f4kSeedPeriods(t, st, handler,
		[]int64{10000000, 10000000, 10000000, 40000000})
	current := refs[len(refs)-1]
	before := f4kStateSnapshot(t, st)
	post := filing.NewPostFilingService(st, pack, clock)
	if err := post.Sweep(t.Context()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	f4kAssertSingleFinding(t, st, current)
	if f4kStateSnapshot(t, st) != before {
		t.Fatalf("post-filing finding changed return state:\nbefore=%s\nafter=%s",
			before, f4kStateSnapshot(t, st))
	}
	f4kAssertFindingEvent(t, st, current)
	f4kAssertFindingVisibility(t, handler, current)
	f4kAssertSecondRunKeepsOneFinding(t, st, post, clock, current, before)
}

func f4kAssertSingleFinding(t *testing.T, st *store.Store, current string) {
	t.Helper()
	findings := f4kFindings(t, st, current)
	if len(findings) != 1 {
		t.Fatalf("findings = %+v, want exactly one", findings)
	}
	f := findings[0]
	if f.Return != current || f.Version != 1 || f.Rule != "sales_above_average" ||
		f.Reason != "sales_above_average" || f.Visibility != "officer" ||
		!strings.Contains(f.Detail, "box_01_std_sales") {
		t.Fatalf("finding = %+v", f)
	}
}

func f4kAssertFindingEvent(t *testing.T, st *store.Store, current string) {
	t.Helper()
	if got := f4kFindingEvents(t, st); got != 1 {
		t.Fatalf("return_finding_recorded events = %d, want 1", got)
	}
	var dataJSON []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnFindingRecorded)).Scan(&dataJSON); err != nil {
		t.Fatalf("read return_finding_recorded data: %v", err)
	}
	var payload filing.ReturnFindingRecordedPayload
	if err := json.Unmarshal(dataJSON, &payload); err != nil {
		t.Fatalf("decode return_finding_recorded payload: %v", err)
	}
	if payload.Return != current || payload.Version != 1 ||
		payload.Rule != "sales_above_average" || payload.Visibility != "officer" {
		t.Fatalf("return_finding_recorded payload = %+v", payload)
	}
	var marker struct {
		SchemaID      string `json:"schema_id"`
		SchemaVersion int    `json:"schema_version"`
	}
	if err := json.Unmarshal(dataJSON, &marker); err != nil {
		t.Fatalf("decode return_finding_recorded schema marker: %v", err)
	}
	if marker.SchemaID != "ReturnFindingRecorded" || marker.SchemaVersion != 1 {
		t.Fatalf("return_finding_recorded schema marker = %+v", marker)
	}
}

func f4kAssertFindingVisibility(t *testing.T, handler http.Handler, current string) {
	t.Helper()
	owner := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(current, 1), "", ""), http.StatusOK)
	if len(owner.Findings) != 0 {
		t.Fatalf("owner sees officer-only findings: %+v", owner.Findings)
	}
	officer := f1lDecodeVersion(t, f1lRequest(t, handler, f1eCheckerA(), http.MethodGet,
		f1lVersionPath(current, 1), "", ""), http.StatusOK)
	if len(officer.Findings) != 1 || officer.Findings[0].Rule != "sales_above_average" ||
		officer.Findings[0].Visibility != "officer" {
		t.Fatalf("officer findings = %+v, want one officer finding", officer.Findings)
	}
}

func f4kAssertSecondRunKeepsOneFinding(t *testing.T, st *store.Store,
	post *filing.PostFilingService, clock *f1lMutableClock, current, before string,
) {
	t.Helper()
	clock.at = clock.at.Add(time.Minute)
	if err := post.Sweep(t.Context()); err != nil {
		t.Fatalf("second Sweep: %v", err)
	}
	if again := f4kFindings(t, st, current); len(again) != 1 {
		t.Fatalf("findings after second run = %+v, want still one", again)
	}
	if got := f4kFindingEvents(t, st); got != 1 {
		t.Fatalf("return_finding_recorded events after second run = %d, want 1", got)
	}
	if f4kStateSnapshot(t, st) != before {
		t.Fatal("second post-filing run changed return state")
	}
}

func TestF4kTaxpayerFindingIsVisibleToOwnerAndOfficer(t *testing.T) {
	t.Parallel()
	taxpayerRule := countrypack.ValidationRule{
		Kind: countrypack.ValidationKindCompare, Tier: countrypack.ValidationTierPostFiling,
		Reason: "sales_over_limit", Pointer: "/fields/box_01_std_sales",
		Left: "box_01_std_sales", Operator: "lte", Value: "300000.00",
		Visibility: countrypack.ValidationVisibilityTaxpayer,
	}
	pack := f4kPack(t, f4kHistoryRule(countrypack.ValidationVisibilityOfficer), taxpayerRule)
	st := openFilingTestStore(t)
	clock := &f1lMutableClock{at: f1iInstant.Add(time.Hour)}
	handler := filing.NewReturnHandler(st, pack, clock, f1oTestOptions()...)
	refs := f4kSeedPeriods(t, st, handler,
		[]int64{10000000, 10000000, 10000000, 40000000})
	current := refs[len(refs)-1]
	if err := filing.NewPostFilingService(st, pack, clock).Sweep(t.Context()); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if got := f4kFindings(t, st, current); len(got) != 2 {
		t.Fatalf("findings = %+v, want two", got)
	}
	ownerRec := f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(current, 1), "", "")
	owner := f1lDecodeVersion(t, ownerRec, http.StatusOK)
	if len(owner.Findings) != 1 || owner.Findings[0].Rule != "sales_over_limit" ||
		owner.Findings[0].Visibility != "taxpayer" {
		t.Fatalf("owner findings = %+v, want taxpayer finding only", owner.Findings)
	}
	if strings.Contains(ownerRec.Body.String(), "sales_above_average") {
		t.Fatalf("owner response leaked officer-only finding: %s", ownerRec.Body.String())
	}
	officer := f1lDecodeVersion(t, f1lRequest(t, handler, f1eCheckerA(), http.MethodGet,
		f1lVersionPath(current, 1), "", ""), http.StatusOK)
	if len(officer.Findings) != 2 {
		t.Fatalf("officer findings = %+v, want both", officer.Findings)
	}
	ownerList := f1lDecodeVersions(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionsPath(current), "", ""))
	if len(ownerList) != 1 || len(ownerList[0].Findings) != 1 ||
		ownerList[0].Findings[0].Rule != "sales_over_limit" {
		t.Fatalf("owner listed findings = %+v", ownerList)
	}
	officerList := f1lDecodeVersions(t, f1lRequest(t, handler, f1eCheckerA(), http.MethodGet,
		f1lVersionsPath(current), "", ""))
	if len(officerList) != 1 || len(officerList[0].Findings) != 2 {
		t.Fatalf("officer listed findings = %+v", officerList)
	}
}

func TestF4kMissingDefinitionRecordsFailureWithoutFindingsOrStateChange(t *testing.T) {
	t.Parallel()
	base := f1iPack(t)
	st := openFilingTestStore(t)
	clock := &f1lMutableClock{at: f1iInstant.Add(time.Hour)}
	handler := filing.NewReturnHandler(st, base, clock, f1oTestOptions()...)
	refs := f4kSeedPeriods(t, st, handler,
		[]int64{10000000, 10000000, 10000000, 40000000})
	current := refs[len(refs)-1]
	before := f4kStateSnapshot(t, st)

	missing := *base
	missing.Filing.Definitions = nil
	err := filing.NewPostFilingService(st, &missing, clock).Sweep(t.Context())
	if err == nil || !strings.Contains(err.Error(), "missing definition") {
		t.Fatalf("Sweep with missing definition = %v, want missing definition error", err)
	}
	if got := f4kFindings(t, st, current); len(got) != 0 {
		t.Fatalf("findings after failed check = %+v, want none", got)
	}
	if got := f4kFindingEvents(t, st); got != 0 {
		t.Fatalf("events after failed check = %d, want 0", got)
	}
	if f4kStateSnapshot(t, st) != before {
		t.Fatal("failed post-filing check changed return state")
	}
	var attempts int
	if err := st.QueryRow(t.Context(),
		`SELECT attempts FROM job_item_failure WHERE job = $1`,
		filing.PostFilingChecksJob).Scan(&attempts); err != nil {
		t.Fatalf("read post-filing job failure: %v", err)
	}
	if attempts < 1 {
		t.Fatalf("post-filing failure attempts = %d, want at least 1", attempts)
	}
	var nilService *filing.PostFilingService
	if err := nilService.Sweep(t.Context()); err == nil {
		t.Fatal("nil PostFilingService Sweep succeeded")
	}
	if err := filing.NewPostFilingService(nil, nil, nil).Sweep(t.Context()); err == nil {
		t.Fatal("PostFilingService without store succeeded")
	}
}
