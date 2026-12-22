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
	for _, entry := range got.History {
		if entry.Action == "draft_revised" && entry.Office == "B" && slices.Contains(entry.ChangedFields, "office") {
			return
		}
	}
	t.Fatalf("missing office change in history: %+v", got.History)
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
}
