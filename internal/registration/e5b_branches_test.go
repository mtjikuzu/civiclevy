package registration

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestE5bTaxTypesAndEvidenceBranches(t *testing.T) {
	t.Parallel()
	open := NewLocalOpenCasesAdapter()
	filing := NewLocalSuspensionFilingAdapter()
	s := newTestServerWith(t, WithOpenCasesPort(open), WithSuspensionFilingPort(filing))
	app := approveBusiness(t, s, "000000911", "Nora", "New", "500000.00", []any{})
	today := fixedInstant.Format("2006-01-02")
	active := activateTypes(t, s, app.Taxpayer.TIN, today, "vat")
	if _, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5b-types-open",
		app.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"}); err != nil {
		t.Fatalf("open transfer: %v", err)
	}
	transfer, err := s.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenOwner), app.Taxpayer.TIN)
	if err != nil || len(transfer.Cases) != 1 {
		t.Fatalf("list transfer cases = %+v, %v", transfer, err)
	}
	c := transfer.Cases[0]
	if active["vat"].State != TypeRegistrationStateActive {
		t.Fatalf("vat state = %q", active["vat"].State)
	}
	open.SeedOpenCase(OpenCase{Reference: "audit-vat", TaxType: "vat", Kind: "audit", State: "open"})
	// A duplicate reference and a closed case are deduplicated and ignored.
	open.SeedOpenCase(OpenCase{Reference: "audit-vat", TaxType: "vat", Kind: "audit", State: "open"})
	open.SeedOpenCase(OpenCase{Reference: "closed-vat", TaxType: "vat", Kind: "audit", State: TypeRegistrationStateClosed})
	// An open case with no reference falls back to its kind.
	open.SeedOpenCase(OpenCase{Kind: "objection", TaxType: "vat", State: "open"})
	// An unposted return with no obligation falls back to a derived name, and a
	// processed return is ignored.
	filing.SeedUnpostedReturn(app.TaxpayerRef, "vat", UnpostedReturn{TaxType: "vat"})
	filing.SeedUnpostedReturn(app.TaxpayerRef, "vat", UnpostedReturn{Obligation: "posted", Processed: true})

	_, err = s.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "req-e5b-types-approve", c.Reference)
	var blocked *TransferBlockedError
	if !errors.As(err, &blocked) {
		t.Fatalf("approval error = %v, want TransferBlockedError", err)
	}
	if len(blocked.OpenCases) != 2 || len(blocked.UnpostedReturns) != 1 {
		t.Fatalf("blockers = %+v, want deduplicated audit-vat and objection plus derived return", blocked)
	}

	// With no active registrations, configured pack tax types are scanned.
	open2 := NewLocalOpenCasesAdapter()
	filing2 := NewLocalSuspensionFilingAdapter()
	s2 := newTestServerWith(t, WithOpenCasesPort(open2), WithSuspensionFilingPort(filing2))
	app2 := approveIndividual(t, s2)
	open2.SeedOpenCase(OpenCase{Reference: "pack-case", TaxType: "income_tax", Kind: "audit", State: "open"})
	t2, err := s2.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5b-pack-open",
		app2.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatalf("open transfer without types: %v", err)
	}
	_, err = s2.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "req-e5b-pack-approve", t2.Reference)
	if !errors.As(err, &blocked) || len(blocked.OpenCases) != 1 || blocked.OpenCases[0] != "pack-case" {
		t.Fatalf("pack tax type blocker error = %v, want pack-case", err)
	}

	// A pack with no configured types and no registrations still clears.
	sBase := newTestServer(t)
	emptyPack := *sBase.pack
	emptyPack.Taxes.Types = nil
	emptyPack.Evidence.Catalogues = slices.Clone(emptyPack.Evidence.Catalogues)
	for i, cat := range emptyPack.Evidence.Catalogues {
		emptyPack.Evidence.Catalogues[i].Entries = slices.DeleteFunc(slices.Clone(cat.Entries), func(rule countrypack.EvidenceRule) bool {
			return rule.TaxType != ""
		})
	}
	s3 := newTestServerWithPack(t, &emptyPack)
	app3 := approveIndividual(t, s3)
	t3, err := s3.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5b-empty-open",
		app3.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatalf("open transfer for empty types: %v", err)
	}
	approved, err := s3.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "req-e5b-empty-approve", t3.Reference)
	if err != nil || approved.State != TransferStateTransferred {
		t.Fatalf("empty tax type approval = %+v, %v", approved, err)
	}
}

