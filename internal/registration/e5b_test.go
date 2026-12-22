package registration

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

var (
	e5bSupervisorB = auth.Principal{
		ID:      domain.PrincipalID("principal-supervisor-b"),
		Roles:   []auth.Role{auth.RoleSupervisor},
		Office:  auth.Office("B"),
		Offices: []auth.Office{"B"},
	}
	e5bOfficeC = auth.Principal{
		ID:      domain.PrincipalID("principal-maker-c"),
		Roles:   []auth.Role{auth.RoleMaker},
		Office:  auth.Office("C"),
		Offices: []auth.Office{"C"},
	}
)

type e5bFixture struct {
	s         *testServer
	app       Application
	open      *LocalOpenCasesAdapter
	filing    *LocalSuspensionFilingAdapter
	transfer  TransferCase
	taxpayer  string
	tin       string
	requestID string
}

func newE5bFixture(t *testing.T) *e5bFixture {
	t.Helper()
	open := NewLocalOpenCasesAdapter()
	filing := NewLocalSuspensionFilingAdapter()
	s := newTestServerWith(t, WithOpenCasesPort(open), WithSuspensionFilingPort(filing))
	app := approveIndividual(t, s)
	transfer, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner),
		"req-e5b-open", app.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatalf("RequestRelocation: %v", err)
	}
	if transfer.State != TransferStatePending || transfer.FromOffice != "A" || transfer.ToOffice != "B" {
		t.Fatalf("opened transfer = %+v, want pending A -> B", transfer)
	}
	return &e5bFixture{
		s: s, app: app, open: open, filing: filing, transfer: transfer,
		taxpayer: app.TaxpayerRef, tin: app.Taxpayer.TIN, requestID: "req-e5b-open",
	}
}

func (f *e5bFixture) approveWith(t *testing.T, actor auth.Principal, requestID string) (TransferCase, error) {
	t.Helper()
	return f.s.svc.ApproveTransfer(t.Context(), actor, requestID, f.transfer.Reference)
}

func (f *e5bFixture) transferState(t *testing.T) string {
	t.Helper()
	return scalarString(t, f.s.store, `SELECT state FROM transfer_case WHERE reference = $1`, f.transfer.Reference)
}

func (f *e5bFixture) acceptanceTaskCount(t *testing.T) int64 {
	t.Helper()
	return scalarInt(t, f.s.store,
		`SELECT count(*) FROM transfer_acceptance_task WHERE transfer = $1`, f.transfer.Reference)
}

func (f *e5bFixture) grantCount(t *testing.T) int64 {
	t.Helper()
	return scalarInt(t, f.s.store,
		`SELECT count(*) FROM transfer_dossier_grant WHERE transfer = $1`, f.transfer.Reference)
}

func (f *e5bFixture) bCanReadDossier(t *testing.T) error {
	t.Helper()
	_, err := f.s.svc.LookupByTIN(t.Context(), testPrincipal(t, tokenMakerB), "req-b-read", f.tin)
	return err
}

func TestE5bCase1OpenCaseBlocksApprovalAndKeepsBOut(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	fx.open.SeedOpenCase(OpenCase{Reference: "audit-case-1", TaxType: "vat", Kind: "audit", State: "open"})

	_, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "req-e5b-approve")
	var blocked *TransferBlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("approval error = %v, want TransferBlockedError", err)
	}
	if len(blocked.OpenCases) != 1 || blocked.OpenCases[0] != "audit-case-1" || len(blocked.UnpostedReturns) != 0 {
		t.Fatalf("blockers = %+v, want only audit-case-1 open case", blocked)
	}
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("blocked error = %v, want conflict", err)
	}
	if got := fx.transferState(t); got != TransferStatePending {
		t.Fatalf("state after blocked approval = %q, want pending", got)
	}
	if got := fx.acceptanceTaskCount(t); got != 0 {
		t.Fatalf("acceptance tasks after blocked approval = %d, want 0", got)
	}
	if got := fx.grantCount(t); got != 0 {
		t.Fatalf("grants after blocked approval = %d, want 0", got)
	}
	if err := fx.bCanReadDossier(t); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("office B read after blocked approval = %v, want not found", err)
	}
}

