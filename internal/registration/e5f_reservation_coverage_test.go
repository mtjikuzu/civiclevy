package registration

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type e5fReserveRow struct {
	err  error
	kind string
	id   string
}

func (r e5fReserveRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) > 0 {
		if s, ok := dest[0].(*string); ok {
			*s = r.kind
		}
	}
	if len(dest) > 1 {
		if s, ok := dest[1].(*string); ok {
			*s = r.id
		}
	}
	return nil
}

type e5fReserveTx struct {
	pgx.Tx
	execs []error
	rows  []pgx.Row
}

func (t *e5fReserveTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	if len(t.execs) == 0 {
		return pgconn.CommandTag{}, nil
	}
	err := t.execs[0]
	t.execs = t.execs[1:]
	return pgconn.CommandTag{}, err
}

func (t *e5fReserveTx) QueryRow(context.Context, string, ...any) pgx.Row {
	if len(t.rows) == 0 {
		return e5fReserveRow{err: errors.New("unexpected query")}
	}
	row := t.rows[0]
	t.rows = t.rows[1:]
	return row
}

func e5fInsertReservation(t *testing.T, s *testServer, taxpayer, registration, kind, holder string) {
	t.Helper()
	e5aExec(t, s, `INSERT INTO registration_reservation (taxpayer, registration, holder_kind, holder_id, created_at)
		VALUES ($1, NULLIF($2, ''), $3, $4, $5)`, taxpayer, registration, kind, holder, fixedInstant)
}

func TestE5fReservationHelperBranches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	valid := Reservation{Taxpayer: "taxpayer-x", HolderKind: ReservationHolderMaintenance, HolderID: "app-x"}

	closed := newTestServer(t)
	closed.store.Close()
	if err := Reserve(ctx, closed.store, valid, fixedInstant); err == nil {
		t.Fatal("Reserve on closed store = nil, want error")
	}
	if err := Release(ctx, closed.store, "taxpayer-x", "app-x"); err == nil {
		t.Fatal("Release on closed store = nil, want error")
	}
	if err := releaseReservationByHolder(ctx, closed.store, "app-x"); err == nil {
		t.Fatal("releaseReservationByHolder on closed store = nil, want error")
	}

	tx := &e5fReserveTx{
		execs: []error{errors.New("lock failed")},
		rows:  []pgx.Row{e5fReserveRow{err: pgx.ErrNoRows}},
	}
	if err := Reserve(ctx, tx, valid, fixedInstant); err == nil {
		t.Fatal("Reserve with lock failure = nil, want error")
	}
	tx = &e5fReserveTx{
		execs: []error{nil},
		rows:  []pgx.Row{e5fReserveRow{err: errors.New("query failed")}},
	}
	if err := Reserve(ctx, tx, valid, fixedInstant); err == nil {
		t.Fatal("Reserve with lookup failure = nil, want error")
	}
	tx = &e5fReserveTx{
		execs: []error{nil, &pgconn.PgError{Code: "23505"}},
		rows: []pgx.Row{
			e5fReserveRow{err: pgx.ErrNoRows},
			e5fReserveRow{kind: ReservationHolderTransfer, id: "tr-1"},
		},
	}
	var conflict *ReservationConflictError
	if err := Reserve(ctx, tx, valid, fixedInstant); !errors.As(err, &conflict) || conflict.ActiveID != "tr-1" {
		t.Fatalf("Reserve unique race reload error = %v, want conflict tr-1", err)
	}
	tx = &e5fReserveTx{
		execs: []error{nil, &pgconn.PgError{Code: "23505"}},
		rows:  []pgx.Row{e5fReserveRow{err: pgx.ErrNoRows}, e5fReserveRow{err: errors.New("reload failed")}},
	}
	if err := Reserve(ctx, tx, valid, fixedInstant); err == nil {
		t.Fatal("Reserve unique reload failure = nil, want error")
	}
	tx = &e5fReserveTx{
		execs: []error{nil, &pgconn.PgError{Code: "23505"}},
		rows:  []pgx.Row{e5fReserveRow{err: pgx.ErrNoRows}, e5fReserveRow{err: pgx.ErrNoRows}},
	}
	if err := Reserve(ctx, tx, valid, fixedInstant); !errors.Is(err, ErrReservationConflict) {
		t.Fatalf("Reserve unique with no active row error = %v, want reservation conflict", err)
	}
	if err := reserveConflict(errors.New("plain cause")); err == nil || err.Error() != "plain cause" {
		t.Fatalf("reserveConflict plain error = %v, want unchanged cause", err)
	}
}

