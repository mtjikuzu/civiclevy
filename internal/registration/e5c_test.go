package registration

import (
	"context"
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

// e5cFixture opens a relocation from A to B through the route and hands it
// over through the approve route, so acceptance tests start from one
// transferred case.
func e5cFixture(t *testing.T) (*e5bFixture, TransferCase) {
	t.Helper()
	fx := newE5bFixture(t)
	return fx, fx.handOver(t)
}

func e5cAcceptPath(reference string) string {
	return "/api/v1/transfers/" + reference + "/accept"
}

// The acceptance story (a sending supervisor refused, the destination
// accepting twice with one key, one replacement certificate and both office
// decisions in history) is TestE5TransferJourneyThroughHTTP. This file keeps
// the acceptance branches and storage failures.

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
		self.transfer.Reference, TransferApprovalRequest{Revision: ptrInt(1)}); err != nil {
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
	rec := s.request(t, tokenMakerA, http.MethodPost, e5SegmentPath(app.Taxpayer.TIN),
		mustJSON(t, SegmentChangeRequest{Segment: "SEG-NEW", Reason: "rebalance"}), "")
	assertStatus(t, rec, http.StatusOK)
	c := e5HandOver(t, s, tokenSupervisor, decodeTransferCase(t, rec).Reference, 1)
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
	transfer := e5OpenRelocation(t, s2, app2.Taxpayer.TIN, relocationAddress("HOME"))
	e5HandOver(t, s2, tokenSupervisor, transfer.Reference, 1)
	assertStatus(t, e5Accept(t, s2, tokenSupervisorB, transfer.Reference, ""), http.StatusOK)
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

func TestTransferAcceptanceQueueRequiresSupervisor(t *testing.T) {
	t.Parallel()
	fx, handed := e5cFixture(t)
	for _, token := range []string{tokenMakerB, tokenCheckerB, tokenMakerA, tokenCheckerA, tokenAuditorA, tokenOwner} {
		rec := fx.s.request(t, token, http.MethodGet, "/api/v1/transfers/acceptance-tasks", "", "")
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s queue status = %d, want 403", token, rec.Code)
		}
	}
	requireEqual(t, "sending queue size", len(e5AcceptanceTasks(t, fx.s, tokenSupervisor)), 0)
	tasks := e5AcceptanceTasks(t, fx.s, tokenSupervisorB)
	requireEqual(t, "destination queue size", len(tasks), 1)
	requireEqual(t, "incoming transfer", tasks[0].Transfer, handed.Reference)
	requireEqual(t, "destination maker dossier", fx.dossierStatus(t, tokenMakerB), http.StatusOK)
	requireEqual(t, "destination checker dossier", fx.dossierStatus(t, tokenCheckerB), http.StatusOK)
}
