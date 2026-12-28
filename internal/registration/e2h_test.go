package registration

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func e2hPack(t *testing.T, enabled bool) *countrypack.Pack {
	t.Helper()
	base, err := testpack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	pack := *base
	pack.EmergencyContactChanges = countrypack.EmergencyContactChanges{Enabled: enabled}
	return &pack
}

func e2hProfile(phone, email string) map[string]any {
	profile := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	profile["contact"] = map[string]any{"email": email, "phone": phone}
	return profile
}

func e2hOpenPendingAddressRequest(t *testing.T, s *testServer) string {
	t.Helper()
	e2mForceReview(s)
	pending := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Pending Road"))
	rec := submitDraft(t, s, tokenOwner, pending.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.State != StateSubmitted {
		t.Fatalf("pending address request state = %q, want submitted", app.State)
	}
	return pending.Reference
}

func e2hSubmitOTP(t *testing.T, s *testServer, reference, code string) *httptest.ResponseRecorder {
	t.Helper()
	return s.request(t, tokenOwner, http.MethodPost, submitPath(reference),
		mustJSON(t, map[string]any{"revision": 1, "one_time_code": code}), "")
}

func e2hAlertCount(t *testing.T, s *testServer, reference string) int64 {
	t.Helper()
	return scalarInt(t, s.store,
		`SELECT count(*) FROM contact_alert WHERE application = $1 AND state = 'dispatched'`,
		reference)
}

func e2hAssertAlert(t *testing.T, s *testServer, reference, fieldPath, channel, side, recipient string) {
	t.Helper()
	got := scalarInt(t, s.store,
		`SELECT count(*) FROM contact_alert
		 WHERE application = $1 AND field_path = $2 AND channel = $3
		   AND side = $4 AND recipient = $5 AND state = 'dispatched'`,
		reference, fieldPath, channel, side, recipient)
	if got != 1 {
		t.Fatalf("%s %s alert to %q = %d, want 1", fieldPath, side, recipient, got)
	}
}

func effectiveEmail(t *testing.T, s *testServer, partyRef string, revision int) string {
	t.Helper()
	p, found, err := loadPartyProfile(t.Context(), s.store, partyRef, revision)
	if err != nil || !found {
		t.Fatalf("load contact: %v", err)
	}
	return stringValue(p.Contact.Email)
}

func e2hAssertPendingLock(t *testing.T, s *testServer, partyRef, pendingRef string) {
	t.Helper()
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, pendingRef); got != StateSubmitted {
		t.Fatalf("pending request state = %q, want submitted", got)
	}
	if got := e2aOpenAmendmentCount(t, s, partyRef); got != 1 {
		t.Fatalf("open amendment rows = %d, want 1", got)
	}
	open := scalarString(t, s.store,
		`SELECT reference FROM party_application
		 WHERE purpose = 'profile_amendment' AND party_ref = $1
		   AND state IN ('submitted', 'held')
		 ORDER BY submitted_at, reference LIMIT 1`, partyRef)
	if open != pendingRef {
		t.Fatalf("open maintenance request = %q, want %q", open, pendingRef)
	}
}

