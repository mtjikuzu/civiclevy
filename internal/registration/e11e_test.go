package registration

import (
	"encoding/json"
	"net/http"
	"testing"
	"testing/fstest"

	"github.com/mtjikuzu/civiclevy/internal/external"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const entityLEI = "TEST00SYNTHETICAAA22"

func createEntityDraft(t *testing.T, s *testServer, profile map[string]any, refresh bool) party.Draft {
	t.Helper()
	body := mustJSON(t, map[string]any{"kind": "organisation", "purpose": "full", "profile": profile, "refresh_gleif": refresh})
	rec := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", body, "")
	assertStatus(t, rec, http.StatusCreated)
	var d party.Draft
	if err := json.Unmarshal(rec.Body.Bytes(), &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func entityDirectory() fstest.MapFS {
	return fstest.MapFS{entityLEI + ".json": {Data: []byte(`{"lei":"TEST00SYNTHETICAAA22","legal_name":"Synthetic Co","direct_parent_lei":"TEST00SYNTHETICBBB80","ultimate_parent_lei":"TEST00SYNTHETICBBB80"}`)}}
}

func TestE11eTwoActiveISOResidenciesExport(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refresh bool
	}{{"disabled", false}, {"unavailable", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			if !tc.refresh {
				s.partySvc.SetDirectory(external.LocalGLEIF{Files: entityDirectory()})
			}
			profile := e11aProfile()
			profile["lei"] = entityLEI
			profile["relationships"] = []any{map[string]any{"kind": "parent", "country": "AWAY", "tin": "FOREIGN123456789", "lei": "TEST00SYNTHETICBBB80", "effective_start": "2026-01-01"}}
			profile["tax_residencies"] = []any{
				map[string]any{"country": "NA", "tin": "ONE1", "effective_start": "2026-01-01"},
				map[string]any{"country": "ZA", "tin": "TWO2", "effective_start": "2026-01-01"},
			}
			d := createEntityDraft(t, s, profile, tc.refresh)
			assertStatus(t, submitDraft(t, s, tokenOwner, d.Reference, 1, ""), http.StatusOK)
			approval := s.request(t, tokenCheckerA, http.MethodPost, approvePath(d.Reference), reviewApproveBody(t, 1), "")
			assertStatus(t, approval, http.StatusOK)
			approved := decodeApp(t, approval)
			rec := s.request(t, tokenService, http.MethodGet, e11aExtractPath(approved.Taxpayer.TIN, "crs", ExtractPurposeCRS), "", "")
			assertStatus(t, rec, http.StatusOK)
			var extract CRSExtract
			if err := json.Unmarshal(rec.Body.Bytes(), &extract); err != nil {
				t.Fatal(err)
			}
			got := map[string]string{}
			for _, pair := range extract.Residencies {
				got[pair.Country] = pair.ForeignTIN
			}
			if len(extract.Residencies) != 2 || got["NA"] != "ONE1" || got["ZA"] != "TWO2" || extract.Fields[ExtractFieldParentLEI] != "TEST00SYNTHETICBBB80" {
				t.Fatalf("extract = %+v", extract)
			}
			if got := scalarInt(t, s.store, "SELECT count(*) FROM entity_metadata_snapshot"); got != 0 {
				t.Fatalf("unexpected snapshots = %d", got)
			}
		})
	}
}
