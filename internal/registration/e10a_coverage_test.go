package registration

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

type e10aTx struct {
	pgx.Tx
	execN   int
	failAt  int
	rows    int64
	execErr error
	rowErr  error
}

func (t *e10aTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	t.execN++
	if t.execErr != nil {
		return pgconn.CommandTag{}, t.execErr
	}
	if t.failAt > 0 && t.execN >= t.failAt {
		return pgconn.CommandTag{}, errors.New("boom exec")
	}
	if t.rows > 0 {
		return pgconn.NewCommandTag("UPDATE 1"), nil
	}
	return pgconn.CommandTag{}, nil
}

func (t *e10aTx) QueryRow(context.Context, string, ...any) pgx.Row {
	if t.rowErr != nil {
		return failingScanner{err: t.rowErr}
	}
	return failingScanner{err: pgx.ErrNoRows}
}

func (t *e10aTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, errors.New("boom query")
}

func e10aProfile() party.Profile {
	return party.Profile{
		AccreditationNumber:     ptrString("FA-1"),
		AccreditationValidFrom:  ptrString("2026-05-01"),
		AccreditationValidUntil: ptrString("2026-08-01"),
		ExemptionScope:          ptrString("income_tax"),
	}
}

func TestE10aApprovalAccreditationErrorBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	tin := TINRecord{Reference: "taxpayer-1"}
	app := Application{Reference: "app-1", Office: "A", Party: "party-1", Profile: e10aProfile()}

	if err := s.svc.applyApprovalAccreditation(ctx, &e10aTx{}, app, tin, fixedInstant); err == nil {
		t.Fatal("nil subtype accepted")
	}
	noPolicy := "private_company"
	app.Profile.Subtype = &noPolicy
	if err := s.svc.applyApprovalAccreditation(ctx, &e10aTx{}, app, tin, fixedInstant); err == nil {
		t.Fatal("subtype without policy accepted")
	}
	mission := "mission"
	app.Profile.Subtype = &mission
	if err := s.svc.applyApprovalAccreditation(ctx, &e10aTx{execErr: errors.New("boom")}, app, tin, fixedInstant); err == nil {
		t.Fatal("insert error swallowed")
	}
	if err := s.svc.applyApprovalAccreditation(ctx, &e10aTx{failAt: 2}, app, tin, fixedInstant); err == nil {
		t.Fatal("filing signal error swallowed")
	}
	if err := s.svc.applyApprovalAccreditation(ctx, &e10aTx{}, app, tin, fixedInstant); err != nil {
		t.Fatalf("valid accreditation = %v", err)
	}
}

func TestE10aMonitorAccreditationExpiryBranches(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	boom := errors.New("boom")

	if err := s.svc.monitorAccreditationExpiryTx(ctx, &e10aTx{}, "actor", "req", "2026-08-01", fixedInstant, &DueWorkResult{}); err == nil {
		t.Fatal("load error swallowed")
	}
	record := &accreditationRecord{
		Reference: "accred-1", Party: "party-1", ValidEnd: "2026-08-01", PartyRevision: 1,
	}
	if err := s.svc.monitorAccreditationExpiryRecordTx(ctx, &e10aTx{execErr: boom}, "actor", "req", record, fixedInstant, &DueWorkResult{}); err == nil {
		t.Fatal("suspend error swallowed")
	}
	result := &DueWorkResult{}
	if err := s.svc.monitorAccreditationExpiryRecordTx(ctx, &e10aTx{}, "actor", "req", record, fixedInstant, result); err != nil {
		t.Fatalf("not updated = %v", err)
	}
	if result.AccreditationExemptionsSuspended != 0 {
		t.Fatal("not updated incremented result")
	}
	if err := s.svc.monitorAccreditationExpiryRecordTx(ctx, &e10aTx{rows: 1, failAt: 2}, "actor", "req", record, fixedInstant, &DueWorkResult{}); err == nil {
		t.Fatal("restore error swallowed")
	}
	if err := s.svc.monitorAccreditationExpiryRecordTx(ctx, &e10aTx{rows: 1, failAt: 3}, "actor", "req", record, fixedInstant, &DueWorkResult{}); err == nil {
		t.Fatal("history error swallowed")
	}
	if err := s.svc.monitorAccreditationExpiryRecordTx(ctx, &e10aTx{rows: 1, failAt: 4}, "actor", "req", record, fixedInstant, &DueWorkResult{}); err == nil {
		t.Fatal("task error swallowed")
	}
}

