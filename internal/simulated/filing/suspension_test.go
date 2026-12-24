package filing

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

type recordingTx struct {
	pgx.Tx
	args  [][]any
	err   error
	calls int
}

func (t *recordingTx) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	t.calls++
	t.args = append(t.args, append([]any(nil), args...))
	if t.err != nil {
		return pgconn.CommandTag{}, t.err
	}
	return pgconn.CommandTag{}, nil
}

func TestLocalSuspensionFilingUnpostedReturns(t *testing.T) {
	t.Parallel()
	adapter := NewLocalSuspensionFilingAdapter()
	adapter.SeedUnpostedReturn("tax", "vat", registration.UnpostedReturn{Obligation: "o1", UnpostedAt: time.Unix(1, 0)})
	adapter.SeedUnpostedReturn("tax", "vat", registration.UnpostedReturn{Obligation: "o2", TaxType: "vat"})
	adapter.MarkPosted("tax", "vat", "o1")
	adapter.MarkPosted("tax", "vat", "unknown")
	got, err := adapter.UnpostedReturns(t.Context(), registration.UnpostedReturnsQuery{Taxpayer: "tax", TaxType: "vat"})
	if err != nil || len(got) != 1 || got[0].Obligation != "o2" || got[0].TaxType != "vat" || got[0].Processed {
		t.Fatalf("unposted returns = %+v, %v", got, err)
	}
	if _, err := adapter.UnpostedReturns(t.Context(), registration.UnpostedReturnsQuery{}); err == nil {
		t.Fatal("empty tax type accepted")
	}
	if got, err := adapter.UnpostedReturns(t.Context(), registration.UnpostedReturnsQuery{
		Taxpayer: "other", TaxType: "vat",
	}); err != nil || len(got) != 0 {
		t.Fatalf("other taxpayer returns = %+v, %v", got, err)
	}

	var zero LocalSuspensionFilingAdapter
	zero.SeedUnpostedReturn("tax", "income_tax", registration.UnpostedReturn{Obligation: "i1"})
	got, err = zero.UnpostedReturns(t.Context(), registration.UnpostedReturnsQuery{Taxpayer: "tax", TaxType: "income_tax"})
	if err != nil || len(got) != 1 || got[0].TaxType != "income_tax" {
		t.Fatalf("zero-value adapter returns = %+v, %v", got, err)
	}
}

func TestLocalSuspensionFilingPauseInstructions(t *testing.T) {
	t.Parallel()
	adapter := NewLocalSuspensionFilingAdapter()
	tx := &recordingTx{}
	local := time.FixedZone("offset", 3600)
	created := time.Date(2026, 6, 18, 12, 0, 0, 0, local)
	instruction := registration.FilingPauseInstruction{
		Reference: "ref-1", CaseReference: "case-1", Registration: "reg-1",
		Taxpayer: "tax", TaxType: "vat", CreatedAt: created,
	}
	if err := adapter.PauseTaxType(t.Context(), tx, instruction); err != nil {
		t.Fatalf("PauseTaxType: %v", err)
	}
	if tx.calls != 1 || len(tx.args) != 1 || len(tx.args[0]) != 7 {
		t.Fatalf("pause exec = %d calls, args %+v", tx.calls, tx.args)
	}
	if got := tx.args[0][6].(time.Time); got.Location() != time.UTC || !got.Equal(created) {
		t.Fatalf("stored created_at = %v, want UTC instant", got)
	}
	got := adapter.PauseInstructions()
	if len(got) != 1 || got[0].Instruction != "pause" || got[0].PayloadSchema != domain.VersionOne(pauseSchema) {
		t.Fatalf("pause instructions = %+v", got)
	}
	if err := adapter.PauseTaxType(t.Context(), tx, instruction); err != nil {
		t.Fatalf("replayed PauseTaxType: %v", err)
	}
	if len(adapter.PauseInstructions()) != 1 || tx.calls != 2 {
		t.Fatalf("replayed pause = %+v calls=%d", adapter.PauseInstructions(), tx.calls)
	}
	if err := adapter.PauseTaxType(t.Context(), nil, instruction); err == nil ||
		!strings.Contains(err.Error(), "transaction unavailable") {
		t.Fatalf("nil transaction error = %v", err)
	}
	if err := adapter.PauseTaxType(t.Context(), tx, registration.FilingPauseInstruction{}); err == nil ||
		!strings.Contains(err.Error(), "missing required field") {
		t.Fatalf("missing fields error = %v", err)
	}
	unknown := registration.FilingPauseInstruction{
		PayloadSchema: domain.PayloadSchema{SchemaID: pauseSchema, SchemaVersion: 99},
	}
	if err := adapter.PauseTaxType(t.Context(), tx, unknown); !errors.Is(err, domain.ErrUnknownVersion) {
		t.Fatalf("unknown version error = %v", err)
	}
	bad := registration.FilingPauseInstruction{
		PayloadSchema: domain.PayloadSchema{SchemaID: "Other", SchemaVersion: 1},
	}
	if err := adapter.PauseTaxType(t.Context(), tx, bad); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("wrong schema error = %v", err)
	}
	failing := &recordingTx{err: errors.New("insert failed")}
	if err := adapter.PauseTaxType(t.Context(), failing, instruction); err == nil ||
		!strings.Contains(err.Error(), "record filing pause instruction: insert failed") {
		t.Fatalf("exec error = %v", err)
	}
}

