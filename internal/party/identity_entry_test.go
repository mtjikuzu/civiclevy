package party

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

const identityChecksPath = "/api/v1/parties/identity-checks"

type identityCheckCase struct {
	name     string
	token    string
	body     string
	status   int
	complete bool
	warning  string
	refusals int64
}

// assertIdentityCheckCase posts one check and asserts the status, the refusal
// audit, that nothing was reserved or saved, and the result body.
func assertIdentityCheckCase(t *testing.T, s *testServer, tc identityCheckCase, requestID string, secrets []string) {
	t.Helper()
	reserved := scalarInt(t, s.store, `SELECT count(*) FROM identity_record`)
	drafts := scalarInt(t, s.store, `SELECT count(*) FROM party_application`)
	rec := s.requestWithID(t, tc.token, http.MethodPost, identityChecksPath, tc.body, requestID)
	assertStatus(t, rec, tc.status)
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE request_id = $1 AND target = 'identity-entry' AND reason = 'duplicate_identity'`,
		requestID); got != tc.refusals {
		t.Fatalf("duplicate refusal audit rows = %d, want %d", got, tc.refusals)
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM identity_record`) != reserved ||
		scalarInt(t, s.store, `SELECT count(*) FROM party_application`) != drafts {
		t.Fatal("the check reserved an identity or saved a draft")
	}
	switch tc.status {
	case http.StatusOK:
		var got IdentityCheckResult
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if got.Complete != tc.complete || got.Warning != tc.warning {
			t.Fatalf("result = %+v, want complete=%v warning=%q", got, tc.complete, tc.warning)
		}
	case http.StatusConflict:
		problem := decodeProblem(t, rec)
		if len(problem.Errors) != 1 || problem.Errors[0].Pointer != "/identity" ||
			problem.Errors[0].Reason != string(domain.ReasonDuplicateIdentity) {
			t.Fatalf("duplicate identity problem = %+v, want /identity duplicate_identity", problem)
		}
		for _, leaked := range secrets {
			if strings.Contains(rec.Body.String(), leaked) {
				t.Fatalf("refusal discloses %q: %s", leaked, rec.Body.String())
			}
		}
	}
}

// The entry check is advisory feedback through the party routes. It compares a
// complete key with pending, active and archived records in any office, refuses
// a taken key without naming a holder, and saves and reserves nothing.
func TestIdentityCheckRouteReportsTakenAndFreeKeys(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	reserve := func(application string, subject duplicate.Subject) {
		t.Helper()
		if _, err := s.svc.duplicate.Reserve(t.Context(), duplicate.ReservationCommand{
			Application: application, Revision: 1, Subject: subject,
			Actor: domain.PrincipalID("principal-seed"), Office: "A", RequestID: "seed-" + application,
		}); err != nil {
			t.Fatalf("seed %s: %v", application, err)
		}
	}
	reserve("app-card", duplicate.Subject{
		Kind: duplicate.KindIndividual, Issuer: "HOME", DocumentKind: "card", Number: "000000001",
		OfficialName: "Ada Lovelace",
	})
	reserve("app-company", duplicate.Subject{
		Kind: duplicate.KindOrganisation, Issuer: "HOME", Number: "00001234", OfficialName: "Example Ltd",
	})
	body := func(fields map[string]string) string {
		out, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	cases := []identityCheckCase{
		{"taken card in other spacing", tokenOwner, body(map[string]string{"kind": "individual", "issuing_country": "HOME", "document_kind": "card", "document_number": "000 000 001"}), http.StatusConflict, false, "", 1},
		{"taken company number without a document kind", tokenMakerA, body(map[string]string{"kind": "organisation", "issuing_country": "HOME", "document_number": "00001234"}), http.StatusConflict, false, "", 1},
		{"free card number", tokenOther, body(map[string]string{"kind": "individual", "issuing_country": "HOME", "document_kind": "card", "document_number": "000000002"}), http.StatusOK, true, "", 0},
		{"same passport number under another authorised issuer", tokenOther, body(map[string]string{"kind": "individual", "issuing_country": "AWAY", "document_kind": "passport", "document_number": "AB123456"}), http.StatusOK, true, "", 0},
		{"key not yet complete", tokenOwner, body(map[string]string{"kind": "individual", "issuing_country": "HOME"}), http.StatusOK, false, duplicate.WarningIncompleteIdentity, 0},
		{"unknown kind", tokenOwner, body(map[string]string{"kind": "trust", "issuing_country": "HOME", "document_number": "1"}), http.StatusUnprocessableEntity, false, "", 0},
		{"missing kind", tokenOwner, `{}`, http.StatusUnprocessableEntity, false, "", 0},
		{"issuer the document kind does not allow", tokenOwner, body(map[string]string{"kind": "individual", "issuing_country": "AWAY", "document_kind": "card", "document_number": "000000009"}), http.StatusUnprocessableEntity, false, "", 0},
		{"unknown field", tokenOwner, `{"kind":"individual","holder":"x"}`, http.StatusBadRequest, false, "", 0},
		{"checker has no draft role", tokenCheckerA, body(map[string]string{"kind": "individual", "issuing_country": "HOME", "document_kind": "card", "document_number": "000000002"}), http.StatusForbidden, false, "", 0},
		{"auditor has no draft role", tokenAuditorA, body(map[string]string{"kind": "individual", "issuing_country": "HOME", "document_kind": "card", "document_number": "000000002"}), http.StatusForbidden, false, "", 0},
		{"no principal", "", body(map[string]string{"kind": "individual"}), http.StatusUnauthorized, false, "", 0},
	}
	secrets := []string{"app-card", "app-company", "Lovelace", "Example Ltd", "principal-seed"}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertIdentityCheckCase(t, s, tc, "identity-check-"+string(rune('a'+i)), secrets)
		})
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, identityChecksPath, "", ""), http.StatusMethodNotAllowed)
	// The handler itself also refuses a request that reached it without a principal.
	assertStatus(t, sendRequest(t, s.partyHandler, "", http.MethodPost, identityChecksPath, `{"kind":"individual"}`, ""), http.StatusUnauthorized)
}

// requestWithID sends a request carrying a request id, so the audit rows it
// writes can be found again.
func (s *testServer) requestWithID(t *testing.T, token, method, path, body, requestID string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
	}
	req.Header.Set("X-Request-Id", requestID)
	rec := httptest.NewRecorder()
	s.handler.ServeHTTP(rec, req)
	return rec
}
