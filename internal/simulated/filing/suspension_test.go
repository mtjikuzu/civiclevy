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

func requireNoError(t *testing.T, err error, label string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", label, err)
	}
}

func requireErrorContains(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want containing %q", err, want)
	}
}

func requireErrorIs(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("error = %v, want %v", err, want)
	}
}

func requireThat(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

func TestLocalSuspensionFilingUnpostedReturns(t *testing.T) {
	t.Parallel()
	adapter := NewLocalSuspensionFilingAdapter()
	adapter.SeedUnpostedReturn("tax", "vat", registration.UnpostedReturn{Obligation: "o1", UnpostedAt: time.Unix(1, 0)})
	adapter.SeedUnpostedReturn("tax", "vat", registration.UnpostedReturn{Obligation: "o2", TaxType: "vat"})
	adapter.MarkPosted("tax", "vat", "o1")
	adapter.MarkPosted("tax", "vat", "unknown")
	got, err := adapter.UnpostedReturns(t.Context(), registration.UnpostedReturnsQuery{Taxpayer: "tax", TaxType: "vat"})
	requireNoError(t, err, "unposted returns")
	requireThat(t, len(got) == 1 && got[0].Obligation == "o2" && got[0].TaxType == "vat" && !got[0].Processed,
		"unposted returns = %+v", got)
	_, err = adapter.UnpostedReturns(t.Context(), registration.UnpostedReturnsQuery{})
	requireErrorContains(t, err, "requires a tax type")
	got, err = adapter.UnpostedReturns(t.Context(), registration.UnpostedReturnsQuery{
		Taxpayer: "other", TaxType: "vat",
	})
	requireNoError(t, err, "other taxpayer returns")
	requireThat(t, len(got) == 0, "other taxpayer returns = %+v", got)

	var zero LocalSuspensionFilingAdapter
	zero.SeedUnpostedReturn("tax", "income_tax", registration.UnpostedReturn{Obligation: "i1"})
	got, err = zero.UnpostedReturns(t.Context(), registration.UnpostedReturnsQuery{Taxpayer: "tax", TaxType: "income_tax"})
	requireNoError(t, err, "zero-value adapter returns")
	requireThat(t, len(got) == 1 && got[0].TaxType == "income_tax", "zero-value adapter returns = %+v", got)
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
	requireNoError(t, adapter.PauseTaxType(t.Context(), tx, instruction), "PauseTaxType")
	requireThat(t, tx.calls == 1 && len(tx.args) == 1 && len(tx.args[0]) == 7,
		"pause exec = %d calls, args %+v", tx.calls, tx.args)
	storedAt, ok := tx.args[0][6].(time.Time)
	requireThat(t, ok && storedAt.Location() == time.UTC && storedAt.Equal(created),
		"stored created_at = %v, want UTC instant", tx.args[0][6])
	got := adapter.PauseInstructions()
	requireThat(t, len(got) == 1 && got[0].Instruction == "pause" &&
		got[0].PayloadSchema == domain.VersionOne(pauseSchema), "pause instructions = %+v", got)
	requireNoError(t, adapter.PauseTaxType(t.Context(), tx, instruction), "replayed PauseTaxType")
	requireThat(t, len(adapter.PauseInstructions()) == 1 && tx.calls == 2,
		"replayed pause = %+v calls=%d", adapter.PauseInstructions(), tx.calls)
	assertPauseInstructionErrors(t, adapter, tx, instruction)
}

func assertPauseInstructionErrors(t *testing.T, adapter *LocalSuspensionFilingAdapter,
	tx *recordingTx, instruction registration.FilingPauseInstruction,
) {
	t.Helper()
	err := adapter.PauseTaxType(t.Context(), nil, instruction)
	requireErrorContains(t, err, "transaction unavailable")
	err = adapter.PauseTaxType(t.Context(), tx, registration.FilingPauseInstruction{})
	requireErrorContains(t, err, "missing required field")
	unknown := registration.FilingPauseInstruction{
		PayloadSchema: domain.PayloadSchema{SchemaID: pauseSchema, SchemaVersion: 99},
	}
	requireErrorIs(t, adapter.PauseTaxType(t.Context(), tx, unknown), domain.ErrUnknownVersion)
	bad := registration.FilingPauseInstruction{
		PayloadSchema: domain.PayloadSchema{SchemaID: "Other", SchemaVersion: 1},
	}
	requireErrorIs(t, adapter.PauseTaxType(t.Context(), tx, bad), domain.ErrMalformedPayload)
	failing := &recordingTx{err: errors.New("insert failed")}
	err = adapter.PauseTaxType(t.Context(), failing, instruction)
	requireErrorContains(t, err, "record filing pause instruction: insert failed")
}

func TestLocalSuspensionFilingQueueFinalPeriodInstruction(t *testing.T) {
	t.Parallel()
	adapter := NewLocalSuspensionFilingAdapter()
	created := time.Date(2026, 6, 18, 12, 0, 0, 0, time.FixedZone("offset", 3600))
	finalIn := registration.FilingFinalPeriodInstruction{
		Reference: "final-1", CaseReference: "case-1", Taxpayer: "tax",
		EffectiveDate: "2026-06-18", CreatedAt: created,
	}
	tx := &recordingTx{}
	requireNoError(t, adapter.QueueFinalPeriodInstruction(t.Context(), tx, finalIn), "QueueFinalPeriodInstruction")
	requireThat(t, tx.calls == 1 && len(tx.args[0]) == 6, "final exec calls=%d args=%+v", tx.calls, tx.args)
	requireThat(t, tx.args[0][3] == registration.FilingInstructionTruncate,
		"final instruction = %v", tx.args[0][3])
	storedAt, ok := tx.args[0][5].(time.Time)
	requireThat(t, ok && storedAt.Location() == time.UTC && storedAt.Equal(created),
		"stored created_at = %v, want UTC", tx.args[0][5])
	var stored registration.FilingFinalPeriodInstruction
	requireNoError(t, json.Unmarshal(tx.args[0][4].([]byte), &stored), "decode final payload")
	requireThat(t, stored.PayloadSchema == domain.VersionOne(finalPeriodSchema) &&
		stored.Instruction == registration.FilingInstructionTruncate &&
		stored.Targets != nil && len(stored.Targets) == 0, "stored final instruction = %+v", stored)
	assertQueueFinalErrors(t, adapter, tx, finalIn)
}

func assertQueueFinalErrors(t *testing.T, adapter *LocalSuspensionFilingAdapter,
	tx *recordingTx, finalIn registration.FilingFinalPeriodInstruction,
) {
	t.Helper()
	err := adapter.QueueFinalPeriodInstruction(t.Context(), nil, finalIn)
	requireErrorContains(t, err, "transaction unavailable")
	err = adapter.QueueFinalPeriodInstruction(t.Context(), tx, registration.FilingFinalPeriodInstruction{})
	requireErrorContains(t, err, "missing required field")
	invalid := finalIn
	invalid.Instruction = "pause"
	err = adapter.QueueFinalPeriodInstruction(t.Context(), tx, invalid)
	requireErrorContains(t, err, "invalid instruction")
	unknown := finalIn
	unknown.PayloadSchema = domain.PayloadSchema{SchemaID: finalPeriodSchema, SchemaVersion: 99}
	requireErrorIs(t, adapter.QueueFinalPeriodInstruction(t.Context(), tx, unknown), domain.ErrUnknownVersion)
	failing := &recordingTx{err: errors.New("insert failed")}
	err = adapter.QueueFinalPeriodInstruction(t.Context(), failing, finalIn)
	requireErrorContains(t, err, "record filing final-period instruction: insert failed")
}

func TestLocalSuspensionFilingQueueRestoreInstruction(t *testing.T) {
	t.Parallel()
	adapter := NewLocalSuspensionFilingAdapter()
	created := time.Date(2026, 6, 18, 12, 0, 0, 0, time.FixedZone("offset", 3600))
	restoreIn := registration.FilingRestoreInstruction{
		Reference: "restore-1", CaseReference: "case-1", Taxpayer: "tax", CreatedAt: created,
	}
	tx := &recordingTx{}
	requireNoError(t, adapter.QueueRestoreInstruction(t.Context(), tx, restoreIn), "QueueRestoreInstruction")
	requireThat(t, tx.calls == 1 && len(tx.args[0]) == 6 &&
		tx.args[0][3] == registration.FilingInstructionRestore, "restore exec calls=%d args=%+v", tx.calls, tx.args)
	var stored registration.FilingRestoreInstruction
	requireNoError(t, json.Unmarshal(tx.args[0][4].([]byte), &stored), "decode restore payload")
	requireThat(t, stored.PayloadSchema == domain.VersionOne(restoreSchema) &&
		stored.Instruction == registration.FilingInstructionRestore &&
		stored.Targets != nil && len(stored.Targets) == 0, "stored restore instruction = %+v", stored)
	assertQueueRestoreErrors(t, adapter, tx, restoreIn)
}

func assertQueueRestoreErrors(t *testing.T, adapter *LocalSuspensionFilingAdapter,
	tx *recordingTx, restoreIn registration.FilingRestoreInstruction,
) {
	t.Helper()
	err := adapter.QueueRestoreInstruction(t.Context(), nil, restoreIn)
	requireErrorContains(t, err, "transaction unavailable")
	err = adapter.QueueRestoreInstruction(t.Context(), tx, registration.FilingRestoreInstruction{})
	requireErrorContains(t, err, "missing required field")
	invalid := restoreIn
	invalid.Instruction = "pause"
	err = adapter.QueueRestoreInstruction(t.Context(), tx, invalid)
	requireErrorContains(t, err, "invalid instruction")
	unknown := restoreIn
	unknown.PayloadSchema = domain.PayloadSchema{SchemaID: restoreSchema, SchemaVersion: 99}
	requireErrorIs(t, adapter.QueueRestoreInstruction(t.Context(), tx, unknown), domain.ErrUnknownVersion)
	failing := &recordingTx{err: errors.New("insert failed")}
	err = adapter.QueueRestoreInstruction(t.Context(), failing, restoreIn)
	requireErrorContains(t, err, "record filing restore instruction: insert failed")
}

func TestLocalSuspensionFilingReceivedRestoreInstructions(t *testing.T) {
	t.Parallel()
	adapter := NewLocalSuspensionFilingAdapter()
	restore := registration.FilingRestoreInstruction{
		Reference: "restore-1", Targets: []registration.FilingRestoreTarget{{Registration: "reg-1"}},
	}
	if err := adapter.ReceiveRestoreInstruction(t.Context(), "restore-1", restore); err != nil {
		t.Fatal(err)
	}
	requireThat(t, adapter.DeliveryCount() == 1 && adapter.DeliveryOrder("restore-1") == 1 &&
		adapter.DeliveryOrder("missing") == 0, "delivery order after restore = count %d, order %d",
		adapter.DeliveryCount(), adapter.DeliveryOrder("restore-1"))
	replayed := restore
	replayed.Reference = "ignored"
	if err := adapter.ReceiveRestoreInstruction(t.Context(), "restore-1", replayed); err != nil {
		t.Fatal(err)
	}
	got := adapter.RestoreInstructions()
	requireThat(t, len(got) == 1 && got[0].Reference == "restore-1", "replayed restore changed state: %+v", got)
	if err := adapter.ReceiveRestoreInstruction(t.Context(), "restore-2", restore); err != nil {
		t.Fatal(err)
	}
	requireThat(t, adapter.DeliveryOrder("restore-2") == 2, "second restore order = %d, want 2",
		adapter.DeliveryOrder("restore-2"))
	got[0].Reference = "changed"
	requireThat(t, adapter.RestoreInstructions()[0].Reference == "restore-1", "restore instructions not copied")
}

func TestLocalSuspensionFilingReceivedFinalPeriodInstructions(t *testing.T) {
	t.Parallel()
	adapter := NewLocalSuspensionFilingAdapter()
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
	requireErrorIs(t, err, sentinel)
	requireThat(t, called == 1 && adapter.DeliveryOrder("final-1") == 0 &&
		adapter.DeliveryCount() == 0 && len(adapter.FinalPeriodInstructions()) == 0,
		"failed prepare = %v calls=%d count=%d finals=%d", err, called,
		adapter.DeliveryCount(), len(adapter.FinalPeriodInstructions()))
	err = adapter.ReceiveFinalPeriodInstruction(t.Context(), "final-1", finalIn,
		func(_ context.Context, got registration.FilingFinalPeriodInstruction) error {
			called++
			return checkPreparedFinal(got, finalIn)
		})
	requireNoError(t, err, "successful prepare")
	requireThat(t, called == 2 && adapter.DeliveryOrder("final-1") == 1 && adapter.DeliveryCount() == 1,
		"successful prepare = %v calls=%d count=%d order=%d", err, called,
		adapter.DeliveryCount(), adapter.DeliveryOrder("final-1"))
	replayedPrepare := 0
	err = adapter.ReceiveFinalPeriodInstruction(t.Context(), "final-1", finalIn,
		func(context.Context, registration.FilingFinalPeriodInstruction) error {
			replayedPrepare++
			return sentinel
		})
	requireThat(t, err == nil && replayedPrepare == 0, "replayed final prepare = %v calls=%d", err, replayedPrepare)
	requireNoError(t, adapter.ReceiveFinalPeriodInstruction(t.Context(), "final-2", finalIn, nil),
		"final without prepare")
	requireThat(t, adapter.DeliveryCount() == 2 && adapter.DeliveryOrder("final-2") == 2,
		"final-2 delivery = count %d order %d", adapter.DeliveryCount(), adapter.DeliveryOrder("final-2"))
	finals := adapter.FinalPeriodInstructions()
	finals[0].Targets[0].Registration = "changed"
	freshFinals := adapter.FinalPeriodInstructions()
	requireThat(t, len(freshFinals) == 2 && freshFinals[0].Targets[0].Registration == "reg-1",
		"final instructions not copied: %+v", freshFinals)
}

func checkPreparedFinal(got, want registration.FilingFinalPeriodInstruction) error {
	if got.Reference != want.Reference || len(got.Targets) != 1 {
		return errors.New("prepare received unexpected instruction")
	}
	return nil
}
