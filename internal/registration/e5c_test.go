package registration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
)

func e5cFixture(t *testing.T) (*e5bFixture, TransferCase) {
	t.Helper()
	fx := newE5bFixture(t)
	_, err := fx.s.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor),
		"req-e5c-handover", fx.transfer.Reference)
	if err != nil {
		t.Fatalf("ApproveTransfer: %v", err)
	}
	c, err := fx.s.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenOwner), fx.tin)
	if err != nil || len(c.Cases) != 1 {
		t.Fatalf("list transfer after handover = %+v, %v", c, err)
	}
	return fx, c.Cases[0]
}

func e5cAcceptPath(reference string) string {
	return "/api/v1/transfers/" + reference + "/accept"
}

// E5c case 1: Given a handover from A to B, when a supervisor in A tries to
// accept it, then the request fails and status stays Transferred.
func TestE5cCase1SendingSupervisorCannotAcceptTransfer(t *testing.T) {
	t.Parallel()
	fx, transfer := e5cFixture(t)
	rec := fx.s.request(t, tokenSupervisor, http.MethodPost, e5cAcceptPath(transfer.Reference), "", "req-e5c-1")
	assertStatus(t, rec, http.StatusNotFound)
	if got := fx.transferState(t); got != TransferStateTransferred {
		t.Fatalf("transfer state after sending office acceptance = %q, want transferred", got)
	}
	if got := scalarString(t, fx.s.store, `SELECT office FROM party WHERE reference = $1`, fx.app.Party); got != "A" {
		t.Fatalf("home office after refused acceptance = %q, want A", got)
	}
	if got := fx.acceptanceTaskCount(t); got != 1 {
		t.Fatalf("acceptance tasks after refused acceptance = %d, want 1", got)
	}
	if got := transferReservationCount(t, fx.s, fx.taxpayer); got != 1 {
		t.Fatalf("reservation after refused acceptance = %d, want 1", got)
	}
}

