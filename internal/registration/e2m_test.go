package registration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const e2mReviewEvidence = "REVIEWEVIDENCE1"

func e2mRegistryMatch(s *testServer, match bool) {
	s.svc.simulations[registryProvider] = simulation{match: func(map[string]string) bool { return match }}
}

func e2mForceReview(s *testServer) {
	e2mRegistryMatch(s, false)
}

func reviewApproveBody(t *testing.T, revision int) string {
	t.Helper()
	return mustJSON(t, map[string]any{
		"revision": revision, "evidence_references": []string{e2mReviewEvidence},
	})
}

func e2mApproveWithEvidence(t *testing.T, s *testServer, token, reference string, evidence []string) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"revision": 1}
	if evidence != nil {
		body["evidence_references"] = evidence
	}
	return s.request(t, token, http.MethodPost, approvePath(reference), mustJSON(t, body), "")
}

func e2mPendingAmendment(t *testing.T, s *testServer, failure string) (Application, string) {
	t.Helper()
	approved := approveIndividual(t, s)
	if failure == CheckOutcomeFailed {
		e2mRegistryMatch(s, false)
	} else {
		s.svc.simulations[registryProvider] = simulation{fault: failure}
	}
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Review Road")
	amendment := createAmendment(t, s, proposed)
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	return approved, amendment.Reference
}

func e2mEffectiveAddress(t *testing.T, s *testServer, partyRef string, revision int) string {
	t.Helper()
	return scalarString(t, s.store,
		`SELECT profile->'addresses'->0->>'first_line'
		 FROM party_profile_version WHERE party = $1 AND revision = $2`, partyRef, revision)
}

