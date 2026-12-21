package registration

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

const e4gVATClosureDate = "2026-06-18"

func e4gSeedCredentials(t *testing.T, fx *tirionE4fFixture) {
	t.Helper()
	now := fx.clock.Now()
	inputs := []credential.IssueRequest{
		{
			Reference: "cred-reg-" + fx.app.TaxpayerRef, Taxpayer: fx.app.TaxpayerRef,
			Kind: credential.KindRegistration, Serial: "SER-REG", IssuedAt: now,
		},
		{
			Reference: "cred-vat-" + fx.app.TaxpayerRef, Taxpayer: fx.app.TaxpayerRef,
			TaxType: "vat", Kind: credential.KindTaxType, Serial: "SER-VAT", IssuedAt: now,
		},
		{
			Reference: "cred-income-" + fx.app.TaxpayerRef, Taxpayer: fx.app.TaxpayerRef,
			TaxType: "income_tax", Kind: credential.KindTaxType, Serial: "SER-INC", IssuedAt: now,
		},
	}
	for _, input := range inputs {
		if _, err := credential.Issue(t.Context(), fx.s.store, input, now); err != nil {
			t.Fatalf("issue credential %s: %v", input.Reference, err)
		}
	}
}

func e4gEventCount(t *testing.T, fx *tirionE4fFixture, kind string) int64 {
	t.Helper()
	return scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'effective_date' = $2`,
		outbox.EventType(kind), e4gVATClosureDate)
}

func e4gTaskCount(t *testing.T, fx *tirionE4fFixture, destination, action string) int64 {
	t.Helper()
	return scalarInt(t, fx.s.store,
		`SELECT count(*) FROM task_notice WHERE destination = $1 AND action = $2`,
		destination, action)
}

func e4gCredentialState(t *testing.T, fx *tirionE4fFixture, reference string) string {
	t.Helper()
	return scalarString(t, fx.s.store,
		`SELECT status || ':' || COALESCE(invalidation_effective_date::text, '')
		 FROM issued_credential WHERE reference = $1`, reference)
}

func e4gAssertNoFinalisationArtifacts(t *testing.T, fx *tirionE4fFixture, registration string) {
	t.Helper()
	if got := scalarString(t, fx.s.store,
		`SELECT state || ':' || COALESCE(to_char(archived_at, 'YYYY-MM-DD'), '') || ':' || retention_years
		 FROM type_registration WHERE reference = $1`, registration); got != "active::0" {
		t.Fatalf("registration after blocked closure = %q, want active with no archive", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		registration, ActionTypeRegistrationClosed); got != 0 {
		t.Fatalf("closure history rows before finalisation = %d, want 0", got)
	}
	if got := e4gEventCount(t, fx, outbox.ActionDeregistrationNotice); got != 0 {
		t.Fatalf("deregistration notices before finalisation = %d, want 0", got)
	}
	if got := e4gEventCount(t, fx, outbox.ActionDeregistrationCertificate); got != 0 {
		t.Fatalf("deregistration certificates before finalisation = %d, want 0", got)
	}
	for _, reference := range []string{
		"cred-reg-" + fx.app.TaxpayerRef,
		"cred-vat-" + fx.app.TaxpayerRef,
		"cred-income-" + fx.app.TaxpayerRef,
	} {
		if got := e4gCredentialState(t, fx, reference); got != "valid:" {
			t.Fatalf("credential %s before finalisation = %q, want valid", reference, got)
		}
	}
}

func e4gApprove(t *testing.T, fx *tirionE4fFixture, token, registration, request, reason string) int {
	t.Helper()
	rec := fx.s.request(t, token, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, registration, request, "approve"),
		actionBody(t, 1, reason), "")
	return rec.Code
}

func TestE4gCase1OpenAuditAndVATDebitBlockVATClosure(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000981", "Vito", "Vesper", "500000.00",
		tirionE4fVATSelections()...)
	e4gSeedCredentials(t, fx)
	vat := fx.active["vat"]
	sibling := fx.active["income_tax"]
	fx.open.SeedOpenCase(OpenCase{Reference: "audit-e4g-vat-1", TaxType: "vat",
		Kind: "audit", State: "open"})
	fx.balances.SeedBalance(TaxTypeBalance{TaxType: "vat", Amount: "200.00",
		Kind: BalanceKindDebit, Unpaid: true, PaymentNoticeDate: e4gVATClosureDate})

	statusReq := tirionE4fProposeClose(t, fx,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		"CESS-E4G-BLOCK", documentaryClosureVerification("CESS-E4G-BLOCK", e4gVATClosureDate))
	if code := e4gApprove(t, fx, tokenCheckerA, vat.Reference, statusReq.Reference,
		"supervisor attempts closure"); code != http.StatusConflict {
		t.Fatalf("blocked VAT closure status = %d, want 409", code)
	}

	if got := e4gTaskCount(t, fx, DeregistrationTaskDestinationAudit,
		DeregistrationTaskActionOpenCase); got != 1 {
		t.Fatalf("audit blocker tasks = %d, want 1", got)
	}
	if got := e4gTaskCount(t, fx, DeregistrationTaskDestinationCollection,
		DeregistrationTaskActionCollection); got != 1 {
		t.Fatalf("collection blocker tasks = %d, want 1", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT decision_state FROM type_registration_status_request WHERE reference = $1`,
		statusReq.Reference); got != TypeStatusRequestPending {
		t.Fatalf("closure submission after blocked attempt = %q, want pending", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT status FROM taxpayer WHERE tin = $1`, fx.app.Taxpayer.TIN); got != TaxpayerStatusActive {
		t.Fatalf("master taxpayer status after blocked VAT closure = %q, want active", got)
	}
	e4gAssertNoFinalisationArtifacts(t, fx, vat.Reference)
	if got := scalarString(t, fx.s.store,
		`SELECT state FROM type_registration WHERE reference = $1`, sibling.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("sibling state after blocked VAT closure = %q, want active", got)
	}
}

func TestE4gCase2IndependentApprovalFinalisesClearedVAT(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000982", "Wade", "Wren", "500000.00",
		tirionE4fVATSelections()...)
	e4gSeedCredentials(t, fx)
	vat := fx.active["vat"]
	sibling := fx.active["income_tax"]
	tinBefore := fx.app.Taxpayer.TIN

	statusReq := tirionE4fProposeClose(t, fx,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		"CESS-E4G-CLEAR", documentaryClosureVerification("CESS-E4G-CLEAR", e4gVATClosureDate))
	e4gAssertThreePassedGates(t, fx, statusReq.Reference)

	approve := fx.s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference, "approve"),
		actionBody(t, 1, "independent VAT closure"), "")
	assertStatus(t, approve, http.StatusOK)
	closed := decodeTypeRegistration(t, approve)
	e4gAssertClosedVATView(t, closed)
	e4gAssertArchivedAndUntouchedRows(t, fx, vat, sibling, tinBefore, statusReq.Reference)
	e4gAssertVATCredentialsAfterClosure(t, fx)
	e4gAssertVATClosureEventsAndHistory(t, fx, vat)
}

func e4gAssertThreePassedGates(t *testing.T, fx *tirionE4fFixture, caseRef string) {
	t.Helper()
	clearance, err := fx.s.svc.GetDeregistrationClearance(t.Context(), caseRef)
	if err != nil {
		t.Fatalf("get scoped clearance: %v", err)
	}
	if clearance.ClosureBlocked || clearance.State != DeregistrationClearanceStateCleared ||
		len(clearance.Gates) != 3 {
		t.Fatalf("scoped clearance before approval = %+v, want three passed gates", clearance)
	}
	for _, gate := range clearance.Gates {
		if gate.Outcome != SuspensionCheckPassed {
			t.Fatalf("clearance gate before approval = %+v, want passed", gate)
		}
	}
	if clearance.ClearedAt == nil || clearance.ClearedAt.UTC().Format("2006-01-02") != e4gVATClosureDate {
		t.Fatalf("clearance passed date = %+v, want %s", clearance.ClearedAt, e4gVATClosureDate)
	}
}

func e4gAssertClosedVATView(t *testing.T, closed TypeRegistration) {
	t.Helper()
	if closed.State != TypeRegistrationStateClosed || closed.EffectiveEnd != e4gVATClosureDate ||
		!closed.Archived || closed.ArchivedAt == "" || closed.TerminalEventDate != e4gVATClosureDate ||
		closed.RetentionYears != 10 || closed.RetentionUntil != "2036-06-18" || !closed.ReadOnly {
		t.Fatalf("closed VAT registration = %+v", closed)
	}
}

func e4gAssertArchivedAndUntouchedRows(t *testing.T, fx *tirionE4fFixture, vat, sibling TypeRegistration,
	tinBefore, caseRef string) {
	t.Helper()
	if got := scalarString(t, fx.s.store,
		`SELECT state || ':' || to_char(effective_end, 'YYYY-MM-DD') || ':' ||
		        (archived_at IS NOT NULL) || ':' || retention_years || ':' ||
		        to_char(retention_until, 'YYYY-MM-DD') || ':' || closure_request || ':' || closure_evidence
		 FROM type_registration WHERE reference = $1`, vat.Reference); got != "closed:2026-06-18:true:10:2036-06-18:"+caseRef+":CESS-E4G-CLEAR" {
		t.Fatalf("archived VAT row = %q", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT state || ':' || COALESCE(to_char(archived_at, 'YYYY-MM-DD'), '') || ':' ||
		        retention_years || ':' || COALESCE(effective_end::text, '')
		 FROM type_registration WHERE reference = $1`, sibling.Reference); got != "active::0:" {
		t.Fatalf("sibling row after VAT closure = %q, want untouched active", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT status || ':' || tin FROM taxpayer WHERE tin = $1`, fx.app.Taxpayer.TIN); got != TaxpayerStatusActive+":"+tinBefore {
		t.Fatalf("master taxpayer after VAT closure = %q", got)
	}
}

func e4gAssertVATCredentialsAfterClosure(t *testing.T, fx *tirionE4fFixture) {
	t.Helper()
	if got := e4gCredentialState(t, fx, "cred-vat-"+fx.app.TaxpayerRef); got != "invalid:2026-06-18" {
		t.Fatalf("VAT credential after closure = %q, want invalid on closure date", got)
	}
	for _, reference := range []string{
		"cred-reg-" + fx.app.TaxpayerRef,
		"cred-income-" + fx.app.TaxpayerRef,
	} {
		if got := e4gCredentialState(t, fx, reference); got != "valid:" {
			t.Fatalf("unrelated credential %s after VAT closure = %q, want valid", reference, got)
		}
	}
}

func e4gAssertVATClosureEventsAndHistory(t *testing.T, fx *tirionE4fFixture, vat TypeRegistration) {
	t.Helper()
	if got := e4gEventCount(t, fx, outbox.ActionDeregistrationNotice); got != 1 {
		t.Fatalf("VAT closure notices = %d, want 1", got)
	}
	if got := e4gEventCount(t, fx, outbox.ActionDeregistrationCertificate); got != 1 {
		t.Fatalf("VAT closure certificates = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'effective_date' = $2
		   AND data->>'registration_reference' = $3 AND data->>'tax_type' = 'vat'`,
		outbox.EventType(outbox.ActionDeregistrationNotice), e4gVATClosureDate, vat.Reference); got != 1 {
		t.Fatalf("VAT scoped closure notices = %d, want 1", got)
	}

	if got := scalarString(t, fx.s.store,
		`SELECT metadata->>'effective_date' || ':' || (metadata->>'retention_years') || ':' ||
		        (metadata->>'retention_until') || ':' || (metadata->>'read_only') || ':' ||
		        (metadata->>'registration') || ':' || (metadata->>'tax_type')
		 FROM history_record WHERE target = $1 AND action = $2 ORDER BY id DESC LIMIT 1`,
		vat.Reference, ActionTypeRegistrationClosed); got != "2026-06-18:10:2036-06-18:true:"+vat.Reference+":vat" {
		t.Fatalf("closure history metadata = %q", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		vat.Reference, ActionTypeRegistrationClosed); got != 1 {
		t.Fatalf("VAT closure history rows = %d, want 1", got)
	}
}

func TestE4gRejectsSameOfficerApproval(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000983", "Xena", "Xylum", "500000.00",
		tirionE4fVATSelections()...)
	e4gSeedCredentials(t, fx)
	vat := fx.active["vat"]
	propose := fx.s.request(t, tokenMakerCheckerA, http.MethodPost,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalClose, "self submitted closure", map[string]any{
			"supporting_reference": "CESS-E4G-SELF", "event_date": e4gVATClosureDate,
			"verification": documentaryClosureVerification("CESS-E4G-SELF", e4gVATClosureDate),
		}), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTypeStatusRequest(t, propose)

	self := fx.s.request(t, tokenMakerCheckerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference, "approve"),
		actionBody(t, 1, "submitting officer self approval"), "")
	assertStatus(t, self, http.StatusForbidden)
	if got := scalarString(t, fx.s.store,
		`SELECT decision_state FROM type_registration_status_request WHERE reference = $1`,
		statusReq.Reference); got != TypeStatusRequestPending {
		t.Fatalf("closure submission after self approval = %q, want pending", got)
	}
	e4gAssertNoFinalisationArtifacts(t, fx, vat.Reference)
}