func TestE5fReserveMaintenanceBranches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := newTestServer(t)
	approved := approveIndividual(t, s)
	app := decodeApp(t, s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/"+approved.Reference, "", ""))

	// Lookup failure propagates.
	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `ALTER TABLE taxpayer RENAME TO taxpayer_e5f_gone`); err != nil {
			return err
		}
		return s.svc.reserveMaintenance(ctx, tx, app, fixedInstant)
	}); err == nil {
		t.Fatal("reserveMaintenance with missing taxpayer table = nil, want error")
	}

	// Non-maintenance conflict falls through to the raw conflict.
	e5fInsertReservation(t, s, approved.TaxpayerRef, "", ReservationHolderTransfer, "tr-e5f")
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.svc.reserveMaintenance(ctx, tx, app, fixedInstant)
	})
	if !errors.Is(err, ErrReservationConflict) {
		t.Fatalf("reserveMaintenance non-maintenance conflict = %v, want conflict", err)
	}

	// Non-conflict storage failure propagates.
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `ALTER TABLE registration_reservation RENAME TO registration_reservation_e5f_gone`); err != nil {
			return err
		}
		return s.svc.reserveMaintenance(ctx, tx, app, fixedInstant)
	})
	if err == nil || errors.Is(err, ErrReservationConflict) {
		t.Fatalf("reserveMaintenance missing reservation table = %v, want storage error", err)
	}
}

// e5fRequireOnlyHeldLock checks that a refused competing request left the
// existing reservation as the only lock on the taxpayer, took no second lock,
// and wrote neither a proposal case nor its history or event rows.
func e5fRequireOnlyHeldLock(t *testing.T, s *testServer, taxpayer string, extraCases ...string) {
	t.Helper()
	requireRows(t, s, "reservations on the taxpayer", 1, `SELECT count(*) FROM registration_reservation WHERE taxpayer=$1`, taxpayer)
	requireRows(t, s, "reservation still held by the active holder", 1, `SELECT count(*) FROM registration_reservation WHERE taxpayer=$1 AND holder_id='app-e5f-open'`, taxpayer)
	requireRows(t, s, "audited refusal", 1, `SELECT count(*) FROM history_record WHERE action='refusal' AND reason=$1`, "conflict")
	for _, query := range extraCases {
		requireRows(t, s, query, 0, query)
	}
}