func TestE5bApprovalErrorPathsAndAdapterFailures(t *testing.T) {
	t.Parallel()
	// Missing adapters surface as internal errors.
	s := newTestServer(t)
	app := approveIndividual(t, s)
	transfer, err := s.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5b-adapter-open",
		app.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatalf("open transfer: %v", err)
	}
	e5bAssertMissingAdaptersFail(t, s, transfer)
	e5bAssertAdapterErrorsPropagate(t)
	e5bAssertMissingRecordsAndRace(t)
}

func e5bAssertMissingAdaptersFail(t *testing.T, s *testServer, transfer TransferCase) {
	t.Helper()
	s.svc.openCases = nil
	if _, err := s.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "req-e5b-adapter-approve",
		transfer.Reference); err == nil {
		t.Fatal("approval without open cases adapter = nil, want error")
	}
	s.svc.openCases = NewLocalOpenCasesAdapter()
	s.svc.unpostedReturns = nil
	if _, err := s.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "req-e5b-adapter-approve2",
		transfer.Reference); err == nil {
		t.Fatal("approval without unposted returns adapter = nil, want error")
	}
}

func e5bAssertAdapterErrorsPropagate(t *testing.T) {
	t.Helper()
	// Adapter errors propagate.
	s2 := newTestServerWith(t, WithOpenCasesPort(failingOpenCases{err: errors.New("open cases down")}))
	app2 := approveIndividual(t, s2)
	t2, err := s2.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5b-openfail-open",
		app2.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatalf("open transfer for open adapter failure: %v", err)
	}
	if _, err := s2.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "req-e5b-openfail-approve",
		t2.Reference); err == nil || err.Error() != "open cases down" {
		t.Fatalf("open cases adapter error = %v, want open cases down", err)
	}
	s3 := newTestServerWith(t, WithUnpostedReturnsPort(failingUnpostedReturns{err: errors.New("returns down")}))
	app3 := approveIndividual(t, s3)
	t3, err := s3.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5b-retfail-open",
		app3.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatalf("open transfer for returns adapter failure: %v", err)
	}
	if _, err := s3.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "req-e5b-retfail-approve",
		t3.Reference); err == nil || err.Error() != "returns down" {
		t.Fatalf("returns adapter error = %v, want returns down", err)
	}
}

func e5bAssertMissingRecordsAndRace(t *testing.T) {
	t.Helper()
	s4 := newTestServer(t)
	app4 := approveIndividual(t, s4)
	t4, err := s4.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5b-missing-open",
		app4.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatalf("open transfer: %v", err)
	}
	e5aExec(t, s4, `ALTER TABLE transfer_case DROP CONSTRAINT transfer_case_taxpayer_fkey`)
	e5aExec(t, s4, `UPDATE transfer_case SET taxpayer = 'taxpayer-absent' WHERE reference = $1`, t4.Reference)
	if _, err := s4.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "req-e5b-missing-taxpayer",
		t4.Reference); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("approval with missing taxpayer = %v, want not found", err)
	}

	s5 := newTestServer(t)
	app5 := approveIndividual(t, s5)
	t5, err := s5.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5b-missing-party-open",
		app5.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatalf("open transfer: %v", err)
	}
	e5aExec(t, s5, `ALTER TABLE transfer_case DROP CONSTRAINT transfer_case_party_fkey`)
	e5aExec(t, s5, `UPDATE transfer_case SET party = 'party-absent' WHERE reference = $1`, t5.Reference)
	if _, err := s5.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "req-e5b-missing-party",
		t5.Reference); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("approval with missing party = %v, want not found", err)
	}

	// A handover update that loses its pending state conflicts safely.
	s6 := newTestServer(t)
	app6 := approveIndividual(t, s6)
	t6, err := s6.svc.RequestRelocation(t.Context(), testPrincipal(t, tokenOwner), "req-e5b-race-open",
		app6.Taxpayer.TIN, RelocationRequest{Address: relocationAddress("HOME"), Reason: "move"})
	if err != nil {
		t.Fatalf("open transfer: %v", err)
	}
	if err := s6.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		t6.Revision = 99
		updated, err := updateTransferCaseHandedOver(ctx, tx, t6, "other", nil, fixedInstant)
		if err != nil {
			return err
		}
		if updated {
			t.Fatal("stale handover update reported success")
		}
		return nil
	}); err != nil {
		t.Fatalf("stale update call: %v", err)
	}
}