func TestE4gRequiresOfficerSubmissionBeforeApproval(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000984", "Yara", "Yew", "500000.00",
		tirionE4fVATSelections()...)
	e4gSeedCredentials(t, fx)
	vat := fx.active["vat"]
	if _, err := fx.s.svc.ApproveTypeStatus(t.Context(), e4bChecker, "req-e4g-missing-submission",
		fx.app.Taxpayer.TIN, vat.Reference, "typeregstat-missing",
		TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("no submission")}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("approval without officer submission = %v, want not found", err)
	}
	e4gAssertNoFinalisationArtifacts(t, fx, vat.Reference)
}

func TestE4gRecheckBlocksLateBlockers(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000985", "Zane", "Zinnia", "500000.00",
		tirionE4fVATSelections()...)
	e4gSeedCredentials(t, fx)
	vat := fx.active["vat"]
	statusReq := tirionE4fProposeClose(t, fx,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		"CESS-E4G-RECHECK", documentaryClosureVerification("CESS-E4G-RECHECK", e4gVATClosureDate))
	clearance, err := fx.s.svc.GetDeregistrationClearance(t.Context(), statusReq.Reference)
	if err != nil || clearance.ClosureBlocked {
		t.Fatalf("clearance before regression = %+v/%v, want cleared", clearance, err)
	}
	fx.open.SeedOpenCase(OpenCase{Reference: "audit-e4g-late", TaxType: "vat",
		Kind: "audit", State: "open"})
	fx.balances.SeedBalance(TaxTypeBalance{TaxType: "vat", Amount: "200.00",
		Kind: BalanceKindDebit, Unpaid: true, PaymentNoticeDate: e4gVATClosureDate})
	if code := e4gApprove(t, fx, tokenCheckerA, vat.Reference, statusReq.Reference,
		"attempt after regression"); code != http.StatusConflict {
		t.Fatalf("stale clearance approval status = %d, want 409", code)
	}
	if got := e4gTaskCount(t, fx, DeregistrationTaskDestinationAudit,
		DeregistrationTaskActionOpenCase); got != 1 {
		t.Fatalf("commit-time audit blocker tasks = %d, want 1", got)
	}
	if got := e4gTaskCount(t, fx, DeregistrationTaskDestinationCollection,
		DeregistrationTaskActionCollection); got != 1 {
		t.Fatalf("commit-time collection blocker tasks = %d, want 1", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT decision_state FROM type_registration_status_request WHERE reference = $1`,
		statusReq.Reference); got != TypeStatusRequestPending {
		t.Fatalf("submission after failed commit recheck = %q, want pending", got)
	}
	e4gAssertNoFinalisationArtifacts(t, fx, vat.Reference)
}

func TestE4gRecheckBlocksChangedAccountState(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000986", "Abe", "Aspen", "500000.00",
		tirionE4fVATSelections()...)
	e4gSeedCredentials(t, fx)
	vat := fx.active["vat"]
	statusReq := tirionE4fProposeClose(t, fx,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		"CESS-E4G-STATE", documentaryClosureVerification("CESS-E4G-STATE", e4gVATClosureDate))
	if _, err := fx.s.store.Exec(t.Context(),
		`UPDATE type_registration SET state = 'suspended' WHERE reference = $1`, vat.Reference); err != nil {
		t.Fatalf("change account state before commit: %v", err)
	}
	if code := e4gApprove(t, fx, tokenCheckerA, vat.Reference, statusReq.Reference,
		"attempt after state change"); code != http.StatusConflict {
		t.Fatalf("changed-state approval status = %d, want 409", code)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT state || ':' || COALESCE(to_char(archived_at, 'YYYY-MM-DD'), '')
		 FROM type_registration WHERE reference = $1`, vat.Reference); got != "suspended:" {
		t.Fatalf("registration after commit-time state refusal = %q, want suspended unarchived", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		vat.Reference, ActionTypeRegistrationClosed); got != 0 {
		t.Fatalf("closure history after state refusal = %d, want 0", got)
	}
	if got := e4gEventCount(t, fx, outbox.ActionDeregistrationNotice); got != 0 {
		t.Fatalf("notices after state refusal = %d, want 0", got)
	}
	if got := e4gCredentialState(t, fx, "cred-vat-"+fx.app.TaxpayerRef); got != "valid:" {
		t.Fatalf("VAT credential after state refusal = %q, want valid", got)
	}
}

func TestE4gClosureDateUsesThirdGatePassedDay(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000987", "Bea", "Birch", "500000.00",
		tirionE4fVATSelections()...)
	e4gSeedCredentials(t, fx)
	vat := fx.active["vat"]
	statusReq := tirionE4fProposeClose(t, fx,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		"CESS-E4G-DATE", documentaryClosureVerification("CESS-E4G-DATE", e4gVATClosureDate))
	fx.clock.Set(time.Date(2026, 6, 20, 12, 0, 0, 0, time.UTC))

	approved, err := fx.s.svc.ApproveTypeStatus(t.Context(), e4bChecker, "req-e4g-later-approval",
		fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference,
		TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("approval after gate day")})
	if err != nil {
		t.Fatalf("approval after gate passed day: %v", err)
	}
	if approved.State != TypeRegistrationStateClosed || approved.EffectiveEnd != e4gVATClosureDate ||
		approved.RetentionUntil != "2036-06-18" {
		t.Fatalf("closure date after later approval = %+v, want %s", approved, e4gVATClosureDate)
	}
	if got := e4gEventCount(t, fx, outbox.ActionDeregistrationNotice); got != 1 {
		t.Fatalf("notice on gate passed date = %d, want 1", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT to_char(archived_at AT TIME ZONE 'UTC', 'YYYY-MM-DD') FROM type_registration WHERE reference = $1`,
		vat.Reference); got != "2026-06-20" {
		t.Fatalf("archived date = %q, want actual finalisation day", got)
	}
}

func TestE4gDuplicateAndRejectedApprovalAreIdempotent(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000988", "Cora", "Cypress", "500000.00",
		tirionE4fVATSelections()...)
	e4gSeedCredentials(t, fx)
	vat := fx.active["vat"]
	sibling := fx.active["income_tax"]
	statusReq := tirionE4fProposeClose(t, fx,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		"CESS-E4G-DUP", documentaryClosureVerification("CESS-E4G-DUP", e4gVATClosureDate))
	for i := 0; i < 2; i++ {
		if _, err := fx.s.svc.ApproveTypeStatus(t.Context(), e4bChecker,
			"req-e4g-repeat-"+stringIntValue(i), fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference,
			TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("repeat approval")}); err != nil {
			t.Fatalf("approval replay %d: %v", i, err)
		}
	}
	if _, err := fx.s.svc.RejectTypeStatus(t.Context(), e4bChecker, "req-e4g-late-reject",
		fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference,
		TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("late reject")}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("late rejection after approval = %v, want conflict", err)
	}
	if got := e4gEventCount(t, fx, outbox.ActionDeregistrationNotice); got != 1 {
		t.Fatalf("notices after duplicate approval = %d, want 1", got)
	}
	if got := e4gEventCount(t, fx, outbox.ActionDeregistrationCertificate); got != 1 {
		t.Fatalf("certificates after duplicate approval = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		vat.Reference, ActionTypeRegistrationClosed); got != 1 {
		t.Fatalf("closure history after duplicate approval = %d, want 1", got)
	}
	if got := e4gCredentialState(t, fx, "cred-vat-"+fx.app.TaxpayerRef); got != "invalid:2026-06-18" {
		t.Fatalf("VAT credential after duplicate approval = %q", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT state FROM type_registration WHERE reference = $1`, sibling.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("sibling after duplicate approval = %q, want active", got)
	}
}