func TestE5fReservationConflictThroughHTTPPaths(t *testing.T) {
	t.Parallel()
	t.Run("type_closure_reserve_conflict", func(t *testing.T) {
		t.Parallel()
		fx := tirionE4fNewFixture(t, "000000961", "Nadia", "Nile", "500000.00", tirionE4fVATSelections()...)
		e5fInsertReservation(t, fx.s, fx.app.TaxpayerRef, "", ReservationHolderMaintenance, "app-e5f-open")
		vat := fx.active["vat"]
		rec := fx.s.request(t, tokenMakerA, http.MethodPost,
			typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
			proposeStatusBody(t, 1, TypeStatusProposalClose, "type cessation", map[string]any{
				"supporting_reference": "CESS-E5F-1", "event_date": "2026-06-18",
				"verification": documentaryClosureVerification("CESS-E5F-1", "2026-06-18"),
			}), "")
		assertStatus(t, rec, http.StatusConflict)
		problem := decodeProblem(t, rec)
		if issue, ok := findIssue(problem.Errors, pointerActiveReservation); !ok || issue.Reason != reasonReservationConflict {
			t.Fatalf("type closure reservation conflict problem = %+v", problem.Errors)
		}
		e5fRequireOnlyHeldLock(t, fx.s, fx.app.TaxpayerRef)
		requireRows(t, fx.s, "VAT registration state", 1, `SELECT count(*) FROM type_registration WHERE reference=$1 AND state='active'`, vat.Reference)
	})

	t.Run("replacement_reserve_conflict", func(t *testing.T) {
		t.Parallel()
		s := newTestServer(t)
		approved := approveIndividual(t, s)
		e5fInsertReservation(t, s, approved.TaxpayerRef, "", ReservationHolderMaintenance, "app-e5f-open")
		body := documentReplacementProposal(t, StatutoryEventCivilRegistryCorrection, []string{"CORRECTION123"},
			documentCandidate("card", "HOME", "000000002"), "correction")
		rec := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(approved.Taxpayer.TIN), body, "")
		assertStatus(t, rec, http.StatusConflict)
		e5fRequireOnlyHeldLock(t, s, approved.TaxpayerRef)
		requireRows(t, s, "document replacement cases", 0, `SELECT count(*) FROM document_replacement_request`)
		requireRows(t, s, "replacement history", 0, `SELECT count(*) FROM history_record WHERE action LIKE 'document_replacement%'`)
	})

	t.Run("request_tax_types_reserve_conflict", func(t *testing.T) {
		t.Parallel()
		s := newTestServer(t)
		approved := approveBusiness(t, s, "000000962", "Omar", "Onyx", "500000.00", []any{})
		e5fInsertReservation(t, s, approved.TaxpayerRef, "", ReservationHolderMaintenance, "app-e5f-open")
		today := fixedInstant.Format("2006-01-02")
		rec := s.request(t, tokenOwner, http.MethodPost, laterTaxTypesPath(approved.Taxpayer.TIN),
			requestTaxTypesBody(t, []any{map[string]any{"type": "vat", "requested_start": today}}), "")
		assertStatus(t, rec, http.StatusConflict)
		e5fRequireOnlyHeldLock(t, s, approved.TaxpayerRef)
	})

	t.Run("insert_type_status_unique_and_storage_failure", func(t *testing.T) {
		t.Parallel()
		s := newTestServer(t)
		app := approveBusiness(t, s, "000000963", "Priya", "Pine", "500000.00", []any{})
		tin := app.Taxpayer.TIN
		today := fixedInstant.Format("2006-01-02")
		ref := activateTypes(t, s, tin, today, "vat")["vat"].Reference
		propose := s.request(t, tokenMakerA, http.MethodPost, typeStatusRequestsPath(tin, ref),
			proposeStatusBody(t, 1, TypeStatusProposalSuspended, "grounds recorded", nil), "")
		assertStatus(t, propose, http.StatusOK)
		existing := decodeTypeStatusRequest(t, propose)
		data := typeActionContext{
			partyInfo: partyRecord{Reference: app.Party, Office: app.Office},
			taxpayer:  TaxpayerSummary{Reference: app.TaxpayerRef},
			reg:       TypeRegistration{Reference: ref, Taxpayer: app.TaxpayerRef, Type: "vat", State: TypeRegistrationStateActive, Revision: 1},
		}
		dup := TypeStatusRequest{
			Reference: existing.Reference, Registration: ref, TargetRevision: 1,
			PreviousState: TypeRegistrationStateActive, ProposedState: TypeStatusProposalSuspended,
			Reason: "dup", Maker: "principal-maker-a", DecisionState: TypeStatusRequestPending,
			CreatedAt: fixedInstant, UpdatedAt: fixedInstant,
		}
		err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return s.svc.insertTypeStatusProposal(ctx, tx, typeStatusProposalInsert{actor: e4bMaker, requestID: "req-e5f-dup", data: data, statusReq: dup, proposed: TypeStatusProposalSuspended, closingCase: TaxpayerStatusRequest{}, closingPlan: nil, now: fixedInstant, today: today})
		})
		if !errors.Is(err, domain.ErrConflict) {
			t.Fatalf("insertTypeStatusProposal duplicate = %v, want conflict", err)
		}
		missing := dup
		missing.Reference = "tsr-e5f-missing"
		err = s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `ALTER TABLE type_registration_status_request RENAME TO trsr_e5f_gone`); err != nil {
				return err
			}
			return s.svc.insertTypeStatusProposal(ctx, tx, typeStatusProposalInsert{actor: e4bMaker, requestID: "req-e5f-missing", data: data, statusReq: missing, proposed: TypeStatusProposalSuspended, closingCase: TaxpayerStatusRequest{}, closingPlan: nil, now: fixedInstant, today: today})
		})
		if err == nil || errors.Is(err, domain.ErrConflict) {
			t.Fatalf("insertTypeStatusProposal missing table = %v, want storage error", err)
		}
	})

	t.Run("type_closure_open_case_failure", func(t *testing.T) {
		t.Parallel()
		fx := tirionE4fNewFixture(t, "000000964", "Quinn", "Quartz", "500000.00", tirionE4fVATSelections()...)
		vat := fx.active["vat"]
		cleanup := failRelation(t, fx.s, "e5f_fail_closure_backing", "taxpayer_status_request", "INSERT")
		defer cleanup()
		rec := fx.s.request(t, tokenMakerA, http.MethodPost,
			typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
			proposeStatusBody(t, 1, TypeStatusProposalClose, "type cessation", map[string]any{
				"supporting_reference": "CESS-E5F-4", "event_date": "2026-06-18",
				"verification": documentaryClosureVerification("CESS-E5F-4", "2026-06-18"),
			}), "")
		assertStatus(t, rec, http.StatusInternalServerError)
	})
}

func TestE5fParentStatusInsertProposalBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000965", "Rhea", "Reed", "500000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	propose := proposeWithVerification(t, s, app.Taxpayer.TIN, TaxpayerStatusDeregistered,
		"CLOSE-E5F-1", today, documentaryClosureVerification("CLOSE-E5F-1", today))
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	data := parentActionContext{
		partyInfo: partyRecord{Reference: app.Party, Office: app.Office},
		taxpayer:  TaxpayerSummary{Reference: app.TaxpayerRef, TIN: app.Taxpayer.TIN},
		revision:  1,
	}

	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return s.svc.insertParentProposal(ctx, tx, parentProposalInsert{
			data: data, proposed: TaxpayerStatusDeregistered, statusReq: statusReq,
			actor: domain.PrincipalID("principal-maker-a"), now: fixedInstant, today: today,
		})
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("insertParentProposal duplicate = %v, want conflict", err)
	}

	missing := statusReq
	missing.Reference = "pstr-e5f-missing"
	missing.ProposedState = TaxpayerStatusSuspended
	err = s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `ALTER TABLE taxpayer_status_request RENAME TO tsr_e5f_gone`); err != nil {
			return err
		}
		return s.svc.insertParentProposal(ctx, tx, parentProposalInsert{
			data: data, proposed: TaxpayerStatusSuspended, statusReq: missing,
			actor: domain.PrincipalID("principal-maker-a"), now: fixedInstant, today: today,
		})
	})
	if err == nil || errors.Is(err, domain.ErrConflict) {
		t.Fatalf("insertParentProposal missing table = %v, want storage error", err)
	}
}

func TestE5fReleaseReservationFailureBranches(t *testing.T) {
	t.Parallel()
	t.Run("type_registration_approve_and_reject", e5fTestTypeRegistrationApproveRejectReleaseFailure)
	t.Run("document_replacement_reject_and_approve", e5fTestDocumentReplacementReleaseFailure)
	t.Run("taxpayer_status_reject_withdraw_approve", e5fTestTaxpayerStatusReleaseFailures)
	t.Run("type_closure_approve_and_withdraw", e5fTestTypeClosureReleaseFailures)
}

func e5fTestTypeRegistrationApproveRejectReleaseFailure(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"approve", "reject"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			app := approveBusiness(t, s, "000000966", "Sage", "Stone", "500000.00", []any{})
			tin := app.Taxpayer.TIN
			today := fixedInstant.Format("2006-01-02")
			batch := createLaterTypeBatch(t, s, tokenOwner, tin, map[string]any{"type": "vat", "requested_start": today})
			ref := batch.Registrations[0].Reference
			cleanup := failRelation(t, s, "e5f_fail_release_reservation", "registration_reservation", "DELETE")
			defer cleanup()
			rec := s.request(t, tokenCheckerA, http.MethodPost, typeActionPath(tin, ref, action),
				actionBody(t, 1, "e5f release failure"), "")
			assertStatus(t, rec, http.StatusInternalServerError)
		})
	}
}