func TestE5bCase2UnpostedReturnBlocksApprovalAndKeepsBOut(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	fx.filing.SeedUnpostedReturn(fx.taxpayer, "vat", UnpostedReturn{
		Obligation: "vat-2026-11", TaxType: "vat", UnpostedAt: fixedInstant,
	})

	_, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "req-e5b-approve")
	var blocked *TransferBlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("approval error = %v, want TransferBlockedError", err)
	}
	if len(blocked.OpenCases) != 0 || len(blocked.UnpostedReturns) != 1 || blocked.UnpostedReturns[0] != "vat-2026-11" {
		t.Fatalf("blockers = %+v, want only vat-2026-11 unposted return", blocked)
	}
	if got := fx.transferState(t); got != TransferStatePending {
		t.Fatalf("state after blocked approval = %q, want pending", got)
	}
	if got := fx.acceptanceTaskCount(t); got != 0 {
		t.Fatalf("acceptance tasks after blocked approval = %d, want 0", got)
	}
	if err := fx.bCanReadDossier(t); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("office B read after blocked approval = %v, want not found", err)
	}
}

func TestE5bCase3BothBlockersReported(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	fx.open.SeedOpenCase(OpenCase{Reference: "objection-case-2", TaxType: "paye", Kind: "objection", State: "open"})
	fx.filing.SeedUnpostedReturn(fx.taxpayer, "vat", UnpostedReturn{
		Obligation: "vat-2026-12", TaxType: "vat", UnpostedAt: fixedInstant,
	})

	_, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "req-e5b-approve")
	var blocked *TransferBlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("approval error = %v, want TransferBlockedError", err)
	}
	if len(blocked.OpenCases) != 1 || len(blocked.UnpostedReturns) != 1 {
		t.Fatalf("blockers = %+v, want both open case and unposted return", blocked)
	}
	msg := err.Error()
	for _, want := range []string{SuspensionCheckOpenCases, SuspensionCheckUnpostedReturns} {
		if !strings.Contains(msg, want) {
			t.Fatalf("blocked error %q does not identify blocker %q", msg, want)
		}
	}
	if got := fx.transferState(t); got != TransferStatePending {
		t.Fatalf("state after blocked approval = %q, want pending", got)
	}
}

func TestE5bCase4ClearedIndependentSupervisorHandsOverDossier(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	approved, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "req-e5b-approve")
	if err != nil {
		t.Fatalf("ApproveTransfer: %v", err)
	}
	assertHandoverApplied(t, fx, approved)
	assertHandoverQueueAndAccess(t, fx, approved)
}

func assertHandoverApplied(t *testing.T, fx *e5bFixture, approved TransferCase) {
	t.Helper()
	if approved.State != TransferStateTransferred || approved.ApprovedBy != "principal-supervisor-a" ||
		approved.ApprovedAt == nil || approved.Revision != 2 {
		t.Fatalf("approved transfer = %+v", approved)
	}
	if got := fx.transferState(t); got != TransferStateTransferred {
		t.Fatalf("state after approval = %q, want transferred", got)
	}
	if len(approved.EvidenceReferences) == 0 || !containsEvidence(approved.EvidenceReferences, "PROOF12345") {
		t.Fatalf("evidence references at handover = %v, want PROOF12345", approved.EvidenceReferences)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.transfer.Reference, ActionTransferHandedOver); got != 1 {
		t.Fatalf("handover history rows = %d, want 1", got)
	}
	if got := fx.acceptanceTaskCount(t); got != 1 {
		t.Fatalf("acceptance tasks = %d, want 1", got)
	}
	if got := fx.grantCount(t); got != 1 {
		t.Fatalf("dossier grants = %d, want 1", got)
	}
}

func assertHandoverQueueAndAccess(t *testing.T, fx *e5bFixture, approved TransferCase) {
	t.Helper()
	assertAcceptanceQueueForB(t, fx, approved)
	assertOfficeDoesNotSeeQueue(t, fx, tokenCheckerA, "req-a-queue")
	assertBReadsEvidence(t, fx, approved)
	if got := scalarString(t, fx.s.store, `SELECT office FROM party WHERE reference = $1`, fx.app.Party); got != "A" {
		t.Fatalf("home office after handover = %q, want A (final acceptance is out of scope)", got)
	}
}

func assertAcceptanceQueueForB(t *testing.T, fx *e5bFixture, approved TransferCase) {
	t.Helper()
	tasks, err := fx.s.svc.ListTransferAcceptanceTasks(t.Context(), testPrincipal(t, tokenCheckerB), "req-b-queue")
	if err != nil {
		t.Fatalf("ListTransferAcceptanceTasks for B: %v", err)
	}
	if !singleAcceptanceTask(tasks, fx.transfer.Reference, approved.EvidenceReferences) {
		t.Fatalf("acceptance tasks for B = %+v", tasks)
	}
}

