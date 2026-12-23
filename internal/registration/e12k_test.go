package registration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/party"
)

func TestE12kReturnedOwnerGuidanceNamesCorrectionAndChannelsWithoutFlags(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	profile := individualWith("000000051", "Return", "Me")
	d := createDraft(t, s, tokenOwner, "individual", "full", profile)
	assertStatus(t, submitDraft(t, s, tokenOwner, d.Reference, 1, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, returnPath(d.Reference), actionBody(t, 1, "correct address"), ""), http.StatusOK)
	path := "/api/v1/registrations/" + d.Reference
	read := s.request(t, tokenOwner, http.MethodGet, path, "", "")
	assertStatus(t, read, http.StatusOK)
	if got := decodeApp(t, read); got.RiskPreview != nil || got.Risk != nil || got.RiskDelivery != nil || len(got.Candidates) > 0 {
		t.Fatal("owner read disclosed internal review flags")
	}
	staff := s.request(t, tokenCheckerA, http.MethodGet, path, "", "")
	assertStatus(t, staff, http.StatusOK)
	if got := decodeApp(t, staff); got.Guidance != nil || got.RiskPreview == nil {
		t.Fatal("checker must retain internal review view without owner guidance")
	}
	var view struct {
		Guidance map[string]json.RawMessage `json:"guidance"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	requireRows(t, s, "return history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='application_returned' AND reason='correct address' AND next_state='returned'`, d.Reference)
	requireRows(t, s, "stored state", 1, `SELECT count(*) FROM party_application WHERE reference=$1 AND state='returned'`, d.Reference)
	if len(view.Guidance) != 2 || !strings.Contains(strings.ToLower(string(view.Guidance["next_step"])), "correct") || string(view.Guidance["channels"]) != `["self_service","assisted"]` {
		t.Fatalf("unexpected guidance: %s", view.Guidance)
	}
}

func TestE12kRegistrationRevisionRoutesUntilFirstSubmission(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.pack.Processing.CaptureDays = 6
	profile := individualWith("000000061", "Ada", "Example")
	d := createDraft(t, s, tokenOwner, "individual", "full", profile)
	address := profile["addresses"].([]any)[0].(map[string]any)
	revise := func(revision int, region string) {
		t.Helper()
		address["region"] = region
		body := mustJSON(t, map[string]any{"revision": revision, "profile": profile})
		rec := s.request(t, tokenOwner, http.MethodPost, revisePath(d.Reference), body, "")
		assertStatus(t, rec, http.StatusOK)
		if got := decodeApp(t, rec); got.Office != "B" || got.CaptureDueDate != fixedInstant.AddDate(0, 0, 6).Format(time.DateOnly) {
			t.Fatalf("office %s, due %s", got.Office, got.CaptureDueDate)
		}
	}
	revise(1, "SOUTH")
	assertStatus(t, submitDraft(t, s, tokenOwner, d.Reference, 2, ""), http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodPost, returnPath(d.Reference), actionBody(t, 2, "correct address"), ""), http.StatusOK)
	revise(2, "NORTH")
	address["first_line"] = "2 Main St"
	revise(3, "NORTH")
	// Only the pre-submission revision changed the owning office. The two
	// later revisions kept it and left no office change in history.
	requireRows(t, s, "office change history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='draft_revised' AND 'office' = ANY(changed_fields)`, d.Reference)
	requireRows(t, s, "revision history", 3, `SELECT count(*) FROM history_record WHERE target=$1 AND action IN ('draft_revised','application_revision_started')`, d.Reference)
	requireRows(t, s, "stored office and due date", 1, `SELECT count(*) FROM party_application WHERE reference=$1 AND office='B' AND capture_due_date = $2::date`, d.Reference, fixedInstant.AddDate(0, 0, 6).Format(time.DateOnly))
}

func TestE12kOwnerGuidanceCoversEveryApplicationState(t *testing.T) {
	t.Parallel()
	for _, state := range []string{StateDraft, StateSubmitted, StateHeld, StateReturned, StateRejected, StateApproved, StateCompleted, StateCancelled} {
		got := party.OwnerGuidance(state, tokenOwner, tokenOwner)
		if got == nil || got.NextStep == "" || len(got.Channels) == 0 {
			t.Errorf("missing guidance for %q", state)
		}
	}
	if party.OwnerGuidance(StateDraft, tokenOwner, tokenCheckerA) != nil || party.OwnerGuidance("unknown", tokenOwner, tokenOwner) != nil {
		t.Error("guidance outside owner view or unknown state")
	}
}