func e5fTestDocumentReplacementReleaseFailure(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"reject", "approve"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			s := newTestServer(t)
			approved := approveIndividual(t, s)
			body := documentReplacementProposal(t, StatutoryEventCivilRegistryCorrection, []string{"CORRECTION123"},
				documentCandidate("card", "HOME", "000000002"), "correction")
			propose := s.request(t, tokenMakerA, http.MethodPost, documentReplacementsPath(approved.Taxpayer.TIN), body, "")
			assertStatus(t, propose, http.StatusOK)
			request := decodeDocumentReplacementRequest(t, propose)
			cleanup := failRelation(t, s, "e5f_fail_release_reservation", "registration_reservation", "DELETE")
			defer cleanup()
			rec := s.request(t, tokenCheckerA, http.MethodPost,
				documentReplacementDecisionPath(approved.Taxpayer.TIN, request.Reference, action),
				actionBody(t, 1, "e5f release failure"), "")
			assertStatus(t, rec, http.StatusInternalServerError)
		})
	}
}

func e5fTestTaxpayerStatusReleaseFailures(t *testing.T) {
	t.Parallel()
	t.Run("reject", func(t *testing.T) {
		t.Parallel()
		fx := newE4bFixture(t, "000000967", "Tara", "Tide")
		statusReq := e4bProposeDeregistration(t, fx, "CESS-E5F-R")
		cleanup := failRelation(t, fx.s, "e5f_fail_release_reservation", "registration_reservation", "DELETE")
		defer cleanup()
		if _, err := fx.s.svc.RejectTaxpayerStatus(t.Context(), e4bChecker, "req-e5f-reject",
			fx.app.Taxpayer.TIN, statusReq.Reference,
			TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("insufficient")}); err == nil {
			t.Fatal("reject with failing reservation release = nil, want error")
		}
	})
	t.Run("withdraw", func(t *testing.T) {
		t.Parallel()
		fx := newE4bFixture(t, "000000968", "Uma", "Umber")
		statusReq := e4bProposeDeregistration(t, fx, "CESS-E5F-W")
		cleanup := failRelation(t, fx.s, "e5f_fail_release_reservation", "registration_reservation", "DELETE")
		defer cleanup()
		if _, err := fx.s.svc.WithdrawTaxpayerStatus(t.Context(), e4bMaker, "req-e5f-withdraw",
			fx.app.Taxpayer.TIN, statusReq.Reference,
			TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("withdrawn")}); err == nil {
			t.Fatal("withdraw with failing reservation release = nil, want error")
		}
	})
	t.Run("approve", func(t *testing.T) {
		t.Parallel()
		fx := newE4cFixture(t, "000000969", "Vera", "Vale")
		e4dSeedCredentials(t, fx, fx.app.TaxpayerRef)
		statusReq := e4cProposeDeregistration(t, fx, "CESS-E5F-A")
		cleanup := failRelation(t, fx.s, "e5f_fail_release_reservation", "registration_reservation", "DELETE")
		defer cleanup()
		if _, err := fx.s.svc.ApproveTaxpayerStatus(t.Context(), e4bChecker, "req-e5f-approve",
			fx.app.Taxpayer.TIN, statusReq.Reference,
			TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("approved")}); err == nil {
			t.Fatal("approve with failing reservation release = nil, want error")
		}
	})
}

func e5fTestTypeClosureReleaseFailures(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"approve", "withdraw"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			fx := tirionE4fNewFixture(t, "000000970", "Wren", "West", "500000.00",
				map[string]any{"type": "vat"}, map[string]any{"type": "income_tax"})
			vat := fx.active["vat"]
			statusReq := tirionE4fProposeClose(t, fx,
				typeStatusRequestsPath(fx.app.Taxpayer.TIN, vat.Reference),
				"CESS-E5F-C", documentaryClosureVerification("CESS-E5F-C", "2026-06-18"))
			cleanup := failRelation(t, fx.s, "e5f_fail_release_reservation", "registration_reservation", "DELETE")
			defer cleanup()
			e5fAssertTypeClosureReleaseFails(t, fx, vat, statusReq, action)
		})
	}
}

