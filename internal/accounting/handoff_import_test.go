package accounting

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type handoffImportAck struct {
	handoff, journal, business string
	payload                    []byte
}

type mapHandoffHistory struct {
	payloads map[string][]byte
	err      error
}

func (h mapHandoffHistory) HandoffRequest(_ context.Context, reference string) ([]byte, error) {
	if h.err != nil {
		return nil, h.err
	}
	raw, ok := h.payloads[reference]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return raw, nil
}

func seedImportAcknowledgements(t *testing.T, st *Store, acks []handoffImportAck) {
	t.Helper()
	at := time.Date(2026, 2, 16, 12, 0, 0, 0, time.UTC)
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		for _, ack := range acks {
			digest, err := instructionDigest(ack.payload)
			if err != nil {
				return err
			}
			refs := `["` + ack.business + `"]`
			if _, err := tx.Exec(ctx, `INSERT INTO handoff_acknowledgement
				(handoff_reference, source, request_digest, business_references, journal_reference, acknowledged_at)
				VALUES ($1, $2, $3, $4::jsonb, $5, $6)`,
				ack.handoff, handoffSource, digest, refs, ack.journal, at); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func buildImportHandoffs(t *testing.T, f assessmentFixture, firstBatch, returns int) (map[string][]byte, []handoffImportAck) {
	t.Helper()
	payloads := make(map[string][]byte, returns)
	acks := make([]handoffImportAck, 0, returns)
	for i := 1; i <= returns; i++ {
		returnRef := fmt.Sprintf("RET-%04d", i)
		payload := f.Handoff(returnRef, 100000+int64(i))
		handoff := payload[handoffReferenceField].(string)
		entry := payload["entries"].([]acctest.Payload)[0]
		business := entry["business_reference"].(string)
		payloads[handoff] = handoffJSON(t, payload)
		// Acknowledgement order is the simulation's journal reference order,
		// deliberately the reverse of handoff reference order for the first
		// batch so the test proves which order the import follows.
		sequence := firstBatch - i + 1
		if i > firstBatch {
			sequence = i
		}
		acks = append(acks, handoffImportAck{
			handoff: handoff, journal: fmt.Sprintf("JRN-%06d", sequence), business: business, payload: payloads[handoff],
		})
	}
	return payloads, acks
}

func importCount(t *testing.T, st *Store, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return count
}

func requireImportSuccess(t *testing.T, err error, context string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", context, err)
	}
}

func TestHandoffImportReplaysAcknowledgedHandoffsAndResumes(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	const firstBatch, addedBatch = 200, 10
	payloads, acks := buildImportHandoffs(t, f, firstBatch, firstBatch+addedBatch)
	history := mapHandoffHistory{payloads: payloads}
	seedImportAcknowledgements(t, f.store, acks[:firstBatch])
	blocked := acks[firstBatch/2-1]
	delete(payloads, blocked.handoff)
	_, err := f.receiver().Import(t.Context(), history)
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("stop halfway = %v", err)
	}
	paused, err := scanJob(f.store.QueryRow(t.Context(), "SELECT "+jobColumns+" FROM job_run WHERE kind=$1", handoffImportKind))
	if err != nil || paused.State != stopped || paused.Processed != firstBatch/2 {
		t.Fatalf("paused run = %+v, %v", paused, err)
	}
	if got := importCount(t, f.store, `SELECT count(*) FROM ledger_journal`); got != firstBatch/2 {
		t.Fatalf("journals after stop = %d, want %d", got, firstBatch/2)
	}
	progress, err := readImportProgress(t.Context(), f.store)
	requireImportSuccess(t, err, "read paused progress")
	if progress.State != stopped || progress.HandoffsImported != firstBatch/2 || progress.EntriesImported != firstBatch/2 ||
		progress.JournalReference != fmt.Sprintf("JRN-%06d", firstBatch/2) ||
		progress.HandoffReference != fmt.Sprintf("HO-RET-%04d", firstBatch/2+1) {
		t.Fatalf("paused progress = %+v", progress)
	}
	if got := importCount(t, f.store, `SELECT count(*) FROM outbox`); got != 0 {
		t.Fatalf("outbox rows after stop = %d, want 0", got)
	}

	payloads[blocked.handoff] = blocked.payload
	done, err := f.receiver().Import(t.Context(), history)
	if err != nil || done.ID != paused.ID || done.State != finished || done.Processed != firstBatch {
		t.Fatalf("resumed run = %+v, %v", done, err)
	}
	assertImportedLedger(t, f.store, firstBatch, firstBatch)
	progress, err = readImportProgress(t.Context(), f.store)
	requireImportSuccess(t, err, "read finished progress")
	if progress.State != finished || progress.HandoffsImported != firstBatch ||
		progress.EntriesImported != firstBatch ||
		progress.HandoffReference != "HO-RET-0001" ||
		progress.JournalReference != fmt.Sprintf("JRN-%06d", firstBatch) {
		t.Fatalf("finished progress = %+v", progress)
	}
	if got := importCount(t, f.store, `SELECT count(*) FROM outbox`); got != 0 {
		t.Fatalf("outbox rows after import = %d, want 0", got)
	}

	seedImportAcknowledgements(t, f.store, acks[firstBatch:])
	caughtUp, err := f.receiver().Import(t.Context(), history)
	requireImportSuccess(t, err, "catch-up import run")
	if caughtUp.ID == done.ID || caughtUp.State != finished || caughtUp.Processed != addedBatch {
		t.Fatalf("catch-up run = %+v, want a new finished run of %d", caughtUp, addedBatch)
	}
	assertImportedLedger(t, f.store, firstBatch+addedBatch, firstBatch+addedBatch)
	progress, err = readImportProgress(t.Context(), f.store)
	requireImportSuccess(t, err, "read caught-up progress")
	if progress.HandoffsImported != firstBatch+addedBatch ||
		progress.EntriesImported != firstBatch+addedBatch ||
		progress.HandoffReference != "HO-RET-0210" ||
		progress.JournalReference != fmt.Sprintf("JRN-%06d", firstBatch+addedBatch) {
		t.Fatalf("caught-up progress = %+v", progress)
	}
	again, err := f.receiver().Import(t.Context(), history)
	requireImportSuccess(t, err, "idle import run")
	if again.ID != caughtUp.ID {
		t.Fatalf("idle import run = %+v, want finished run %d", again, caughtUp.ID)
	}
	if got := importCount(t, f.store, `SELECT count(*) FROM ledger_journal`); got != firstBatch+addedBatch {
		t.Fatalf("journals after idle run = %d, want %d", got, firstBatch+addedBatch)
	}
}

