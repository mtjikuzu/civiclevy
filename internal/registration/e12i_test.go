package registration

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/party"
)

func TestE12iCaseFoldedActiveEmailHoldsWithoutDisclosingHolder(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	holder := validIndividual()
	holder["contact"] = map[string]any{"email": "a.citizen@example.org"}
	approved := approveNewProfile(t, s, "individual", holder)
	s.addCivilRecord("000000009", "Grace Hopper")
	profile := individualWith("000000009", "Grace", "Hopper")
	profile["contact"] = map[string]any{"email": "  A.Citizen@Example.org  "}
	draft := createDraft(t, s, tokenOwner, "individual", "full", profile)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateHeld || !hasHold(app, HoldPossibleMatch) || len(app.Candidates) != 0 || strings.Contains(rec.Body.String(), approved.Reference) || strings.Contains(rec.Body.String(), approved.Party) {
		t.Fatalf("applicant response %s", rec.Body.String())
	}
	check := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+draft.Reference, "", "")
	assertStatus(t, check, http.StatusOK)
	candidates := decodeApp(t, check).Candidates
	if len(candidates) != 1 || candidates[0].MatchBand != "advisory" || candidates[0].Criterion != "email_equal" {
		t.Fatalf("candidates %v", candidates)
	}
	approvedReview := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approvedReview, http.StatusOK)
	if decodeApp(t, approvedReview).State != StateCompleted {
		t.Fatal("advisory contact required separate resolution")
	}
	requireRows(t, s, "held history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='application_held'`, draft.Reference)
	requireRows(t, s, "advisory candidate rows", 1, `SELECT count(*) FROM review_candidate WHERE application=$1 AND match_band='advisory' AND criterion='email_equal'`, draft.Reference)
	requireRows(t, s, "approval history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='application_approved' AND actor='principal-checker-a'`, draft.Reference)
	requireRows(t, s, "checker candidate read audit", 1, `SELECT count(*) FROM audit_record WHERE action='protected_read' AND actor='principal-checker-a' AND target=$1`, draft.Reference)
	requireRows(t, s, "applicant-visible disclosure of the holder", 0, `SELECT count(*) FROM owner_notice WHERE body::text LIKE '%'||$1||'%'`, approved.Party)
}

const sharedPath = "/api/v1/registrations/shared-contacts"

func TestE12iThreeSharedPhonesScopedToOffice(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.pack.Contact.PhoneUniqueness = "off"
	s.pack.Contact.EmailUniqueness = "off"
	first := approveIndividual(t, s)
	want := []string{first.Party}
	for i, name := range []string{"Grace Hopper", "Marie Curie", "Ruth Smith"} {
		n := []string{"000000009", "000000011", "000000022"}[i]
		s.addCivilRecord(n, name)
		given, family, _ := strings.Cut(name, " ")
		profile := individualWith(n, given, family)
		profile["contact"] = map[string]any{"phone": "00 1234-5678"}
		holder := approveNewProfile(t, s, "individual", profile)
		if i != 2 {
			want = append(want, holder.Party)
			continue
		}
		if _, err := s.store.Exec(t.Context(), `UPDATE party SET office='B' WHERE reference=$1`, holder.Party); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(want)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, sharedPath, "", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerIdentity, http.MethodGet, sharedPath, "", ""), http.StatusForbidden)
	rec := s.request(t, tokenCheckerContact, http.MethodGet, sharedPath, "", "")
	assertStatus(t, rec, http.StatusOK)
	var rows []struct {
		Kind, Value string
		Parties     []string
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0].Kind != "phone" || rows[0].Value != "*****5678" || !slices.Equal(rows[0].Parties, want) {
		t.Fatalf("report %s", rec.Body.String())
	}
	requireRows(t, s, "granted report audit rows", 1, `SELECT count(*) FROM audit_record WHERE target_kind='shared-contacts' AND reason='shared_contacts_read' AND outcome<>'failed'`)
	requireRows(t, s, "refused report audit rows", 2, `SELECT count(*) FROM audit_record WHERE target='shared-contacts' AND reason=$1`, refusalReasonForbidden)
}

