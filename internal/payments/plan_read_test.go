package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func planListPath(taxpayer string) string {
	return strings.Replace(TaxpayerPlansPath, "{taxpayer_reference}", taxpayer, 1)
}

func activePlanThroughHTTP(t *testing.T, f *planServiceFixture) Plan {
	t.Helper()
	activating := approvePlanForActivation(t, f)
	refs := planInstalmentReferences(len(activating.Schedule))
	consumePlanAnswer(t, f, planAnswerEvent(planActivationEventID, PlanBookedAction,
		activating.Reference, planBookedBody(t, activating.Reference, refs)))
	active, err := f.svc.Get(t.Context(), planOwner(), "req", activating.Reference)
	if err != nil {
		t.Fatal(err)
	}
	return active
}

func planScheduleAmount(t *testing.T, pack *countrypack.Pack, item PlanInstalment) string {
	t.Helper()
	capital, err := planMoneyMinor(item.Capital, pack.FractionalDigits)
	if err != nil {
		t.Fatal(err)
	}
	interest, err := planMoneyMinor(item.Interest, pack.FractionalDigits)
	if err != nil {
		t.Fatal(err)
	}
	amount, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, capital+interest)
	if err != nil {
		t.Fatal(err)
	}
	return amount.String()
}

func planReadFacts(t *testing.T, pack *countrypack.Pack, plan Plan, states []string) []PlanInstalmentFact {
	t.Helper()
	facts := make([]PlanInstalmentFact, len(plan.Schedule))
	for i, item := range plan.Schedule {
		state := "open"
		if i < len(states) {
			state = states[i]
		}
		facts[i] = PlanInstalmentFact{
			Number: item.Number, LiabilityReference: plan.InstalmentLiabilityReferences[i],
			DueDate: item.DueDate, Amount: planScheduleAmount(t, pack, item), State: state,
		}
	}
	return facts
}

func planScheduleTotal(t *testing.T, pack *countrypack.Pack, schedule []PlanInstalment) string {
	t.Helper()
	var total int64
	for _, item := range schedule {
		amount, err := pack.MoneyMinor(planScheduleAmount(t, pack, item))
		if err != nil {
			t.Fatal(err)
		}
		total += amount
	}
	amount, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, total)
	if err != nil {
		t.Fatal(err)
	}
	return amount.String()
}

func findPlanSummary(t *testing.T, list []PlanSummary, reference string) PlanSummary {
	t.Helper()
	for _, item := range list {
		if item.Reference == reference {
			return item
		}
	}
	t.Fatalf("plan %s not in %+v", reference, list)
	return PlanSummary{}
}

func fetchPlanList(t *testing.T, h http.Handler, actor auth.Principal, taxpayer string) []PlanSummary {
	t.Helper()
	rec := planServiceHTTP(t, h, actor, http.MethodGet, planListPath(taxpayer), "")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	var list []PlanSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode plan list %s: %v", rec.Body, err)
	}
	return list
}

func assertActivePlanSummary(t *testing.T, f *planServiceFixture, active Plan, summary PlanSummary) {
	t.Helper()
	firstAmount := planScheduleAmount(t, f.pack, active.Schedule[0])
	if summary.Reference != active.Reference || summary.State != PlanStateActive ||
		summary.Settled != firstAmount || summary.NextDueDay != "2027-03-15" ||
		len(summary.Schedule) != len(active.Schedule) ||
		summary.Schedule[0].State != "settled" ||
		summary.Schedule[0].LiabilityReference != active.InstalmentLiabilityReferences[0] ||
		summary.Schedule[1].State != "open" || summary.Schedule[1].DueDate != "2027-03-15" {
		t.Fatalf("active summary = %+v", summary)
	}
}

func assertCompletedPlanList(t *testing.T, f *planServiceFixture, h http.Handler, active Plan) {
	t.Helper()
	allSettled := planReadFacts(t, f.pack, active,
		[]string{"settled", "settled", "settled", "settled", "settled",
			"settled", "settled", "settled", "settled", "settled"})
	f.ledger.instalments[active.Reference] = allSettled
	consumePlanSettled(t, f, "evt-list-complete", active.Reference)
	list := fetchPlanList(t, h, planOwner(), "TP-1")
	if len(list) != 1 {
		t.Fatalf("completed list = %+v", list)
	}
	completed := list[0]
	total := planScheduleTotal(t, f.pack, active.Schedule)
	if completed.State != PlanStateCompleted || completed.NextDueDay != "" ||
		completed.Settled != total || completed.Schedule[9].State != "settled" {
		t.Fatalf("completed summary = %+v, want settled %s", completed, total)
	}
}