func assertImportedLedger(t *testing.T, st *Store, journals, entries int64) {
	t.Helper()
	var ok bool
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM ledger_journal) = $1
		AND (SELECT count(*) FROM ledger_entry WHERE source = $2) = $3
		AND (SELECT count(DISTINCT business_reference) FROM ledger_entry) = $3
		AND (SELECT count(*) FROM instruction WHERE source = $2) = $1
		AND (SELECT count(*) FROM handoff_acknowledgement a
			JOIN instruction i ON i.reference = a.handoff_reference AND i.source = $2
			JOIN ledger_journal j ON j.id = i.journal_id
				AND j.journal_reference = a.journal_reference) = $1
		AND (SELECT bool_and(journal_reference = 'JRN-' || lpad(ord::text, 6, '0'))
			FROM (SELECT journal_reference, row_number() OVER (ORDER BY id) ord FROM ledger_journal) ordered)
		AND (SELECT business_reference FROM ledger_entry ORDER BY id LIMIT 1) = 'RET-0200/v1/post/1'`,
		journals, handoffSource, entries).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("imported ledger check = %t, %v", ok, err)
	}
}

func TestHandoffImportSuppressesLateFilingPenaltyEvent(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	payload := f.lateHandoff("RET-LATE", 200000, 1)
	handoff := payload[handoffReferenceField].(string)
	entry := payload["entries"].([]acctest.Payload)[0]
	history := mapHandoffHistory{payloads: map[string][]byte{handoff: handoffJSON(t, payload)}}
	seedImportAcknowledgements(t, f.store, []handoffImportAck{{
		handoff: handoff, journal: "JRN-000777", business: entry["business_reference"].(string), payload: handoffJSON(t, payload),
	}})
	run, err := f.receiver().Import(t.Context(), history)
	requireImportSuccess(t, err, "import late handoff")
	if run.State != finished || run.Processed != 1 {
		t.Fatalf("late import run = %+v", run)
	}
	var ok bool
	err = f.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM ledger_journal) = 2
		AND EXISTS (SELECT FROM ledger_journal WHERE journal_reference = 'JRN-000777')
		AND (SELECT count(*) FROM charge WHERE component = 'LFPEN'
			AND basis_minor = 200000 AND due_minor = 10000 AND posted_minor = 10000
			AND entry_id IS NOT NULL) = 1
		AND NOT EXISTS (SELECT FROM outbox)
		AND (SELECT count(*) FROM instruction) = 1
		AND (SELECT state FROM import_progress) = 'finished'`).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("late filing import = %t, %v", ok, err)
	}
}