func e5fAssertTypeClosureReleaseFails(t *testing.T, fx *tirionE4fFixture, vat TypeRegistration,
	statusReq TypeStatusRequest, action string) {
	t.Helper()
	if action == "approve" {
		_, err := fx.s.svc.ApproveTypeStatus(t.Context(), e4bChecker, "req-e5f-tc-approve",
			fx.app.Taxpayer.TIN, vat.Reference, statusReq.Reference,
			TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("verified")})
		if err == nil {
			t.Fatal("type closure approve with failing release = nil, want error")
		}
		return
	}
	_, err := fx.s.svc.WithdrawTaxpayerStatus(t.Context(), e4bMaker, "req-e5f-tc-withdraw",
		fx.app.Taxpayer.TIN, statusReq.Reference,
		TypeStatusDecisionRequest{Revision: stringInt(1), Reason: stringPtr("withdrawn")})
	if err == nil {
		t.Fatal("type closure withdraw with failing release = nil, want error")
	}
}

func TestE5fSubmissionReleaseAndEmergencyPinFailures(t *testing.T) {
	t.Parallel()
	t.Run("amendment_withdraw_release_failure", func(t *testing.T) {
		t.Parallel()
		s := newTestServer(t)
		approveIndividual(t, s)
		e2mForceReview(s)
		amendment := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Open Road"))
		assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
		cleanup := failRelation(t, s, "e5f_fail_release_reservation", "registration_reservation", "DELETE")
		defer cleanup()
		rec := s.request(t, tokenOwner, http.MethodPost, withdrawPath(amendment.Reference),
			actionBody(t, 1, "withdraw"), "")
		assertStatus(t, rec, http.StatusInternalServerError)
	})

	t.Run("amendment_reject_release_failure", func(t *testing.T) {
		t.Parallel()
		s := newTestServer(t)
		approveIndividual(t, s)
		e2mForceReview(s)
		amendment := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Open Road"))
		assertStatus(t, submitDraft(t, s, tokenOwner, amendment.Reference, 1, ""), http.StatusOK)
		cleanup := failRelation(t, s, "e5f_fail_release_reservation", "registration_reservation", "DELETE")
		defer cleanup()
		rec := s.request(t, tokenCheckerA, http.MethodPost, rejectPath(amendment.Reference),
			actionBody(t, 1, "reject"), "")
		assertStatus(t, rec, http.StatusInternalServerError)
	})

	t.Run("plain_pin_submission_failure", func(t *testing.T) {
		t.Parallel()
		s := newTestServer(t)
		approveIndividual(t, s)
		e2mForceReview(s)
		amendment := createAmendment(t, s, withAddress(individualWith("000000001", "Ada", "Lovelace"), "2 Open Road"))
		cleanup := failRelation(t, s, "e5f_fail_application_update", "party_application", "UPDATE")
		defer cleanup()
		rec := submitDraft(t, s, tokenOwner, amendment.Reference, 1, "")
		assertStatus(t, rec, http.StatusInternalServerError)
	})

	t.Run("emergency_pin_submission_failure", func(t *testing.T) {
		t.Parallel()
		s := newTestServerWithPack(t, e2hPack(t, true))
		approveIndividual(t, s)
		amendment := createAmendment(t, s, e2hProfile("+19876543", "ada@example.test"))
		cleanup := failRelation(t, s, "e5f_fail_application_update", "party_application", "UPDATE")
		defer cleanup()
		rec := e2hSubmitOTP(t, s, amendment.Reference, DefaultOneTimeCode)
		assertStatus(t, rec, http.StatusInternalServerError)
	})
}