func TestE4gConcurrentApprovalsSingleFinalisation(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000989", "Dara", "Dogwood", "500000.00",
		tirionE4fVATSelections()...)
	e4gSeedCredentials(t, fx)
	vat := fx.active["vat"]
	sibling := fx.active["income_tax"]
	statusReq := tirionE4fProposeClose(t, fx,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		"CESS-E4G-CONCURRENT", documentaryClosureVerification("CESS-E4G-CONCURRENT", e4gVATClosureDate))
	actors := []auth.Principal{
		e4bChecker,
		{
			ID:      domain.PrincipalID("principal-checker-c"),
			Roles:   []auth.Role{auth.RoleChecker},
			Office:  auth.Office("A"),
			Offices: []auth.Office{"A"},
		},
	}
	start := make(chan struct{})
	errs := make(chan error, len(actors))
	var wg sync.WaitGroup
	for i, actor := range actors {
		wg.Add(1)
		go func(index int, actor auth.Principal) {
			defer wg.Done()
			<-start
			_, err := fx.s.svc.ApproveTypeStatus(context.Background(), actor,
				"req-e4g-concurrent-"+stringIntValue(index), fx.app.Taxpayer.TIN, vat.Reference,
				statusReq.Reference, TypeStatusDecisionRequest{
					Revision: stringInt(1), Reason: stringPtr("concurrent closure"),
				})
			errs <- err
		}(i, actor)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent approval error = %v, want nil", err)
		}
	}
	if got := e4gEventCount(t, fx, outbox.ActionDeregistrationNotice); got != 1 {
		t.Fatalf("notices after concurrent approval = %d, want 1", got)
	}
	if got := e4gEventCount(t, fx, outbox.ActionDeregistrationCertificate); got != 1 {
		t.Fatalf("certificates after concurrent approval = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		vat.Reference, ActionTypeRegistrationClosed); got != 1 {
		t.Fatalf("closure history after concurrent approval = %d, want 1", got)
	}
	if got := e4gCredentialState(t, fx, "cred-vat-"+fx.app.TaxpayerRef); got != "invalid:2026-06-18" {
		t.Fatalf("VAT credential after concurrent approval = %q", got)
	}
	if got := e4gCredentialState(t, fx, "cred-income-"+fx.app.TaxpayerRef); got != "valid:" {
		t.Fatalf("income credential after concurrent approval = %q, want valid", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT state FROM type_registration WHERE reference = $1`, sibling.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("sibling after concurrent approval = %q, want active", got)
	}
}

func TestE4gReadOnlyArchiveAndReadableHistoryAfterNineYears(t *testing.T) {
	t.Parallel()
	fx := tirionE4fNewFixture(t, "000000990", "Elin", "Elder", "500000.00",
		tirionE4fVATSelections()...)
	e4gSeedCredentials(t, fx)
	vat := fx.active["vat"]
	sibling := fx.active["income_tax"]
	statusReq := tirionE4fProposeClose(t, fx,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
		"CESS-E4G-ARCHIVE", documentaryClosureVerification("CESS-E4G-ARCHIVE", e4gVATClosureDate))
	if _, err := fx.s.svc.ApproveTypeStatus(t.Context(), e4bChecker, "req-e4g-archive",
		fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference,
		TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("archive closure")}); err != nil {
		t.Fatalf("close for archive: %v", err)
	}

	fx.clock.Set(time.Date(2035, 6, 18, 12, 0, 0, 0, time.UTC))
	e4gAssertArchivedVATAfterNineYears(t, fx, vat.Reference)
	e4gAssertArchivedVATImmutable(t, fx, vat.Reference, statusReq.Reference, sibling.Reference)
	e4gAssertHistoryReadableAfterRetentionWindow(t, fx, vat.Reference)
}

func e4gAssertArchivedVATAfterNineYears(t *testing.T, fx *tirionE4fFixture, vatRef string) {
	t.Helper()
	list := fx.s.request(t, tokenAuditorA, http.MethodGet,
		"/api/v1/taxpayers/"+fx.app.Taxpayer.TIN+"/tax-types", "", "")
	assertStatus(t, list, http.StatusOK)
	registrations := decodeTypeRegistrations(t, list)
	var archived *TypeRegistration
	for i := range registrations {
		if registrations[i].Reference == vatRef {
			archived = &registrations[i]
		}
	}
	if archived == nil || archived.State != TypeRegistrationStateClosed ||
		!archived.Archived || !archived.ReadOnly || archived.EffectiveEnd != e4gVATClosureDate ||
		archived.RetentionYears != 10 || archived.RetentionUntil != "2036-06-18" {
		t.Fatalf("archived VAT after nine years = %+v", archived)
	}
	foundTerminal := false
	for _, entry := range archived.History {
		if entry.Action == ActionTypeRegistrationClosed {
			foundTerminal = true
			if entry.Metadata["effective_date"] != e4gVATClosureDate ||
				entry.Metadata["retention_until"] != "2036-06-18" {
				t.Fatalf("terminal history metadata after nine years = %+v", entry.Metadata)
			}
		}
	}
	if !foundTerminal {
		t.Fatalf("archived VAT history missing closure entry: %+v", archived.History)
	}
}

func e4gAssertArchivedVATImmutable(t *testing.T, fx *tirionE4fFixture, vatRef, statusReqRef, siblingRef string) {
	t.Helper()
	for _, statement := range []string{
		`UPDATE type_registration SET state = 'active' WHERE reference = '` + vatRef + `'`,
		`DELETE FROM type_registration WHERE reference = '` + vatRef + `'`,
		`UPDATE type_registration_status_request SET decision_reason = 'tampered' WHERE reference = '` + statusReqRef + `'`,
		`DELETE FROM type_registration_status_request WHERE reference = '` + statusReqRef + `'`,
		`UPDATE history_record SET reason = 'tampered' WHERE target = '` + vatRef + `'`,
		`DELETE FROM history_record WHERE target = '` + vatRef + `'`,
	} {
		if _, err := fx.s.store.Exec(t.Context(), statement); err == nil {
			t.Fatalf("read-only archive mutation unexpectedly succeeded: %s", statement)
		}
	}
	if _, err := fx.s.store.Exec(t.Context(),
		`UPDATE type_registration SET updated_at = updated_at WHERE reference = $1`, siblingRef); err != nil {
		t.Fatalf("sibling registration became read-only = %v", err)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT status || ':' || tin FROM taxpayer WHERE tin = $1`, fx.app.Taxpayer.TIN); got != TaxpayerStatusActive+":"+fx.app.Taxpayer.TIN {
		t.Fatalf("master taxpayer after archive = %q", got)
	}
}

func e4gAssertHistoryReadableAfterRetentionWindow(t *testing.T, fx *tirionE4fFixture, vatRef string) {
	t.Helper()
	fx.clock.Set(time.Date(2036, 6, 19, 12, 0, 0, 0, time.UTC))
	later := fx.s.request(t, tokenAuditorA, http.MethodGet,
		"/api/v1/taxpayers/"+fx.app.Taxpayer.TIN+"/tax-types", "", "")
	assertStatus(t, later, http.StatusOK)
	registrations := decodeTypeRegistrations(t, later)
	for _, reg := range registrations {
		if reg.Reference == vatRef && len(reg.History) == 0 {
			t.Fatalf("archived VAT history became unreadable after retention window: %+v", reg)
		}
	}
}