func TestLocalSuspensionFilingQueueInstructions(t *testing.T) {
	t.Parallel()
	adapter := NewLocalSuspensionFilingAdapter()
	created := time.Date(2026, 6, 18, 12, 0, 0, 0, time.FixedZone("offset", 3600))
	finalIn := registration.FilingFinalPeriodInstruction{
		Reference: "final-1", CaseReference: "case-1", Taxpayer: "tax",
		EffectiveDate: "2026-06-18", CreatedAt: created,
	}
	tx := &recordingTx{}
	if err := adapter.QueueFinalPeriodInstruction(t.Context(), tx, finalIn); err != nil {
		t.Fatalf("QueueFinalPeriodInstruction: %v", err)
	}
	if tx.calls != 1 || len(tx.args[0]) != 6 {
		t.Fatalf("final exec calls=%d args=%+v", tx.calls, tx.args)
	}
	if tx.args[0][3] != registration.FilingInstructionTruncate {
		t.Fatalf("final instruction = %v", tx.args[0][3])
	}
	if got := tx.args[0][5].(time.Time); got.Location() != time.UTC || !got.Equal(created) {
		t.Fatalf("stored created_at = %v, want UTC", got)
	}
	var stored registration.FilingFinalPeriodInstruction
	if err := json.Unmarshal(tx.args[0][4].([]byte), &stored); err != nil {
		t.Fatalf("decode final payload: %v", err)
	}
	if stored.PayloadSchema != domain.VersionOne(finalPeriodSchema) ||
		stored.Instruction != registration.FilingInstructionTruncate || stored.Targets == nil || len(stored.Targets) != 0 {
		t.Fatalf("stored final instruction = %+v", stored)
	}
	if err := adapter.QueueFinalPeriodInstruction(t.Context(), nil, finalIn); err == nil ||
		!strings.Contains(err.Error(), "transaction unavailable") {
		t.Fatalf("final nil tx error = %v", err)
	}
	if err := adapter.QueueFinalPeriodInstruction(t.Context(), tx, registration.FilingFinalPeriodInstruction{}); err == nil ||
		!strings.Contains(err.Error(), "missing required field") {
		t.Fatalf("final missing fields error = %v", err)
	}
	invalidFinal := finalIn
	invalidFinal.Instruction = "pause"
	if err := adapter.QueueFinalPeriodInstruction(t.Context(), tx, invalidFinal); err == nil ||
		!strings.Contains(err.Error(), "invalid instruction") {
		t.Fatalf("final invalid instruction error = %v", err)
	}
	unknown := finalIn
	unknown.PayloadSchema = domain.PayloadSchema{SchemaID: finalPeriodSchema, SchemaVersion: 99}
	if err := adapter.QueueFinalPeriodInstruction(t.Context(), tx, unknown); !errors.Is(err, domain.ErrUnknownVersion) {
		t.Fatalf("final unknown version error = %v", err)
	}
	failing := &recordingTx{err: errors.New("insert failed")}
	if err := adapter.QueueFinalPeriodInstruction(t.Context(), failing, finalIn); err == nil ||
		!strings.Contains(err.Error(), "record filing final-period instruction: insert failed") {
		t.Fatalf("final exec error = %v", err)
	}

	restoreIn := registration.FilingRestoreInstruction{
		Reference: "restore-1", CaseReference: "case-1", Taxpayer: "tax", CreatedAt: created,
	}
	tx = &recordingTx{}
	if err := adapter.QueueRestoreInstruction(t.Context(), tx, restoreIn); err != nil {
		t.Fatalf("QueueRestoreInstruction: %v", err)
	}
	if tx.calls != 1 || len(tx.args[0]) != 6 || tx.args[0][3] != registration.FilingInstructionRestore {
		t.Fatalf("restore exec calls=%d args=%+v", tx.calls, tx.args)
	}
	var storedRestore registration.FilingRestoreInstruction
	if err := json.Unmarshal(tx.args[0][4].([]byte), &storedRestore); err != nil {
		t.Fatalf("decode restore payload: %v", err)
	}
	if storedRestore.PayloadSchema != domain.VersionOne(restoreSchema) ||
		storedRestore.Instruction != registration.FilingInstructionRestore || storedRestore.Targets == nil ||
		len(storedRestore.Targets) != 0 {
		t.Fatalf("stored restore instruction = %+v", storedRestore)
	}
	if err := adapter.QueueRestoreInstruction(t.Context(), nil, restoreIn); err == nil ||
		!strings.Contains(err.Error(), "transaction unavailable") {
		t.Fatalf("restore nil tx error = %v", err)
	}
	if err := adapter.QueueRestoreInstruction(t.Context(), tx, registration.FilingRestoreInstruction{}); err == nil ||
		!strings.Contains(err.Error(), "missing required field") {
		t.Fatalf("restore missing fields error = %v", err)
	}
	invalidRestore := restoreIn
	invalidRestore.Instruction = "pause"
	if err := adapter.QueueRestoreInstruction(t.Context(), tx, invalidRestore); err == nil ||
		!strings.Contains(err.Error(), "invalid instruction") {
		t.Fatalf("restore invalid instruction error = %v", err)
	}
	unknownRestore := restoreIn
	unknownRestore.PayloadSchema = domain.PayloadSchema{SchemaID: restoreSchema, SchemaVersion: 99}
	if err := adapter.QueueRestoreInstruction(t.Context(), tx, unknownRestore); !errors.Is(err, domain.ErrUnknownVersion) {
		t.Fatalf("restore unknown version error = %v", err)
	}
	failing = &recordingTx{err: errors.New("insert failed")}
	if err := adapter.QueueRestoreInstruction(t.Context(), failing, restoreIn); err == nil ||
		!strings.Contains(err.Error(), "record filing restore instruction: insert failed") {
		t.Fatalf("restore exec error = %v", err)
	}
}

