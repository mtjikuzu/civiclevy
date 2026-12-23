package e2e

import (
	"net/http"
	"strings"
	"testing"
)

const (
	j39DeclarationsPath = "/ownership-declarations"
	j39Threshold        = 25
	j39AsOf             = "2026-04-30"
	j39ParentShare      = "50"
)

type j39Declaration struct {
	Reference        string `json:"reference"`
	Taxpayer         string `json:"taxpayer"`
	TIN              string `json:"tin"`
	EntityKind       string `json:"entity_kind"`
	State            string `json:"state"`
	Version          int    `json:"version"`
	PackVersion      string `json:"pack_version"`
	ThresholdPercent int    `json:"threshold_percent"`
}

type j39Version struct {
	Taxpayer         string `json:"taxpayer"`
	Version          int    `json:"version"`
	Declaration      string `json:"declaration"`
	EntityKind       string `json:"entity_kind"`
	PackVersion      string `json:"pack_version"`
	ThresholdPercent int    `json:"threshold_percent"`
}

type j39Relationship struct {
	Kind             string `json:"kind"`
	Country          string `json:"country"`
	TIN              string `json:"tin"`
	OwnershipPercent string `json:"ownership_percent"`
	EffectiveStart   string `json:"effective_start"`
	EffectiveEnd     string `json:"effective_end"`
}

type j39Link struct {
	From    string `json:"from"`
	To      string `json:"to"`
	Percent string `json:"percent"`
}

type j39Path struct {
	Links   []j39Link `json:"links"`
	Percent string    `json:"percent"`
}

type j39Owner struct {
	Key              string    `json:"key"`
	FullName         string    `json:"full_name"`
	Qualified        bool      `json:"qualified"`
	EffectivePercent string    `json:"effective_percent"`
	Paths            []j39Path `json:"paths"`
}

type j39Effective struct {
	Taxpayer string     `json:"taxpayer"`
	TIN      string     `json:"tin"`
	AsOf     string     `json:"as_of"`
	Owners   []j39Owner `json:"owners"`
	Cycles   []any      `json:"cycles"`
}

type j39Export struct {
	Version       string        `json:"version"`
	Taxpayer      string        `json:"taxpayer"`
	TIN           string        `json:"tin"`
	OwnershipVer  int           `json:"ownership_version"`
	Persons       []j39Person   `json:"persons"`
	Relationships []j39Relation `json:"relationships"`
}

type j39Person struct {
	FullName string `json:"fullName"`
}

type j39Relation struct {
	Role             string `json:"role"`
	OwnershipPercent string `json:"ownershipPercent"`
	Qualified        bool   `json:"qualified"`
}

type j39State struct {
	Declarations int64
	Versions     int64
	DeclState    string
	ParentLink   string
	FiuRefusals  int64
}

type j39Journey struct {
	t          *testing.T
	a          *app
	parent     approvedTaxpayer
	subsidiary approvedTaxpayer
	parentRef  string
	subRef     string
	declRef    string
	parentLink string
}

// TestJ39OwnershipJourneyThroughProductionRoutes declares and approves direct
// owners on a company over the production routes, reads the dated parent link
// and BODS export, and computes indirect ownership through a subsidiary.
// Invalid totals and a premature approval change nothing; an investigator
// without authority is refused without seeing the graph.
func TestJ39OwnershipJourneyThroughProductionRoutes(t *testing.T) {
	t.Parallel()
	j := j39Start(t)
	base := j39State{ParentLink: j.parentLink}
	declared := base
	declared.Declarations = 1
	declared.DeclState = "submitted"
	approved := declared
	approved.Versions = 1
	approved.DeclState = "approved"
	refused := approved
	refused.FiuRefusals = 1

	steps := []struct {
		name string
		act  func()
		want j39State
	}{
		{"declaring owners over 100 percent is refused naming the rule and changes nothing", j.refusesOverHundred, base},
		{"the owner declares the direct shareholders and percentages", j.declaresOwners, declared},
		{"the submitting office cannot self-approve the declaration", j.refusesSelfApproval, declared},
		{"an independent checker approves ownership version one", j.approvesOwnership, approved},
		{"the parent link and BODS export read from the approved version", j.readsLinkAndExport, approved},
		{"effective ownership traverses the parent link to thirty percent", j.readsEffectiveOwnership, approved},
		{"an investigator without authority is refused without seeing the graph", j.refusesUnauthorisedInvestigator, refused},
	}
	for _, step := range steps {
		t.Logf("%s", step.name)
		step.act()
		if got := j.snapshot(); got != step.want {
			t.Fatalf("%s state = %+v, want %+v", step.name, got, step.want)
		}
	}
}

