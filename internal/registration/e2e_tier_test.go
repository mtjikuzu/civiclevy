package registration

import (
	"context"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const e2eNewBankToken = "BANKNEW00009"

func allowNewBankToken(t *testing.T, s *testServer) {
	t.Helper()
	sim := s.svc.simulations[bank]
	previous := sim.match
	sim.match = func(fields map[string]string) bool {
		if fields["bank_token"] == e2eNewBankToken {
			return fields["subject_evidence_token"] == "PROOF12345"
		}
		if previous != nil {
			return previous(fields)
		}
		return false
	}
	s.svc.simulations[bank] = sim
}

func insertRefundPayout(t *testing.T, s *testServer, taxpayer, reference, state string) {
	t.Helper()
	_, err := s.store.Exec(t.Context(),
		`INSERT INTO refund_payout
		 (reference, taxpayer, amount, state, hold_reason, held_at, created_at, updated_at)
		 VALUES ($1, $2, '100.00', $3, '', NULL, $4, $4)`,
		reference, taxpayer, state, fixedInstant,
	)
	if err != nil {
		t.Fatalf("insert refund payout %s: %v", reference, err)
	}
}

func effectiveFirstLine(t *testing.T, s *testServer, partyRef string) string {
	t.Helper()
	return scalarString(t, s.store,
		`SELECT profile->'addresses'->0->>'first_line'
		 FROM party_profile_version WHERE party = $1 AND revision = 1`, partyRef)
}

func effectivePhone(t *testing.T, s *testServer, partyRef string, revision int) string {
	t.Helper()
	p, found, err := loadPartyProfile(t.Context(), s.store, partyRef, revision)
	if err != nil || !found {
		t.Fatalf("load contact: %v", err)
	}
	return stringValue(p.Contact.Phone)
}

func effectiveBank(t *testing.T, s *testServer, partyRef string, revision int) string {
	t.Helper()
	return scalarString(t, s.store,
		`SELECT profile->>'bank_reference'
		 FROM party_profile_version WHERE party = $1 AND revision = $2`, partyRef, revision)
}

func TestE2eCase1Tier1PhoneChangeCommitsWithoutReviewQueueAndAlertsBothContacts(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	const oldPhone, newPhone = "+12345678", "+19876543"
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	proposed["contact"] = map[string]any{"email": "ada@example.test", "phone": newPhone}
	amendment := createAmendment(t, s, proposed)

	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(amendment.Reference),
		mustJSON(t, map[string]any{"revision": 1, "one_time_code": DefaultOneTimeCode}), "")
	assertStatus(t, rec, http.StatusOK)
	completed := decodeApp(t, rec)
	if completed.State != StateCompleted {
		t.Fatalf("tier 1 state = %q, want completed", completed.State)
	}
	if completed.TierRouting == nil || completed.TierRouting.Tier != countrypack.ChangeTierLow ||
		!completed.TierRouting.OneTimeVerified {
		t.Fatalf("tier 1 route = %+v", completed.TierRouting)
	}
	if len(completed.TierRouting.DriverFields) != 1 || completed.TierRouting.DriverFields[0] != contactPhonePath {
		t.Fatalf("tier 1 driver fields = %v, want [%s]", completed.TierRouting.DriverFields, contactPhonePath)
	}

	queue := decodeQueue(t, s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/review-queue", "", ""))
	for _, queued := range queue {
		if queued.Reference == amendment.Reference {
			t.Fatalf("tier 1 amendment appears in review queue: %+v", queued)
		}
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM party_application WHERE reference = $1 AND state IN ('submitted', 'held')`,
		amendment.Reference); got != 0 {
		t.Fatalf("tier 1 pending review rows = %d, want 0", got)
	}

	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM contact_alert WHERE application = $1 AND state = 'dispatched'`,
		amendment.Reference); got != 2 {
		t.Fatalf("contact alerts = %d, want exactly 2", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM contact_alert
		 WHERE application = $1 AND field_path = $2 AND channel = 'phone'
		   AND side = 'old' AND recipient = $3`, amendment.Reference, contactPhonePath, oldPhone); got != 1 {
		t.Fatalf("old phone alerts = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM contact_alert
		 WHERE application = $1 AND field_path = $2 AND channel = 'phone'
		   AND side = 'new' AND recipient = $3`, amendment.Reference, contactPhonePath, newPhone); got != 1 {
		t.Fatalf("new phone alerts = %d, want 1", got)
	}

	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, approved.Party); got != 2 {
		t.Fatalf("party profile versions = %d, want 2", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM domain_events_outbox WHERE data->>'request_reference'=$1 AND data->>'action'='amendment_decision'`, amendment.Reference); got != 0 {
		t.Fatalf("Tier 1 decision notices = %d", got)
	}
	if got := effectivePhone(t, s, approved.Party, 2); got != newPhone {
		t.Fatalf("effective phone = %q, want %q", got, newPhone)
	}
}

func TestE2eCase2Tier2AddressChangeInconclusiveCheckHoldsOldAddress(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	s.svc.simulations[registryProvider] = simulation{fault: CheckOutcomeUnavailable}
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Pending Road")
	amendment := createAmendment(t, s, proposed)

	rec := submitDraft(t, s, tokenOwner, amendment.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	pending := decodeApp(t, rec)
	if pending.State != StateHeld || !hasHold(pending, holdRegistryInconclusive) {
		t.Fatalf("tier 2 inconclusive state/holds = %q/%v", pending.State, pending.Holds)
	}
	if pending.TierRouting == nil || pending.TierRouting.Tier != countrypack.ChangeTierMedium ||
		pending.TierRouting.RegistryCheckOutcome != CheckOutcomeUnavailable {
		t.Fatalf("tier 2 route = %+v", pending.TierRouting)
	}
	if got := effectiveFirstLine(t, s, approved.Party); got != "1 Main St" {
		t.Fatalf("effective address while pending = %q, want 1 Main St", got)
	}
	if got := scalarString(t, s.store,
		`SELECT profile->'addresses'->0->>'first_line'
		 FROM party_application_version WHERE application = $1 AND revision = 1`,
		amendment.Reference); got != "2 Pending Road" {
		t.Fatalf("stored pending address = %q, want 2 Pending Road", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, approved.Party); got != 1 {
		t.Fatalf("effective profile versions while pending = %d, want 1", got)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), approveBody(t, 1), ""), http.StatusUnprocessableEntity)
	if got := effectiveFirstLine(t, s, approved.Party); got != "1 Main St" {
		t.Fatalf("effective address after refused missing-evidence approval = %q", got)
	}
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference),
		reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	if got := scalarString(t, s.store,
		`SELECT profile->'addresses'->0->>'first_line'
		 FROM party_profile_version WHERE party = $1 AND revision = 2`, approved.Party); got != "2 Pending Road" {
		t.Fatalf("effective address after independent review = %q, want 2 Pending Road", got)
	}
}

func TestE2eCase3CombinedTier3PhoneAndBankChangeFlagsRefundsAndWaitsForVerificationAndApproval(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	const newPhone = "+19876543"
	newBank := e2eNewBankToken
	allowNewBankToken(t, s)
	insertRefundPayout(t, s, approved.TaxpayerRef, "refund-pending-1", "pending")
	insertRefundPayout(t, s, approved.TaxpayerRef, "refund-pending-2", "pending")
	insertRefundPayout(t, s, approved.TaxpayerRef, "refund-paid-1", "paid")

	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	proposed["contact"] = map[string]any{"email": "ada@example.test", "phone": newPhone}
	proposed["bank_reference"] = newBank
	amendment := createAmendment(t, s, proposed)
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(amendment.Reference), mustJSON(t, map[string]any{
		"revision": 1, "step_up_proof": "step-up-proof-123",
		"evidence_references": []string{"BANKPROOF12345"},
	}), "")
	assertStatus(t, rec, http.StatusOK)
	submitted := decodeApp(t, rec)
	assertTier3Submitted(t, submitted)
	assertTier3RefundsHeld(t, s)
	assertTier3Pending(t, s, approved.Party)
	assertTier3SelfApprovalDenied(t, s, approved.Party, amendment.Reference)
	assertTier3Approved(t, s, approved.Party, amendment.Reference, newPhone, newBank)
}

func assertTier3Submitted(t *testing.T, submitted Application) {
	t.Helper()
	if submitted.State != StateSubmitted {
		t.Fatalf("combined tier 3 state = %q, want submitted", submitted.State)
	}
	route := submitted.TierRouting
	if route == nil {
		t.Fatal("combined tier 3 route is nil")
	}
	if route.Tier != countrypack.ChangeTierHigh || !route.BankDetailsChanged || route.RefundsHeld != 2 {
		t.Fatalf("combined tier 3 route = %+v", route)
	}
	if route.StepUpReference == "" || len(route.EvidenceReferences) != 1 {
		t.Fatalf("combined tier 3 verification = %+v", route)
	}
	if len(route.DriverFields) != 1 || route.DriverFields[0] != bankReferencePath {
		t.Fatalf("tier 3 driver fields = %v, want [%s]", route.DriverFields, bankReferencePath)
	}
	if route.FieldTiers[contactPhonePath] != countrypack.ChangeTierLow ||
		route.FieldTiers[bankReferencePath] != countrypack.ChangeTierHigh {
		t.Fatalf("tier 3 field tiers = %v", route.FieldTiers)
	}
}

func assertTier3RefundsHeld(t *testing.T, s *testServer) {
	t.Helper()
	for _, reference := range []string{"refund-pending-1", "refund-pending-2"} {
		assertRefundState(t, s, reference, "held")
	}
	assertRefundState(t, s, "refund-paid-1", "paid")
}

func assertRefundState(t *testing.T, s *testServer, reference, want string) {
	t.Helper()
	got := scalarString(t, s.store, `SELECT state FROM refund_payout WHERE reference = $1`, reference)
	if got != want {
		t.Fatalf("refund %s state = %q, want %q", reference, got, want)
	}
}

func assertTier3Pending(t *testing.T, s *testServer, partyRef string) {
	t.Helper()
	assertTier3ChangesStillPending(t, s, partyRef)
	if got := effectivePhone(t, s, partyRef, 1); got != "+12345678" {
		t.Fatalf("phone changed before approval: %q", got)
	}
}

func assertTier3SelfApprovalDenied(t *testing.T, s *testServer, partyRef, reference string) {
	t.Helper()
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, approvePath(reference), approveBody(t, 1), ""), http.StatusForbidden)
	if got := effectiveBank(t, s, partyRef, 1); got != "BANKREF12345" {
		t.Fatalf("self approval changed bank: %q", got)
	}
}

func assertTier3Approved(t *testing.T, s *testServer, partyRef, reference, newPhone, newBank string) {
	t.Helper()
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	completed := decodeApp(t, rec)
	if completed.State != StateCompleted {
		t.Fatalf("approved combined tier 3 state = %q, want completed", completed.State)
	}
	if got := effectivePhone(t, s, partyRef, 2); got != newPhone {
		t.Fatalf("effective phone after approval = %q, want %q", got, newPhone)
	}
	if got := effectiveBank(t, s, partyRef, 2); got != newBank {
		t.Fatalf("effective bank after approval = %q, want %q", got, newBank)
	}
}

func TestE2eCase4TierAggregationUsesHighestFieldTierRegardlessOfOrder(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	assertTierAggregationCases(t, s)
	assertMixedTierSubmission(t, s)
}

type tierAggregationCase struct {
	name    string
	fields  []string
	tier    int
	drivers []string
}

func tierAggregationCases() []tierAggregationCase {
	addressPath := "/profile/addresses/0/first_line"
	return []tierAggregationCase{
		{name: "phone then bank", fields: []string{contactPhonePath, bankReferencePath}, tier: 3, drivers: []string{bankReferencePath}},
		{name: "bank then phone", fields: []string{bankReferencePath, contactPhonePath}, tier: 3, drivers: []string{bankReferencePath}},
		{name: "phone then address", fields: []string{contactPhonePath, addressPath}, tier: 2, drivers: []string{addressPath}},
		{name: "address then phone", fields: []string{addressPath, contactPhonePath}, tier: 2, drivers: []string{addressPath}},
		{name: "phone only", fields: []string{contactPhonePath}, tier: 1, drivers: []string{contactPhonePath}},
		{name: "email and phone", fields: []string{contactPhonePath, contactEmailPath}, tier: 1, drivers: []string{contactEmailPath, contactPhonePath}},
		{name: "no fields", fields: []string{}, tier: 0, drivers: []string{}},
		{name: "unclassified fails safe", fields: []string{"/profile/unclassified"}, tier: 3, drivers: []string{"/profile/unclassified"}},
	}
}

func assertTierAggregationCases(t *testing.T, s *testServer) {
	t.Helper()
	for _, tc := range tierAggregationCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tier, drivers, tiers := s.pack.EffectiveChangeTier(tc.fields)
			assertTierAggregationResult(t, tc, tier, drivers, tiers)
		})
	}
}

func assertTierAggregationResult(t *testing.T, tc tierAggregationCase, tier int, drivers []string, tiers map[string]int) {
	t.Helper()
	if tier != tc.tier {
		t.Fatalf("tier = %d, want %d", tier, tc.tier)
	}
	if len(drivers) != len(tc.drivers) {
		t.Fatalf("drivers = %v, want %v", drivers, tc.drivers)
	}
	for i := range tc.drivers {
		if drivers[i] != tc.drivers[i] {
			t.Fatalf("drivers = %v, want %v", drivers, tc.drivers)
		}
	}
	for _, field := range tc.fields {
		if tiers[field] == 0 {
			t.Fatalf("field %s missing from tier map %v", field, tiers)
		}
	}
}

func assertMixedTierSubmission(t *testing.T, s *testServer) {
	t.Helper()
	approved := approveIndividual(t, s)
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Mixed Tier Road")
	proposed["contact"] = map[string]any{"email": "ada@example.test", "phone": "+19876543"}
	amendment := createAmendment(t, s, proposed)
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	app := decodeApp(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+amendment.Reference, "", ""))
	if app.TierRouting == nil || app.TierRouting.Tier != countrypack.ChangeTierMedium {
		t.Fatalf("integration route = %+v, want tier 2", app.TierRouting)
	}
	if got := effectiveFirstLine(t, s, approved.Party); got != "1 Main St" {
		t.Fatalf("effective address before approval = %q", got)
	}
}

func TestE2eCase5TierGateCannotBeBypassed(t *testing.T) {
	t.Parallel()
	t.Run("tier 2 route missing refuses commit", runE2eTier2RouteMissingRefusesCommit)
	t.Run("recomputed higher tier after submission refuses commit", runE2eRecomputedHigherTierRefusesCommit)
	t.Run("tier 1 route without verified one-time code refuses commit", runE2eTier1UnverifiedOneTimeCodeRefusesCommit)
}

func runE2eTier2RouteMissingRefusesCommit(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	e2mForceReview(s)
	amendment := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Bypass Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	if _, err := s.store.Exec(t.Context(),
		`DELETE FROM amendment_tier_route WHERE application = $1`,
		amendment.Reference); err != nil {
		t.Fatalf("tamper tier route: %v", err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), reviewApproveBody(t, 1), ""), http.StatusConflict)
	if got := effectiveFirstLine(t, s, approved.Party); got != "1 Main St" {
		t.Fatalf("effective address after bypass attempt = %q", got)
	}
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, amendment.Reference); got != StateSubmitted {
		t.Fatalf("state after refused bypass = %q, want submitted", got)
	}
}

func runE2eRecomputedHigherTierRefusesCommit(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	e2mForceReview(s)
	allowNewBankToken(t, s)
	amendment := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Recomputed Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	if _, err := s.store.Exec(t.Context(),
		`UPDATE party_application_version
		 SET profile = jsonb_set(profile, '{bank_reference}', to_jsonb($2::text))
		 WHERE application = $1 AND revision = 1`, amendment.Reference, e2eNewBankToken); err != nil {
		t.Fatalf("tamper profile change: %v", err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), reviewApproveBody(t, 1), ""), http.StatusConflict)
	if got := effectiveFirstLine(t, s, approved.Party); got != "1 Main St" {
		t.Fatalf("effective address after recompute bypass = %q", got)
	}
	if got := effectiveBank(t, s, approved.Party, 1); got != "BANKREF12345" {
		t.Fatalf("effective bank after recompute bypass = %q", got)
	}
}

func runE2eTier1UnverifiedOneTimeCodeRefusesCommit(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	proposed["contact"] = map[string]any{"email": "ada@example.test", "phone": "+19876543"}
	amendment := createAmendment(t, s, proposed)
	ctx := t.Context()
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		app, found, loadErr := loadApplication(ctx, tx, amendment.Reference, false)
		if loadErr != nil || !found {
			return loadErr
		}
		route := TierRouting{
			Reference: "tier-unverified", Tier: 1, Rule: tierRule(1),
			DriverFields: []string{contactPhonePath}, FieldTiers: map[string]int{contactPhonePath: 1},
			PackVersion: s.pack.Edition, RoutedAt: fixedInstant,
		}
		if insertErr := insertTierRoute(ctx, tx, app, route); insertErr != nil {
			return insertErr
		}
		_, completeErr := s.svc.completeAmendment(ctx, tx, app, domain.PrincipalID("principal-owner"), "bypass", fixedInstant, "req-bypass")
		if completeErr == nil {
			return nil
		}
		return completeErr
	})
	if err == nil {
		t.Fatal("completeAmendment without verified one-time code = nil, want refusal")
	}
	if got := effectivePhone(t, s, approved.Party, 1); got != "+12345678" {
		t.Fatalf("effective phone after tier 1 bypass = %q", got)
	}
}

func TestE2eCase6Failures(t *testing.T) {
	t.Parallel()
	t.Run("failed_registry", runE2eFailedRegistry)
	t.Run("missing_step_up", runE2eMissingStepUp)
	t.Run("missing_evidence", runE2eMissingEvidence)
	t.Run("missing_bank_check", runE2eMissingBankCheck)
	t.Run("bad_one_time_code", runE2eBadOneTimeCode)
	t.Run("approval_rejected", runE2eApprovalRejected)
}

func runE2eFailedRegistry(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	s.svc.simulations[registryProvider] = simulation{match: func(map[string]string) bool { return false }}
	amendment := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Failed Registry Road"))
	rec := submitDraft(t, s, tokenOwner, amendment.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	if got := decodeApp(t, rec).State; got != StateSubmitted {
		t.Fatalf("state after failed registry check = %q, want submitted", got)
	}
	if got := effectiveFirstLine(t, s, approved.Party); got != "1 Main St" {
		t.Fatalf("effective address after failed registry check = %q", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, approved.Party); got != 1 {
		t.Fatalf("profile versions after failed registry check = %d, want 1", got)
	}
	approveRec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference),
		reviewApproveBody(t, 1), "")
	assertStatus(t, approveRec, http.StatusOK)
	if got := scalarString(t, s.store,
		`SELECT profile->'addresses'->0->>'first_line'
		 FROM party_profile_version WHERE party = $1 AND revision = 2`, approved.Party); got != "2 Failed Registry Road" {
		t.Fatalf("effective address after independent review = %q", got)
	}
}

func runE2eMissingStepUp(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	allowNewBankToken(t, s)
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	proposed["contact"] = map[string]any{"email": "ada@example.test", "phone": "+19876543"}
	proposed["bank_reference"] = e2eNewBankToken
	amendment := createAmendment(t, s, proposed)
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(amendment.Reference), mustJSON(t, map[string]any{
		"revision": 1, "evidence_references": []string{"BANKPROOF12345"},
	}), "")
	assertStatus(t, rec, http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), approveBody(t, 1), ""), http.StatusConflict)
	assertTier3ChangesStillPending(t, s, approved.Party)
}

func runE2eMissingEvidence(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	allowNewBankToken(t, s)
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	proposed["contact"] = map[string]any{"email": "ada@example.test", "phone": "+19876543"}
	proposed["bank_reference"] = e2eNewBankToken
	amendment := createAmendment(t, s, proposed)
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(amendment.Reference), mustJSON(t, map[string]any{
		"revision": 1, "step_up_proof": "step-up-proof-123",
	}), "")
	assertStatus(t, rec, http.StatusOK)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), approveBody(t, 1), ""), http.StatusConflict)
	assertTier3ChangesStillPending(t, s, approved.Party)
}

func runE2eMissingBankCheck(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	proposed["contact"] = map[string]any{"email": "ada@example.test", "phone": "+19876543"}
	proposed["bank_reference"] = "BANKNOPE0009"
	amendment := createAmendment(t, s, proposed)
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(amendment.Reference), mustJSON(t, map[string]any{
		"revision": 1, "step_up_proof": "step-up-proof-123",
		"evidence_references": []string{"BANKPROOF12345"},
	}), "")
	assertStatus(t, rec, http.StatusOK)
	if app := decodeApp(t, rec); app.State != StateHeld {
		t.Fatalf("unverified bank amendment state = %q, want held", app.State)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), approveBody(t, 1), ""), http.StatusConflict)
	assertTier3ChangesStillPending(t, s, approved.Party)
}

func runE2eBadOneTimeCode(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	for _, code := range []string{"", "000000"} {
		assertBadOneTimeCode(t, s, code)
	}
	if got := effectivePhone(t, s, approved.Party, 1); got != "+12345678" {
		t.Fatalf("effective phone after refused one-time codes = %q", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM contact_alert`); got != 0 {
		t.Fatalf("contact alerts after refused tier 1 submits = %d, want 0", got)
	}
}

func assertBadOneTimeCode(t *testing.T, s *testServer, code string) {
	t.Helper()
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
	proposed["contact"] = map[string]any{"email": "ada@example.test", "phone": "+19876543"}
	amendment := createAmendment(t, s, proposed)
	body := map[string]any{"revision": 1}
	if code != "" {
		body["one_time_code"] = code
	}
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(amendment.Reference), mustJSON(t, body), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, amendment.Reference); got != StateDraft {
		t.Fatalf("tier 1 draft state after code %q = %q", code, got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM amendment_tier_route WHERE application = $1`, amendment.Reference); got != 0 {
		t.Fatalf("tier 1 route rows after refused code %q = %d, want 0", code, got)
	}
}

func runE2eApprovalRejected(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	e2mForceReview(s)
	amendment := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Rejected Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, rejectPath(amendment.Reference), actionBody(t, 1, "not accepted"), "")
	assertStatus(t, rec, http.StatusOK)
	if got := decodeApp(t, rec).State; got != StateRejected {
		t.Fatalf("rejected state = %q, want rejected", got)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(amendment.Reference), reviewApproveBody(t, 1), ""), http.StatusConflict)
	if got := effectiveFirstLine(t, s, approved.Party); got != "1 Main St" {
		t.Fatalf("effective address after rejection = %q", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, approved.Party); got != 1 {
		t.Fatalf("profile versions after rejection = %d, want 1", got)
	}
}

func assertTier3ChangesStillPending(t *testing.T, s *testServer, partyRef string) {
	t.Helper()
	if got := effectivePhone(t, s, partyRef, 1); got != "+12345678" {
		t.Fatalf("effective phone after refused tier 3 commit = %q", got)
	}
	if got := effectiveBank(t, s, partyRef, 1); got != "BANKREF12345" {
		t.Fatalf("effective bank after refused tier 3 commit = %q", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, partyRef); got != 1 {
		t.Fatalf("profile versions after refused tier 3 commit = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_approved'`,
		partyRef); got != 0 {
		t.Fatalf("spurious approval history rows = %d, want 0", got)
	}
}

func TestE2eTierInconclusiveRegistryOutcomesHold(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"pending", CheckOutcomeUnavailable, CheckOutcomeTimeout, "malformed"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			approveIndividual(t, s)
			s.svc.simulations[registryProvider] = simulation{fault: fault}
			amendment := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Inconclusive Road"))
			rec := submitDraft(t, s, tokenOwner, amendment.Reference, 1, "")
			assertStatus(t, rec, http.StatusOK)
			app := decodeApp(t, rec)
			if app.State != StateHeld || !hasHold(app, holdRegistryInconclusive) {
				t.Fatalf("fault %s state/holds = %q/%v", fault, app.State, app.Holds)
			}
			if app.TierRouting == nil || app.TierRouting.RegistryCheckOutcome == CheckOutcomePassed ||
				app.TierRouting.RegistryCheckOutcome == "" {
				t.Fatalf("fault %s route = %+v", fault, app.TierRouting)
			}
		})
	}
}