func singleAcceptanceTask(tasks []TransferAcceptanceTask, transfer string, evidence []string) bool {
	if len(tasks) != 1 {
		return false
	}
	task := tasks[0]
	if task.Transfer != transfer || task.Office != "B" || task.State != TransferAcceptanceStatePending {
		return false
	}
	if len(task.EvidenceReferences) != len(evidence) {
		return false
	}
	for _, ref := range evidence {
		if !containsEvidence(task.EvidenceReferences, ref) {
			return false
		}
	}
	return true
}

func assertOfficeDoesNotSeeQueue(t *testing.T, fx *e5bFixture, token, requestID string) {
	t.Helper()
	tasks, err := fx.s.svc.ListTransferAcceptanceTasks(t.Context(), testPrincipal(t, token), requestID)
	if err != nil {
		t.Fatalf("ListTransferAcceptanceTasks for %s: %v", token, err)
	}
	if len(tasks) != 0 {
		t.Fatalf("acceptance tasks for %s = %+v, want none", token, tasks)
	}
}

func assertBReadsEvidence(t *testing.T, fx *e5bFixture, approved TransferCase) {
	t.Helper()
	view, err := fx.s.svc.LookupByTIN(t.Context(), testPrincipal(t, tokenMakerB), "req-b-read", fx.tin)
	if err != nil {
		t.Fatalf("office B scoped dossier read after transfer: %v", err)
	}
	if view.Party != fx.app.Party || view.Profile.Evidence == nil ||
		view.Profile.Evidence.Reference == nil || *view.Profile.Evidence.Reference != "PROOF12345" {
		t.Fatalf("office B dossier view = %+v, want evidence PROOF12345", view)
	}
	if len(approved.EvidenceReferences) == 0 {
		t.Fatal("handover approved no evidence references")
	}
}

func TestE5bCase5RequesterCannotApproveOwnTransfer(t *testing.T) {
	t.Parallel()
	requester := auth.Principal{
		ID:      domain.PrincipalID("principal-supervisor-a"),
		Roles:   []auth.Role{auth.RoleSupervisor, auth.RoleMaker},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
	s := newTestServer(t)
	app := approveIndividual(t, s)
	selfTransfer, err := s.svc.RequestRelocation(t.Context(), requester, "req-e5b-self-open",
		app.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatalf("request relocation by requester: %v", err)
	}
	_, err = s.svc.ApproveTransfer(t.Context(), requester, "req-e5b-self-approve", selfTransfer.Reference)
	if !errors.Is(err, ErrTransferSelfApproval) {
		t.Fatalf("self approval error = %v, want ErrTransferSelfApproval", err)
	}
	if !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("self approval error = %v, want forbidden", err)
	}
	if got := scalarString(t, s.store, `SELECT state FROM transfer_case WHERE reference = $1`, selfTransfer.Reference); got != TransferStatePending {
		t.Fatalf("state after self approval = %q, want pending", got)
	}
}

func TestE5bCase6WrongOfficeAndNonSupervisorRejected(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	if _, err := fx.approveWith(t, e5bSupervisorB, "req-e5b-b"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("receiving-office supervisor approval = %v, want not found", err)
	}
	if _, err := fx.approveWith(t, testPrincipal(t, tokenMakerA), "req-e5b-maker"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("non-supervisor approval = %v, want forbidden", err)
	}
	if _, err := fx.approveWith(t, testPrincipal(t, tokenCheckerA), "req-e5b-checker"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("checker approval = %v, want forbidden", err)
	}
	if got := fx.transferState(t); got != TransferStatePending {
		t.Fatalf("state after rejected approvals = %q, want pending", got)
	}
	if got := fx.acceptanceTaskCount(t); got != 0 {
		t.Fatalf("acceptance tasks after rejected approvals = %d, want 0", got)
	}
}

func TestE5bCase7RepeatApprovalRejectedWithoutSecondTask(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	if _, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "req-e5b-approve"); err != nil {
		t.Fatalf("first approval: %v", err)
	}
	_, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "req-e5b-approve-again")
	var stateErr *TransferStateError
	if !errors.As(err, &stateErr) {
		t.Fatalf("repeat approval error = %v, want TransferStateError", err)
	}
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("repeat approval error = %v, want conflict", err)
	}
	if got := fx.acceptanceTaskCount(t); got != 1 {
		t.Fatalf("acceptance tasks after repeat approval = %d, want 1", got)
	}
	if got := fx.grantCount(t); got != 1 {
		t.Fatalf("grants after repeat approval = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.transfer.Reference, ActionTransferHandedOver); got != 1 {
		t.Fatalf("handover history rows after repeat = %d, want 1", got)
	}
}

