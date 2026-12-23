package registration

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

const e4dEffectiveDate = "2026-06-18"

func e4dSeedCredentials(t *testing.T, fx *e4cFixture, taxpayer string) {
	t.Helper()
	now := fx.clock.Now()
	inputs := []credential.IssueRequest{
		{
			Reference: "cred-reg-" + taxpayer, Taxpayer: taxpayer,
			Kind: credential.KindRegistration, Serial: "SER-REG", IssuedAt: now,
		},
		{
			Reference: "cred-vat-" + taxpayer, Taxpayer: taxpayer, TaxType: "vat",
			Kind: credential.KindTaxType, Serial: "SER-VAT", IssuedAt: now,
		},
	}
	for _, input := range inputs {
		if _, err := credential.Issue(t.Context(), fx.s.store, input, now); err != nil {
			t.Fatalf("issue credential %s: %v", input.Reference, err)
		}
	}
}

func e4dEventCount(t *testing.T, fx *e4cFixture, kind string) int64 {
	t.Helper()
	return scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'effective_date' = $2`,
		outbox.EventType(kind), e4dEffectiveDate)
}

func e4dAssertNoTerminalArtifacts(t *testing.T, fx *e4cFixture, taxpayerRef string) {
	t.Helper()
	if got := e4dEventCount(t, fx, outbox.ActionDeregistrationNotice); got != 0 {
		t.Fatalf("formal notices before approval = %d, want 0", got)
	}
	if got := e4dEventCount(t, fx, outbox.ActionDeregistrationCertificate); got != 0 {
		t.Fatalf("certificates before approval = %d, want 0", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		taxpayerRef, ActionTaxpayerDeregistered); got != 0 {
		t.Fatalf("terminal history before approval = %d, want 0", got)
	}
	credentials, err := credential.ListByTaxpayer(t.Context(), fx.s.store, taxpayerRef)
	if err != nil {
		t.Fatalf("list credentials: %v", err)
	}
	for _, item := range credentials {
		if item.Status != credential.StatusValid || item.InvalidatedAt != nil {
			t.Fatalf("credential invalidated before approval = %+v", item)
		}
	}
}

func TestE4dCase1SubmittingOfficerCannotSelfApprove(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000971", "Aria", "Amber")
	e4dSeedCredentials(t, fx, fx.app.TaxpayerRef)
	propose := fx.s.request(t, tokenMakerCheckerA, http.MethodPost,
		taxpayerStatusRequestsPath(fx.app.Taxpayer.TIN),
		proposeStatusBody(t, 1, TaxpayerStatusDeregistered, "terminal grounds", map[string]any{
			"supporting_reference": "CESS-E4D-1", "event_date": "2026-06-18",
			"verification": documentaryClosureVerification("CESS-E4D-1", "2026-06-18"),
		}), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if statusReq.Maker != "principal-maker-checker-a" {
		t.Fatalf("closure case maker = %q", statusReq.Maker)
	}
	clearance := e4cClearance(t, fx, statusReq.Reference)
	if clearance.ClosureBlocked || clearance.State != DeregistrationClearanceStateCleared {
		t.Fatalf("clearance before self-approval = %+v, want cleared", clearance)
	}
	for _, kind := range []string{SuspensionCheckOpenCases, SuspensionCheckUnpostedReturns, SuspensionCheckBalances} {
		if gate := e4cGate(t, clearance, kind); gate.Outcome != SuspensionCheckPassed {
			t.Fatalf("%s gate = %+v, want passed", kind, gate)
		}
	}

	self := fx.s.request(t, tokenMakerCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(fx.app.Taxpayer.TIN, statusReq.Reference, "approve"),
		actionBody(t, 1, "self approval"), "")
	assertStatus(t, self, http.StatusForbidden)

	selfPrincipal := auth.Principal{
		ID:      domain.PrincipalID("principal-maker-checker-a"),
		Roles:   []auth.Role{auth.RoleMaker, auth.RoleChecker},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
	if _, err := fx.s.svc.ApproveTaxpayerStatus(t.Context(), selfPrincipal, "req-e4d-self",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Reason: stringPtr("self approval")}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("service self approval = %v, want forbidden", err)
	}

	if got := scalarString(t, fx.s.store, `SELECT status FROM taxpayer WHERE tin = $1`,
		fx.app.Taxpayer.TIN); got != TaxpayerStatusActive {
		t.Fatalf("taxpayer status after self approval = %q, want active", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT decision_state FROM taxpayer_status_request WHERE reference = $1`,
		statusReq.Reference); got != TypeStatusRequestPending {
		t.Fatalf("closure case after self approval = %q, want pending", got)
	}
	active, found, err := ActiveReservation(t.Context(), fx.s.store, fx.app.TaxpayerRef, "")
	if err != nil || !found || active.HolderID != statusReq.Reference {
		t.Fatalf("pending closure reservation = %+v/%v/%v, want %s", active, found, err, statusReq.Reference)
	}
	e4dAssertNoTerminalArtifacts(t, fx, fx.app.TaxpayerRef)
}