func TestHandoffImportStopsOnUnavailableHistory(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	seedImportAcknowledgements(t, f.store, []handoffImportAck{{
		handoff: "HO-ACK", journal: "JRN-000001", business: "RET-0001/v1/post/1", payload: []byte("{}"),
	}})
	history := mapHandoffHistory{err: domain.ErrNotFound}
	if _, err := f.receiver().Import(t.Context(), history); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing history import = %v", err)
	}
	var state string
	if err := f.store.QueryRow(t.Context(), `SELECT state FROM import_progress`).Scan(&state); err != nil || state != stopped {
		t.Fatalf("progress state = %q, %v, want stopped", state, err)
	}
	if got := importCount(t, f.store, `SELECT count(*) FROM ledger_journal`); got != 0 {
		t.Fatalf("journals = %d, want 0", got)
	}
}

func TestHandoffImportRejectsMismatchedOrRefusedInstruction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		handoff  string
		change   func(acctest.Payload)
		ackRef   string
		wantText string
	}{
		{
			name: "different handoff reference", handoff: "HO-OTHER",
			ackRef: "HO-ACK", wantText: "instruction differs",
		},
		{
			name: "refused instruction", handoff: "HO-ACK",
			change: func(p acctest.Payload) { p["tax_type"] = "unknown" },
			ackRef: "HO-ACK", wantText: "refused: tax_type_unknown",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newAssessmentFixture(t)
			payload := f.Handoff("RET-0001", 100000)
			if tc.handoff != "" {
				payload[handoffReferenceField] = tc.handoff
			}
			if tc.change != nil {
				tc.change(payload)
			}
			entry := payload["entries"].([]acctest.Payload)[0]
			history := mapHandoffHistory{payloads: map[string][]byte{
				tc.ackRef: handoffJSON(t, payload),
			}}
			seedImportAcknowledgements(t, f.store, []handoffImportAck{{
				handoff: tc.ackRef, journal: "JRN-000001",
				business: entry["business_reference"].(string), payload: handoffJSON(t, payload),
			}})
			_, err := f.receiver().Import(t.Context(), history)
			if err == nil || !strings.Contains(err.Error(), tc.wantText) {
				t.Fatalf("import error = %v, want %q", err, tc.wantText)
			}
			if got := importCount(t, f.store, `SELECT count(*) FROM ledger_journal`); got != 0 {
				t.Fatalf("journals = %d, want 0", got)
			}
			if got := importCount(t, f.store, `SELECT count(*) FROM instruction`); got != 0 {
				t.Fatalf("instructions = %d, want 0", got)
			}
		})
	}
}

func TestHandoffImportRequiresDependencies(t *testing.T) {
	t.Parallel()
	if _, err := (HandoffReceiver{}).Import(t.Context(), nil); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unconfigured import = %v", err)
	}
}