func j39Start(t *testing.T) *j39Journey {
	t.Helper()
	dir := t.TempDir()
	claims := eidClaims("000000009", "Grace", "Hopper", "1985-05-05", "female")
	writeEIDAssertion(t, dir, "subsidiary", claims)
	a := startAppWithEnvironment(t, newTestDatabase(t, "j39owners").url, nil, false,
		map[string]string{"CIVICLEVY_EID_DIR": dir})
	parentProfile := validOrganisationProfile()
	parentProfile["legal_form"] = "cooperative"
	delete(parentProfile, "ownership")
	parent := registerAndApproveTaxpayer(t, a, registrationSetup{
		Kind: "organisation", Applicant: testTokenApplicant1, Profile: parentProfile,
	})
	parentRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, parent.TIN)
	subProfile := j39SubsidiaryProfile(claims, parent.TIN)
	subsidiary := registerApprovedEIDIndividual(t, a, testTokenApplicant2, "subsidiary", subProfile)
	subRef := readJSONString(t, a.store, `SELECT reference FROM taxpayer WHERE tin = $1`, subsidiary.TIN)
	return &j39Journey{
		t: t, a: a, parent: parent, subsidiary: subsidiary,
		parentRef: parentRef, subRef: subRef,
		parentLink: "parent:" + parent.TIN + ":" + j39ParentShare,
	}
}

func j39SubsidiaryProfile(claims map[string]any, parentTIN string) map[string]any {
	profile := eidIndividualProfile(claims, map[string]any{
		"contact":        map[string]any{"email": "grace@example.test", "phone": "+19876543"},
		"bank_reference": "BANKU1234567",
	})
	profile["relationships"] = []any{
		map[string]any{
			"kind": "parent", "country": "HOME", "tin": parentTIN,
			"ownership_percent": j39ParentShare, "effective_start": "2026-01-01",
		},
	}
	return profile
}

func (j *j39Journey) declarationPath() string {
	return "/api/v1/taxpayers/" + j.parent.TIN + j39DeclarationsPath
}

func (j *j39Journey) refusesOverHundred() {
	j.t.Helper()
	body := map[string]any{
		"entity_kind": "entity",
		"declarations": []any{
			j39Shareholder("Ada Lovelace", "51"),
			j39Shareholder("Grace Hopper", "50"),
		},
	}
	resp := journeyCall(j.t, j.a, "over 100 declaration", http.MethodPost,
		j.declarationPath(), testTokenApplicant1, journeyBody(j.t, "over 100 declaration", body))
	problem := journeyProblemBody(j.t, "over 100 declaration", resp, http.StatusUnprocessableEntity)
	issue := requireJourneyIssue(j.t, "over 100 declaration", problem, "/declarations", "total_exceeds_limit")
	requireJourneyTrue(j.t, "over 100 declaration has detail", issue.Detail != "")
}

func j39Shareholder(name, percent string) map[string]any {
	return map[string]any{
		"role": "shareholder", "full_name": name,
		"identifier_absence_reason": "Not issued", "ownership_percent": percent,
	}
}

func (j *j39Journey) declaresOwners() {
	j.t.Helper()
	body := map[string]any{
		"entity_kind": "entity",
		"declarations": []any{
			j39Shareholder("Ada Lovelace", "60"),
			j39Shareholder("Hana Holder", "20"),
		},
	}
	resp := journeyCall(j.t, j.a, "declare owners", http.MethodPost,
		j.declarationPath(), testTokenApplicant1, journeyBody(j.t, "declare owners", body))
	journeyStatus(j.t, "declare owners", resp, http.StatusOK)
	var decl j39Declaration
	journeyDecode(j.t, "declare owners", resp, &decl)
	j.declRef = decl.Reference
	requireJourneyTrue(j.t, "declaration reference", decl.Reference != "")
	requireJourneyEqual(j.t, "declaration taxpayer", decl.Taxpayer, j.parentRef)
	requireJourneyEqual(j.t, "declaration TIN", decl.TIN, j.parent.TIN)
	requireJourneyEqual(j.t, "declaration kind", decl.EntityKind+":"+decl.State, "entity:submitted")
	requireJourneyEqual(j.t, "declaration version", decl.Version, 0)
	requireJourneyEqual(j.t, "declaration pack", decl.PackVersion, "EXAMPLE-1")
	requireJourneyEqual(j.t, "declaration threshold", decl.ThresholdPercent, j39Threshold)
}