func TestE2eTierPackConfigurationAndUnitHelpers(t *testing.T) {
	t.Parallel()
	t.Run("default pack tiers classify contact address and bank", func(t *testing.T) {
		t.Parallel()
		assertDefaultPackTiers(t)
	})
	t.Run("custom pack tier table wins over defaults", func(t *testing.T) {
		t.Parallel()
		assertCustomPackTiers(t)
	})
	t.Run("tier helpers normalize evidence and contacts", func(t *testing.T) {
		t.Parallel()
		assertTierHelpers(t)
	})
}

func assertDefaultPackTiers(t *testing.T) {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	checks := []struct {
		path string
		tier int
	}{
		{"/profile/contact/phone", countrypack.ChangeTierLow},
		{"/profile/addresses/0/postal_code", countrypack.ChangeTierMedium},
		{"/profile/bank_reference", countrypack.ChangeTierHigh},
	}
	for _, check := range checks {
		if got := pack.ChangeTierForField(check.path); got != check.tier {
			t.Fatalf("%s tier = %d, want %d", check.path, got, check.tier)
		}
	}
}

func assertCustomPackTiers(t *testing.T) {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	pack.ProfileChangeTiers = countrypack.ProfileChangeTiers{
		Tier1: []string{"/profile/bank_reference"},
	}
	if got := pack.ChangeTierForField("/profile/bank_reference"); got != countrypack.ChangeTierLow {
		t.Fatalf("custom bank tier = %d, want 1", got)
	}
	if got := pack.ChangeTierForField("/profile/contact/phone"); got != countrypack.ChangeTierHigh {
		t.Fatalf("unclassified custom field tier = %d, want fail-safe 3", got)
	}
}

func assertTierHelpers(t *testing.T) {
	t.Helper()
	if rule := tierRule(3); rule != "profile_change_tier.3" {
		t.Fatalf("rule = %q", rule)
	}
	if rule := tierRule(0); rule != "profile_change_tier.none" {
		t.Fatalf("none rule = %q", rule)
	}
	evidence := normalizeEvidenceReferences([]string{" A ", "", "A", "B"})
	if len(evidence) != 2 || evidence[0] != "A" || evidence[1] != "B" {
		t.Fatalf("normalized evidence = %v", evidence)
	}
}