func TestE4dCase2IndependentApprovalFinalisesClosure(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000972", "Bram", "Birch")
	e4dSeedCredentials(t, fx, fx.app.TaxpayerRef)
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4D-2")

	approved, err := fx.s.svc.ApproveTaxpayerStatus(t.Context(), e4bChecker, "req-e4d-approve",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("independent closure")})
	if err != nil {
		t.Fatalf("independent approval: %v", err)
	}
	e4dAssertApprovedClosure(t, approved)
	e4dAssertTerminalRowImmutable(t, fx)
	e4dAssertCredentialsInvalidated(t, fx)
	e4dAssertTerminalArtifacts(t, fx, 1)
	e4dAssertTerminalHistoryMetadata(t, fx)
}

func e4dAssertApprovedClosure(t *testing.T, approved TaxpayerStatusView) {
	t.Helper()
	if approved.Status != TaxpayerStatusDeregistered || !approved.Archived ||
		approved.EffectiveDate != "2026-06-18" || approved.TerminalEventDate != "2026-06-18" {
		t.Fatalf("approved deregistration view = %+v", approved)
	}
	if approved.RetentionYears != 10 || approved.RetentionUntil != "2036-06-18" || !approved.ReadOnly {
		t.Fatalf("retention metadata = %+v", approved)
	}
}

func e4dAssertTerminalRowImmutable(t *testing.T, fx *e4cFixture) {
	t.Helper()
	// The TIN remains reserved on the archived terminal row.
	if got := scalarString(t, fx.s.store,
		`SELECT status FROM taxpayer WHERE tin = $1`, fx.app.Taxpayer.TIN); got != TaxpayerStatusDeregistered {
		t.Fatalf("terminal taxpayer status = %q, want deregistered", got)
	}
	if _, err := fx.s.store.Exec(t.Context(),
		`UPDATE taxpayer SET status = 'active' WHERE tin = $1`, fx.app.Taxpayer.TIN); err == nil {
		t.Fatal("terminal taxpayer update unexpectedly succeeded")
	}
	if _, err := fx.s.store.Exec(t.Context(),
		`DELETE FROM taxpayer WHERE tin = $1`, fx.app.Taxpayer.TIN); err == nil {
		t.Fatal("terminal taxpayer delete unexpectedly succeeded")
	}
}

func e4dAssertCredentialsInvalidated(t *testing.T, fx *e4cFixture) {
	t.Helper()
	// Every credential is invalid from the closure effective date.
	credentials, err := credential.ListByTaxpayer(t.Context(), fx.s.store, fx.app.TaxpayerRef)
	if err != nil {
		t.Fatalf("list invalidated credentials: %v", err)
	}
	if len(credentials) != 2 {
		t.Fatalf("credentials after closure = %d, want 2", len(credentials))
	}
	for _, item := range credentials {
		if item.Status != credential.StatusInvalid ||
			item.InvalidationEffectiveDate != "2026-06-18" ||
			item.InvalidatedAt == nil || !item.InvalidatedAt.Equal(fx.clock.Now()) {
			t.Fatalf("credential after closure = %+v", item)
		}
	}
}

func e4dAssertTerminalArtifacts(t *testing.T, fx *e4cFixture, want int64) {
	t.Helper()
	// Exactly one formal notice and one deregistration certificate are queued.
	if got := e4dEventCount(t, fx, outbox.ActionDeregistrationNotice); got != want {
		t.Fatalf("formal notices = %d, want %d", got, want)
	}
	if got := e4cOutboxNoticeCount(t, fx, outbox.ActionDeregistrationNotice); got != want {
		t.Fatalf("owner formal notices = %d, want %d", got, want)
	}
	if got := e4dEventCount(t, fx, outbox.ActionDeregistrationCertificate); got != want {
		t.Fatalf("deregistration certificates = %d, want %d", got, want)
	}
}

