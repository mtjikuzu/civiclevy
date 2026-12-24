package e2e

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	j51SupportReference = "SALE-501"
	j51Value            = "7500.00"
)

type j51Succession struct {
	Reference               string   `json:"reference"`
	Kind                    string   `json:"kind"`
	State                   string   `json:"state"`
	Revision                int      `json:"revision"`
	PredecessorTIN          string   `json:"predecessor_tin"`
	PredecessorName         string   `json:"predecessor_name"`
	PredecessorTradingName  *string  `json:"predecessor_trading_name"`
	PredecessorTradingNames []string `json:"predecessor_trading_names"`
	PredecessorFIN          *string  `json:"predecessor_fin"`
	SuccessorTIN            string   `json:"successor_tin"`
	TypeReference           string   `json:"type_reference"`
	TransactionDate         string   `json:"transaction_date"`
	Value                   string   `json:"value"`
	SupportingReference     string   `json:"supporting_reference"`
	GoingConcern            *bool    `json:"going_concern"`
}

type j51State struct {
	Predecessor string
	Succession  string
	Types       string
	Profiles    int64
	History     int64
	Snapshots   int64
}

type j51Journey struct {
	t            *testing.T
	a            *app
	sole         approvedTaxpayer
	company      approvedTaxpayer
	soleRef      string
	soleFIN      string
	soleVAT      string
	successionID string
}

