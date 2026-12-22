package registration

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

var e7dTradingNames = [10]string{"Zephyr", "Quartz", "Fjord", "Mosaic", "Vivid", "Orbit", "Plume", "Karma", "Lyric", "Nimbus"}

func e7dApproveCompany(t *testing.T, s *testServer, number, name string, relationships []any) Application {
	t.Helper()
	acceptNewCompany(t, s, number, name, "2020-01-01")
	token := "BANKU" + number[len(number)-7:]
	allowBankTokenForProof(t, s, token, "COMPANY12345")
	profile := withAddress(e12bOrgProfile(number, name), "1 Main St")
	profile["contact"] = map[string]any{"email": "company" + number + "@example.test"}
	profile["trading_name"] = e7dTradingNames[int(number[len(number)-1]-'0')]
	profile["bank_reference"] = token
	if relationships != nil {
		profile["relationships"] = relationships
	}
	return e7bApproveOrganisation(t, s, profile)
}

func e7dDeclare(t *testing.T, s *testServer, tin string, declarations []any) {
	t.Helper()
	for _, d := range declarations {
		d.(map[string]any)["identifier_absence_reason"] = "Not issued"
	}
	declarations = append(declarations, map[string]any{"role": "senior_managing_official", "full_name": "Example Manager", "identifier": "M01"}, map[string]any{"role": "public_officer", "full_name": "Example Officer", "identifier": "P01"})
	body := mustJSON(t, map[string]any{"entity_kind": "entity", "declarations": declarations})
	submitted := s.request(t, tokenMakerA, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/ownership-declarations", body, "")
	assertStatus(t, submitted, http.StatusOK)
	var decl OwnershipDeclaration
	if err := json.Unmarshal(submitted.Body.Bytes(), &decl); err != nil {
		t.Fatalf("decode declaration: %v", err)
	}
	approve := s.request(t, tokenCheckerA, http.MethodPost,
		"/api/v1/taxpayers/"+tin+"/ownership-declarations/"+decl.Reference+"/approve", "", "")
	assertStatus(t, approve, http.StatusOK)
}

func TestE7dEffectiveOwnershipTraversesParentShare(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	parent := e7dApproveCompany(t, s, "00009001", "Parent Holdings Ltd", nil)
	parentTIN := parent.Taxpayer.TIN
	e7dDeclare(t, s, parentTIN, []any{
		map[string]any{"role": "shareholder", "full_name": "Ada Lovelace", "ownership_percent": "60"},
	})
	subsidiary := e7dApproveCompany(t, s, "00009002", "Subsidiary Trading Ltd", []any{
		map[string]any{"kind": "parent", "country": "HOME", "tin": parentTIN,
			"ownership_percent": "50", "effective_start": "2026-01-01"},
	})
	out, err := s.svc.EffectiveOwnershipAsOf(t.Context(), testPrincipal(t, tokenCheckerA),
		"req-e7d", subsidiary.Taxpayer.TIN, "2026-04-30")
	if err != nil {
		t.Fatalf("EffectiveOwnershipAsOf: %v", err)
	}
	if out.TIN != subsidiary.Taxpayer.TIN || out.AsOf != "2026-04-30" || len(out.Owners) != 1 {
		t.Fatalf("effective ownership = %+v, want 1 owner", out)
	}
	owner := out.Owners[0]
	if owner.FullName != "Ada Lovelace" || owner.EffectivePercent != "30" || len(owner.Paths) != 1 {
		t.Fatalf("owner = %+v, want Ada Lovelace at 30 with 1 path", owner)
	}
	links := owner.Paths[0].Links
	if len(links) != 2 || links[0].From != subsidiary.Taxpayer.TIN || links[0].To != parentTIN ||
		links[0].Percent != "50" || links[1].From != parentTIN || links[1].To != owner.Key || links[1].Percent != "60" {
		t.Fatalf("path links = %+v, want subsidiary->parent and parent->person", links)
	}
}

func TestE7dEffectiveOwnershipAddsDirectStakeOnDateBoundary(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	parent := e7dApproveCompany(t, s, "00009011", "Parent Boundary Ltd", nil)
	e7dDeclare(t, s, parent.Taxpayer.TIN, []any{
		map[string]any{"role": "shareholder", "full_name": "Ada Lovelace", "ownership_percent": "60"},
	})
	subsidiary := e7dApproveCompany(t, s, "00009012", "Subsidiary Boundary Ltd", []any{
		map[string]any{"kind": "parent", "country": "HOME", "tin": parent.Taxpayer.TIN,
			"ownership_percent": "50", "effective_start": "2026-01-01"},
	})
	e7dDeclare(t, s, subsidiary.Taxpayer.TIN, []any{
		map[string]any{"role": "shareholder", "full_name": "Ada Lovelace", "ownership_percent": "5",
			"effective_start": "2026-01-01", "effective_end": "2026-06-01"},
	})
	may, err := s.svc.EffectiveOwnershipAsOf(t.Context(), testPrincipal(t, tokenCheckerA),
		"req-may", subsidiary.Taxpayer.TIN, "2026-05-31")
	if err != nil {
		t.Fatalf("May query: %v", err)
	}
	if len(may.Owners) != 1 || may.Owners[0].EffectivePercent != "35" || len(may.Owners[0].Paths) != 2 {
		t.Fatalf("31 May owners = %+v, want 35 across 2 paths", may.Owners)
	}
	june, err := s.svc.EffectiveOwnershipAsOf(t.Context(), testPrincipal(t, tokenCheckerA),
		"req-june", subsidiary.Taxpayer.TIN, "2026-06-01")
	if err != nil {
		t.Fatalf("June query: %v", err)
	}
	if len(june.Owners) != 1 || june.Owners[0].EffectivePercent != "30" || len(june.Owners[0].Paths) != 1 {
		t.Fatalf("1 June owners = %+v, want 30 across 1 path", june.Owners)
	}
}

func TestE7dEffectiveOwnershipFlagsCycleAndKeepsTotals(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	parent := e7dApproveCompany(t, s, "00009021", "Parent Cycle Ltd", nil)
	parentTIN := parent.Taxpayer.TIN
	subsidiary := e7dApproveCompany(t, s, "00009022", "Subsidiary Cycle Ltd", []any{
		map[string]any{"kind": "parent", "country": "HOME", "tin": parentTIN,
			"ownership_percent": "50", "effective_start": "2026-01-01"},
	})
	back := mustJSON(t, []any{
		map[string]any{"kind": "parent", "country": "HOME", "tin": subsidiary.Taxpayer.TIN,
			"ownership_percent": "100", "effective_start": "2026-01-01"},
	})
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_profile_version SET profile = jsonb_set(profile, '{relationships}', $2::jsonb)
		 WHERE party = $1 AND revision = 1`, parent.Party, back); err != nil {
		t.Fatalf("add cycle link on parent: %v", err)
	}
	out, err := s.svc.EffectiveOwnershipAsOf(t.Context(), testPrincipal(t, tokenCheckerA),
		"req-cycle", subsidiary.Taxpayer.TIN, "2026-04-30")
	if err != nil {
		t.Fatalf("EffectiveOwnershipAsOf: %v", err)
	}
	if len(out.Owners) != 0 || len(out.Cycles) == 0 {
		t.Fatalf("cycle result = %+v, want no owners and at least one cycle flag", out)
	}
	cycle := out.Cycles[0]
	if cycle.RepeatedTIN != subsidiary.Taxpayer.TIN || len(cycle.Path) != 3 {
		t.Fatalf("cycle flag = %+v, want repeated %s over 3 nodes", cycle, subsidiary.Taxpayer.TIN)
	}
}

func TestE7dOwnershipStakeValidationAndActorRefusal(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := e7cApproveCompany(t, s)
	path := "/api/v1/taxpayers/" + app.Taxpayer.TIN + "/ownership-declarations"
	cases := []map[string]any{
		{"entity_kind": "entity", "declarations": []any{
			map[string]any{"role": "shareholder", "full_name": "Ada", "ownership_percent": "50",
				"effective_start": "2026-06-01", "effective_end": "2026-05-01"},
		}},
		{"entity_kind": "entity", "declarations": []any{
			map[string]any{"role": "shareholder", "full_name": "Ada", "ownership_percent": "101"},
		}},
		{"entity_kind": "entity", "declarations": []any{
			map[string]any{"role": "shareholder", "full_name": "Ada", "ownership_percent": "50",
				"effective_start": "2026-02-30"},
		}},
		{"entity_kind": "entity", "declarations": []any{
			map[string]any{"role": "shareholder", "full_name": "Ada", "ownership_percent": "50",
				"identifier": strings.Repeat("X", 41)},
		}},
		{"entity_kind": "entity", "declarations": []any{
			map[string]any{"role": "shareholder", "full_name": "Ada", "ownership_percent": "50",
				"effective_start": "2026-01-01", "effective_end": "2026-02-30"},
		}},
	}
	for _, body := range cases {
		rec := s.request(t, tokenMakerA, http.MethodPost, path, mustJSON(t, body), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
	}
	ok := s.request(t, tokenMakerA, http.MethodPost, path, mustJSON(t, map[string]any{
		"entity_kind": "entity", "declarations": []any{
			map[string]any{"role": "shareholder", "full_name": "Ada", "ownership_percent": "50",
				"effective_start": "2026-01-01", "effective_end": "2026-06-01", "identifier": "ADA-ID"},
		},
	}), "")
	assertStatus(t, ok, http.StatusOK)

	_, err := s.svc.EffectiveOwnershipAsOf(t.Context(), testPrincipal(t, tokenOwner),
		"req-owner", app.Taxpayer.TIN, "2026-04-30")
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("applicant EffectiveOwnershipAsOf error = %v, want not found", err)
	}
	_, err = s.svc.EffectiveOwnershipAsOf(t.Context(), testPrincipal(t, tokenMakerA),
		"req-maker", app.Taxpayer.TIN, "2026-04-30")
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("maker EffectiveOwnershipAsOf error = %v, want not found", err)
	}
	_, err = s.svc.EffectiveOwnershipAsOf(t.Context(), testPrincipal(t, tokenCheckerA),
		"req-date", app.Taxpayer.TIN, "2026-02-30")
	var validation *party.ValidationError
	if !errors.As(err, &validation) || validation.Issues[0].Pointer != datePointer {
		t.Fatalf("invalid date error = %v, want date validation error", err)
	}
}