func e4dAssertTerminalHistoryMetadata(t *testing.T, fx *e4cFixture) {
	t.Helper()
	// Terminal history carries the effective date and retention metadata.
	if got := scalarString(t, fx.s.store,
		`SELECT next_state FROM history_record
		 WHERE target = $1 AND action = $2 ORDER BY id DESC LIMIT 1`,
		fx.app.TaxpayerRef, ActionTaxpayerDeregistered); got != TaxpayerStatusDeregistered {
		t.Fatalf("terminal history next state = %q", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT metadata->>'effective_date' || ':' || (metadata->>'retention_years') || ':' ||
		        (metadata->>'retention_until') || ':' || (metadata->>'read_only')
		 FROM history_record
		 WHERE target = $1 AND action = $2 ORDER BY id DESC LIMIT 1`,
		fx.app.TaxpayerRef, ActionTaxpayerDeregistered); got != "2026-06-18:10:2036-06-18:true" {
		t.Fatalf("terminal history metadata = %q", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT retention_years || ':' || COALESCE(to_char(retention_until, 'YYYY-MM-DD'), '') || ':' ||
		        COALESCE(to_char(terminal_event_date, 'YYYY-MM-DD'), '')
		 FROM taxpayer WHERE reference = $1`, fx.app.TaxpayerRef); got != "10:2036-06-18:2026-06-18" {
		t.Fatalf("terminal taxpayer retention = %q", got)
	}
}

func TestE4dApprovalRejectsStaleExpiredClearance(t *testing.T) {
	t.Parallel()
	t.Run("gate regressed after cleared snapshot", runE4dApprovalRejectsRegressedGate)
	t.Run("clearance snapshot from earlier day expired", runE4dApprovalRejectsExpiredClearance)
	t.Run("missing clearance record rejected", runE4dApprovalRejectsMissingClearance)
}

func runE4dApprovalRejectsRegressedGate(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000973", "Cora", "Cedar")
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4D-3A")
	if clearance := e4cClearance(t, fx, statusReq.Reference); clearance.ClosureBlocked {
		t.Fatalf("clearance before regression = %+v, want cleared", clearance)
	}
	fx.open.SeedOpenCase(OpenCase{
		Reference: "audit-e4d-stale", TaxType: "vat", Kind: "audit", State: "open",
	})
	err := e4cAttemptApproval(t, fx, statusReq.Reference)
	e4dAssertBlockedConflict(t, err, "approval after gate regression")
	e4dAssertStillActiveWithoutArtifacts(t, fx, "status after stale clearance refusal")
}

func runE4dApprovalRejectsExpiredClearance(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000974", "Dax", "Dune")
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4D-3B")
	fx.clock.Set(time.Date(2026, 6, 19, 12, 0, 0, 0, time.UTC))
	err := e4cAttemptApproval(t, fx, statusReq.Reference)
	var blocked *DeregistrationClearanceBlockedError
	if !errors.As(err, &blocked) || !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("approval with expired clearance snapshot = %v, want blocked conflict", err)
	}
	if len(blocked.Blocking) != 1 || blocked.Blocking[0] != DeregistrationReasonClearanceStale {
		t.Fatalf("expired clearance blocking = %+v, want stale", blocked.Blocking)
	}
	if got := scalarString(t, fx.s.store, `SELECT status FROM taxpayer WHERE tin = $1`,
		fx.app.Taxpayer.TIN); got != TaxpayerStatusActive {
		t.Fatalf("status after expired clearance refusal = %q, want active", got)
	}
	e4dAssertNoTerminalArtifacts(t, fx, fx.app.TaxpayerRef)

	// Accounting's feed for the new day and a current daily recheck clear the
	// expiry and allow independent approval.
	refreshBalances(t, fx.s, fx.vat.Reference)
	e4cRunDaily(t, fx, "req-e4d-daily-refresh")
	view, err := fx.s.svc.ApproveTaxpayerStatus(t.Context(), e4bChecker, "req-e4d-after-refresh",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Reason: stringPtr("cleared after daily recheck")})
	if err != nil || view.Status != TaxpayerStatusDeregistered {
		t.Fatalf("approval after daily refresh = %+v/%v", view, err)
	}
}

func runE4dApprovalRejectsMissingClearance(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000975", "Elin", "Elm")
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4D-3C")
	if _, err := fx.s.store.Exec(t.Context(),
		`DELETE FROM deregistration_clearance WHERE case_ref = $1`, statusReq.Reference); err != nil {
		t.Fatalf("remove clearance snapshot: %v", err)
	}
	err := e4cAttemptApproval(t, fx, statusReq.Reference)
	e4dAssertBlockedConflict(t, err, "approval without clearance")
	e4dAssertNoTerminalArtifacts(t, fx, fx.app.TaxpayerRef)
}