func (j *j39Journey) refusesSelfApproval() {
	j.t.Helper()
	resp := journeyCall(j.t, j.a, "maker self approval", http.MethodPost,
		j.declarationPath()+"/"+j.declRef+"/approve", testTokenMakerA, "")
	journeyProblem(j.t, "maker self approval", resp, http.StatusForbidden)
}

func (j *j39Journey) approvesOwnership() {
	j.t.Helper()
	resp := journeyCall(j.t, j.a, "approve ownership", http.MethodPost,
		j.declarationPath()+"/"+j.declRef+"/approve", testTokenCheckerA, "")
	journeyStatus(j.t, "approve ownership", resp, http.StatusOK)
	var version j39Version
	journeyDecode(j.t, "approve ownership", resp, &version)
	requireJourneyEqual(j.t, "approved taxpayer", version.Taxpayer, j.parentRef)
	requireJourneyEqual(j.t, "approved version", version.Version, 1)
	requireJourneyEqual(j.t, "approved declaration", version.Declaration, j.declRef)
	requireJourneyEqual(j.t, "approved kind", version.EntityKind, "entity")
	requireJourneyEqual(j.t, "approved pack", version.PackVersion, "EXAMPLE-1")
	requireJourneyEqual(j.t, "approved threshold", version.ThresholdPercent, j39Threshold)
}

func (j *j39Journey) readsLinkAndExport() {
	j.t.Helper()
	j.assertParentLink()
	j.assertOwnershipExport()
}

func (j *j39Journey) assertParentLink() {
	j.t.Helper()
	path := "/api/v1/taxpayers/" + j.subsidiary.TIN + "/relationships?date=" + j39AsOf
	resp := journeyCall(j.t, j.a, "dated parent link", http.MethodGet, path, testTokenCheckerA, "")
	journeyStatus(j.t, "dated parent link", resp, http.StatusOK)
	var links []j39Relationship
	journeyDecode(j.t, "dated parent link", resp, &links)
	requireJourneyEqual(j.t, "dated link count", len(links), 1)
	link := links[0]
	requireJourneyEqual(j.t, "dated link", link.Kind+":"+link.Country+":"+link.TIN+":"+link.OwnershipPercent+":"+link.EffectiveStart,
		"parent:HOME:"+j.parent.TIN+":"+j39ParentShare+":2026-01-01")
}

func (j *j39Journey) assertOwnershipExport() {
	j.t.Helper()
	path := "/api/v1/taxpayers/" + j.parent.TIN + "/ownership-export"
	resp := journeyCall(j.t, j.a, "ownership export", http.MethodGet, path, testTokenAuditorA, "")
	journeyStatus(j.t, "ownership export", resp, http.StatusOK)
	var export j39Export
	journeyDecode(j.t, "ownership export", resp, &export)
	requireJourneyEqual(j.t, "export document", export.Version+":"+export.Taxpayer+":"+export.TIN, "0.4:"+j.parentRef+":"+j.parent.TIN)
	requireJourneyEqual(j.t, "export version", export.OwnershipVer, 1)
	requireJourneyEqual(j.t, "export persons", len(export.Persons), 2)
	requireJourneyEqual(j.t, "export person names", export.Persons[0].FullName+"|"+export.Persons[1].FullName, "Ada L.|Hana H.")
	requireJourneyEqual(j.t, "export relationships", len(export.Relationships), 2)
	first, second := export.Relationships[0], export.Relationships[1]
	requireJourneyEqual(j.t, "export first role", first.Role+":"+first.OwnershipPercent, "shareholder:60")
	requireJourneyEqual(j.t, "export second role", second.Role+":"+second.OwnershipPercent, "shareholder:20")
	requireJourneyEqual(j.t, "export qualification", first.Qualified, true)
	requireJourneyEqual(j.t, "export second qualification", second.Qualified, false)
}

