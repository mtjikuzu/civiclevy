package registration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const identityChecksPath = "/api/v1/parties/identity-checks"

type identityCheckCase struct {
	name      string
	token     string
	body      string
	status    int
	complete  bool
	warning   string
	refusalOf int // audit rows with the duplicate refusal reason
}

// assertIdentityCheckCase posts one check and asserts the status, the refusal
// audit, that nothing was saved or reserved, and the result body.
func assertIdentityCheckCase(t *testing.T, s *testServer, tc identityCheckCase, requestID string, secrets []string) {
	t.Helper()
	drafts := scalarInt(t, s.store, `SELECT count(*) FROM party_application`)
	identities := scalarInt(t, s.store, `SELECT count(*) FROM identity_record`)
	rec := r13aRequest(t, s, tc.token, http.MethodPost, identityChecksPath, tc.body, requestID)
	assertStatus(t, rec, tc.status)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE request_id = $1 AND target = 'identity-entry' AND reason = 'duplicate_identity'`,
		requestID); got != int64(tc.refusalOf) {
		t.Fatalf("duplicate refusal audit rows = %d, want %d", got, tc.refusalOf)
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM party_application`) != drafts ||
		scalarInt(t, s.store, `SELECT count(*) FROM identity_record`) != identities {
		t.Fatal("the check saved a draft or reserved an identity")
	}
	switch tc.status {
	case http.StatusOK:
		var got struct {
			Complete bool   `json:"complete"`
			Warning  string `json:"warning"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode result: %v", err)
		}
		if got.Complete != tc.complete || got.Warning != tc.warning {
			t.Fatalf("result = %+v, want complete=%v warning=%q", got, tc.complete, tc.warning)
		}
	case http.StatusConflict:
		for _, leaked := range secrets {
			if strings.Contains(rec.Body.String(), leaked) {
				t.Fatalf("refusal discloses %q: %s", leaked, rec.Body.String())
			}
		}
	}
}

// R5a entry check. The route is advisory feedback while an identity key is
// entered: a taken exact key is refused without naming the holder, and a free
// or incomplete key is not. Saving a draft and the binding check at submission
// are unchanged. The cases cover active, pending and archived-by-document
// records, a distinct authorised issuer, an incomplete key, auth refusals, and
// that a refused check saves and reserves nothing.
func TestR5aIdentityCheckRouteReportsTakenKeysWithoutDisclosure(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	active := approveIndividual(t, s)
	// A submitted application holds its key as pending before any decision.
	pending := createDraft(t, s, tokenOwner, "individual", purposeFull, e2dPassportProfile())
	assertStatus(t, submitDraft(t, s, tokenOwner, pending.Reference, 1, ""), http.StatusOK)

	check := func(kind, issuer, docKind, number string) string {
		return mustJSON(t, map[string]any{
			"kind": kind, "issuing_country": issuer, "document_kind": docKind, "document_number": number,
		})
	}
	cases := []identityCheckCase{
		{"active card, other spacing", tokenOther, check("individual", "HOME", "card", "000 000 001"), http.StatusConflict, false, "", 1},
		{"pending passport", tokenOther, check("individual", "AWAY", "passport", "ab 123456"), http.StatusConflict, false, "", 1},
		{"same passport number under a distinct authorised issuer", tokenOther, check("individual", "HOME", "passport", "AB123456"), http.StatusOK, true, "", 0},
		{"unused card number", tokenThird, check("individual", "HOME", "card", "000000004"), http.StatusOK, true, "", 0},
		{"key not yet complete", tokenOther, check("individual", "HOME", "card", ""), http.StatusOK, false, "incomplete_identity", 0},
		{"maker may check for an assisted draft", tokenMakerA, check("individual", "HOME", "card", "000000001"), http.StatusConflict, false, "", 1},
		{"officers without the draft roles are refused", tokenCheckerA, check("individual", "HOME", "card", "000000004"), http.StatusForbidden, false, "", 0},
		{"unknown kind", tokenOther, check("trust", "HOME", "card", "000000004"), http.StatusUnprocessableEntity, false, "", 0},
	}
	secrets := []string{active.Reference, active.Party, pending.Reference, "Lovelace", "principal-owner"}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertIdentityCheckCase(t, s, tc, "r5a-check-"+string(rune('a'+i)), secrets)
		})
	}
	assertStatus(t, r13aRequest(t, s, "", http.MethodPost, identityChecksPath,
		check("individual", "HOME", "card", "000000004"), "r5a-check-anon"), http.StatusUnauthorized)
	assertStatus(t, r13aRequest(t, s, tokenOther, http.MethodGet, identityChecksPath, "", "r5a-check-get"), http.StatusMethodNotAllowed)
}

// The entry check never blocks a save. A second draft with an exact key that is
// already taken is created, and the collision is enforced at submission, where
// it becomes a hold for review.
func TestR5aDraftWithTakenKeyStillSavesAndIsHeldAtSubmit(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approveIndividual(t, s)
	rec := r13aRequest(t, s, tokenOther, http.MethodPost, identityChecksPath,
		mustJSON(t, map[string]any{"kind": "individual", "issuing_country": "HOME", "document_kind": "card", "document_number": "000000001"}),
		"r5a-advisory")
	assertStatus(t, rec, http.StatusConflict)

	draft := createDraft(t, s, tokenOther, "individual", purposeFull,
		withAddress(individualWith("000000001", "Other", "Person"), "9 Other Road"))
	submit := submitDraft(t, s, tokenOther, draft.Reference, 1, "")
	assertStatus(t, submit, http.StatusOK)
	if app := decodeApp(t, submit); !hasHold(app, HoldPossibleMatch) {
		t.Fatalf("submitted duplicate application holds = %+v, want a possible-match hold", app.Holds)
	}
}
