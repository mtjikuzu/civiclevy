package e2e

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
)

const (
	j38BranchPath    = "/profile/branches"
	j38InitialOpen   = "2025-03-01"
	j38AddOpen       = "2025-04-01"
	j38ClosingDate   = "2026-06-01"
	j38ClosingReason = "Relocated"
	j38ReopenReason  = "Returned to the high street"
)

type j38BranchView struct {
	Reference       string         `json:"reference"`
	Name            string         `json:"name"`
	Main            bool           `json:"main"`
	OpeningDate     string         `json:"opening_date"`
	ClosingDate     string         `json:"closing_date"`
	ClosingReason   string         `json:"closing_reason"`
	ReopeningReason string         `json:"reopening_reason"`
	Address         map[string]any `json:"address"`
	District        string         `json:"district"`
	Location        string         `json:"location"`
	Activity        string         `json:"activity"`
	Contact         map[string]any `json:"contact"`
	TypeReference   string         `json:"type_reference"`
}

type j38TierRouting struct {
	Tier                 int      `json:"tier"`
	DriverFields         []string `json:"driver_fields"`
	RegistryCheckOutcome string   `json:"registry_check_outcome"`
	ClearanceSource      string   `json:"clearance_source"`
	ClearedBy            string   `json:"cleared_by"`
}

type j38Application struct {
	Reference          string          `json:"reference"`
	State              string          `json:"state"`
	Revision           int             `json:"revision"`
	PriorPartyRevision int             `json:"prior_party_revision"`
	Party              string          `json:"party"`
	TierRouting        *j38TierRouting `json:"tier_routing"`
	Profile            struct {
		TradingName  string          `json:"trading_name"`
		TradingNames []string        `json:"trading_names"`
		Branches     []j38BranchView `json:"branches"`
	} `json:"profile"`
}

type j38State struct {
	Revision int
	Versions int64
	Drafts   int64
	Current  string
	History  string
}

type j38Journey struct {
	t      *testing.T
	a      *app
	fx     approvedTaxpayer
	base   map[string]any
	branch map[string]any
	added  map[string]any
	closed map[string]any
	reopen map[string]any
}

func j38BranchProfile(profile map[string]any, branches ...map[string]any) map[string]any {
	items := make([]any, 0, len(branches))
	for _, branch := range branches {
		items = append(items, branch)
	}
	profile["branches"] = items
	return profile
}

func j38Branch(index int, main bool, opening string) map[string]any {
	branch := j38Outlet(index)
	branch["main"] = main
	branch["opening_date"] = opening
	return branch
}