func e2hAssertContactUnchanged(t *testing.T, s *testServer, partyRef string) {
	t.Helper()
	if got := effectivePhone(t, s, partyRef, 1); got != "+12345678" {
		t.Fatalf("effective phone = %q, want +12345678", got)
	}
	if got := effectiveEmail(t, s, partyRef, 1); got != "ada@example.test" {
		t.Fatalf("effective email = %q, want ada@example.test", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_profile_version WHERE party = $1`, partyRef); got != 1 {
		t.Fatalf("party profile versions = %d, want 1", got)
	}
}

func TestE2hCase1EnabledTier1PhoneUpdateWithPendingAddressRequest(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e2hPack(t, true))
	approved := approveIndividual(t, s)
	pendingRef := e2hOpenPendingAddressRequest(t, s)
	const oldPhone, newPhone = "+12345678", "+19876543"
	amendment := createAmendment(t, s, e2hProfile(newPhone, "ada@example.test"))

	rec := e2hSubmitOTP(t, s, amendment.Reference, DefaultOneTimeCode)
	assertStatus(t, rec, http.StatusOK)
	completed := decodeApp(t, rec)
	if completed.State != StateCompleted {
		t.Fatalf("emergency phone update state = %q, want completed", completed.State)
	}
	if completed.TierRouting == nil || completed.TierRouting.Tier != countrypack.ChangeTierLow ||
		!completed.TierRouting.OneTimeVerified {
		t.Fatalf("emergency phone route = %+v", completed.TierRouting)
	}
	if got := effectivePhone(t, s, approved.Party, 2); got != newPhone {
		t.Fatalf("effective phone after update = %q, want %q", got, newPhone)
	}
	if got := e2hAlertCount(t, s, amendment.Reference); got != 2 {
		t.Fatalf("contact alerts = %d, want 2", got)
	}
	e2hAssertAlert(t, s, amendment.Reference, contactPhonePath, channelPhone, alertSideOld, oldPhone)
	e2hAssertAlert(t, s, amendment.Reference, contactPhonePath, channelPhone, alertSideNew, newPhone)
	e2hAssertPendingLock(t, s, approved.Party, pendingRef)

	blocked := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "3 Blocked Road"))
	e2aAssertOpenRequestConflict(t, submitDraft(t, s, tokenOwner, blocked.Reference, 1, ""), pendingRef)
}

func TestE2hCase2DisabledOptionConflictsForEmailChange(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e2hPack(t, false))
	approved := approveIndividual(t, s)
	pendingRef := e2hOpenPendingAddressRequest(t, s)
	amendment := createAmendment(t, s, e2hProfile("+12345678", "ada.emergency@example.test"))

	rec := e2hSubmitOTP(t, s, amendment.Reference, DefaultOneTimeCode)
	e2aAssertOpenRequestConflict(t, rec, pendingRef)
	if got := e2hAlertCount(t, s, amendment.Reference); got != 0 {
		t.Fatalf("contact alerts = %d, want 0", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, amendment.Reference); got != StateDraft {
		t.Fatalf("refused amendment state = %q, want draft", got)
	}
	e2hAssertContactUnchanged(t, s, approved.Party)
	e2hAssertPendingLock(t, s, approved.Party, pendingRef)
}

func TestE2hCase3EnabledEmailUpdateWithPendingAddressRequest(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e2hPack(t, true))
	approved := approveIndividual(t, s)
	pendingRef := e2hOpenPendingAddressRequest(t, s)
	const oldEmail, newEmail = "ada@example.test", "ada.emergency@example.test"
	amendment := createAmendment(t, s, e2hProfile("+12345678", newEmail))

	rec := e2hSubmitOTP(t, s, amendment.Reference, DefaultOneTimeCode)
	assertStatus(t, rec, http.StatusOK)
	completed := decodeApp(t, rec)
	if completed.State != StateCompleted {
		t.Fatalf("emergency email update state = %q, want completed", completed.State)
	}
	if got := effectiveEmail(t, s, approved.Party, 2); got != newEmail {
		t.Fatalf("effective email after update = %q, want %q", got, newEmail)
	}
	if got := e2hAlertCount(t, s, amendment.Reference); got != 2 {
		t.Fatalf("contact alerts = %d, want 2", got)
	}
	e2hAssertAlert(t, s, amendment.Reference, contactEmailPath, channelEmail, alertSideOld, oldEmail)
	e2hAssertAlert(t, s, amendment.Reference, contactEmailPath, channelEmail, alertSideNew, newEmail)
	e2hAssertPendingLock(t, s, approved.Party, pendingRef)
}

func TestE2hCase4StaleVerificationDecisionDoesNotOverwriteLaterContact(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e2hPack(t, true))
	approved := approveIndividual(t, s)
	pendingRef := e2hOpenPendingAddressRequest(t, s)
	const stalePhone, newerPhone = "+11111111", "+22222222"
	stale := createAmendment(t, s, e2hProfile(stalePhone, "ada@example.test"))
	newer := createAmendment(t, s, e2hProfile(newerPhone, "ada@example.test"))

	owner := auth.Principal{ID: domain.PrincipalID("principal-owner"), Roles: []auth.Role{auth.RoleApplicant}}
	var duringVerificationErr error
	changed := false
	s.svc.oneTimeCode = OneTimeCodeVerifierFunc(func(ctx context.Context, actor domain.PrincipalID, recipient, code string) error {
		if err := (defaultOneTimeCodeVerifier{code: DefaultOneTimeCode}).Verify(ctx, actor, recipient, code); err != nil {
			return err
		}
		if !changed && recipient == stalePhone {
			changed = true
			revision := 1
			_, duringVerificationErr = s.svc.Submit(ctx, owner, "req-e2h-newer", newer.Reference,
				SubmitRequest{Revision: &revision, OneTimeCode: DefaultOneTimeCode})
		}
		return nil
	})

	rec := e2hSubmitOTP(t, s, stale.Reference, DefaultOneTimeCode)
	if duringVerificationErr != nil {
		t.Fatalf("newer contact update during verification: %v", duringVerificationErr)
	}
	if !changed {
		t.Fatal("one-time code verification did not start against the stale contact state")
	}
	assertStatus(t, rec, http.StatusConflict)
	problem := decodeProblem(t, rec)
	if problem.Status != http.StatusConflict || problem.Detail != "conflict" ||
		len(problem.Errors) != 1 || problem.Errors[0].Pointer != "/prior_party_revision" ||
		problem.Errors[0].Reason != string(domain.ReasonProfileSuperseded) {
		t.Fatalf("stale verification problem = %+v", problem)
	}
	if got := effectivePhone(t, s, approved.Party, 2); got != newerPhone {
		t.Fatalf("effective phone after stale decision = %q, want %q", got, newerPhone)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_profile_version WHERE party = $1`, approved.Party); got != 2 {
		t.Fatalf("party profile versions = %d, want 2", got)
	}
	if got := e2hAlertCount(t, s, newer.Reference); got != 2 {
		t.Fatalf("newer contact alerts = %d, want 2", got)
	}
	if got := e2hAlertCount(t, s, stale.Reference); got != 0 {
		t.Fatalf("stale contact alerts = %d, want 0", got)
	}
	if got := scalarString(t, s.store,
		`SELECT state FROM party_application WHERE reference = $1`, stale.Reference); got != StateDraft {
		t.Fatalf("stale application state = %q, want draft", got)
	}
	if scalarInt(t, s.store,
		`SELECT count(*) FROM party_application WHERE reference = $1 AND submitted_at IS NULL`, stale.Reference) != 1 {
		t.Fatalf("stale application retained submission metadata")
	}
	e2hAssertPendingLock(t, s, approved.Party, pendingRef)
}

func TestE2hCase5MissingOrInvalidOTPRejectedWhilePending(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e2hPack(t, true))
	approved := approveIndividual(t, s)
	pendingRef := e2hOpenPendingAddressRequest(t, s)
	cases := []struct {
		name   string
		submit func(reference string) *httptest.ResponseRecorder
	}{
		{name: "missing", submit: func(reference string) *httptest.ResponseRecorder {
			return submitDraft(t, s, tokenOwner, reference, 1, "")
		}},
		{name: "invalid", submit: func(reference string) *httptest.ResponseRecorder {
			return e2hSubmitOTP(t, s, reference, "000000")
		}},
	}
	for _, tc := range cases {
		amendment := createAmendment(t, s, e2hProfile("+19876543", "ada@example.test"))
		rec := tc.submit(amendment.Reference)
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		if got := e2hAlertCount(t, s, amendment.Reference); got != 0 {
			t.Fatalf("%s contact alerts = %d, want 0", tc.name, got)
		}
		if got := scalarString(t, s.store,
			`SELECT state FROM party_application WHERE reference = $1`, amendment.Reference); got != StateDraft {
			t.Fatalf("%s rejected amendment state = %q, want draft", tc.name, got)
		}
		if got := scalarInt(t, s.store,
			`SELECT count(*) FROM amendment_tier_route WHERE application = $1`, amendment.Reference); got != 0 {
			t.Fatalf("%s tier routes after rejected code = %d, want 0", tc.name, got)
		}
		e2hAssertContactUnchanged(t, s, approved.Party)
		e2hAssertPendingLock(t, s, approved.Party, pendingRef)
	}
}