// E5c case 2: Given a changed address, when B accepts twice with the same key,
// then the taxpayer is Active in B with 1 replacement request and both office
// decisions in history.
func TestE5cCase2ReceivingOfficeAcceptsIdempotentlyWithCertificateReplacement(t *testing.T) {
	t.Parallel()
	fx, transfer := e5cFixture(t)
	first := fx.s.request(t, tokenSupervisorB, http.MethodPost, e5cAcceptPath(transfer.Reference), "", "req-e5c-2")
	if first.Code != http.StatusOK {
		_, directErr := fx.s.svc.AcceptTransfer(t.Context(), testPrincipal(t, tokenSupervisorB), "req-e5c-2", transfer.Reference)
		t.Fatalf("first acceptance status = %d, direct service error = %v", first.Code, directErr)
	}
	assertStatus(t, first, http.StatusOK)
	second := fx.s.request(t, tokenSupervisorB, http.MethodPost, e5cAcceptPath(transfer.Reference), "", "req-e5c-2")
	assertStatus(t, second, http.StatusOK)

	var accepted TransferCase
	if err := json.NewDecoder(first.Body).Decode(&accepted); err != nil {
		t.Fatalf("decode acceptance: %v", err)
	}
	if accepted.State != TransferStateAccepted {
		t.Fatalf("accepted transfer state = %q, want accepted", accepted.State)
	}
	if got := scalarString(t, fx.s.store, `SELECT office FROM party WHERE reference = $1`, fx.app.Party); got != "B" {
		t.Fatalf("home office after acceptance = %q, want B", got)
	}
	if got := scalarString(t, fx.s.store, `SELECT status FROM taxpayer WHERE reference = $1`, fx.taxpayer); got != TaxpayerStatusActive {
		t.Fatalf("taxpayer status after acceptance = %q, want active", got)
	}
	if got := transferReservationCount(t, fx.s, fx.taxpayer); got != 0 {
		t.Fatalf("reservations after acceptance = %d, want 0", got)
	}
	requests, err := outbound.ListByKind(t.Context(), fx.s.store, outbound.KindCertificateReplacement)
	if err != nil {
		t.Fatalf("list certificate replacement requests: %v", err)
	}
	if len(requests) != 1 {
		t.Fatalf("certificate replacement requests = %+v, want 1", requests)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		transfer.Reference, ActionTransferHandedOver); got != 1 {
		t.Fatalf("handover history rows = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		transfer.Reference, ActionTransferAccepted); got != 1 {
		t.Fatalf("acceptance history rows = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2 AND metadata->>'from_office' = 'A'`,
		transfer.Reference, ActionTransferAccepted); got != 1 {
		t.Fatalf("prior office decision rows = %d, want 1", got)
	}
}

func e5cRaiseTrigger(t *testing.T, s *testServer, table, event, name string) {
	t.Helper()
	e5aExec(t, s, `CREATE OR REPLACE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'blocked'; END $$`)
	e5aExec(t, s, `CREATE TRIGGER `+name+` BEFORE `+event+` ON `+table+`
FOR EACH ROW EXECUTE FUNCTION `+name+`()`)
}

func e5cSkipUpdateTrigger(t *testing.T, s *testServer) {
	t.Helper()
	e5aExec(t, s, `CREATE OR REPLACE FUNCTION e5c_skip_update() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RETURN NULL; END $$`)
	e5aExec(t, s, `CREATE TRIGGER e5c_skip_update BEFORE UPDATE ON transfer_case
FOR EACH ROW EXECUTE FUNCTION e5c_skip_update()`)
}

func TestE5cAcceptTransferAuthorizationAndStateBranches(t *testing.T) {
	t.Parallel()
	if _, err := (&Service{}).AcceptTransfer(t.Context(), auth.Principal{}, "req-nil-store", "transfer-x"); err == nil {
		t.Fatal("accept with nil store = nil, want error")
	}

	// A pending transfer cannot be accepted and an unknown reference is not found.
	pending := newE5bFixture(t)
	if _, err := pending.s.svc.AcceptTransfer(t.Context(), testPrincipal(t, tokenSupervisorB),
		"req-e5c-pending", pending.transfer.Reference); !errors.Is(err, ErrTransferState) {
		t.Fatalf("accept pending transfer = %v, want transfer state error", err)
	}
	if _, err := pending.s.svc.AcceptTransfer(t.Context(), testPrincipal(t, tokenSupervisorB),
		"req-e5c-missing", "transfer-absent"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("accept missing transfer = %v, want not found", err)
	}

	// A non-supervisor is forbidden and the approver cannot accept its own handover.
	fx, transfer := e5cFixture(t)
	if _, err := fx.s.svc.AcceptTransfer(t.Context(), testPrincipal(t, tokenOwner),
		"req-e5c-owner", transfer.Reference); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("accept by owner = %v, want forbidden", err)
	}
	self := newE5bFixture(t)
	approver := auth.Principal{
		ID:      domain.PrincipalID("principal-supervisor-b"),
		Roles:   []auth.Role{auth.RoleSupervisor},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
	if _, err := self.s.svc.ApproveTransfer(t.Context(), approver, "req-e5c-self-approve",
		self.transfer.Reference); err != nil {
		t.Fatalf("ApproveTransfer: %v", err)
	}
	if _, err := self.s.svc.AcceptTransfer(t.Context(), testPrincipal(t, tokenSupervisorB),
		"req-e5c-self-accept", self.transfer.Reference); !errors.Is(err, ErrTransferSelfApproval) {
		t.Fatalf("self acceptance = %v, want self approval error", err)
	}
}

func TestE5cAcceptTransferBranchesWithoutCertificateReplacement(t *testing.T) {
	t.Parallel()
	// A segment change has no address change, so acceptance queues no certificate.
	s := newTestServer(t)
	app := approveIndividual(t, s)
	c, err := s.svc.ChangeSegment(t.Context(), testPrincipal(t, tokenMakerA), "req-e5c-seg-open",
		app.Taxpayer.TIN, SegmentChangeRequest{Segment: "SEG-NEW", Reason: "rebalance"})
	if err != nil {
		t.Fatalf("ChangeSegment: %v", err)
	}
	if _, err := s.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "req-e5c-seg-approve",
		c.Reference); err != nil {
		t.Fatalf("ApproveTransfer: %v", err)
	}
	acceptor := auth.Principal{
		ID:      domain.PrincipalID("principal-supervisor-accept"),
		Roles:   []auth.Role{auth.RoleSupervisor},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
	if _, err := s.svc.AcceptTransfer(t.Context(), acceptor, "req-e14l-unassigned", c.Reference); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unassigned destination segment: %v", err)
	}
	acceptor.Segments = []string{c.ToSegment}
	accepted, err := s.svc.AcceptTransfer(t.Context(), acceptor, "req-e5c-seg-accept", c.Reference)
	if err != nil || accepted.State != TransferStateAccepted {
		t.Fatalf("segment acceptance = %+v, %v", accepted, err)
	}
	requests, err := outbound.ListByKind(t.Context(), s.store, outbound.KindCertificateReplacement)
	if err != nil || len(requests) != 0 {
		t.Fatalf("certificate requests after segment acceptance = %+v, %v, want none", requests, err)
	}

	// A relocation whose pack prints no certificate fields queues none either.
	base := newTestServer(t)
	pack := *base.pack
	pack.ProfileFollowUp.CertificateFields = nil
	s2 := newTestServerWithPack(t, &pack)
	app2 := approveIndividual(t, s2)
	transfer, err := s2.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5c-nocert-open",
		app2.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatalf("RequestRelocation: %v", err)
	}
	if _, err := s2.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "req-e5c-nocert-approve",
		transfer.Reference); err != nil {
		t.Fatalf("ApproveTransfer: %v", err)
	}
	if _, err := s2.svc.AcceptTransfer(t.Context(), testPrincipal(t, tokenSupervisorB), "req-e5c-nocert-accept",
		transfer.Reference); err != nil {
		t.Fatalf("AcceptTransfer: %v", err)
	}
	requests, err = outbound.ListByKind(t.Context(), s2.store, outbound.KindCertificateReplacement)
	if err != nil || len(requests) != 0 {
		t.Fatalf("certificate requests without pack fields = %+v, %v, want none", requests, err)
	}
}