func TestE5bCase8ClearanceFlipAllowsHandoverOnce(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	fx.open.SeedOpenCase(OpenCase{Reference: "audit-case-flip", TaxType: "vat", Kind: "audit", State: "open"})
	fx.filing.SeedUnpostedReturn(fx.taxpayer, "vat", UnpostedReturn{
		Obligation: "vat-flip", TaxType: "vat", UnpostedAt: fixedInstant,
	})
	if _, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "req-e5b-blocked"); err == nil {
		t.Fatal("blocked approval = nil, want error")
	}
	if got := fx.transferState(t); got != TransferStatePending {
		t.Fatalf("state after blocked attempt = %q, want pending", got)
	}

	fx.open.CloseOpenCase("vat", "audit-case-flip")
	fx.filing.MarkPosted(fx.taxpayer, "vat", "vat-flip")
	approved, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "req-e5b-approve")
	if err != nil {
		t.Fatalf("approval after clearance cleared: %v", err)
	}
	if approved.State != TransferStateTransferred {
		t.Fatalf("approved state = %q, want transferred", approved.State)
	}
	if got := fx.acceptanceTaskCount(t); got != 1 {
		t.Fatalf("acceptance tasks after flipped clearance = %d, want 1", got)
	}
	if _, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "req-e5b-again"); err == nil {
		t.Fatal("second approval after handover = nil, want error")
	}
	if got := fx.acceptanceTaskCount(t); got != 1 {
		t.Fatalf("acceptance tasks after second approval = %d, want 1", got)
	}
}

func TestE5bCase9NoEvidenceReferencesStillCreatesTask(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	e5aExec(t, fx.s, `UPDATE party_profile_version SET profile = profile #- '{evidence}' WHERE party = $1`, fx.app.Party)
	e5aExec(t, fx.s, `DELETE FROM verification_check
WHERE application IN (
    SELECT reference FROM party_application WHERE party_ref = $1 OR reference = $2
)`, fx.app.Party, fx.app.Reference)

	approved, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "req-e5b-approve")
	if err != nil {
		t.Fatalf("approval without evidence: %v", err)
	}
	if approved.State != TransferStateTransferred || approved.EvidenceReferences == nil ||
		len(approved.EvidenceReferences) != 0 {
		t.Fatalf("approved transfer evidence = %+v, want empty non-nil set", approved.EvidenceReferences)
	}
	if got := fx.acceptanceTaskCount(t); got != 1 {
		t.Fatalf("acceptance tasks without evidence = %d, want 1", got)
	}
	tasks, err := fx.s.svc.ListTransferAcceptanceTasks(t.Context(), testPrincipal(t, tokenCheckerB), "req-b-queue")
	if err != nil {
		t.Fatalf("ListTransferAcceptanceTasks: %v", err)
	}
	if len(tasks) != 1 || tasks[0].EvidenceReferences == nil || len(tasks[0].EvidenceReferences) != 0 {
		t.Fatalf("acceptance task without evidence = %+v, want empty non-nil set", tasks)
	}
}

