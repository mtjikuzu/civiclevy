package party

import (
	"net/http"
	"testing"
	"testing/fstest"

	"github.com/mtjikuzu/civiclevy/internal/external"
)

const entityLEI = "TEST00SYNTHETICAAA22"

func entityDirectory() fstest.MapFS {
	return fstest.MapFS{entityLEI + ".json": {Data: []byte(`{"lei":"TEST00SYNTHETICAAA22","legal_name":"Synthetic Co","direct_parent_lei":"TEST00SYNTHETICBBB80","ultimate_parent_lei":"TEST00SYNTHETICBBB80"}`)}}
}

func TestE11eSaveLinksBothLevelsToChecksumValidLEI(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	files := entityDirectory()
	s.svc.SetDirectory(external.LocalGLEIF{Files: files})
	profile := validOrganisation()
	profile["lei"] = "test00synt-hetic aaa22"
	body := mustJSON(t, map[string]any{"kind": "organisation", "purpose": "full", "profile": profile, "refresh_gleif": true})
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", body, "")
	assertStatus(t, rec, http.StatusCreated)
	d := decodeDraft(t, rec)
	path := "/api/v1/parties/drafts/" + d.Reference
	for revision := 1; revision <= 2; revision++ {
		if got := scalarInt(t, s.store, `SELECT count(*) FROM entity_metadata_snapshot
 WHERE application=$1 AND revision=$2 AND lei=$3 AND legal_name='Synthetic Co'
 AND direct_parent_lei='TEST00SYNTHETICBBB80' AND ultimate_parent_lei='TEST00SYNTHETICBBB80'`, d.Reference, revision, entityLEI); got != 1 {
			t.Fatalf("missing snapshot at revision %d", revision)
		}
		if revision == 2 {
			delete(files, entityLEI+".json")
		}
		body := mustJSON(t, map[string]any{"revision": revision, "profile": profile, "refresh_gleif": true})
		assertStatus(t, s.request(t, tokenOwner, http.MethodPut, path, body, ""), http.StatusOK)
	}
	if got := scalarInt(t, s.store, "SELECT count(*) FROM entity_metadata_snapshot"); got != 2 {
		t.Fatalf("snapshots after unavailable refresh = %d", got)
	}
}

func TestE11eInvalidResidencyOrClassificationRefusesSave(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.svc.SetDirectory(external.LocalGLEIF{Files: entityDirectory()})
	for _, tc := range []struct{ country, class, pointer string }{
		{"AWAY", "active_nfe", "/profile/tax_residencies/0/country"},
		{"AN", "passive_nfe", "/profile/tax_residencies/0/country"},
		{"NA", "other", "/profile/crs_classification"},
	} {
		profile := validOrganisation()
		profile["lei"] = entityLEI
		profile["crs_classification"] = tc.class
		profile["tax_residencies"] = []any{map[string]any{"country": tc.country, "tin": "ONE1", "effective_start": "2026-01-01"}}
		body := mustJSON(t, map[string]any{"kind": "organisation", "purpose": "full", "profile": profile, "refresh_gleif": true})
		rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", body, "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		if issue, ok := findIssue(decodeProblem(t, rec).Errors, tc.pointer); !ok || issue.Reason != "unknown_code" {
			t.Fatalf("unexpected issue: %s", rec.Body)
		}
	}
	if got := scalarInt(t, s.store, "SELECT count(*) FROM entity_metadata_snapshot"); got != 0 {
		t.Fatalf("unexpected snapshots = %d", got)
	}
}