func TestE5cAcceptTransferStorageFailures(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")

	// Helper functions propagate database errors and missing acceptance tasks.
	e5cAssertAcceptTransferHelperErrors(t, boom)

	t.Run("case update failure", func(t *testing.T) {
		t.Parallel()
		e5cAssertAcceptTransferBlockedError(t, "transfer_case", "UPDATE", "e5c_block_case_update",
			"req-e5c-case-fail", "accept transfer case")
	})
	t.Run("stale case update", func(t *testing.T) {
		t.Parallel()
		fx, transfer := e5cFixture(t)
		e5cSkipUpdateTrigger(t, fx.s)
		if _, err := fx.s.svc.AcceptTransfer(t.Context(), testPrincipal(t, tokenSupervisorB),
			"req-e5c-stale", transfer.Reference); !errors.Is(err, ErrTransferState) {
			t.Fatalf("accept with skipped case update = %v, want transfer state error", err)
		}
	})
	t.Run("transfer load failure", func(t *testing.T) {
		t.Parallel()
		e5cAssertAcceptTransferStorageFailure(t, `ALTER TABLE transfer_case RENAME TO e5c_transfer_case_gone`,
			"req-e5c-load-fail", "accept with missing transfer table = nil, want error")
	})
	t.Run("task missing", func(t *testing.T) {
		t.Parallel()
		fx, transfer := e5cFixture(t)
		e5aExec(t, fx.s, `DELETE FROM transfer_acceptance_task`)
		if _, err := fx.s.svc.AcceptTransfer(t.Context(), testPrincipal(t, tokenSupervisorB),
			"req-e5c-task-missing", transfer.Reference); err == nil ||
			!strings.Contains(err.Error(), "acceptance task missing") {
			t.Fatalf("accept without task = %v, want acceptance task missing error", err)
		}
	})
	t.Run("reservation release failure", func(t *testing.T) {
		t.Parallel()
		e5cAssertAcceptTransferBlockedError(t, "registration_reservation", "DELETE", "e5c_block_reservation_delete",
			"req-e5c-release-fail", "release taxpayer reservation")
	})
	t.Run("party assignment failure", func(t *testing.T) {
		t.Parallel()
		e5cAssertAcceptTransferBlockedError(t, "party", "UPDATE", "e5c_block_party_update",
			"req-e5c-party-fail", "update party assignment")
	})
	t.Run("outbound enqueue failure", func(t *testing.T) {
		t.Parallel()
		e5cAssertAcceptTransferBlockedInsert(t, "outbound_request", "INSERT", "e5c_block_outbound_insert",
			"req-e5c-outbound-fail", "accept with blocked outbound insert = nil, want error")
	})
	t.Run("history write failure", func(t *testing.T) {
		t.Parallel()
		e5cAssertAcceptTransferBlockedInsert(t, "history_record", "INSERT", "e5c_block_history_insert",
			"req-e5c-history-fail", "accept with blocked history insert = nil, want error")
	})
}

func e5cAssertAcceptTransferHelperErrors(t *testing.T, boom error) {
	t.Helper()
	if _, err := updateTransferCaseAccepted(t.Context(), errDBTX{err: boom}, "transfer-x", "actor", fixedInstant, 1); err == nil {
		t.Fatal("updateTransferCaseAccepted error = nil, want error")
	}
	if err := acceptTransferTask(t.Context(), errDBTX{err: boom}, "transfer-x", fixedInstant); err == nil {
		t.Fatal("acceptTransferTask error = nil, want error")
	}
	if err := acceptTransferTask(t.Context(), errDBTX{}, "transfer-x", fixedInstant); err == nil {
		t.Fatal("acceptTransferTask with no rows = nil, want error")
	}
	if err := releaseTaxpayerReservation(t.Context(), errDBTX{err: boom}, "taxpayer-x", "transfer-x"); err == nil {
		t.Fatal("releaseTaxpayerReservation error = nil, want error")
	}
	if err := updatePartyAssignment(t.Context(), errDBTX{err: boom}, "party-x", "B", "SEG", fixedInstant); err == nil {
		t.Fatal("updatePartyAssignment error = nil, want error")
	}
}