func createTerminatedPlanForList(t *testing.T, f *planServiceFixture) Plan {
	t.Helper()
	terminated := activePlanThroughHTTP(t, f)
	if _, err := f.st.Exec(t.Context(), `UPDATE payments.plan
		SET state=$2, accelerated_amount_minor=800000, revision=revision+1
		WHERE reference=$1`, terminated.Reference, PlanStateTerminated); err != nil {
		t.Fatal(err)
	}
	f.ledger.instalments[terminated.Reference] = planReadFacts(t, f.pack, terminated,
		[]string{"settled", "unwound", "unwound", "unwound", "unwound",
			"unwound", "unwound", "unwound", "unwound", "unwound"})
	return terminated
}

func assertTerminatedPlanList(t *testing.T, f *planServiceFixture, h http.Handler,
	terminated Plan, completedReference string,
) {
	t.Helper()
	firstAmount := planScheduleAmount(t, f.pack, terminated.Schedule[0])
	list := fetchPlanList(t, h, planOwner(), "TP-1")
	got := findPlanSummary(t, list, terminated.Reference)
	if got.State != PlanStateTerminated || got.AcceleratedAmount != "8000.00" ||
		got.NextDueDay != "" || got.Settled != firstAmount ||
		got.Schedule[0].State != "settled" || got.Schedule[1].State != "unwound" {
		t.Fatalf("terminated summary = %+v", got)
	}
	if completedAgain := findPlanSummary(t, list, completedReference); completedAgain.State != PlanStateCompleted {
		t.Fatalf("completed plan changed = %+v", completedAgain)
	}
}

func TestPlanListShowsScheduleSettlementNextDueAndAcceleratedAmount(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	active := activePlanThroughHTTP(t, f)
	facts := planReadFacts(t, f.pack, active,
		[]string{"settled", "open", "open", "open", "open", "open", "open", "open", "open", "open"})
	facts[1].DueDate = "2027-03-15"
	f.ledger.instalments = map[string][]PlanInstalmentFact{active.Reference: facts}
	list := fetchPlanList(t, h, planOwner(), "TP-1")
	if len(list) != 1 {
		t.Fatalf("list = %+v", list)
	}
	assertActivePlanSummary(t, f, active, list[0])
	assertPlanListAudit(t, f, 1)
	assertCompletedPlanList(t, f, h, active)
	terminated := createTerminatedPlanForList(t, f)
	assertTerminatedPlanList(t, f, h, terminated, active.Reference)
}

func assertPlanListAudit(t *testing.T, f *planServiceFixture, want int) {
	t.Helper()
	var got int
	err := f.st.QueryRow(t.Context(), `SELECT count(*) FROM core.audit_record
		WHERE target_kind='plan' AND action='protected_read' AND reason=$1`,
		planListedReadReason).Scan(&got)
	if err != nil || got != want {
		t.Fatalf("plan list audit = %d, want %d, err %v", got, want, err)
	}
}

func planReadAgentMandate() AccountMandate {
	return AccountMandate{
		Reference: "mandate-plan", Client: "TP-1", RepresentativePrincipal: planSimTestAgent,
		Actions: []string{planMandateAction}, State: mandateStateAccepted,
		ValidFrom: "2026-01-01", ValidUntil: "2027-01-01",
	}
}

type planListAccessCase struct {
	name     string
	actor    auth.Principal
	method   string
	taxpayer string
	setup    func(*planServiceFixture)
	status   int
	reason   string
	empty    bool
}

func agentPlanListScope(mandate *AccountMandate) AccountScope {
	scope := AccountScope{Owner: "someone-else"}
	if mandate != nil {
		scope.Mandates = []AccountMandate{*mandate}
	}
	return scope
}