func e4dAssertBlockedConflict(t *testing.T, err error, message string) {
	t.Helper()
	var blocked *DeregistrationClearanceBlockedError
	if !errors.As(err, &blocked) || !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("%s = %v, want blocked conflict", message, err)
	}
}

func e4dAssertStillActiveWithoutArtifacts(t *testing.T, fx *e4cFixture, message string) {
	t.Helper()
	if got := scalarString(t, fx.s.store, `SELECT status FROM taxpayer WHERE tin = $1`,
		fx.app.Taxpayer.TIN); got != TaxpayerStatusActive {
		t.Fatalf("%s = %q, want active", message, got)
	}
	e4dAssertNoTerminalArtifacts(t, fx, fx.app.TaxpayerRef)
}

func TestE4dRepeatApprovalDoesNotDuplicateTerminalEffects(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000976", "Fira", "Fir")
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4D-4")
	if _, err := fx.s.svc.ApproveTaxpayerStatus(t.Context(), e4bChecker, "req-e4d-repeat-first",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Reason: stringPtr("first approval")}); err != nil {
		t.Fatalf("first approval: %v", err)
	}
	replay, err := fx.s.svc.ApproveTaxpayerStatus(t.Context(), e4bChecker, "req-e4d-repeat-second",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Reason: stringPtr("repeat approval")})
	if err != nil || replay.Status != TaxpayerStatusDeregistered {
		t.Fatalf("repeat approval = %+v/%v", replay, err)
	}
	if _, err := fx.s.svc.RejectTaxpayerStatus(t.Context(), e4bChecker, "req-e4d-repeat-reject",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Reason: stringPtr("late rejection")}); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("late rejection = %v, want conflict", err)
	}
	if got := e4dEventCount(t, fx, outbox.ActionDeregistrationNotice); got != 1 {
		t.Fatalf("formal notices after repeat = %d, want 1", got)
	}
	if got := e4dEventCount(t, fx, outbox.ActionDeregistrationCertificate); got != 1 {
		t.Fatalf("certificates after repeat = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.app.TaxpayerRef, ActionTaxpayerDeregistered); got != 1 {
		t.Fatalf("terminal history rows after repeat = %d, want 1", got)
	}
}