func e2mAssertPendingOldValue(t *testing.T, s *testServer, partyRef, reference string) {
	t.Helper()
	if got := scalarString(t, s.store, `SELECT state FROM party_application WHERE reference = $1`, reference); got != StateHeld && got != StateSubmitted {
		t.Fatalf("pending application state = %q, want held or submitted", got)
	}
	if got := e2mEffectiveAddress(t, s, partyRef, 1); got != "1 Main St" {
		t.Fatalf("effective address while pending = %q, want 1 Main St", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, partyRef); got != 1 {
		t.Fatalf("profile versions while pending = %d, want 1", got)
	}
}

func e2mAssertRouteClearance(t *testing.T, s *testServer, reference, source, reviewer string, evidence []string) {
	t.Helper()
	var gotSource, gotReviewer string
	var gotEvidence []string
	if err := s.store.QueryRow(t.Context(),
		`SELECT clearance_source, reviewer, review_evidence_references
		 FROM amendment_tier_route WHERE application = $1 AND application_revision = 1`,
		reference,
	).Scan(&gotSource, &gotReviewer, &gotEvidence); err != nil {
		t.Fatalf("load tier route clearance: %v", err)
	}
	if gotSource != source || gotReviewer != reviewer {
		t.Fatalf("tier clearance = %q/%q, want %q/%q", gotSource, gotReviewer, source, reviewer)
	}
	if len(gotEvidence) != len(evidence) {
		t.Fatalf("tier clearance evidence = %v, want %v", gotEvidence, evidence)
	}
	for i := range evidence {
		if gotEvidence[i] != evidence[i] {
			t.Fatalf("tier clearance evidence = %v, want %v", gotEvidence, evidence)
		}
	}
}

func e2mAuditMetadata(t *testing.T, s *testServer, reference, action string) map[string]any {
	t.Helper()
	var raw []byte
	err := s.store.QueryRow(t.Context(),
		`SELECT metadata FROM history_record
		 WHERE target = $1 AND action = $2 ORDER BY id DESC LIMIT 1`,
		reference, action,
	).Scan(&raw)
	if err != nil {
		t.Fatalf("load %s audit metadata: %v", action, err)
	}
	var metadata map[string]any
	if err := json.Unmarshal(raw, &metadata); err != nil {
		t.Fatalf("decode %s audit metadata: %v", action, err)
	}
	return metadata
}

func TestE2mCase1AutoMatch(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		profile func() map[string]any
		check   func(*testServer, string)
	}{
		{
			name: "address",
			profile: func() map[string]any {
				return withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Automatic Road")
			},
			check: func(s *testServer, partyRef string) {
				if got := e2mEffectiveAddress(t, s, partyRef, 2); got != "2 Automatic Road" {
					t.Fatalf("effective address = %q, want 2 Automatic Road", got)
				}
			},
		},
		{
			name: "activity",
			profile: func() map[string]any {
				profile := withAddress(individualWith("000000001", "Ada", "Lovelace"), "1 Main St")
				profile["primary_sector"] = "4690"
				return profile
			},
			check: func(s *testServer, partyRef string) {
				if got := scalarString(t, s.store,
					`SELECT profile->>'primary_sector' FROM party_profile_version WHERE party = $1 AND revision = 2`,
					partyRef); got != "4690" {
					t.Fatalf("effective activity sector = %q, want 4690", got)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			e2mRegistryMatch(s, true)
			approved := approveIndividual(t, s)
			amendment := createAmendment(t, s, tc.profile())
			rec := submitDraft(t, s, tokenOwner, amendment.Reference, 1, "")
			assertStatus(t, rec, http.StatusOK)
			completed := decodeApp(t, rec)
			if completed.State != StateCompleted {
				t.Fatalf("definitive match state = %q, want completed", completed.State)
			}
			if completed.TierRouting == nil || completed.TierRouting.Tier != countrypack.ChangeTierMedium ||
				completed.TierRouting.ClearanceSource != ClearanceSourceAutomatedMatch {
				t.Fatalf("definitive match route = %+v", completed.TierRouting)
			}
			tc.check(s, approved.Party)
			e2mAssertAutomatedMatchAudit(t, s, amendment.Reference)
		})
	}
}

func e2mAssertAutomatedMatchAudit(t *testing.T, s *testServer, reference string) {
	t.Helper()
	e2mAssertRouteClearance(t, s, reference, ClearanceSourceAutomatedMatch, "", nil)
	metadata := e2mAuditMetadata(t, s, reference, ActionTierCleared)
	if metadata["clearing_source"] != ClearanceSourceAutomatedMatch {
		t.Fatalf("audit clearing source = %+v", metadata)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_approved' AND actor LIKE 'principal-%'`,
		reference); got != 0 {
		t.Fatalf("human approval records for automated match = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'approved' AND actor LIKE 'principal-%'`,
		reference); got != 0 {
		t.Fatalf("human approval decisions for automated match = %d, want 0", got)
	}
}

func TestE2mCase2Contributor(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{CheckOutcomeFailed, CheckOutcomeUnavailable} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			approved := approveIndividual(t, s)
			if failure == CheckOutcomeFailed {
				e2mRegistryMatch(s, false)
			} else {
				s.svc.simulations[registryProvider] = simulation{fault: failure}
			}
			proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Contributor Review Road")
			body := mustJSON(t, map[string]any{
				"kind": "individual", "purpose": PurposeProfileAmendment,
				"subject_party": approved.Party, "profile": proposed,
			})
			rec := s.request(t, tokenMakerCheckerA, http.MethodPost, "/api/v1/parties/drafts", body, "")
			assertStatus(t, rec, http.StatusCreated)
			var draft struct {
				Reference string `json:"reference"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil {
				t.Fatalf("decode contributor draft: %v", err)
			}
			uploadContributorProofs(t, s, draft.Reference)
			submit := s.request(t, tokenMakerCheckerA, http.MethodPost, submitPath(draft.Reference),
				walkInSubmitBody(t, walkInPayload([]string{"IDPROOF01", "IDPROOF02"}, []string{"POA0000001"}, false, ""), nil), "")
			assertStatus(t, submit, http.StatusOK)
			e2mAssertPendingOldValue(t, s, approved.Party, draft.Reference)
			approveRec := e2mApproveWithEvidence(t, s, tokenMakerCheckerA, draft.Reference, []string{e2mReviewEvidence})
			assertStatus(t, approveRec, http.StatusForbidden)
			e2mAssertPendingOldValue(t, s, approved.Party, draft.Reference)
			if got := scalarInt(t, s.store,
				`SELECT count(*) FROM amendment_tier_route WHERE application = $1 AND clearance_source <> ''`,
				draft.Reference); got != 0 {
				t.Fatalf("refused contributor approval cleared route rows = %d, want 0", got)
			}
		})
	}
}

func TestE2mCase3Evidence(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{CheckOutcomeFailed, CheckOutcomeInconclusiveForTest()} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			approved, reference := e2mPendingAmendment(t, s, failure)
			cases := []struct {
				name string
				body string
			}{
				{name: "nil", body: mustJSON(t, map[string]any{"revision": 1})},
				{name: "empty", body: mustJSON(t, map[string]any{"revision": 1, "evidence_references": []string{}})},
				{name: "blank", body: mustJSON(t, map[string]any{"revision": 1, "evidence_references": []string{"   "}})},
				{name: "blank_single", body: mustJSON(t, map[string]any{"revision": 1, "evidence_reference": "   "})},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference), tc.body, "")
					assertStatus(t, rec, http.StatusUnprocessableEntity)
					problem := decodeProblem(t, rec)
					if len(problem.Errors) == 0 || problem.Errors[0].Pointer != "/evidence_references" {
						t.Fatalf("missing evidence problem = %+v", problem)
					}
					e2mAssertPendingOldValue(t, s, approved.Party, reference)
				})
			}
		})
	}
}

// CheckOutcomeInconclusiveForTest keeps the inconclusive fixture readable.
func CheckOutcomeInconclusiveForTest() string { return CheckOutcomeUnavailable }

func TestE2mCase4Review(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{CheckOutcomeFailed, CheckOutcomeUnavailable, CheckOutcomeTimeout, CheckOutcomeMalformed} {
		t.Run(failure, func(t *testing.T) {
			t.Parallel()
			runE2mCase4Review(t, failure)
		})
	}
}

func runE2mCase4Review(t *testing.T, failure string) {
	t.Helper()
	s := newTestServer(t)
	approved, reference := e2mPendingAmendment(t, s, failure)
	calls := 0
	s.svc.simulations[registryProvider] = simulation{match: func(map[string]string) bool {
		calls++
		return true
	}}
	rec := e2mApproveWithEvidence(t, s, tokenCheckerA, reference, []string{e2mReviewEvidence})
	assertStatus(t, rec, http.StatusOK)
	if calls != 0 {
		t.Fatalf("approval invoked automated check %d times, want 0", calls)
	}
	completed := decodeApp(t, rec)
	if completed.State != StateCompleted {
		t.Fatalf("review approval state = %q, want completed", completed.State)
	}
	if got := e2mEffectiveAddress(t, s, approved.Party, 2); got != "2 Review Road" {
		t.Fatalf("effective address after review = %q, want 2 Review Road", got)
	}
	e2mAssertRouteClearance(t, s, reference, ClearanceSourceIndependentReview, "principal-checker-a", []string{e2mReviewEvidence})
	metadata := e2mAuditMetadata(t, s, reference, ActionTierCleared)
	if metadata["clearing_source"] != ClearanceSourceIndependentReview ||
		metadata["reviewer"] != "principal-checker-a" {
		t.Fatalf("review audit metadata = %+v", metadata)
	}
	evidence, ok := metadata["evidence_references"].([]any)
	if !ok || len(evidence) != 1 || evidence[0] != e2mReviewEvidence {
		t.Fatalf("review audit evidence = %+v", metadata["evidence_references"])
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM registration_decision WHERE target = $1 AND action = 'approved' AND actor = 'principal-checker-a'`,
		reference); got != 1 {
		t.Fatalf("review approval decisions = %d, want 1", got)
	}
}

func TestE2mCase5TierControl(t *testing.T) {
	t.Parallel()
	t.Run("tier2only_auto_applies", runE2mTier2OnlyAutoApplies)
	t.Run("higher_tier_blocks_tier2_auto_apply", runE2mHigherTierBlocksTier2AutoApply)
}

func runE2mTier2OnlyAutoApplies(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mRegistryMatch(s, true)
	approved := approveIndividual(t, s)
	amendment := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "3 Tier Two Only Road"))
	rec := submitDraft(t, s, tokenOwner, amendment.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	if got := decodeApp(t, rec).State; got != StateCompleted {
		t.Fatalf("tier 2 only state = %q, want completed", got)
	}
	if got := e2mEffectiveAddress(t, s, approved.Party, 2); got != "3 Tier Two Only Road" {
		t.Fatalf("tier 2 only effective address = %q", got)
	}
}

func runE2mHigherTierBlocksTier2AutoApply(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mRegistryMatch(s, true)
	approved := approveIndividual(t, s)
	proposed := withAddress(individualWith("000000001", "Ada", "Lovelace"), "4 Higher Control Road")
	proposed["given_names"] = "Grace"
	proposed["family_name"] = "Hopper"
	amendment := createAmendment(t, s, proposed)
	rec := s.request(t, tokenOwner, http.MethodPost, submitPath(amendment.Reference), mustJSON(t, map[string]any{
		"revision": 1, "step_up_proof": "step-up-proof-123",
		"evidence_references": []string{e2mReviewEvidence},
	}), "")
	assertStatus(t, rec, http.StatusOK)
	pending := decodeApp(t, rec)
	if pending.State != StateSubmitted {
		t.Fatalf("higher tier change set state = %q, want submitted", pending.State)
	}
	if pending.TierRouting == nil || pending.TierRouting.Tier != countrypack.ChangeTierHigh ||
		pending.TierRouting.ClearanceSource != "" {
		t.Fatalf("higher tier change set route = %+v", pending.TierRouting)
	}
	if got := e2mEffectiveAddress(t, s, approved.Party, 1); got != "1 Main St" {
		t.Fatalf("tier 2 portion applied under higher control = %q", got)
	}
	if given, family := e2iEffectiveName(t, s, approved.Party, 1); given != "Ada" || family != "Lovelace" {
		t.Fatalf("higher tier effective name changed early = %q %q", given, family)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM amendment_tier_route WHERE application = $1 AND clearance_source <> ''`,
		amendment.Reference); got != 0 {
		t.Fatalf("cleared route rows under higher control = %d, want 0", got)
	}
	if tierTwoAutomatedMatch(*pending.TierRouting) {
		t.Fatal("tier two automated match predicate accepted a higher-tier route")
	}
}

func TestE2mCase6Duplicates(t *testing.T) {
	t.Parallel()
	t.Run("duplicate_automated_match", runE2mDuplicateAutomatedMatch)
	t.Run("duplicate_review_approval", runE2mDuplicateReviewApproval)
	t.Run("racing_review_approvals", runE2mRacingReviewApprovals)
}

func runE2mDuplicateAutomatedMatch(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	e2mRegistryMatch(s, true)
	approved := approveIndividual(t, s)
	amendment := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "5 Duplicate Auto Road"))
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
	assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusConflict)
	if got := e2mEffectiveAddress(t, s, approved.Party, 2); got != "5 Duplicate Auto Road" {
		t.Fatalf("effective address after duplicate match = %q", got)
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, approved.Party); got != 2 {
		t.Fatalf("party revision after duplicate match = %d, want 2", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, approved.Party); got != 2 {
		t.Fatalf("profile versions after duplicate match = %d, want 2", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		amendment.Reference, ActionTierCleared); got != 1 {
		t.Fatalf("tier clearance audit rows after duplicate match = %d, want 1", got)
	}
}

func runE2mDuplicateReviewApproval(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved, reference := e2mPendingAmendment(t, s, CheckOutcomeFailed)
	assertStatus(t, e2mApproveWithEvidence(t, s, tokenCheckerA, reference, []string{e2mReviewEvidence}), http.StatusOK)
	assertStatus(t, e2mApproveWithEvidence(t, s, tokenCheckerA, reference, []string{e2mReviewEvidence}), http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, approved.Party); got != 2 {
		t.Fatalf("party revision after duplicate review = %d, want 2", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, approved.Party); got != 2 {
		t.Fatalf("profile versions after duplicate review = %d, want 2", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		reference, ActionTierCleared); got != 1 {
		t.Fatalf("tier clearance audit rows after duplicate review = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_approved'`,
		reference); got != 1 {
		t.Fatalf("approval audit rows after duplicate review = %d, want 1", got)
	}
}

func runE2mRacingReviewApprovals(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved, reference := e2mPendingAmendment(t, s, CheckOutcomeUnavailable)
	body := mustJSON(t, map[string]any{"revision": 1, "evidence_references": []string{e2mReviewEvidence}})
	results := make([]*httptest.ResponseRecorder, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			results[index] = e2aSend(t.Context(), s.handler, tokenCheckerA, http.MethodPost,
				approvePath(reference), body)
		}(i)
	}
	close(start)
	wg.Wait()
	codes := []int{results[0].Code, results[1].Code}
	oneEach := (codes[0] == http.StatusOK && codes[1] == http.StatusConflict) ||
		(codes[1] == http.StatusOK && codes[0] == http.StatusConflict)
	if !oneEach {
		t.Fatalf("racing approval statuses = %v, want one 200 and one 409", codes)
	}
	if got := scalarInt(t, s.store, `SELECT revision FROM party WHERE reference = $1`, approved.Party); got != 2 {
		t.Fatalf("party revision after racing review = %d, want 2", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM party_profile_version WHERE party = $1`, approved.Party); got != 2 {
		t.Fatalf("profile versions after racing review = %d, want 2", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		reference, ActionTierCleared); got != 1 {
		t.Fatalf("tier clearance audit rows after racing review = %d, want 1", got)
	}
}

func TestE2mEvidence(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	approved, reference := e2mPendingAmendment(t, s, CheckOutcomeTimeout)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(reference), mustJSON(t, map[string]any{
		"revision": 1, "evidence_reference": " " + e2mReviewEvidence + " ",
	}), "")
	assertStatus(t, rec, http.StatusOK)
	if got := e2mEffectiveAddress(t, s, approved.Party, 2); got != "2 Review Road" {
		t.Fatalf("effective address after single-field evidence = %q", got)
	}
	e2mAssertRouteClearance(t, s, reference, ClearanceSourceIndependentReview, "principal-checker-a", []string{e2mReviewEvidence})
	if !strings.Contains(rec.Body.String(), ClearanceSourceIndependentReview) {
		t.Fatalf("completed response did not expose clearance source: %s", rec.Body.String())
	}
}