// TestJ51SuccessionJourneyThroughProductionRoutes incorporates a sole trader
// into a new company over the production routes. A request without a supporting
// reference is refused naming the field and changes nothing. The maker records
// the going-concern incorporation with the predecessor VAT account, an
// independent checker approves it into a permanent takeover, a stale replay is
// refused, and a second succession for the taken-over predecessor conflicts.
func TestJ51SuccessionJourneyThroughProductionRoutes(t *testing.T) {
	t.Parallel()
	j := j51Start(t)
	base := j51State{
		Predecessor: "active:1:open",
		Succession:  "0:",
		Types:       "vat=active:" + j.soleFIN,
		Profiles:    1,
	}
	valued := base
	valued.Snapshots = 1
	recorded := valued
	recorded.Succession = "1:incorporation:1:pending:true:" + j.soleFIN
	recorded.History = 1
	approved := recorded
	approved.Predecessor = "active:2:taken_over"
	approved.Succession = "1:incorporation:2:principal-checker-a:true:" + j.soleFIN
	approved.History = 2

	steps := []struct {
		name string
		act  func()
		want j51State
	}{
		{"a succession without a supporting reference is refused naming the field", j.refusesMissingSupport, base},
		{"Accounting posts a zero balance snapshot for the predecessor VAT account", j.postsZeroBalance, valued},
		{"a maker records the going-concern incorporation of the sole trader", j.recordsSuccession, recorded},
		{"the maker cannot approve their own succession record", j.refusesMakerApproval, recorded},
		{"an independent checker approves the succession and links the company", j.approvesSuccession, approved},
		{"replaying the approval is refused as a stale conflict", j.refusesStaleApproval, approved},
		{"a second succession for the taken-over predecessor is refused", j.refusesSecondSuccession, approved},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act()
		if got := j.snapshot(); got != step.want {
			t.Fatalf("%s state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

func j51Start(t *testing.T) *j51Journey {
	t.Helper()
	a := startApp(t, newTestDatabase(t, "j51succession").url)
	soleProfile := validIndividualProfile()
	soleProfile["subtype"] = "sole_proprietor"
	soleProfile["trading_names"] = []any{"Ada Consulting"}
	soleProfile["contact"] = map[string]any{"email": "ada.consulting@example.test", "phone": "+19876543"}
	soleProfile["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": "2 Other Road", "locality": "Town",
		"region": "NORTH", "postal_code": "12345", "country": "HOME",
	}}
	sole := registerAndApproveTaxpayer(t, a, registrationSetup{
		Applicant: testTokenApplicant1, Profile: soleProfile,
	})
	soleVAT := activateVAT(t, a, sole, testTokenApplicant1, testTokenCheckerA)
	soleFIN := readJSONString(t, a.store,
		`SELECT COALESCE(fin, '') FROM type_registration WHERE reference = $1`, soleVAT.Reference)
	soleRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, sole.TIN)
	company := registerAndApproveTaxpayer(t, a, registrationSetup{
		Kind: "organisation", Applicant: testTokenApplicant2, Profile: validOrganisationProfile(),
	})
	return &j51Journey{
		t: t, a: a, sole: sole, company: company,
		soleRef: soleRef, soleFIN: soleFIN, soleVAT: soleVAT.Reference,
	}
}

func (j *j51Journey) successionsPath() string {
	return "/api/v1/taxpayers/" + j.sole.TIN + "/successions"
}

func (j *j51Journey) successionBody(t *testing.T, support string) map[string]any {
	t.Helper()
	body := map[string]any{
		"kind": "incorporation", "going_concern": true,
		"successor_tin": j.company.TIN, "type_reference": j.soleVAT,
		"transaction_date": j.a.clock.Now().UTC().Format(time.DateOnly),
		"value":            j51Value,
	}
	if support != "" {
		body["supporting_reference"] = support
	}
	return body
}

func (j *j51Journey) refusesMissingSupport() {
	j.t.Helper()
	body := journeyBody(j.t, "missing support", j.successionBody(j.t, ""))
	resp := journeyCall(j.t, j.a, "missing support", http.MethodPost,
		j.successionsPath(), testTokenMakerA, body)
	problem := journeyProblemBody(j.t, "missing support", resp, http.StatusUnprocessableEntity)
	issue := requireJourneyIssue(j.t, "missing support", problem, "/supporting_reference", "missing")
	requireJourneyTrue(j.t, "missing support has detail", issue.Detail != "")
}

func (j *j51Journey) postsZeroBalance() {
	j.t.Helper()
	path := "/api/v1/registrations/" + j.soleVAT + "/balance-snapshots"
	resp := journeyCall(j.t, j.a, "post zero balance", http.MethodPost, path, testTokenService,
		balanceSnapshotBody(j.t, "post zero balance", j.a, "j51-zero"))
	journeyStatus(j.t, "post zero balance", resp, http.StatusOK)
	var snapshot balanceSnapshotView
	journeyDecode(j.t, "post zero balance", resp, &snapshot)
	requireJourneyEqual(j.t, "zero balance snapshot",
		snapshot.Registration+":"+snapshot.TaxType+":"+snapshot.Amount+":"+snapshot.Kind,
		j.soleVAT+":vat:0.00:none")
}

func (j *j51Journey) recordsSuccession() {
	j.t.Helper()
	body := journeyBody(j.t, "record succession", j.successionBody(j.t, j51SupportReference))
	resp := journeyCall(j.t, j.a, "record succession", http.MethodPost,
		j.successionsPath(), testTokenMakerA, body)
	journeyStatus(j.t, "record succession", resp, http.StatusOK)
	var record j51Succession
	journeyDecode(j.t, "record succession", resp, &record)
	j.successionID = record.Reference
	j51AssertRecorded(j.t, j, record)
}

func j51AssertRecorded(t *testing.T, j *j51Journey, record j51Succession) {
	t.Helper()
	requireJourneyEqual(t, "succession reference", strings.HasPrefix(record.Reference, "succession-"), true)
	requireJourneyEqual(t, "succession kind", record.Kind, "incorporation")
	requireJourneyEqual(t, "succession state", record.State+":"+strconv.Itoa(record.Revision), "pending:1")
	requireJourneyEqual(t, "succession predecessor", record.PredecessorTIN+":"+record.PredecessorName, j.sole.TIN+":Ada Lovelace")
	requireJourneyEqual(t, "succession successor", record.SuccessorTIN, j.company.TIN)
	requireJourneyEqual(t, "succession type", record.TypeReference, j.soleVAT)
	requireJourneyEqual(t, "succession value", record.Value+":"+record.SupportingReference, j51Value+":"+j51SupportReference)
	requireJourneyEqual(t, "succession date", record.TransactionDate, j.a.clock.Now().UTC().Format(time.DateOnly))
	requireJourneyEqual(t, "succession going concern", record.GoingConcern != nil && *record.GoingConcern, true)
	requireJourneyEqual(t, "succession predecessor FIN", j51Ptr(record.PredecessorFIN), j.soleFIN)
	requireJourneyEqual(t, "succession trading names", strings.Join(record.PredecessorTradingNames, ","), "Ada Consulting")
	requireJourneyEqual(t, "succession trading name", j51Ptr(record.PredecessorTradingName), "")
}

func j51Ptr(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (j *j51Journey) approvalPath() string {
	return j.successionsPath() + "/" + j.successionID + "/approve"
}

func (j *j51Journey) refusesMakerApproval() {
	j.t.Helper()
	resp := journeyCall(j.t, j.a, "maker approve succession", http.MethodPost,
		j.approvalPath(), testTokenMakerA, journeyBody(j.t, "maker approve succession", map[string]any{"revision": 1}))
	journeyProblem(j.t, "maker approve succession", resp, http.StatusForbidden)
}

func (j *j51Journey) approvesSuccession() {
	j.t.Helper()
	resp := journeyCall(j.t, j.a, "approve succession", http.MethodPost,
		j.approvalPath(), testTokenCheckerA, journeyBody(j.t, "approve succession", map[string]any{"revision": 1}))
	journeyStatus(j.t, "approve succession", resp, http.StatusOK)
	var record j51Succession
	journeyDecode(j.t, "approve succession", resp, &record)
	requireJourneyEqual(j.t, "approved succession reference", record.Reference, j.successionID)
	requireJourneyEqual(j.t, "approved succession state", record.State+":"+strconv.Itoa(record.Revision), "approved:2")
	requireJourneyEqual(j.t, "approved succession going concern", record.GoingConcern != nil && *record.GoingConcern, true)
	requireJourneyEqual(j.t, "approved succession FIN", j51Ptr(record.PredecessorFIN), j.soleFIN)
	requireJourneyEqual(j.t, "approved succession successor", record.SuccessorTIN, j.company.TIN)
}

func (j *j51Journey) refusesStaleApproval() {
	j.t.Helper()
	resp := journeyCall(j.t, j.a, "stale approve succession", http.MethodPost,
		j.approvalPath(), testTokenCheckerA, journeyBody(j.t, "stale approve succession", map[string]any{"revision": 1}))
	journeyConflict(j.t, "stale approve succession", resp, "/revision", "stale_revision")
}

func (j *j51Journey) refusesSecondSuccession() {
	j.t.Helper()
	body := journeyBody(j.t, "second succession", j.successionBody(j.t, j51SupportReference))
	resp := journeyCall(j.t, j.a, "second succession", http.MethodPost,
		j.successionsPath(), testTokenMakerA, body)
	journeyConflict(j.t, "second succession", resp, "/succession", "succession_already_applied")
}

func (j *j51Journey) snapshot() j51State {
	j.t.Helper()
	return j51State{
		Predecessor: readJSONString(j.t, j.a.store,
			`SELECT status || ':' || revision || ':' ||
			        CASE WHEN taken_over_by IS NULL THEN 'open' ELSE 'taken_over' END
			 FROM taxpayer WHERE reference = $1`, j.soleRef),
		Succession: readJSONString(j.t, j.a.store,
			`SELECT (SELECT count(*) FROM business_succession WHERE predecessor = $1)::text || ':' ||
			 COALESCE((SELECT kind || ':' || revision || ':' || COALESCE(decided_by, 'pending') || ':' ||
			          COALESCE(going_concern::text, '') || ':' || COALESCE(predecessor_fin, '')
			   FROM business_succession WHERE predecessor = $1 ORDER BY recorded_at DESC LIMIT 1), '')`,
			j.soleRef),
		Types: readJSONString(j.t, j.a.store,
			`SELECT COALESCE(string_agg(type || '=' || state || ':' || COALESCE(fin, ''), ',' ORDER BY type, reference), '')
			 FROM type_registration WHERE taxpayer = $1`, j.soleRef),
		Profiles: readJSONCount(j.t, j.a.store,
			`SELECT count(*) FROM party_profile_version WHERE party = $1`, j.sole.Party),
		History: readJSONCount(j.t, j.a.store,
			`SELECT count(*) FROM history_record
			 WHERE target IN (SELECT reference FROM business_succession WHERE predecessor = $1)
			   AND action IN ('succession_recorded', 'succession_approved')`, j.soleRef),
		Snapshots: readJSONCount(j.t, j.a.store,
			`SELECT count(*) FROM registration_balance_snapshot WHERE registration = $1`, j.soleVAT),
	}
}
