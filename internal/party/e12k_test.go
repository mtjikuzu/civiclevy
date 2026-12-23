package party

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func TestE12kSelfServicePhysicalDistrictRevisionReroutesAndRecordsOffice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := validIndividual()
	address := profile["addresses"].([]any)[0].(map[string]any)
	address["geo_point"] = GeoPoint{Latitude: 25, Longitude: 25}
	created := s.request(t, tokenOwner, http.MethodPost, "/api/v1/parties/drafts", createBody(t, "individual", "full", profile), "")
	assertStatus(t, created, http.StatusCreated)
	d := decodeDraft(t, created)
	path := "/api/v1/parties/drafts/" + d.Reference
	address["geo_point"] = GeoPoint{Latitude: 5, Longitude: 5}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPut, path, reviseBody(t, 1, profile), ""), http.StatusOK)
	read := s.request(t, tokenOwner, http.MethodGet, path, "", "")
	assertStatus(t, read, http.StatusOK)
	got := decodeDraft(t, read)
	if d.Office != "A" || got.Office != "B" {
		t.Fatalf("office %q -> %q", d.Office, got.Office)
	}
	found := false
	for _, entry := range got.History {
		if entry.Action == "draft_revised" && entry.Office == "B" && slices.Contains(entry.ChangedFields, "office") {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing office change in history: %+v", got.History)
	}
	// The stored row and the history table agree with the API read.
	if stored := scalarString(t, s.store, `SELECT office FROM party_application WHERE reference = $1`, d.Reference); stored != "B" {
		t.Errorf("stored office = %q, want B", stored)
	}
	if n := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target = $1 AND action = 'draft_revised' AND office = 'B' AND 'office' = ANY(changed_fields) AND previous_state = 'draft' AND next_state = 'draft'`, d.Reference); n != 1 {
		t.Errorf("office-change history rows = %d, want 1", n)
	}
	if n := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target = $1 AND action = 'draft_created' AND office = 'A'`, d.Reference); n != 1 {
		t.Errorf("creation history rows at the original office = %d, want 1", n)
	}
}

func TestE12kAssistedCaptureDueThreeDaysAfterMarchSecond(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.svc.clock = clock.NewFixedClock(time.Date(2026, time.March, 2, 23, 59, 0, 0, time.UTC))
	rec := s.request(t, tokenMakerA, http.MethodPost, "/api/v1/parties/drafts", createBody(t, "individual", "full", map[string]any{}), "")
	assertStatus(t, rec, http.StatusCreated)
	s.svc.pack.Processing.CaptureDays = 7
	path := "/api/v1/parties/drafts/" + decodeDraft(t, rec).Reference
	read := s.request(t, tokenMakerA, http.MethodGet, path, "", "")
	assertStatus(t, read, http.StatusOK)
	if got := decodeDraft(t, read); got.CaptureDueDate != "2026-03-05" || got.Guidance != nil {
		t.Fatal("expected March 5 capture due date")
	}
	// The due date is stored at creation: the later pack change does not move it.
	if stored := scalarString(t, s.store, `SELECT capture_due_date::text FROM party_application WHERE reference = $1`, decodeDraft(t, read).Reference); stored != "2026-03-05" {
		t.Errorf("stored capture due date = %q, want 2026-03-05", stored)
	}
	if n := scalarInt(t, s.store, `SELECT count(*) FROM history_record WHERE target = $1 AND action = 'draft_created' AND actor = 'principal-maker-a' AND channel = 'assisted'`, decodeDraft(t, read).Reference); n != 1 {
		t.Errorf("assisted creation history rows = %d, want 1", n)
	}
}