func TestE5bCase10AccessBoundaryBeforeAndAfterTransfer(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	makerB := testPrincipal(t, tokenMakerB)
	checkerB := testPrincipal(t, tokenCheckerB)

	if _, err := fx.s.svc.LookupByTIN(t.Context(), makerB, "req-b-before", fx.tin); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("B dossier read before transfer = %v, want not found", err)
	}
	if _, err := fx.s.svc.ListTypeRegistrations(t.Context(), makerB, "req-b-before", fx.tin); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("B tax type read before transfer = %v, want not found", err)
	}
	if _, err := fx.s.svc.CurrentSegmentation(t.Context(), makerB, "req-b-before", fx.tin); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("B segmentation read before transfer = %v, want not found", err)
	}
	if _, err := fx.s.svc.ListTransferCases(t.Context(), makerB, fx.tin); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("B transfer read before transfer = %v, want not found", err)
	}

	if _, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "req-e5b-approve"); err != nil {
		t.Fatalf("ApproveTransfer: %v", err)
	}

	view, err := fx.s.svc.LookupByTIN(t.Context(), makerB, "req-b-after", fx.tin)
	if err != nil {
		t.Fatalf("B dossier read after transfer: %v", err)
	}
	if view.Profile.Evidence == nil || view.Profile.Evidence.Reference == nil ||
		*view.Profile.Evidence.Reference != "PROOF12345" {
		t.Fatalf("B evidence after transfer = %+v, want PROOF12345", view.Profile.Evidence)
	}
	if _, err := fx.s.svc.ListTypeRegistrations(t.Context(), makerB, "req-b-after", fx.tin); err != nil {
		t.Fatalf("B tax type read after transfer: %v", err)
	}
	if _, err := fx.s.svc.CurrentSegmentation(t.Context(), makerB, "req-b-after", fx.tin); err != nil {
		t.Fatalf("B segmentation read after transfer: %v", err)
	}
	if _, err := fx.s.svc.ListTransferCases(t.Context(), makerB, fx.tin); err != nil {
		t.Fatalf("B transfer read after transfer: %v", err)
	}
	if _, err := fx.s.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenMakerA), fx.tin); err != nil {
		t.Fatalf("A transfer read after transfer: %v", err)
	}
	if _, err := fx.s.svc.LookupByTIN(t.Context(), checkerB, "req-checker-b", fx.tin); err != nil {
		t.Fatalf("B checker dossier read after transfer: %v", err)
	}

	if _, err := fx.s.svc.LookupByTIN(t.Context(), e5bOfficeC, "req-c-read", fx.tin); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("office C dossier read after transfer = %v, want forbidden", err)
	}
	if _, err := fx.s.svc.ListTypeRegistrations(t.Context(), e5bOfficeC, "req-c-types", fx.tin); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("office C tax type read after transfer = %v, want forbidden", err)
	}
}

func TestE5bCase11ConcurrentApprovalsOneSuccessOneTask(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	supervisor := testPrincipal(t, tokenSupervisor)

	type outcome struct {
		err error
		tc  TransferCase
	}
	results := make(chan outcome, 2)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			tc, err := fx.s.svc.ApproveTransfer(context.Background(), supervisor,
				"req-e5b-concurrent", fx.transfer.Reference)
			results <- outcome{tc: tc, err: err}
		}()
	}
	close(start)
	wg.Wait()
	close(results)

	var success, conflicts int
	for result := range results {
		switch {
		case result.err == nil:
			success++
			if result.tc.State != TransferStateTransferred {
				t.Errorf("successful concurrent approval state = %q", result.tc.State)
			}
		case errors.Is(result.err, ErrTransferState):
			conflicts++
		default:
			t.Errorf("unexpected concurrent approval error = %v", result.err)
		}
	}
	if success != 1 || conflicts != 1 {
		t.Fatalf("concurrent outcomes = %d success, %d conflicts; want 1 and 1", success, conflicts)
	}
	if got := fx.acceptanceTaskCount(t); got != 1 {
		t.Fatalf("acceptance tasks after concurrent approvals = %d, want 1", got)
	}
	if got := fx.grantCount(t); got != 1 {
		t.Fatalf("grants after concurrent approvals = %d, want 1", got)
	}
}

func TestE5bTransferBlockedErrorRenderingAndNotFound(t *testing.T) {
	t.Parallel()
	var empty TransferBlockedError
	if empty.Error() == "" || !errors.Is(&empty, ErrTransferBlocked) {
		t.Fatalf("empty blocked error = %v", empty.Error())
	}
	both := &TransferBlockedError{OpenCases: []string{"c"}, UnpostedReturns: []string{"r"}}
	if !strings.Contains(both.Error(), SuspensionCheckOpenCases) ||
		!strings.Contains(both.Error(), SuspensionCheckUnpostedReturns) {
		t.Fatalf("both blocker message = %q", both.Error())
	}
	stateErr := &TransferStateError{Reference: "transfer-x", State: TransferStateTransferred}
	if stateErr.Error() == "" || !errors.Is(stateErr, ErrTransferState) || !errors.Is(stateErr, domain.ErrConflict) {
		t.Fatalf("state error = %v", stateErr)
	}

	fx := newE5bFixture(t)
	if _, err := fx.s.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor),
		"req-e5b-missing", "transfer-missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("approve missing transfer = %v, want not found", err)
	}
	// Unscoped and unauthenticated approval attempts are forbidden.
	if _, err := fx.approveWith(t, auth.Principal{}, "req-e5b-anon"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous approval = %v, want forbidden", err)
	}
	if _, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "req-e5b-ok"); err != nil {
		t.Fatalf("fixture approval: %v", err)
	}
	if _, err := fx.approveWith(t, e5bSupervisorB, "req-e5b-b-repeat"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("B approval on transferred case = %v, want not found", err)
	}
}
