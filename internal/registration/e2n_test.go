package registration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func TestE2nUnchangedRevisionFourRefusedWithoutReservation(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approveIndividual(t, s)
	e2aAdvanceRevisionToFour(t, s)
	draft := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "4 Advance Road"))
	if draft.PriorPartyRevision != 4 {
		t.Fatalf("base revision = %d", draft.PriorPartyRevision)
	}
	assertUnchangedSubmission(t, s, draft.Reference, 1)
}

func assertUnchangedSubmission(t *testing.T, s *testServer, ref string, revision int) {
	t.Helper()
	rec := submitDraft(t, s, tokenOwner, ref, revision, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	body := rec.Body.String()
	if !strings.Contains(body, ref) || !strings.Contains(body, `"reason":"unchanged"`) {
		t.Fatalf("unchanged refusal = %s", body)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM registration_reservation WHERE holder_id=$1`, ref); got != 0 {
		t.Fatalf("reservations = %d", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference=$1`, ref); got != StateDraft {
		t.Fatalf("state = %s", got)
	}
}

func TestE2nTierThreeNameApprovalQueuesOnePrivateOwnerNotice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	draft := createAmendment(t, s, e2iPersonProfile("000000001", "Katherine", "Johnson", ""))
	rec := e2iSubmitComplete(t, s, draft.Reference)
	assertStatus(t, rec, http.StatusOK)
	if route := decodeApp(t, rec).TierRouting; route == nil || route.Tier != countrypack.ChangeTierHigh {
		t.Fatalf("route = %+v", route)
	}
	e2iApproveComplete(t, s, approved.Party, draft.Reference)
	assertAmendmentNotice(t, s, draft.Reference, DecisionApproved)
}

func TestE2nTierTwoReviewNotifiesOwner(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		decision string
		path     func(string) string
	}{{DecisionReturned, returnPath}, {DecisionRejected, rejectPath}, {DecisionApproved, approvePath}} {
		t.Run(tc.decision, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			approveIndividual(t, s)
			e2mForceReview(s)
			draft := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Pending Road"))
			ref := draft.Reference
			assertStatus(t, submitDraft(t, s, tokenOwner, ref, 1, ""), http.StatusOK)
			body := actionBody(t, 1, "verify 2 Pending Road")
			if tc.decision == DecisionApproved {
				body = reviewApproveBody(t, 1)
			}
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, tc.path(ref), body, ""), http.StatusOK)
			assertAmendmentNotice(t, s, ref, tc.decision)
			if tc.decision == DecisionReturned {
				base := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
				assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(ref), mustJSON(t, map[string]any{"revision": 1, "profile": base}), ""), http.StatusOK)
				assertUnchangedSubmission(t, s, ref, 2)
			}
		})
	}
}

func assertAmendmentNotice(t *testing.T, s *testServer, ref, decision string) {
	t.Helper()
	raw := scalarString(t, s.store, `SELECT coalesce(jsonb_agg(envelope),'[]')::text FROM domain_events_outbox WHERE event_type=$1 AND data->>'request_reference'=$2`, outbox.EventType(outbox.ActionAmendmentDecision), ref)
	var events []outbox.Event
	if err := json.Unmarshal([]byte(raw), &events); err != nil || len(events) != 1 {
		t.Fatalf("expected one notice, got %s (%v)", raw, err)
	}
	data := events[0].Data
	if data.Recipient != "principal-owner" || data.Outcome != decision || data.RequestReference != ref {
		t.Fatalf("decision notice = %+v", data)
	}
	for _, value := range []string{"Ada", "Lovelace", "Katherine", "Johnson", "1 Main St", "2 Pending Road"} {
		if strings.Contains(raw, value) {
			t.Fatal("protected value in decision notice")
		}
	}
}
