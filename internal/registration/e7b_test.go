package registration

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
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
	const lei = "5493001KJTIIGC8Y1R35"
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

func TestE7bRelationshipsDefaultDateAndErrors(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := withAddress(validOrganisation(), "1 Default Date Road")
	profile["relationships"] = []any{
		map[string]any{
			"kind":            "parent",
			"country":         "AWAY",
			"tin":             "DEFAULTDATE01",
			"effective_start": "2026-01-01",
		},
	}
	approved := e7bApproveOrganisation(t, s, profile)
	if approved.Taxpayer == nil || approved.Taxpayer.TIN == "" {
		t.Fatalf("approved taxpayer = %+v", approved.Taxpayer)
	}
	tin := approved.Taxpayer.TIN

	rec := s.request(t, tokenCheckerA, http.MethodGet, e7bPath(tin), "", "")
	assertStatus(t, rec, http.StatusOK)
	links := decodeRelationships(t, rec.Body.Bytes())
	if len(links) != 1 || links[0].TIN != "DEFAULTDATE01" {
		t.Fatalf("default date relationships = %+v, want DEFAULTDATE01", links)
	}

	assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, e7bPath(tin)+"?date=2026-02-30", "", ""),
		http.StatusUnprocessableEntity)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, e7bPath("000000024"), "", ""),
		http.StatusNotFound)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, e7bPath(tin), "", ""),
		http.StatusMethodNotAllowed)
}

func TestE7bRelationshipHandlerDirectBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	h := handler{svc: s.svc}

	rec := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, e7bPath("000000001"), nil)
	req.SetPathValue("tin", "000000001")
	h.handleRelationships(rec, req)
	assertStatus(t, rec, http.StatusMethodNotAllowed)

	rec = httptest.NewRecorder()
	req = httptest.NewRequestWithContext(t.Context(), http.MethodGet, e7bPath("000000001"), nil)
	req.SetPathValue("tin", "000000001")
	h.handleRelationships(rec, req)
	assertStatus(t, rec, http.StatusUnauthorized)
}

func TestE7bActiveRelationshipsIntersections(t *testing.T) {
	t.Parallel()
	rels := []party.Relationship{
		{Kind: "parent", TIN: "A", EffectiveStart: "2026-01-01", EffectiveEnd: "2026-05-01"},
		{Kind: "parent", TIN: "B", EffectiveStart: "2026-01-01"},
		{Kind: "parent", TIN: "C", EffectiveStart: "", EffectiveEnd: "2027-01-01"},
		{Kind: "parent", TIN: "D", EffectiveStart: "2026-05-01"},
	}
	before := activeRelationships(rels, "2026-04-30")
	if len(before) != 2 || before[0].TIN != "A" || before[1].TIN != "B" {
		t.Fatalf("active on 30 April = %+v, want A and B", before)
	}
	onDay := activeRelationships(rels, "2026-05-01")
	if len(onDay) != 2 || onDay[0].TIN != "B" || onDay[1].TIN != "D" {
		t.Fatalf("active on 1 May = %+v, want B and D", onDay)
	}
	if got := activeRelationships(nil, "2026-05-01"); len(got) != 0 || got == nil {
		t.Fatalf("active relationships nil = %#v, want empty non-nil slice", got)
	}
}

func TestE7bRelationshipsAsOfRejectsInvalidDate(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	_, err := s.svc.RelationshipsAsOf(t.Context(), auth.Principal{}, "request-id", "000000001", "2026-02-30")
	if err == nil {
		t.Fatal("RelationshipsAsOf invalid date = nil error, want validation error")
	}
	var validation *party.ValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 1 || validation.Issues[0].Pointer != datePointer {
		t.Fatalf("RelationshipsAsOf invalid date error = %v, want %s validation error", err, datePointer)
	}
	_, err = s.svc.RelationshipsAsOf(t.Context(), auth.Principal{}, "request-id", "000000001", "")
	if err == nil {
		t.Fatal("RelationshipsAsOf without principal = nil error, want forbidden")
	}
	if errors.As(err, &validation) {
		t.Fatalf("RelationshipsAsOf default date error = %v, want authorization error", err)
	}
}