func planListAccessCases(agent, officer auth.Principal) []planListAccessCase {
	wrongAction := planReadAgentMandate()
	wrongAction.Actions = []string{"request_refund"}
	otherTax := planReadAgentMandate()
	otherTax.TaxTypes = []string{"paye"}
	covered := planReadAgentMandate()
	return []planListAccessCase{
		{"owner", planOwner(), http.MethodGet, "", nil, http.StatusOK, "", false},
		{"owner unknown taxpayer", planOwner(), http.MethodGet, "TP-MISSING",
			func(f *planServiceFixture) { f.registry.scope = AccountScope{} }, http.StatusNotFound, "not found", false},
		{"scope lookup error", planOwner(), http.MethodGet, "",
			func(f *planServiceFixture) { f.registry.err = errors.New("registry unavailable") }, http.StatusInternalServerError, "", false},
		{"agent covered", agent, http.MethodGet, "",
			func(f *planServiceFixture) { f.registry.scope = agentPlanListScope(&covered) }, http.StatusOK, "", false},
		{"agent no mandate", agent, http.MethodGet, "",
			func(f *planServiceFixture) { f.registry.scope = agentPlanListScope(nil) }, http.StatusNotFound, "not found", false},
		{"agent wrong action", agent, http.MethodGet, "",
			func(f *planServiceFixture) { f.registry.scope = agentPlanListScope(&wrongAction) }, http.StatusForbidden, "mandate_action_missing", false},
		{"agent other tax type", agent, http.MethodGet, "",
			func(f *planServiceFixture) { f.registry.scope = agentPlanListScope(&otherTax) }, http.StatusOK, "", true},
		{"officer", officer, http.MethodGet, "", nil, http.StatusOK, "", false},
		{"officer unknown taxpayer", officer, http.MethodGet, "TP-MISSING",
			func(f *planServiceFixture) { f.registry.scope = AccountScope{} }, http.StatusNotFound, "not found", false},
		{"ledger error", planOwner(), http.MethodGet, "",
			func(f *planServiceFixture) { f.ledger.instalmentsErr = errors.New("ledger unavailable") }, http.StatusServiceUnavailable, "", false},
		{"unauthenticated", auth.Principal{}, http.MethodGet, "", nil, http.StatusUnauthorized, "", false},
		{"method not allowed", planOwner(), http.MethodPost, "", nil, http.StatusMethodNotAllowed, "", false},
	}
}

func runPlanListAccessCase(t *testing.T, f *planServiceFixture, h http.Handler, tc planListAccessCase) {
	t.Helper()
	f.registry.scope = AccountScope{Owner: planSimTestOwner}
	f.registry.err = nil
	f.ledger.instalmentsErr = nil
	if tc.setup != nil {
		tc.setup(f)
	}
	taxpayer := tc.taxpayer
	if taxpayer == "" {
		taxpayer = "TP-1"
	}
	rec := planServiceHTTP(t, h, tc.actor, tc.method, planListPath(taxpayer), "")
	if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.reason) {
		t.Errorf("%s: response = %d %s, want %d %s", tc.name, rec.Code, rec.Body, tc.status, tc.reason)
		return
	}
	if tc.status == http.StatusOK {
		assertPlanListAccessBody(t, tc.name, rec.Body.Bytes(), tc.empty)
	}
}

func assertPlanListAccessBody(t *testing.T, name string, body []byte, empty bool) {
	t.Helper()
	var list []PlanSummary
	if err := json.Unmarshal(body, &list); err != nil || (len(list) == 0) != empty {
		t.Errorf("%s: body = %s, empty %t, err %v", name, body, empty, err)
	}
}

func assertPlanListDeniedAudit(t *testing.T, f *planServiceFixture) {
	t.Helper()
	var denied, notFound int
	err := f.st.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE reason=$1),
		count(*) FILTER (WHERE reason=$2)
		FROM core.audit_record WHERE target_kind='plan' AND action='refusal' AND outcome='denied'`,
		string(domain.ReasonMandateActionMissing), "not_found").Scan(&denied, &notFound)
	if err != nil || denied != 1 || notFound != 3 {
		t.Fatalf("denied plan reads = %d/%d, want 1/3, err %v", denied, notFound, err)
	}
}

func assertPlanListServiceEdges(t *testing.T, f *planServiceFixture) {
	t.Helper()
	if _, err := f.svc.ListByTaxpayer(t.Context(), planOwner(), "req", "  "); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank taxpayer = %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.svc.ListByTaxpayer(cancelled, planOwner(), "req", "TP-1"); err == nil {
		t.Fatal("cancelled list succeeded")
	}
}

func TestPlanListAccessRules(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	h := NewPlanHandler(f.svc)
	createPlanThroughHTTP(t, h, planOwner(), planCreateBody(10, true))
	for _, tc := range planListAccessCases(planAgent(), planOfficer()) {
		runPlanListAccessCase(t, f, h, tc)
	}
	assertPlanListDeniedAudit(t, f)
	assertPlanListServiceEdges(t, f)
}

func TestPlanListUnavailableWithoutWiring(t *testing.T) {
	t.Parallel()
	h := NewPlanHandler(nil)
	rec := planServiceHTTP(t, h, planOwner(), http.MethodGet, planListPath("TP-1"), "")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable list = %d %s", rec.Code, rec.Body)
	}
}