func TestE5fSuspensionReservationBranches(t *testing.T) {
	t.Parallel()
	t.Run("open_case_reserve_conflict_and_storage_failure", e5fTestOpenCaseReservationBranches)
	t.Run("type_status_suspension_clearance_reserve_conflict", e5fTestTypeStatusSuspensionReservationConflict)
	t.Run("authorize_unknown_registration_and_storage_failure", e5fTestAuthorizeRegistrationReservationBranches)
	t.Run("execute_and_close_release_failure", e5fTestExecuteCloseReleaseFailures)
	t.Run("expiry_flag_and_release_failure", e5fTestExpiryFlagAndReleaseFailures)
}

func e5fTestOpenCaseReservationBranches(t *testing.T) {
	t.Parallel()
	t.Run("conflict", func(t *testing.T) {
		t.Parallel()
		fx := newE3bFixture(t, "000000975", "Xena", "Xenon")
		e5fInsertReservation(t, fx.s, fx.app.TaxpayerRef, "", ReservationHolderMaintenance, "app-e5f-open")
		_, err := fx.s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "req-e5f-susp-conflict",
			fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{Reason: e3bStringPtr("conflict")})
		if !errors.Is(err, ErrReservationConflict) {
			t.Fatalf("OpenSuspensionCase with conflicting reservation = %v, want reservation conflict", err)
		}
	})
	t.Run("storage_failure", func(t *testing.T) {
		t.Parallel()
		fx := newE3bFixture(t, "000000976", "Yuri", "Yale")
		cleanup := failRelation(t, fx.s, "e5f_fail_reservation_insert", "registration_reservation", "INSERT")
		defer cleanup()
		if _, err := fx.s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "req-e5f-susp-store",
			fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{Reason: e3bStringPtr("storage")}); err == nil {
			t.Fatal("OpenSuspensionCase with failing reservation insert = nil, want error")
		}
	})
}

func e5fTestTypeStatusSuspensionReservationConflict(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000977", "Zara", "Zion")
	e5fInsertReservation(t, fx.s, fx.app.TaxpayerRef, "", ReservationHolderMaintenance, "app-e5f-open")
	proposeRec := fx.s.request(t, tokenMakerA, http.MethodPost,
		typeStatusRequestsPath(fx.app.Taxpayer.TIN, fx.vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalSuspended, "grounds recorded", nil), "")
	assertStatus(t, proposeRec, http.StatusOK)
	statusReq := decodeTypeStatusRequest(t, proposeRec)
	rec := fx.s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, statusReq.Reference, "approve"),
		actionBody(t, 1, "verified"), "")
	assertStatus(t, rec, http.StatusConflict)
}

func e5fTestAuthorizeRegistrationReservationBranches(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000978", "Abel", "Ash")
	if err := fx.s.svc.AuthorizeTaxTypeOperation(t.Context(), "typereg-missing-e5f", TaxTypeOperationMaintenance); err != nil {
		t.Fatalf("AuthorizeTaxTypeOperation unknown registration = %v, want nil", err)
	}
	execR7bSQL(t, fx.s, `ALTER TABLE registration_reservation RENAME TO registration_reservation_e5f_gone`)
	if err := fx.s.svc.AuthorizeTaxTypeOperation(t.Context(), fx.vat.Reference, TaxTypeOperationMaintenance); err == nil {
		t.Fatal("AuthorizeTaxTypeOperation with missing reservation table = nil, want error")
	}
	execR7bSQL(t, fx.s, `ALTER TABLE registration_reservation_e5f_gone RENAME TO registration_reservation`)
}

func e5fTestExecuteCloseReleaseFailures(t *testing.T) {
	t.Parallel()
	t.Run("execute", e5fTestExecuteReleaseFailure)
	t.Run("close", e5fTestCloseReleaseFailure)
}

func e5fTestExecuteReleaseFailure(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000979", "Bryn", "Birch")
	c, err := fx.s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "req-e5f-susp-exec",
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{Reason: e3bStringPtr("execute")})
	if err != nil {
		t.Fatalf("open suspension case: %v", err)
	}
	if _, err := fx.s.svc.EvaluateSuspensionCaseChecks(t.Context(), e3bFinalChecker, "req-e5f-eval", c.Reference); err != nil {
		t.Fatalf("evaluate suspension checks: %v", err)
	}
	cleanup := failRelation(t, fx.s, "e5f_fail_release_reservation", "registration_reservation", "DELETE")
	defer cleanup()
	if _, err := fx.s.svc.ApproveSuspensionCase(t.Context(), e3bFinalChecker, "req-e5f-approve",
		c.Reference, SuspensionCaseDecisionRequest{}); err == nil {
		t.Fatal("ApproveSuspensionCase with failing release = nil, want error")
	}
}