func TestE10aAccreditationStoreErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	boom := errors.New("boom")
	db := errDBTX{err: boom}
	rec := accreditationRecord{Reference: "r", Party: "p", Taxpayer: "t", Subtype: "mission"}

	if err := insertAccreditationExemption(ctx, db, rec, fixedInstant); err == nil {
		t.Fatal("insert error swallowed")
	}
	if err := upsertSuppressedFilingSignal(ctx, db, "p", "income_tax", "r", fixedInstant); err == nil {
		t.Fatal("upsert error swallowed")
	}
	if err := restoreFilingSignalsForExemption(ctx, db, "p", "r", fixedInstant); err == nil {
		t.Fatal("restore error swallowed")
	}
	if _, err := suspendAccreditationRow(ctx, db, "r", fixedInstant); err == nil {
		t.Fatal("suspend error swallowed")
	}
	if _, err := loadDueAccreditationExpiries(ctx, db, "2026-08-01"); err == nil {
		t.Fatal("load due error swallowed")
	}
	if _, err := loadCurrentAccreditation(ctx, db, "p"); err == nil {
		t.Fatal("load current error swallowed")
	}
	if _, err := loadFilingSignals(ctx, db, "p"); err == nil {
		t.Fatal("load signals error swallowed")
	}
	scanRows := rowsDBTX{rows: &failingRows{remaining: 1, scanErr: boom}}
	if _, err := loadDueAccreditationExpiries(ctx, scanRows, "2026-08-01"); err == nil {
		t.Fatal("load due scan error swallowed")
	}
	if _, err := loadDueAccreditationExpiries(ctx, rowsDBTX{rows: &failingRows{err: boom}}, "2026-08-01"); err == nil {
		t.Fatal("load due iterate error swallowed")
	}
	if _, err := loadFilingSignals(ctx, rowsDBTX{rows: &failingRows{remaining: 1, scanErr: boom}}, "p"); err == nil {
		t.Fatal("load signals scan error swallowed")
	}
	if _, err := loadFilingSignals(ctx, rowsDBTX{rows: &failingRows{err: boom}}, "p"); err == nil {
		t.Fatal("load signals iterate error swallowed")
	}
}

func TestE10aDailyAndServiceHelperBranches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	boom := errors.New("boom")
	if _, _, err := latestTaxpayerActivity(ctx, errDBTX{err: boom}, "t"); err == nil {
		t.Fatal("latest activity error swallowed")
	}
	if _, err := loadDormancyCandidates(ctx, errDBTX{err: boom}); err == nil {
		t.Fatal("dormancy load error swallowed")
	}
	if _, err := loadDormancyCandidates(ctx, rowsDBTX{rows: &failingRows{remaining: 1, scanErr: boom}}); err == nil {
		t.Fatal("dormancy scan error swallowed")
	}
	if _, err := loadDormancyCandidates(ctx, rowsDBTX{rows: &failingRows{err: boom}}); err == nil {
		t.Fatal("dormancy iterate error swallowed")
	}
	if _, err := transitionTaxpayerDormantRow(ctx, errDBTX{err: boom}, "t", 1); err == nil {
		t.Fatal("transition error swallowed")
	}
	if _, _, err := lockDailyRunState(ctx, errDBTX{err: boom}); err == nil {
		t.Fatal("lock daily error swallowed")
	}
	if err := updateDailyRunState(ctx, errDBTX{err: boom}, "2026-12-15", fixedInstant, 0, 0); err == nil {
		t.Fatal("update daily error swallowed")
	}
	if err := updateDailyRunState(ctx, errDBTX{err: boom}, "bad-day", fixedInstant, 0, 0); err == nil {
		t.Fatal("update daily bad day swallowed")
	}

	s := newTestServerWith(t,
		WithProtectedKey([]byte("test-key")),
		WithOneTimeCodeVerifier(defaultOneTimeCodeVerifier{}),
		WithStepUpVerifier(defaultStepUpVerifier{}),
	)
	s.svc.guardCostLimit = 0
	if got := s.svc.evalOptions(); len(got) == 0 {
		t.Fatal("evalOptions empty")
	}
	if targetKindFor("") != "event" {
		t.Fatal("targetKindFor empty")
	}
	if targetKindFor("typereg-1") != refusalTargetTypeRegistration {
		t.Fatal("targetKindFor typereg")
	}
	if targetKindFor("taxpayerstat-1") != refusalTargetTaxpayerStatus {
		t.Fatal("targetKindFor taxpayerstat")
	}
	if err := s.svc.authorizeWrite(auth.Principal{ID: "principal-other", Roles: []auth.Role{auth.RoleApplicant}},
		Application{Purpose: party.PurposeConversion, Owner: "principal-owner"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("authorizeWrite conversion foreign owner = %v, want not found", err)
	}
}