func TestE12iBothRequiredIdentifiesMissingPhone(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.pack.Contact.Required = "both"
	profile := validIndividual()
	profile["contact"] = map[string]any{"email": "only@example.org"}
	draft := createDraft(t, s, tokenOwner, "individual", "full", profile)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile/contact/phone"); !ok || issue.Reason != "missing" {
		t.Fatalf("missing phone not identified %s", rec.Body.String())
	}
	requireRefusalRecorded(t, s, "principal-owner", draft.Reference, "validation_failed", 1)
	requireRows(t, s, "application state", 1, `SELECT count(*) FROM party_application WHERE reference=$1 AND state='draft'`, draft.Reference)
	requireRows(t, s, "held or submitted history", 0, `SELECT count(*) FROM history_record WHERE target=$1 AND action IN ('application_submitted','application_held')`, draft.Reference)
}

func TestE12iPendingPhoneRecheckedAtApprovalAndBlockedUntilDistinct(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.pack.Contact.PhoneUniqueness = "blocking"
	first := createDraft(t, s, tokenOwner, "individual", "full", validIndividual())
	assertStatus(t, submitDraft(t, s, tokenOwner, first.Reference, 1, ""), http.StatusOK)
	s.addCivilRecord("000000009", "Grace Hopper")
	profile := individualWith("000000009", "Grace", "Hopper")
	profile["contact"] = map[string]any{"phone": "+12 (345) 678"}
	second := createDraft(t, s, tokenOther, "individual", "full", profile)
	rec := submitDraft(t, s, tokenOther, second.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	if decodeApp(t, rec).State != StateHeld {
		t.Fatal("second not held")
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(second.Reference), reviewApproveBody(t, 1), ""), http.StatusConflict)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(first.Reference), reviewApproveBody(t, 1), ""), http.StatusConflict)
	ref := scalarString(t, s.store, `SELECT candidate_reference FROM review_candidate WHERE application=$1 AND criterion='phone_equal' AND match_band='blocking' AND candidate_application=$2`, first.Reference, second.Reference)
	if e12cResolve(t, s, first.Reference, ref, "Separate people confirmed").State != StateSubmitted {
		t.Fatal("not released")
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(first.Reference), reviewApproveBody(t, 1), ""), http.StatusOK)
	requireRows(t, s, "held history for the second application", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='application_held'`, second.Reference)
	requireRows(t, s, "blocking candidate rows", 1, `SELECT count(*) FROM review_candidate WHERE application=$1 AND match_band='blocking' AND criterion='phone_equal'`, first.Reference)
	requireRows(t, s, "distinct-parties resolution history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='review_candidate_resolved' AND reason='Separate people confirmed'`, first.Reference)
	requireRows(t, s, "approval history after resolution", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='application_approved'`, first.Reference)
	requireRows(t, s, "approval history for the held application", 0, `SELECT count(*) FROM history_record WHERE target=$1 AND action='application_approved'`, second.Reference)
}

func TestE12iLegacyDormantContactAcrossOffices(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	holder := approveIndividual(t, s)
	for _, q := range []string{
		`UPDATE taxpayer SET status='dormant'`,
		`UPDATE party SET office='B'`,
		`UPDATE party_profile_version SET profile=jsonb_set(profile-'channels','{contact,email}','" ADA@EXAMPLE.TEST "'::jsonb)`,
		`UPDATE party_application_version SET profile=jsonb_set(profile-'channels','{contact,email}','"ada@example.test"'::jsonb)`,
	} {
		if _, err := s.store.Exec(t.Context(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := party.BackfillContacts(t.Context(), s.store); err != nil {
		t.Fatal(err)
	}
	if got := effectiveEmail(t, s, holder.Party, 1); got != "ada@example.test" {
		t.Fatal(got)
	}
	if scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version p,party_application_version a WHERE p.profile #>> '{channels,email}' = a.profile #>> '{channels,email}' AND p.profile #>> '{channels,cipher}' <> a.profile #>> '{channels,cipher}' AND NOT (p.profile->'contact' ? 'email' OR a.profile->'contact' ? 'email')`) != 1 {
		t.Fatal("expected sealed values and matching indexes")
	}
	s.addCivilRecord("000000009", "Grace Hopper")
	profile := individualWith("000000009", "Grace", "Hopper")
	profile["contact"] = map[string]any{"email": "ada@example.test"}
	draft := createDraft(t, s, tokenOwner, "individual", "full", profile)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	if decodeApp(t, rec).State != StateHeld {
		t.Fatal("missed dormant holder")
	}
	requireRows(t, s, "held history", 1, `SELECT count(*) FROM history_record WHERE target=$1 AND action='application_held'`, draft.Reference)
	requireRows(t, s, "advisory candidate rows", 1, `SELECT count(*) FROM review_candidate WHERE application=$1 AND criterion='email_equal'`, draft.Reference)
}