func (j *j39Journey) readsEffectiveOwnership() {
	j.t.Helper()
	path := "/api/v1/taxpayers/" + j.subsidiary.TIN + "/effective-ownership?date=" + j39AsOf
	resp := journeyCall(j.t, j.a, "effective ownership", http.MethodGet, path, testTokenCheckerA, "")
	journeyStatus(j.t, "effective ownership", resp, http.StatusOK)
	var out j39Effective
	journeyDecode(j.t, "effective ownership", resp, &out)
	requireJourneyEqual(j.t, "effective taxpayer", out.Taxpayer+":"+out.TIN+":"+out.AsOf, j.subRef+":"+j.subsidiary.TIN+":"+j39AsOf)
	requireJourneyEqual(j.t, "effective owner count", len(out.Owners), 2)
	requireJourneyEqual(j.t, "effective cycles", len(out.Cycles), 0)
	j.assertEffectiveOwner(out.Owners[0], "Ada L.", "30", true, "60")
	j.assertEffectiveOwner(out.Owners[1], "Hana H.", "10", false, "20")
}

func (j *j39Journey) assertEffectiveOwner(owner j39Owner, name, percent string, qualified bool, parentPercent string) {
	j.t.Helper()
	requireJourneyEqual(j.t, "effective owner "+name, owner.FullName+":"+owner.EffectivePercent, name+":"+percent)
	requireJourneyEqual(j.t, "effective qualification "+name, owner.Qualified, qualified)
	requireJourneyEqual(j.t, "effective paths "+name, len(owner.Paths), 1)
	pay := owner.Paths[0]
	requireJourneyEqual(j.t, "effective path percent "+name, pay.Percent, percent)
	requireJourneyEqual(j.t, "effective path links "+name, len(pay.Links), 2)
	requireJourneyEqual(j.t, "effective first link "+name, pay.Links[0].From+":"+pay.Links[0].To+":"+pay.Links[0].Percent,
		j.subsidiary.TIN+":"+j.parent.TIN+":"+j39ParentShare)
	requireJourneyEqual(j.t, "effective second link "+name, pay.Links[1].From+":"+pay.Links[1].To+":"+pay.Links[1].Percent,
		j.parent.TIN+":"+owner.Key+":"+parentPercent)
}

func (j *j39Journey) refusesUnauthorisedInvestigator() {
	j.t.Helper()
	path := "/api/v1/taxpayers/" + j.subsidiary.TIN + "/effective-ownership?date=" + j39AsOf
	resp := journeyCall(j.t, j.a, "investigator effective ownership", http.MethodGet, path, "fiu", "")
	journeyProblem(j.t, "investigator effective ownership", resp, http.StatusNotFound)
	body := string(resp.Body)
	for _, hidden := range []string{j.parent.TIN, "Ada", "Hana", "relationship", "owners"} {
		requireJourneyTrue(j.t, "investigator refusal hides "+hidden, !strings.Contains(body, hidden))
	}
}

func (j *j39Journey) snapshot() j39State {
	j.t.Helper()
	return j39State{
		Declarations: readJSONCount(j.t, j.a.store,
			`SELECT count(*) FROM ownership_declaration WHERE taxpayer = $1`, j.parentRef),
		Versions: readJSONCount(j.t, j.a.store,
			`SELECT count(*) FROM ownership_version WHERE taxpayer = $1`, j.parentRef),
		DeclState: readJSONString(j.t, j.a.store,
			`SELECT COALESCE((SELECT state FROM ownership_declaration WHERE taxpayer = $1 ORDER BY submitted_at DESC LIMIT 1), '')`,
			j.parentRef),
		ParentLink: readJSONString(j.t, j.a.store,
			`SELECT COALESCE((
			   SELECT (rel.item->>'kind') || ':' || (rel.item->>'tin') || ':' || COALESCE(rel.item->>'ownership_percent', '')
			   FROM party_profile_version v,
			        jsonb_array_elements(COALESCE(v.profile->'relationships', '[]'::jsonb)) AS rel(item)
			   WHERE v.party = $1
			   ORDER BY v.revision DESC
			   LIMIT 1), '')`, j.subsidiary.Party),
		FiuRefusals: readJSONCount(j.t, j.a.store,
			`SELECT count(*) FROM audit_record WHERE actor = 'investigator' AND action = 'refusal'
			   AND outcome = 'denied' AND reason = 'not_found' AND purpose = 'read_ownership'`),
	}
}