func TestE5bAcceptanceQueueAndAccessBranches(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	if _, err := fx.s.svc.ListTransferAcceptanceTasks(t.Context(), auth.Principal{}, "req-no-actor"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous queue read = %v, want forbidden", err)
	}
	if _, err := fx.s.svc.ApproveTransfer(t.Context(), testPrincipal(t, tokenSupervisor), "req-e5b-approve",
		fx.transfer.Reference); err != nil {
		t.Fatalf("approve transfer: %v", err)
	}
	// An applicant owner reads their own dossier; other offices stay out.
	ownerView, err := fx.s.svc.LookupByTIN(t.Context(), testPrincipal(t, tokenOwner), "req-owner-read", fx.tin)
	if err == nil {
		t.Fatalf("applicant TIN lookup unexpectedly returned %+v", ownerView)
	}

	// A malformed queue table propagates its error.
	e5aExec(t, fx.s, `ALTER TABLE transfer_acceptance_task RENAME TO transfer_acceptance_task_gone`)
	if _, err := fx.s.svc.ListTransferAcceptanceTasks(t.Context(), testPrincipal(t, tokenCheckerB), "req-b-broken"); err == nil {
		t.Fatal("queue read with missing table = nil, want error")
	}
}

func TestE5bDossierAccessFailureBranches(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	// Missing taxpayer for an unrecognised party returns not found.
	if err := fx.s.svc.authorizeDossierRead(t.Context(), fx.s.store, testPrincipal(t, tokenMakerB),
		partyRecord{Reference: "party-absent", Office: "A"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("dossier authorization with missing taxpayer = %v, want not found", err)
	}
	// A staff office with no valid staff assignment is not granted access.
	if ok, err := fx.s.svc.receivingDossierAccess(t.Context(), fx.s.store,
		testPrincipal(t, tokenMakerBadOffice), fx.taxpayer, ""); err != nil || ok {
		t.Fatalf("unscoped receiving access = %v, %v, want false/nil", ok, err)
	}
	// The dossier access query surfaces table errors.
	e5aExec(t, fx.s, `ALTER TABLE transfer_dossier_grant RENAME TO transfer_dossier_grant_gone`)
	if _, err := hasTransferredDossierAccess(t.Context(), fx.s.store, fx.taxpayer, "B"); err == nil {
		t.Fatal("dossier access with missing table = nil, want error")
	}
}

func TestE5bHandoverStorageFailureRollsBack(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	e5aBlockInsert(t, fx.s, "transfer_acceptance_task", "block_acceptance_task_insert")
	if _, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "req-e5b-block-task"); err == nil {
		t.Fatal("approval with blocked acceptance task = nil, want error")
	}
	if got := fx.transferState(t); got != TransferStatePending {
		t.Fatalf("state after blocked task insert = %q, want pending", got)
	}
	if got := fx.grantCount(t); got != 0 {
		t.Fatalf("grants after blocked task insert = %d, want 0", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.transfer.Reference, ActionTransferHandedOver); got != 0 {
		t.Fatalf("handover history after blocked task insert = %d, want 0", got)
	}
}

func TestE5bTransferReadStorageErrorPropagates(t *testing.T) {
	t.Parallel()
	fx := newE5bFixture(t)
	if _, err := fx.approveWith(t, testPrincipal(t, tokenSupervisor), "req-e5b-approve"); err != nil {
		t.Fatalf("approval: %v", err)
	}
	e5aExec(t, fx.s, `ALTER TABLE transfer_dossier_grant RENAME TO transfer_dossier_grant_gone`)
	if _, err := fx.s.svc.ListTransferCases(t.Context(), testPrincipal(t, tokenMakerB), fx.tin); err == nil {
		t.Fatal("transfer read with missing grant table = nil, want error")
	}
	if _, err := fx.s.svc.CurrentSegmentation(t.Context(), testPrincipal(t, tokenMakerB), "req-b-seg", fx.tin); err == nil {
		t.Fatal("segmentation read with missing grant table = nil, want error")
	}
}

type failingOpenCases struct{ err error }

func (f failingOpenCases) OpenCases(context.Context, OpenCasesQuery) ([]OpenCase, error) {
	return nil, f.err
}

type failingUnpostedReturns struct{ err error }

func (f failingUnpostedReturns) UnpostedReturns(context.Context, UnpostedReturnsQuery) ([]UnpostedReturn, error) {
	return nil, f.err
}