func TestE4dConcurrentApprovalsPreserveSingleTerminalTransition(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000977", "Gara", "Grove")
	e4dSeedCredentials(t, fx, fx.app.TaxpayerRef)
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4D-5")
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
			_, err := fx.s.svc.ApproveTaxpayerStatus(context.Background(), actor,
				fmt.Sprintf("req-e4d-concurrent-%d", index), fx.app.Taxpayer.TIN,
				statusReq.Reference, TypeStatusDecisionRequest{
					Revision: stringInt(1), Reason: stringPtr("concurrent approval"),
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
	if got := scalarString(t, fx.s.store, `SELECT status FROM taxpayer WHERE tin = $1`,
		fx.app.Taxpayer.TIN); got != TaxpayerStatusDeregistered {
		t.Fatalf("status after concurrent approvals = %q", got)
	}
	if got := e4dEventCount(t, fx, outbox.ActionDeregistrationNotice); got != 1 {
		t.Fatalf("formal notices after concurrent approvals = %d, want 1", got)
	}
	if got := e4dEventCount(t, fx, outbox.ActionDeregistrationCertificate); got != 1 {
		t.Fatalf("certificates after concurrent approvals = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.app.TaxpayerRef, ActionTaxpayerDeregistered); got != 1 {
		t.Fatalf("terminal history rows after concurrent approvals = %d, want 1", got)
	}
	credentials, err := credential.ListByTaxpayer(t.Context(), fx.s.store, fx.app.TaxpayerRef)
	if err != nil {
		t.Fatalf("list credentials after concurrent approvals: %v", err)
	}
	for _, item := range credentials {
		if item.Status != credential.StatusInvalid || item.InvalidationEffectiveDate != "2026-06-18" {
			t.Fatalf("credential after concurrent approvals = %+v", item)
		}
	}
}

func TestE4dCase3ReadOnlyRetentionAndAuditorLookupAfterNineYears(t *testing.T) {
	t.Parallel()
	fx := newE4cFixture(t, "000000978", "Hera", "Hazel")
	fx.s.svc.pack.Deregistration.RetentionYears = 10
	statusReq := e4cProposeDeregistration(t, fx, "CESS-E4D-6")
	if _, err := fx.s.svc.ApproveTaxpayerStatus(t.Context(), e4bChecker, "req-e4d-retention",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Reason: stringPtr("retention closure")}); err != nil {
		t.Fatalf("approve for retention: %v", err)
	}

	// Nine years after the 18 June effective date the archive is still present.
	fx.clock.Set(time.Date(2035, 6, 18, 12, 0, 0, 0, time.UTC))
	view := e4dAssertArchivedAuditorStatusView(t, fx)
	e4dAssertAuditorLookup(t, fx, len(view.History))
	e4dAssertTerminalAndHistoryImmutable(t, fx, statusReq.Reference)
}

func e4dAssertArchivedAuditorStatusView(t *testing.T, fx *e4cFixture) TaxpayerStatusView {
	t.Helper()
	statusRec := fx.s.request(t, tokenAuditorA, http.MethodGet, taxpayerStatusPath(fx.app.Taxpayer.TIN), "", "")
	assertStatus(t, statusRec, http.StatusOK)
	view := decodeTaxpayerStatusView(t, statusRec)
	if view.Status != TaxpayerStatusDeregistered || view.EffectiveDate != "2026-06-18" ||
		view.TerminalEventDate != "2026-06-18" || !view.Archived || !view.ReadOnly {
		t.Fatalf("auditor status view after 9 years = %+v", view)
	}
	if view.RetentionYears != 10 || view.RetentionUntil != "2036-06-18" {
		t.Fatalf("auditor retention metadata = %+v", view)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1`, fx.app.TaxpayerRef); got != int64(len(view.History)) {
		t.Fatalf("auditor history length = %d, DB has %d", len(view.History), got)
	}
	foundTerminal := false
	for _, entry := range view.History {
		if entry.Action == ActionTaxpayerDeregistered {
			foundTerminal = true
			if entry.Metadata["effective_date"] != "2026-06-18" ||
				entry.Metadata["retention_until"] != "2036-06-18" {
				t.Fatalf("terminal history metadata after 9 years = %+v", entry.Metadata)
			}
		}
	}
	if !foundTerminal {
		t.Fatalf("auditor history missing terminal deregistration: %+v", view.History)
	}
	return view
}

func e4dAssertAuditorLookup(t *testing.T, fx *e4cFixture, historyLength int) {
	t.Helper()
	lookupRec := fx.s.request(t, tokenAuditorA, http.MethodGet,
		"/api/v1/taxpayers/"+fx.app.Taxpayer.TIN, "", "")
	assertStatus(t, lookupRec, http.StatusOK)
	lookup := decodeView(t, lookupRec)
	if lookup.Taxpayer.Status != TaxpayerStatusDeregistered ||
		lookup.EffectiveDate != "2026-06-18" || lookup.TerminalEventDate != "2026-06-18" ||
		!lookup.Archived || !lookup.ReadOnly || lookup.RetentionYears != 10 ||
		lookup.RetentionUntil != "2036-06-18" || len(lookup.History) != historyLength {
		t.Fatalf("auditor TIN lookup after 9 years = %+v", lookup)
	}
}

func e4dAssertTerminalAndHistoryImmutable(t *testing.T, fx *e4cFixture, statusRequestRef string) {
	t.Helper()
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM taxpayer WHERE tin = $1 AND status = $2`,
		fx.app.Taxpayer.TIN, TaxpayerStatusDeregistered); got != 1 {
		t.Fatalf("terminal record count after 9 years = %d, want 1", got)
	}
	if _, err := fx.s.store.Exec(t.Context(),
		`UPDATE taxpayer SET retention_until = NULL WHERE tin = $1`, fx.app.Taxpayer.TIN); err == nil {
		t.Fatal("terminal taxpayer was mutable after 9 years")
	}
	if _, err := fx.s.store.Exec(t.Context(),
		`DELETE FROM history_record WHERE target = $1`, fx.app.TaxpayerRef); err == nil {
		t.Fatal("terminal history was mutable after 9 years")
	}
	if _, err := fx.s.store.Exec(t.Context(),
		`UPDATE taxpayer_status_request SET decision_reason = 'tampered' WHERE reference = $1`,
		statusRequestRef); err == nil {
		t.Fatal("terminal status request was mutable after 9 years")
	}
}