func TestLocalSuspensionFilingReceivedInstructions(t *testing.T) {
	t.Parallel()
	adapter := NewLocalSuspensionFilingAdapter()
	restore := registration.FilingRestoreInstruction{
		Reference: "restore-1", Targets: []registration.FilingRestoreTarget{{Registration: "reg-1"}},
	}
	adapter.ReceiveRestoreInstruction("restore-1", restore)
	if adapter.DeliveryCount() != 1 || adapter.DeliveryOrder("restore-1") != 1 || adapter.DeliveryOrder("missing") != 0 {
		t.Fatalf("delivery order after restore = count %d, order %d", adapter.DeliveryCount(), adapter.DeliveryOrder("restore-1"))
	}
	replayed := restore
	replayed.Reference = "ignored"
	adapter.ReceiveRestoreInstruction("restore-1", replayed)
	if got := adapter.RestoreInstructions(); len(got) != 1 || got[0].Reference != "restore-1" {
		t.Fatalf("replayed restore changed state: %+v", got)
	}
	adapter.ReceiveRestoreInstruction("restore-2", restore)
	if adapter.DeliveryOrder("restore-2") != 2 {
		t.Fatalf("second restore order = %d, want 2", adapter.DeliveryOrder("restore-2"))
	}

	finalIn := registration.FilingFinalPeriodInstruction{
		Reference: "final-1", Targets: []registration.FilingPeriodTarget{{Registration: "reg-1"}},
	}
	sentinel := errors.New("prepare failed")
	called := 0
	err := adapter.ReceiveFinalPeriodInstruction(t.Context(), "final-1", finalIn,
		func(context.Context, registration.FilingFinalPeriodInstruction) error {
			called++
			return sentinel
		})
	if !errors.Is(err, sentinel) || called != 1 || adapter.DeliveryOrder("final-1") != 0 ||
		adapter.DeliveryCount() != 2 || len(adapter.FinalPeriodInstructions()) != 0 {
		t.Fatalf("failed prepare = %v calls=%d count=%d finals=%d", err, called,
			adapter.DeliveryCount(), len(adapter.FinalPeriodInstructions()))
	}
	err = adapter.ReceiveFinalPeriodInstruction(t.Context(), "final-1", finalIn,
		func(_ context.Context, got registration.FilingFinalPeriodInstruction) error {
			called++
			if got.Reference != finalIn.Reference || len(got.Targets) != 1 {
				t.Fatalf("prepare received %+v", got)
			}
			return nil
		})
	if err != nil || called != 2 || adapter.DeliveryOrder("final-1") != 3 || adapter.DeliveryCount() != 3 {
		t.Fatalf("successful prepare = %v calls=%d count=%d order=%d", err, called,
			adapter.DeliveryCount(), adapter.DeliveryOrder("final-1"))
	}
	replayedPrepare := 0
	if err := adapter.ReceiveFinalPeriodInstruction(t.Context(), "final-1", finalIn,
		func(context.Context, registration.FilingFinalPeriodInstruction) error {
			replayedPrepare++
			return sentinel
		}); err != nil || replayedPrepare != 0 {
		t.Fatalf("replayed final prepare = %v calls=%d", err, replayedPrepare)
	}
	if err := adapter.ReceiveFinalPeriodInstruction(t.Context(), "final-2", finalIn, nil); err != nil {
		t.Fatalf("final without prepare: %v", err)
	}
	if adapter.DeliveryCount() != 4 || adapter.DeliveryOrder("final-2") != 4 {
		t.Fatalf("final-2 delivery = count %d order %d", adapter.DeliveryCount(), adapter.DeliveryOrder("final-2"))
	}

	finals := adapter.FinalPeriodInstructions()
	finals[0].Targets[0].Registration = "changed"
	freshFinals := adapter.FinalPeriodInstructions()
	if len(freshFinals) != 2 || freshFinals[0].Targets[0].Registration != "reg-1" {
		t.Fatalf("final instructions not copied: %+v", freshFinals)
	}
	restores := adapter.RestoreInstructions()
	restores[0].Reference = "changed"
	freshRestores := adapter.RestoreInstructions()
	if freshRestores[0].Reference != "restore-1" {
		t.Fatalf("restore instructions not copied: %+v", freshRestores)
	}
}