func e5fTestCloseReleaseFailure(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000980", "Cora", "Cypress")
	c, err := fx.s.svc.OpenSuspensionCase(t.Context(), e3bSupervisor, "req-e5f-susp-close",
		fx.app.Taxpayer.TIN, fx.vat.Reference, SuspensionCaseRequest{Reason: e3bStringPtr("close")})
	if err != nil {
		t.Fatalf("open suspension case: %v", err)
	}
	cleanup := failRelation(t, fx.s, "e5f_fail_release_reservation", "registration_reservation", "DELETE")
	defer cleanup()
	if _, err := fx.s.svc.RejectSuspensionCase(t.Context(), e3bFinalChecker, "req-e5f-reject",
		c.Reference, SuspensionCaseDecisionRequest{Reason: e3bStringPtr("reject")}); err == nil {
		t.Fatal("RejectSuspensionCase with failing release = nil, want error")
	}
}

func e5fTestExpiryFlagAndReleaseFailures(t *testing.T) {
	t.Parallel()
	t.Run("flag", e5fTestExpiryFlagFailure)
	t.Run("release", e5fTestExpiryReleaseFailure)
}

func e5fTestExpiryFlagFailure(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000981", "Dax", "Dune")
	clk := useMutableClock(t, fx.s)
	e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, e3cDay(60))
	clk.Set(fixedInstant.AddDate(0, 0, 60))
	cleanup := failRelation(t, fx.s, "e5f_fail_suspension_flag", "suspension_case", "UPDATE")
	defer cleanup()
	if _, err := fx.s.svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(), "req-e5f-expiry-flag"); err == nil {
		t.Fatal("daily expiry with failing flag update = nil, want error")
	}
}

func e5fTestExpiryReleaseFailure(t *testing.T) {
	t.Parallel()
	fx := newE3bFixture(t, "000000982", "Elin", "Elm")
	clk := useMutableClock(t, fx.s)
	c := e3cApprovedLeave(t, fx, SuspensionReasonStudyLeave, e3cDay(60))
	e5fInsertReservation(t, fx.s, fx.app.TaxpayerRef, c.Registration, ReservationHolderSuspension, c.Reference)
	clk.Set(fixedInstant.AddDate(0, 0, 60))
	cleanup := failRelation(t, fx.s, "e5f_fail_release_reservation", "registration_reservation", "DELETE")
	defer cleanup()
	if _, err := fx.s.svc.RunDailyWork(t.Context(), ScheduledServicePrincipal(), "req-e5f-expiry-release"); err == nil {
		t.Fatal("daily expiry with failing reservation release = nil, want error")
	}
}

func TestE5fVerificationOutcomeHandlerProblem(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000983", "Finn", "Fox", "500000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	propose := proposeWithVerification(t, s, app.Taxpayer.TIN, TaxpayerStatusDeregistered,
		"CLOSE-E5F-V", today, nil)
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	rejectedBody := mustJSON(t, map[string]any{
		"ground": GroundClosure, "source": VerificationSourceDocumentary,
		"rejected": true, "reason": "closure proof disputed",
	})
	rejectedRec := s.request(t, tokenMakerA, http.MethodPost,
		deregistrationVerificationPath(app.Taxpayer.TIN, statusReq.Reference), rejectedBody, "")
	assertStatus(t, rejectedRec, http.StatusOK)
	approve := s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(app.Taxpayer.TIN, statusReq.Reference, "approve"),
		actionBody(t, 1, "approve after rejection"), "")
	assertStatus(t, approve, http.StatusConflict)
	problem := decodeProblem(t, approve)
	if issue, ok := findIssue(problem.Errors, "/verification_state"); !ok || issue.Reason != VerificationOutcomeRejected {
		t.Fatalf("verification outcome problem = %+v", problem.Errors)
	}
}