func TestE2hCase6DisabledOptionConflictsForPhoneChange(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e2hPack(t, false))
	approved := approveIndividual(t, s)
	pendingRef := e2hOpenPendingAddressRequest(t, s)
	amendment := createAmendment(t, s, e2hProfile("+19876543", "ada@example.test"))

	rec := e2hSubmitOTP(t, s, amendment.Reference, DefaultOneTimeCode)
	e2aAssertOpenRequestConflict(t, rec, pendingRef)
	if got := e2hAlertCount(t, s, amendment.Reference); got != 0 {
		t.Fatalf("contact alerts = %d, want 0", got)
	}
	e2hAssertContactUnchanged(t, s, approved.Party)
	e2hAssertPendingLock(t, s, approved.Party, pendingRef)
}

func TestE2hCase7AbsentOrDefaultedPackOptionDisabled(t *testing.T) {
	t.Parallel()
	pack := *e2hPack(t, true)
	pack.EmergencyContactChanges = countrypack.EmergencyContactChanges{}
	if pack.EmergencyContactChangesEnabled() {
		t.Fatal("defaulted pack option = enabled, want disabled")
	}
	s := newTestServerWithPack(t, &pack)
	approved := approveIndividual(t, s)
	pendingRef := e2hOpenPendingAddressRequest(t, s)
	amendment := createAmendment(t, s, e2hProfile("+19876543", "ada@example.test"))

	rec := e2hSubmitOTP(t, s, amendment.Reference, DefaultOneTimeCode)
	e2aAssertOpenRequestConflict(t, rec, pendingRef)
	if got := e2hAlertCount(t, s, amendment.Reference); got != 0 {
		t.Fatalf("contact alerts = %d, want 0", got)
	}
	e2hAssertContactUnchanged(t, s, approved.Party)
	e2hAssertPendingLock(t, s, approved.Party, pendingRef)
}
