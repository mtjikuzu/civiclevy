package registration

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type storeInstructionTx struct {
	pgx.Tx
	calls int
	err   error
}

func (tx *storeInstructionTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	tx.calls++
	return pgconn.CommandTag{}, tx.err
}

func TestStoreFilingPauseInstructionValidationAndPersistence(t *testing.T) {
	t.Parallel()
	var nilInstruction *FilingPauseInstruction
	if err := StoreFilingPauseInstruction(t.Context(), nil, nilInstruction); err == nil {
		t.Fatal("nil pause instruction accepted")
	}
	badSchema := FilingPauseInstruction{PayloadSchema: domain.PayloadSchema{SchemaID: "Other", SchemaVersion: 1}}
	if err := StoreFilingPauseInstruction(t.Context(), nil, &badSchema); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("malformed pause schema error = %v", err)
	}
	unknownSchema := FilingPauseInstruction{PayloadSchema: domain.PayloadSchema{SchemaID: filingPauseSchema, SchemaVersion: 99}}
	if err := StoreFilingPauseInstruction(t.Context(), nil, &unknownSchema); !errors.Is(err, domain.ErrUnknownVersion) {
		t.Fatalf("unknown pause schema error = %v", err)
	}
	valid := FilingPauseInstruction{
		Reference: "pause-store", CaseReference: "case-store", Registration: "reg-store",
		Taxpayer: "taxpayer-store", TaxType: "vat", CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.FixedZone("x", 3600)),
	}
	if err := StoreFilingPauseInstruction(t.Context(), nil, &valid); err == nil || !strings.Contains(err.Error(), "transaction unavailable") {
		t.Fatalf("pause without transaction = %v", err)
	}
	tx := &storeInstructionTx{}
	if err := StoreFilingPauseInstruction(t.Context(), tx, &FilingPauseInstruction{}); err == nil || !strings.Contains(err.Error(), "missing required field") {
		t.Fatalf("incomplete pause = %v", err)
	}
	if err := StoreFilingPauseInstruction(t.Context(), tx, &valid); err != nil {
		t.Fatalf("store pause: %v", err)
	}
	if valid.Instruction != "pause" || valid.PayloadSchema != domain.VersionOne(filingPauseSchema) || tx.calls != 1 {
		t.Fatalf("normalized pause = %+v calls=%d", valid, tx.calls)
	}
	tx.err = errors.New("insert failed")
	if err := StoreFilingPauseInstruction(t.Context(), tx, &valid); err == nil || !strings.Contains(err.Error(), "record filing pause instruction") {
		t.Fatalf("pause exec error = %v", err)
	}
}

func TestStoreFilingFinalPeriodInstructionValidationAndPersistence(t *testing.T) {
	t.Parallel()
	var nilInstruction *FilingFinalPeriodInstruction
	if err := StoreFilingFinalPeriodInstruction(t.Context(), nil, nilInstruction); err == nil {
		t.Fatal("nil final period instruction accepted")
	}
	badSchema := FilingFinalPeriodInstruction{PayloadSchema: domain.PayloadSchema{SchemaID: "Other", SchemaVersion: 1}}
	if err := StoreFilingFinalPeriodInstruction(t.Context(), nil, &badSchema); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("malformed final period schema error = %v", err)
	}
	valid := FilingFinalPeriodInstruction{
		Reference: "final-store", CaseReference: "case-store", Taxpayer: "taxpayer-store",
		EffectiveDate: "2026-12-01", CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}
	if err := StoreFilingFinalPeriodInstruction(t.Context(), nil, &valid); err == nil || !strings.Contains(err.Error(), "transaction unavailable") {
		t.Fatalf("final period without transaction = %v", err)
	}
	tx := &storeInstructionTx{}
	if err := StoreFilingFinalPeriodInstruction(t.Context(), tx, &FilingFinalPeriodInstruction{}); err == nil || !strings.Contains(err.Error(), "missing required field") {
		t.Fatalf("incomplete final period = %v", err)
	}
	invalid := valid
	invalid.Instruction = "pause"
	if err := StoreFilingFinalPeriodInstruction(t.Context(), tx, &invalid); err == nil || !strings.Contains(err.Error(), "invalid instruction") {
		t.Fatalf("invalid final period instruction = %v", err)
	}
	if err := StoreFilingFinalPeriodInstruction(t.Context(), tx, &valid); err != nil {
		t.Fatalf("store final period: %v", err)
	}
	if valid.Instruction != FilingInstructionTruncate || valid.Targets == nil ||
		valid.PayloadSchema != domain.VersionOne(finalPeriodSchema) || tx.calls != 1 {
		t.Fatalf("normalized final period = %+v calls=%d", valid, tx.calls)
	}
	tx.err = errors.New("insert failed")
	if err := StoreFilingFinalPeriodInstruction(t.Context(), tx, &valid); err == nil || !strings.Contains(err.Error(), "record filing final-period instruction") {
		t.Fatalf("final period exec error = %v", err)
	}
}

func TestStoreFilingRestoreInstructionValidationAndPersistence(t *testing.T) {
	t.Parallel()
	var nilInstruction *FilingRestoreInstruction
	if err := StoreFilingRestoreInstruction(t.Context(), nil, nilInstruction); err == nil {
		t.Fatal("nil restore instruction accepted")
	}
	badSchema := FilingRestoreInstruction{PayloadSchema: domain.PayloadSchema{SchemaID: "Other", SchemaVersion: 1}}
	if err := StoreFilingRestoreInstruction(t.Context(), nil, &badSchema); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("malformed restore schema error = %v", err)
	}
	valid := FilingRestoreInstruction{
		Reference: "restore-store", CaseReference: "case-store", Taxpayer: "taxpayer-store",
		CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
	}
	if err := StoreFilingRestoreInstruction(t.Context(), nil, &valid); err == nil || !strings.Contains(err.Error(), "transaction unavailable") {
		t.Fatalf("restore without transaction = %v", err)
	}
	tx := &storeInstructionTx{}
	if err := StoreFilingRestoreInstruction(t.Context(), tx, &FilingRestoreInstruction{}); err == nil || !strings.Contains(err.Error(), "missing required field") {
		t.Fatalf("incomplete restore = %v", err)
	}
	invalid := valid
	invalid.Instruction = "pause"
	if err := StoreFilingRestoreInstruction(t.Context(), tx, &invalid); err == nil || !strings.Contains(err.Error(), "invalid instruction") {
		t.Fatalf("invalid restore instruction = %v", err)
	}
	if err := StoreFilingRestoreInstruction(t.Context(), tx, &valid); err != nil {
		t.Fatalf("store restore: %v", err)
	}
	if valid.Instruction != FilingInstructionRestore || valid.Targets == nil ||
		valid.PayloadSchema != domain.VersionOne(restoreSchema) || tx.calls != 1 {
		t.Fatalf("normalized restore = %+v calls=%d", valid, tx.calls)
	}
	tx.err = errors.New("insert failed")
	if err := StoreFilingRestoreInstruction(t.Context(), tx, &valid); err == nil || !strings.Contains(err.Error(), "record filing restore instruction") {
		t.Fatalf("restore exec error = %v", err)
	}
}