func e5cAssertAcceptTransferBlockedError(t *testing.T, table, event, trigger, requestID, wantSubstring string) {
	t.Helper()
	fx, transfer := e5cFixture(t)
	e5cRaiseTrigger(t, fx.s, table, event, trigger)
	if _, err := fx.s.svc.AcceptTransfer(t.Context(), testPrincipal(t, tokenSupervisorB),
		requestID, transfer.Reference); err == nil || !strings.Contains(err.Error(), wantSubstring) {
		t.Fatalf("accept with blocked %s update = %v, want %s error", table, err, wantSubstring)
	}
}

func e5cAssertAcceptTransferBlockedInsert(t *testing.T, table, event, trigger, requestID, message string) {
	t.Helper()
	fx, transfer := e5cFixture(t)
	e5cRaiseTrigger(t, fx.s, table, event, trigger)
	if _, err := fx.s.svc.AcceptTransfer(t.Context(), testPrincipal(t, tokenSupervisorB),
		requestID, transfer.Reference); err == nil {
		t.Fatal(message)
	}
}

func e5cAssertAcceptTransferStorageFailure(t *testing.T, sql, requestID, message string) {
	t.Helper()
	fx, transfer := e5cFixture(t)
	e5aExec(t, fx.s, sql)
	if _, err := fx.s.svc.AcceptTransfer(t.Context(), testPrincipal(t, tokenSupervisorB),
		requestID, transfer.Reference); err == nil {
		t.Fatal(message)
	}
}

type e5cScriptedTx struct {
	pgx.Tx
	rowErr error
}

func (t e5cScriptedTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.NewCommandTag("UPDATE 1"), nil
}

func (t e5cScriptedTx) QueryRow(context.Context, string, ...any) pgx.Row {
	return failingScanner{err: t.rowErr}
}

func TestE5cApplyAcceptancePartyLookupFailures(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	txErr := e5cScriptedTx{rowErr: errors.New("lookup failed")}
	if err := s.svc.applyTransferAcceptanceTx(t.Context(), txErr,
		testPrincipal(t, tokenSupervisorB), "req-e5c-party-lookup", TransferCase{
			Reference: "transfer-x", Taxpayer: "taxpayer-x", Party: "party-x", ToOffice: "B",
		}, fixedInstant); err == nil {
		t.Fatal("apply acceptance with party lookup error = nil, want error")
	}
	txMissing := e5cScriptedTx{rowErr: pgx.ErrNoRows}
	if err := s.svc.applyTransferAcceptanceTx(t.Context(), txMissing,
		testPrincipal(t, tokenSupervisorB), "req-e5c-party-missing", TransferCase{
			Reference: "transfer-x", Taxpayer: "taxpayer-x", Party: "party-x", ToOffice: "B",
		}, fixedInstant); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("apply acceptance with missing party = %v, want not found", err)
	}
}

func TestE5cTransferAcceptanceHandlerBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	h := handler{svc: s.svc}

	rec := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/transfers/acceptance-tasks", nil)
	h.handleTransferAcceptanceTasks(rec, request)
	assertStatus(t, rec, http.StatusMethodNotAllowed)

	rec = httptest.NewRecorder()
	request = httptest.NewRequestWithContext(t.Context(), http.MethodGet,
		"/api/v1/transfers/acceptance-tasks", nil)
	h.handleTransferAcceptanceTasks(rec, request)
	assertStatus(t, rec, http.StatusUnauthorized)

	rec = httptest.NewRecorder()
	request = httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/transfers/transfer-x/accept", nil)
	h.handleAcceptTransfer(rec, request)
	assertStatus(t, rec, http.StatusUnauthorized)

	fx, _ := e5cFixture(t)
	fh := handler{svc: fx.s.svc}
	ctx := auth.WithPrincipal(t.Context(), testPrincipal(t, tokenSupervisorB))
	rec = httptest.NewRecorder()
	request = httptest.NewRequestWithContext(ctx, http.MethodGet,
		"/api/v1/transfers/acceptance-tasks", nil)
	fh.handleTransferAcceptanceTasks(rec, request)
	assertStatus(t, rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), "acceptance-"+fx.transfer.Reference) {
		t.Fatalf("acceptance queue body = %s, want queued task", rec.Body.String())
	}

	e5aExec(t, fx.s, `ALTER TABLE transfer_acceptance_task RENAME TO e5c_acceptance_task_gone`)
	rec = httptest.NewRecorder()
	request = httptest.NewRequestWithContext(ctx, http.MethodGet,
		"/api/v1/transfers/acceptance-tasks", nil)
	fh.handleTransferAcceptanceTasks(rec, request)
	assertStatus(t, rec, http.StatusInternalServerError)
}