func j38Outlet(index int) map[string]any {
	reference, name, line := "BR1", "Main outlet", "4 High Street"
	if index == 1 {
		reference, name, line = "BR2", "Market outlet", "5 Market Square"
	}
	return map[string]any{
		"reference":    reference,
		"name":         name,
		"opening_date": j38InitialOpen,
		"main":         false,
		"address": map[string]any{
			"use": "physical", "first_line": line, "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		},
		"district":       "DIST-A",
		"location":       name,
		"activity":       "Retail",
		"contact":        map[string]any{"email": "outlet" + reference + "@example.test", "phone": "+12345678"},
		"type_reference": "vat",
	}
}

// TestJ38BranchesJourneyThroughProductionRoutes adds, closes and reopens
// branches over the production routes. Closing the main branch is refused with
// a problem naming the field and changes nothing. A valid amendment adds an
// outlet, the registry match clears it and the move of the main designation
// closes the old main, then a reasoned reopening restores it. Every earlier
// profile revision keeps its own branch picture.
func TestJ38BranchesJourneyThroughProductionRoutes(t *testing.T) {
	t.Parallel()
	a := startApp(t, newTestDatabase(t, "j38branches").url)
	j := &j38Journey{t: t, a: a}
	j.base = validOrganisationProfile()
	j.branch = j38Branch(0, true, j38InitialOpen)
	profile := j38BranchProfile(j38CloneProfile(j.base), j.branch)
	j.fx = registerAndApproveTaxpayer(t, a, registrationSetup{Kind: "organisation", Profile: profile})
	partyRef := readJSONString(t, a.store, `SELECT reference FROM party WHERE reference = $1`, j.fx.Party)

	initial := j38State{
		Revision: 1, Versions: 1, Drafts: 0,
		Current: "BR1:true:::",
		History: "1=BR1:true:::",
	}
	added := initial
	added.Revision, added.Versions, added.Drafts = 2, 2, 1
	added.Current = "BR1:true:::|BR2:false:::"
	added.History = "1=BR1:true:::;2=BR1:true:::|BR2:false:::"
	closed := added
	closed.Revision, closed.Versions, closed.Drafts = 3, 3, 2
	closed.Current = "BR1:false:" + j38ClosingDate + ":" + j38ClosingReason + ":|BR2:true:::"
	closed.History = added.History + ";3=" + closed.Current
	reopened := closed
	reopened.Revision, reopened.Versions, reopened.Drafts = 4, 4, 3
	reopened.Current = "BR1:false:::" + j38ReopenReason + "|BR2:true:::"
	reopened.History = closed.History + ";4=" + reopened.Current

	steps := []struct {
		name string
		act  func()
		want j38State
	}{
		{"closing the main branch is refused naming the field and changes nothing", j.refusesClosingMain, initial},
		{"the owner adds a second outlet and the registry match applies it", j.addsBranch, added},
		{"switching main and closing the old main keeps both meanings", j.switchesAndClosesMain, closed},
		{"reopening a closed outlet without a reason is refused naming the field", j.refusesReopenWithoutReason, closed},
		{"reopening the closed outlet with a reason restores it", j.reopensBranch, reopened},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act()
		if got := j.snapshot(partyRef); got != step.want {
			t.Fatalf("%s state = %+v, want %+v", step.name, got, step.want)
		}
	}
	j.assertEarlierRevisions(partyRef)
}

func j38CloneProfile(profile map[string]any) map[string]any {
	out := make(map[string]any, len(profile))
	for key, value := range profile {
		out[key] = value
	}
	return out
}

func (j *j38Journey) amendment(profile map[string]any) string {
	j.t.Helper()
	body, err := draftBody("organisation", "profile_amendment", profile)
	if err != nil {
		j.t.Fatalf("encode branch amendment: %v", err)
	}
	return body
}

func (j *j38Journey) refusesClosingMain() {
	j.t.Helper()
	branch := j38Outlet(0)
	branch["main"] = true
	branch["closing_date"] = j38ClosingDate
	branch["closing_reason"] = j38ClosingReason
	profile := j38BranchProfile(j38CloneProfile(j.base), branch)
	resp := journeyCall(j.t, j.a, "close main branch", http.MethodPost,
		"/api/v1/parties/drafts", testTokenApplicant1, j.amendment(profile))
	problem := journeyProblemBody(j.t, "close main branch", resp, http.StatusUnprocessableEntity)
	issue := requireJourneyIssue(j.t, "close main branch", problem, j38BranchPath+"/0/main", "not_allowed")
	requireJourneyTrue(j.t, "closing main branch has detail", issue.Detail != "")
}

func (j *j38Journey) addsBranch() {
	j.t.Helper()
	j.added = j38Branch(1, false, j38AddOpen)
	profile := j38BranchProfile(j38CloneProfile(j.base), j.branch, j.added)
	app := j.submitAmendment(profile, "add branch", j38BranchPath)
	requireJourneyEqual(j.t, "add branch response", j38BranchList(app.Profile.Branches), "BR1:true:::|BR2:false:::")
}

func (j *j38Journey) switchesAndClosesMain() {
	j.t.Helper()
	j.added = j38Branch(1, true, j38AddOpen)
	j.closed = j38Outlet(0)
	j.closed["closing_date"] = j38ClosingDate
	j.closed["closing_reason"] = j38ClosingReason
	profile := j38BranchProfile(j38CloneProfile(j.base), j.closed, j.added)
	app := j.submitAmendment(profile, "switch and close branch", j38BranchPath)
	requireJourneyEqual(j.t, "switch branch response", j38BranchList(app.Profile.Branches),
		"BR1:false:"+j38ClosingDate+":"+j38ClosingReason+":|BR2:true:::")
}

func (j *j38Journey) refusesReopenWithoutReason() {
	j.t.Helper()
	reopened := j38Branch(0, false, j38InitialOpen)
	profile := j38BranchProfile(j38CloneProfile(j.base), reopened, j.added)
	resp := journeyCall(j.t, j.a, "reopen without reason", http.MethodPost,
		"/api/v1/parties/drafts", testTokenApplicant1, j.amendment(profile))
	problem := journeyProblemBody(j.t, "reopen without reason", resp, http.StatusUnprocessableEntity)
	issue := requireJourneyIssue(j.t, "reopen without reason", problem, j38BranchPath+"/0/reopening_reason", "missing")
	requireJourneyTrue(j.t, "reopen without reason has detail", issue.Detail != "")
}

func (j *j38Journey) reopensBranch() {
	j.t.Helper()
	j.reopen = j38Branch(0, false, j38InitialOpen)
	j.reopen["reopening_reason"] = j38ReopenReason
	profile := j38BranchProfile(j38CloneProfile(j.base), j.reopen, j.added)
	app := j.submitAmendment(profile, "reopen branch", j38BranchPath)
	requireJourneyEqual(j.t, "reopen branch response", j38BranchList(app.Profile.Branches),
		"BR1:false:::"+j38ReopenReason+"|BR2:true:::")
}

func j38BranchList(branches []j38BranchView) string {
	items := make([]string, 0, len(branches))
	for _, branch := range branches {
		items = append(items, branch.Reference+":"+strconv.FormatBool(branch.Main)+":"+
			branch.ClosingDate+":"+branch.ClosingReason+":"+branch.ReopeningReason)
	}
	return strings.Join(items, "|")
}

func (j *j38Journey) submitAmendment(profile map[string]any, step, driver string) j38Application {
	j.t.Helper()
	created := journeyCall(j.t, j.a, step+" draft", http.MethodPost,
		"/api/v1/parties/drafts", testTokenApplicant1, j.amendment(profile))
	journeyStatus(j.t, step+" draft", created, http.StatusCreated)
	var draft draftResponse
	journeyDecode(j.t, step+" draft", created, &draft)
	requireJourneyEqual(j.t, step+" purpose", draft.Purpose, "profile_amendment")
	requireJourneyEqual(j.t, step+" subject", draft.SubjectParty, j.fx.Party)
	requireJourneyEqual(j.t, step+" owner", draft.Owner, "principal-applicant-1")
	required := journeyCall(j.t, j.a, step+" submit", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/submit", testTokenApplicant1,
		journeyBody(j.t, step+" submit", map[string]any{"revision": draft.Revision}))
	journeyStatus(j.t, step+" submit", required, http.StatusOK)
	var app j38Application
	journeyDecode(j.t, step+" submit", required, &app)
	requireJourneyEqual(j.t, step+" state", app.State, "completed")
	requireJourneyEqual(j.t, step+" party", app.Party, j.fx.Party)
	requireJourneyEqual(j.t, step+" prior revision", app.PriorPartyRevision, draft.PriorPartyRevision)
	requireJourneyEqual(j.t, step+" branch count", len(app.Profile.Branches), len(profile["branches"].([]any)))
	j38AssertRoute(j.t, step, app.TierRouting, driver)
	return app
}

func j38AssertRoute(t *testing.T, step string, route *j38TierRouting, driver string) {
	t.Helper()
	requireJourneyTrue(t, step+" has tier route", route != nil)
	requireJourneyEqual(t, step+" tier", route.Tier, 2)
	requireJourneyTrue(t, step+" has driver fields", len(route.DriverFields) > 0)
	for _, field := range route.DriverFields {
		requireJourneyTrue(t, step+" driver "+field, strings.HasPrefix(field, driver))
	}
	requireJourneyEqual(t, step+" registry outcome", route.RegistryCheckOutcome, "passed")
	requireJourneyEqual(t, step+" clearance", route.ClearanceSource, "automated_match")
	requireJourneyEqual(t, step+" cleared by", route.ClearedBy, "system:automated_match")
}

func (j *j38Journey) snapshot(partyRef string) j38State {
	j.t.Helper()
	revision := maintenanceInt(j.t, j.a, `SELECT revision FROM party WHERE reference = $1`, partyRef)
	return j38State{
		Revision: revision,
		Versions: readJSONCount(j.t, j.a.store,
			`SELECT count(*) FROM party_profile_version WHERE party = $1`, partyRef),
		Drafts: readJSONCount(j.t, j.a.store,
			`SELECT count(*) FROM party_application WHERE purpose = 'profile_amendment'`),
		Current: j38BranchesAt(j.t, j.a, partyRef, revision),
		History: j38BranchHistory(j.t, j.a, partyRef),
	}
}

func j38BranchesAt(t *testing.T, a *app, partyRef string, revision int) string {
	t.Helper()
	return readJSONString(t, a.store,
		`SELECT COALESCE(string_agg(
		    b->>'reference' || ':' || COALESCE(b->>'main', '') || ':' ||
		    COALESCE(b->>'closing_date', '') || ':' || COALESCE(b->>'closing_reason', '') || ':' ||
		    COALESCE(b->>'reopening_reason', ''), '|' ORDER BY ordinality), '')
		 FROM party_profile_version v,
		      jsonb_array_elements(COALESCE(v.profile->'branches', '[]'::jsonb)) WITH ORDINALITY AS branch(b, ordinality)
		 WHERE v.party = $1 AND v.revision = $2`, partyRef, revision)
}

func j38BranchHistory(t *testing.T, a *app, partyRef string) string {
	t.Helper()
	return readJSONString(t, a.store,
		`SELECT COALESCE(string_agg(item, ';' ORDER BY revision), '')
		 FROM (
		   SELECT v.revision,
		          v.revision::text || '=' || COALESCE((
		            SELECT string_agg(
		              b->>'reference' || ':' || COALESCE(b->>'main', '') || ':' ||
		              COALESCE(b->>'closing_date', '') || ':' || COALESCE(b->>'closing_reason', '') || ':' ||
		              COALESCE(b->>'reopening_reason', ''), '|' ORDER BY ordinality)
		            FROM jsonb_array_elements(COALESCE(v.profile->'branches', '[]'::jsonb))
		                 WITH ORDINALITY AS branch(b, ordinality)
		          ), '') AS item
		   FROM party_profile_version v
		   WHERE v.party = $1
		 ) history`, partyRef)
}

func (j *j38Journey) assertEarlierRevisions(partyRef string) {
	j.t.Helper()
	requireJourneyEqual(j.t, "stored revision one branches",
		j38BranchesAt(j.t, j.a, partyRef, 1), "BR1:true:::")
	requireJourneyEqual(j.t, "stored revision three branches",
		j38BranchesAt(j.t, j.a, partyRef, 3), "BR1:false:"+j38ClosingDate+":"+j38ClosingReason+":|BR2:true:::")
	requireJourneyEqual(j.t, "stored revision four branches",
		j38BranchesAt(j.t, j.a, partyRef, 4), "BR1:false:::"+j38ReopenReason+"|BR2:true:::")
}
