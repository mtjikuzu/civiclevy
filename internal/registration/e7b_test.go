package registration

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/party"
)

func e7bPath(tin string) string {
	return "/api/v1/taxpayers/" + tin + "/relationships"
}

func decodeRelationships(t *testing.T, body []byte) []party.Relationship {
	t.Helper()
	var out []party.Relationship
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode relationships %q: %v", string(body), err)
	}
	return out
}

func e7bApproveOrganisation(t *testing.T, s *testServer, profile map[string]any) Application {
	t.Helper()
	draft := createDraft(t, s, tokenOwner, "organisation", "full", profile)
	assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeApp(t, rec)
}

func TestE7bCase1SubsidiaryWithForeignParentRetainsCountryTINAndLEI(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	const foreignTIN = "FOREIGN123456789"
	const lei = "5493001KJTIIGC8Y1R12"
	profile := withAddress(validOrganisation(), "1 Subsidiary Road")
	profile["relationships"] = []any{
		map[string]any{
			"kind":            "parent",
			"country":         "AWAY",
			"tin":             foreignTIN,
			"lei":             lei,
			"effective_start": "2026-01-01",
		},
	}
	approved := e7bApproveOrganisation(t, s, profile)
	if approved.Taxpayer == nil || approved.Taxpayer.TIN == "" {
		t.Fatalf("approved subsidiary taxpayer = %+v", approved.Taxpayer)
	}

	rec := s.request(t, tokenCheckerA, http.MethodGet, e7bPath(approved.Taxpayer.TIN)+"?date=2026-04-30", "", "")
	assertStatus(t, rec, http.StatusOK)
	links := decodeRelationships(t, rec.Body.Bytes())
	if len(links) != 1 {
		t.Fatalf("parent links = %+v, want 1", links)
	}
	link := links[0]
	if link.Kind != "parent" || link.Country != "AWAY" || link.TIN != foreignTIN || link.LEI != lei || len(link.LEI) != 20 {
		t.Fatalf("parent link = %+v, want country AWAY TIN %s LEI %s", link, foreignTIN, lei)
	}

	// Independent fresh read of the immutable approved profile revision.
	if got := scalarString(t, s.store,
		`SELECT (profile->'relationships'->0->>'country') || ':' ||
		        (profile->'relationships'->0->>'tin') || ':' ||
		        (profile->'relationships'->0->>'lei')
		 FROM party_profile_version WHERE party = $1 AND revision = 1`, approved.Party); got != "AWAY:"+foreignTIN+":"+lei {
		t.Fatalf("stored parent link = %q", got)
	}
	// A foreign parent must not create a local taxpayer record.
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM taxpayer WHERE tin = $1`, foreignTIN); got != 0 {
		t.Fatalf("local taxpayers for foreign parent TIN = %d, want 0", got)
	}
}

func TestE7bCase2VATGroupMembershipEndsOnFirstOfMay(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := withAddress(validOrganisation(), "1 Group Road")
	profile["relationships"] = []any{
		map[string]any{
			"kind":            "vat_group",
			"country":         "HOME",
			"tin":             "000000011",
			"effective_start": "2026-01-01",
		},
		map[string]any{
			"kind":            "vat_group",
			"country":         "HOME",
			"tin":             "000000012",
			"effective_start": "2026-01-01",
			"effective_end":   "2026-05-01",
		},
	}
	approved := e7bApproveOrganisation(t, s, profile)
	if approved.Taxpayer == nil || approved.Taxpayer.TIN == "" {
		t.Fatalf("approved VAT group taxpayer = %+v", approved.Taxpayer)
	}
	tin := approved.Taxpayer.TIN

	both := s.request(t, tokenCheckerA, http.MethodGet, e7bPath(tin)+"?date=2026-04-30", "", "")
	assertStatus(t, both, http.StatusOK)
	if links := decodeRelationships(t, both.Body.Bytes()); len(links) != 2 {
		t.Fatalf("relations on 30 April = %+v, want 2 members", links)
	}
	one := s.request(t, tokenCheckerA, http.MethodGet, e7bPath(tin)+"?date=2026-05-01", "", "")
	assertStatus(t, one, http.StatusOK)
	remaining := decodeRelationships(t, one.Body.Bytes())
	if len(remaining) != 1 || remaining[0].TIN != "000000011" {
		t.Fatalf("relations on 1 May = %+v, want only member 000000011", remaining)
	}

	// Independent fresh read verifies both dated memberships persisted.
	if got := scalarInt(t, s.store,
		`SELECT jsonb_array_length(profile->'relationships')
		 FROM party_profile_version WHERE party = $1 AND revision = 1`, approved.Party); got != 2 {
		t.Fatalf("stored relationships = %d, want 2", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->'relationships'->1->>'effective_end'
		 FROM party_profile_version WHERE party = $1 AND revision = 1`, approved.Party); got != "2026-05-01" {
		t.Fatalf("stored ending membership day = %q, want 2026-05-01", got)
	}
}
