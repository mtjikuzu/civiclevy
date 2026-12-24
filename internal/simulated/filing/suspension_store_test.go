package filing

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func seedStoredInstructionParents(t *testing.T, st *store.Store) {
	t.Helper()
	at := time.Date(2026, 6, 18, 12, 0, 0, 0, time.UTC)
	statements := []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		  VALUES ('taxpayer-queue', 'party-queue', '000000901', '2026-01-01', 'active', $1)`, []any{at}},
		{`INSERT INTO type_registration
		  (reference, taxpayer, type, state, requested_start, requester, requested_at,
		   pack_version, revision, effective_start, created_at, updated_at)
		  VALUES ('typereg-queue', 'taxpayer-queue', 'vat', 'active', '2026-06-01',
		          'principal-owner', $1, 'EXAMPLE-1', 1, '2026-06-01', $1, $1)`, []any{at}},
		{`INSERT INTO suspension_case
		  (reference, registration, tax_type, state, revision, supervisor, reason, created_at, updated_at)
		  VALUES ('case-queue', 'typereg-queue', 'vat', 'opened', 1, 'supervisor', 'queue test', $1, $1)`, []any{at}},
		{`INSERT INTO suspension_case
		  (reference, registration, tax_type, state, revision, supervisor, reason, created_at, updated_at)
		  VALUES ('case-queue-rollback', 'typereg-queue', 'vat', 'executed', 1, 'supervisor', 'rollback test', $1, $1)`, []any{at}},
		{`INSERT INTO taxpayer_status_request
		  (reference, taxpayer, target_revision, previous_state, proposed_state, reason,
		   maker, decision_state, created_at, updated_at)
		  VALUES ('status-queue', 'taxpayer-queue', 1, 'active', 'deregistered', 'queue test',
		          'principal-maker-a', 'pending', $1, $1)`, []any{at}},
		{`INSERT INTO taxpayer_status_request
		  (reference, taxpayer, target_revision, previous_state, proposed_state, reason,
		   maker, decision_state, created_at, updated_at)
		  VALUES ('status-queue-rollback', 'taxpayer-queue', 1, 'active', 'suspended', 'rollback test',
		          'principal-maker-a', 'rejected', $1, $1)`, []any{at}},
	}
	for _, statement := range statements {
		if _, err := st.Exec(t.Context(), statement.sql, statement.args...); err != nil {
			t.Fatalf("seed queue parent: %v", err)
		}
	}
}

func TestLocalSuspensionFilingPersistsPauseInstructionOnce(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	seedStoredInstructionParents(t, st)
	adapter := NewLocalSuspensionFilingAdapter()
	created := time.Date(2026, 6, 18, 12, 0, 0, 0, time.FixedZone("offset", 3600))
	instruction := registration.FilingPauseInstruction{
		Reference: "pause-ref", CaseReference: "case-queue", Registration: "typereg-queue",
		Taxpayer: "taxpayer-queue", TaxType: "vat", CreatedAt: created,
	}
	for range 2 {
		if err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return adapter.PauseTaxType(ctx, tx, instruction)
		}); err != nil {
			t.Fatalf("PauseTaxType: %v", err)
		}
	}
	count, err := adapter.StoredInstructionCount(t.Context(), st, "pause", "case-queue", "taxpayer-queue", "typereg-queue")
	if err != nil || count != 1 {
		t.Fatalf("stored pause count = %d, %v; want 1", count, err)
	}
	if other, err := adapter.StoredInstructionCount(t.Context(), st, "pause", "other", "", ""); err != nil || other != 0 {
		t.Fatalf("stored pause count for other case = %d, %v; want 0", other, err)
	}
	var caseRef, registrationRef, taxpayer, taxType, instructionText string
	var storedAt time.Time
	if err := st.QueryRow(t.Context(), `
		SELECT case_ref, registration, taxpayer, tax_type, instruction, created_at
		FROM filing_instruction WHERE reference = $1`, "pause-ref",
	).Scan(&caseRef, &registrationRef, &taxpayer, &taxType, &instructionText, &storedAt); err != nil {
		t.Fatalf("read stored pause instruction: %v", err)
	}
	if caseRef != "case-queue" || registrationRef != "typereg-queue" || taxpayer != "taxpayer-queue" ||
		taxType != "vat" || instructionText != "pause" || !storedAt.Equal(created) {
		t.Fatalf("stored pause = %s/%s/%s/%s/%s at %s",
			caseRef, registrationRef, taxpayer, taxType, instructionText, storedAt)
	}

	rollback := instruction
	rollback.Reference = "pause-rollback"
	rollback.CaseReference = "case-queue-rollback"
	sentinel := errors.New("rollback pause")
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := adapter.PauseTaxType(ctx, tx, rollback); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("rollback transaction error = %v, want sentinel", err)
	}
	if count, err := adapter.StoredInstructionCount(t.Context(), st, "pause", "", "", ""); err != nil || count != 1 {
		t.Fatalf("stored pause count after rollback = %d, %v; want 1", count, err)
	}
}

func TestLocalSuspensionFilingPersistsDeregistrationInstructionsOnce(t *testing.T) {
	t.Parallel()
	st := storetest.New(t)
	seedStoredInstructionParents(t, st)
	adapter := NewLocalSuspensionFilingAdapter()
	created := time.Date(2026, 6, 18, 12, 0, 0, 0, time.FixedZone("offset", 3600))
	final := vatFinalInstruction(created)
	restore := vatRestoreInstruction(created)

	persistTwice(t, st, "QueueFinalPeriodInstruction", func(ctx context.Context, tx pgx.Tx) error {
		return adapter.QueueFinalPeriodInstruction(ctx, tx, final)
	})
	assertPersistedFinalInstruction(t, st, adapter, final, created)
	assertFinalInstructionDelivery(t, st, adapter, final, created)

	persistTwice(t, st, "QueueRestoreInstruction", func(ctx context.Context, tx pgx.Tx) error {
		return adapter.QueueRestoreInstruction(ctx, tx, restore)
	})
	assertPersistedRestoreInstruction(t, st, adapter, restore)
	assertDeregistrationRollbacks(t, st, adapter, final, restore)
	assertStoredInstructionQueryErrors(t, st, adapter)
}

func vatFinalInstruction(created time.Time) registration.FilingFinalPeriodInstruction {
	return registration.FilingFinalPeriodInstruction{
		Reference: "final-ref", CaseReference: "status-queue", Taxpayer: "taxpayer-queue",
		EffectiveDate: "2026-06-18", DueIntervalDays: 10, CreatedAt: created,
		Targets: []registration.FilingPeriodTarget{{
			Registration: "typereg-queue", TaxType: "vat", Frequency: "monthly",
			FinalPeriodStart: "2026-06-01", FinalPeriodEnd: "2026-06-18",
			OriginalPeriodEnd: "2026-06-30", DueDate: "2026-06-28", CancelledFrom: "2026-07-01",
			MissingReturns: []registration.FilingReturn{{Obligation: "vat-2026-06"}},
		}},
	}
}

func vatRestoreInstruction(created time.Time) registration.FilingRestoreInstruction {
	return registration.FilingRestoreInstruction{
		Reference: "restore-ref", CaseReference: "status-queue", Taxpayer: "taxpayer-queue",
		EffectiveDate: "2026-06-18", CreatedAt: created,
		Targets: []registration.FilingRestoreTarget{{
			Registration: "typereg-queue", TaxType: "vat", Frequency: "monthly",
			PeriodStart: "2026-06-01", PeriodEnd: "2026-06-30",
		}},
	}
}

func persistTwice(t *testing.T, st *store.Store, name string,
	queue func(context.Context, pgx.Tx) error,
) {
	t.Helper()
	for range 2 {
		if err := st.WithTx(t.Context(), queue); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

func assertPersistedFinalInstruction(t *testing.T, st *store.Store,
	adapter *LocalSuspensionFilingAdapter, final registration.FilingFinalPeriodInstruction, created time.Time,
) {
	t.Helper()
	stored, err := adapter.StoredFinalPeriodInstruction(t.Context(), st, "status-queue")
	if err != nil {
		t.Fatalf("StoredFinalPeriodInstruction: %v", err)
	}
	if stored.Reference != final.Reference || stored.CaseReference != final.CaseReference ||
		stored.Taxpayer != final.Taxpayer || stored.EffectiveDate != final.EffectiveDate ||
		stored.DueIntervalDays != final.DueIntervalDays || stored.Instruction != "truncate" ||
		len(stored.Targets) != 1 || stored.Targets[0].FinalPeriodEnd != "2026-06-18" ||
		len(stored.Targets[0].MissingReturns) != 1 ||
		stored.Targets[0].MissingReturns[0].Obligation != "vat-2026-06" {
		t.Fatalf("stored final-period instruction = %+v", stored)
	}
	if !stored.CreatedAt.Equal(created) {
		t.Fatalf("stored created_at = %s, want %s", stored.CreatedAt, created)
	}
	if count, err := adapter.StoredInstructionCount(t.Context(), st,
		"truncate", "status-queue", "", ""); err != nil || count != 1 {
		t.Fatalf("stored truncate count = %d, %v; want 1", count, err)
	}
}

func assertFinalInstructionDelivery(t *testing.T, st *store.Store,
	adapter *LocalSuspensionFilingAdapter, final registration.FilingFinalPeriodInstruction, created time.Time,
) {
	t.Helper()
	count, complete, err := adapter.StoredInstructionDelivery(t.Context(), st, "truncate", "status-queue", "")
	if err != nil || count != 1 || complete {
		t.Fatalf("delivery state = %d/%v, %v; want 1 undelivered", count, complete, err)
	}
	if _, err := st.Exec(t.Context(),
		`UPDATE deregistration_filing_instruction SET delivered_at = $1 WHERE reference = $2`,
		created.UTC(), final.Reference); err != nil {
		t.Fatalf("mark truncate delivered: %v", err)
	}
	count, complete, err = adapter.StoredInstructionDelivery(t.Context(), st, "truncate", "status-queue", "")
	if err != nil || count != 1 || !complete {
		t.Fatalf("delivery state after mark = %d/%v, %v; want 1 complete", count, complete, err)
	}
}

func assertPersistedRestoreInstruction(t *testing.T, st *store.Store,
	adapter *LocalSuspensionFilingAdapter, restore registration.FilingRestoreInstruction,
) {
	t.Helper()
	if count, err := adapter.StoredInstructionCount(t.Context(), st,
		"restore", "status-queue", "", ""); err != nil || count != 1 {
		t.Fatalf("stored restore count = %d, %v; want 1", count, err)
	}
	decoded, err := adapter.StoredRestoreInstruction(t.Context(), st, "status-queue")
	if err != nil {
		t.Fatalf("StoredRestoreInstruction: %v", err)
	}
	if decoded.Reference != restore.Reference || decoded.Instruction != "restore" ||
		len(decoded.Targets) != 1 || decoded.Targets[0].PeriodEnd != "2026-06-30" {
		t.Fatalf("stored restore = %+v", decoded)
	}
}

func assertDeregistrationRollbacks(t *testing.T, st *store.Store,
	adapter *LocalSuspensionFilingAdapter, final registration.FilingFinalPeriodInstruction,
	restore registration.FilingRestoreInstruction,
) {
	t.Helper()
	sentinel := errors.New("rollback deregistration")
	rollbackFinal := final
	rollbackFinal.Reference = "final-rollback"
	rollbackFinal.CaseReference = "status-queue-rollback"
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := adapter.QueueFinalPeriodInstruction(ctx, tx, rollbackFinal); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("rollback final transaction error = %v, want sentinel", err)
	}
	if count, err := adapter.StoredInstructionCount(t.Context(), st,
		"truncate", "", "", ""); err != nil || count != 1 {
		t.Fatalf("stored truncate count after rollback = %d, %v; want 1", count, err)
	}
	rollbackRestore := restore
	rollbackRestore.Reference = "restore-rollback"
	rollbackRestore.CaseReference = "status-queue-rollback"
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := adapter.QueueRestoreInstruction(ctx, tx, rollbackRestore); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("rollback restore transaction error = %v, want sentinel", err)
	}
}

func assertStoredInstructionQueryErrors(t *testing.T, st *store.Store, adapter *LocalSuspensionFilingAdapter) {
	t.Helper()
	ctx := t.Context()
	if _, err := adapter.StoredInstructionCount(ctx, nil, "pause", "", "", ""); err == nil {
		t.Fatal("nil store count accepted")
	}
	if _, err := adapter.StoredInstructionCount(ctx, st, "other", "", "", ""); err == nil {
		t.Fatal("unknown instruction count accepted")
	}
	if _, err := adapter.StoredInstructionCount(ctx, st, "truncate", "", "", "typereg-queue"); err == nil {
		t.Fatal("deregistration count accepted registration filter")
	}
	if _, _, err := adapter.StoredInstructionDelivery(ctx, nil, "truncate", "", ""); err == nil {
		t.Fatal("nil store delivery accepted")
	}
	if _, _, err := adapter.StoredInstructionDelivery(ctx, st, "pause", "", ""); err == nil {
		t.Fatal("pause delivery accepted")
	}
	if _, err := adapter.StoredFinalPeriodInstruction(ctx, nil, "status-queue"); err == nil {
		t.Fatal("nil store final instruction accepted")
	}
	if _, err := adapter.StoredFinalPeriodInstruction(ctx, st, "missing-case"); err == nil ||
		!strings.Contains(err.Error(), "read stored final-period instruction") {
		t.Fatalf("missing final instruction error = %v", err)
	}
	if _, err := adapter.StoredRestoreInstruction(ctx, nil, "status-queue"); err == nil {
		t.Fatal("nil store restore instruction accepted")
	}
	if _, err := adapter.StoredRestoreInstruction(ctx, st, "missing-case"); err == nil ||
		!strings.Contains(err.Error(), "read stored restore instruction") {
		t.Fatalf("missing restore instruction error = %v", err)
	}
	if _, err := st.Exec(ctx, `
		INSERT INTO deregistration_filing_instruction
		  (reference, case_ref, taxpayer, instruction, payload, created_at)
		VALUES ('malformed-final', 'status-queue-rollback', 'taxpayer-queue', 'truncate',
		        '{"targets":"bad"}'::jsonb, now()),
		       ('malformed-restore', 'status-queue-rollback', 'taxpayer-queue', 'restore',
		        '{"targets":"bad"}'::jsonb, now())`); err != nil {
		t.Fatalf("seed malformed instructions: %v", err)
	}
	if _, err := adapter.StoredFinalPeriodInstruction(ctx, st, "status-queue-rollback"); err == nil ||
		!strings.Contains(err.Error(), "decode stored final-period instruction") {
		t.Fatalf("malformed final instruction error = %v", err)
	}
	if _, err := adapter.StoredRestoreInstruction(ctx, st, "status-queue-rollback"); err == nil ||
		!strings.Contains(err.Error(), "decode stored restore instruction") {
		t.Fatalf("malformed restore instruction error = %v", err)
	}
}
