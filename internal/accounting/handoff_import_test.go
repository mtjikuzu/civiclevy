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
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

type handoffImportAck struct {
	handoff, journal, business string
	payload, simulated         []byte
	offset                     time.Duration
}

type mapHandoffHistory map[string][]byte

func (h mapHandoffHistory) HandoffRequest(_ context.Context, reference string) ([]byte, error) {
	raw, ok := h[reference]
	if !ok {
		return nil, domain.ErrNotFound
	}
	return raw, nil
}

func seedImportAcknowledgements(t *testing.T, st *Store, acks []handoffImportAck) {
	t.Helper()
	if err := storetest.EnableAccountingSimulation(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	writeImportAcknowledgements(t, st, acks)
}

func writeImportAcknowledgements(t *testing.T, st *Store, acks []handoffImportAck) {
	t.Helper()
	at := time.Date(2026, 2, 16, 12, 0, 0, 0, time.UTC)
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var batch pgx.Batch
		for _, ack := range acks {
			digest, err := instructionDigest(ack.payload)
			if err != nil {
				return err
			}
			raw := ack.simulated
			if raw == nil {
				raw = ack.payload
			}
			request, err := ReadLiabilityHandoffRequested(raw)
			if err != nil {
				return err
			}
			var refs []string
			for _, entry := range request.Entries {
				refs = append(refs, entry.BusinessReference)
				batch.Queue(`INSERT INTO journal
					(source,kind,business_reference,handoff_reference,return_reference,version_no,amount,currency,reverses,recorded_at)
					VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, handoffSource, entry.Kind, entry.BusinessReference,
					ack.handoff, request.ReturnReference, entry.VersionNo, entry.Amount, entry.Currency, entry.Reverses, at.Add(ack.offset))
			}
			batch.Queue(`INSERT INTO handoff_acknowledgement
				(handoff_reference, source, request_digest, business_references, journal_reference, acknowledged_at)
				VALUES ($1, $2, $3, $4::jsonb, $5, $6)`,
				ack.handoff, handoffSource, digest, refs, ack.journal, at.Add(ack.offset))
		}
		return tx.SendBatch(ctx, &batch).Close()
	})
	if err != nil {
		t.Fatal(err)
	}
	// The simulation issues every acknowledgement from the shared sequence.
	runPrivileged(t, postingFixture{store: st}, `SELECT setval('journal_reference_seq',
		greatest(max(substring(journal_reference FROM 5)::bigint),
			(SELECT last_value FROM journal_reference_seq))) FROM handoff_acknowledgement`)
}

func buildImportHandoffs(t *testing.T, f assessmentFixture, firstBatch, returns int) (mapHandoffHistory, []handoffImportAck) {
	t.Helper()
	payloads := make(mapHandoffHistory, returns)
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

func importCount(t *testing.T, st *Store, query string) int64 {
	t.Helper()
	var count int64
	if err := st.QueryRow(t.Context(), query).Scan(&count); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return count
}

func requireImportSuccess(t *testing.T, err error, operation string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s: %v", operation, err)
	}
}

func TestHandoffImportReplaysAcknowledgedHandoffsAndResumes(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	const firstBatch, addedBatch = 200, 10
	history, acks := buildImportHandoffs(t, f, firstBatch, firstBatch+addedBatch)
	seedImportAcknowledgements(t, f.store, acks[:firstBatch])

	// Make the next payload unavailable halfway through a page.
	blocked := acks[firstBatch/2-1]
	delete(history, blocked.handoff)
	if _, err := f.receiver().Import(t.Context(), history); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("stop halfway = %v", err)
	}
	paused, err := scanJob(f.store.QueryRow(t.Context(), "SELECT "+jobColumns+" FROM job_run WHERE kind=$1", handoffImportKind))
	if err != nil || paused.State != stopped || paused.Processed != firstBatch/2 {
		t.Fatalf("paused run = %+v, %v", paused, err)
	}
	assertImportCheckpoint(t, f.store, stopped, firstBatch/2, acks[firstBatch/2])
	live := f.receiver()
	live.RequireImport = true
	event := requestedEvent(t, f.Handoff("DURING-IMPORT", 100))
	if err := live.SendEvent(t.Context(), handoffDestination, event); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("delivery during stopped import = %v", err)
	}

	history[blocked.handoff] = blocked.payload
	done, err := f.receiver().Import(t.Context(), history)
	requireImportSuccess(t, err, "resume import")
	if done.ID != paused.ID || done.Processed != firstBatch || done.State != finished {
		t.Fatalf("resumed run = %+v", done)
	}
	assertImportCheckpoint(t, f.store, finished, firstBatch, acks[0])

	seedImportAcknowledgements(t, f.store, acks[firstBatch:])
	caughtUp, err := f.receiver().Import(t.Context(), history)
	requireImportSuccess(t, err, "catch-up import")
	if caughtUp.ID == done.ID || caughtUp.Processed != addedBatch || caughtUp.State != finished {
		t.Fatalf("catch-up run = %+v", caughtUp)
	}
	again, err := f.receiver().Import(t.Context(), history)
	requireImportSuccess(t, err, "idle import")
	if again.ID != caughtUp.ID {
		t.Fatalf("idle import run = %+v, want finished run %d", again, caughtUp.ID)
	}
	assertImportCheckpoint(t, f.store, finished, firstBatch+addedBatch, acks[len(acks)-1])
}

func assertImportCheckpoint(t *testing.T, st *Store, state string, count int64, last handoffImportAck) {
	t.Helper()
	gotState, imported, err := ImportReadiness(t.Context(), st)
	if err != nil || gotState != state || imported != count {
		t.Fatalf("import readiness = %q, %d, %v, want %q, %d", gotState, imported, err, state, count)
	}
	progress, err := readImportProgress(t.Context(), st)
	requireImportSuccess(t, err, "read import progress")
	if progress.State != state || progress.HandoffsImported != count || progress.EntriesImported != count ||
		progress.HandoffReference != last.handoff || progress.JournalReference != last.journal {
		t.Fatalf("progress = %+v, want %s after %d at %s", progress, state, count, last.handoff)
	}
	var ok bool
	err = st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM ledger_journal) = $1
		AND (SELECT count(*) FROM ledger_entry WHERE source = $2) = $1
		AND (SELECT count(DISTINCT business_reference) FROM ledger_entry) = $1
		AND (SELECT count(*) FROM instruction WHERE source = $2) = $1
		AND (SELECT count(*) FROM handoff_acknowledgement a
			JOIN instruction i ON i.reference = a.handoff_reference AND i.source = $2
			JOIN ledger_journal j ON j.id = i.journal_id AND j.journal_reference = a.journal_reference) = $1
		AND (SELECT bool_and(journal_reference = 'JRN-' || lpad(ord::text, 6, '0'))
			FROM (SELECT journal_reference, row_number() OVER (ORDER BY id) ord FROM ledger_journal) ordered)
		AND NOT EXISTS (SELECT FROM outbox)`, count, handoffSource).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expected %d ordered, distinct, silent posts with original references, got %t, %v", count, ok, err)
	}
}

func TestImportOrdersByAcknowledgementAndCatchesLateCommits(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	history, acks := buildImportHandoffs(t, f, 2, 4)
	// The first timestamp precedes a lower-numbered journal. The third
	// transaction only becomes visible after both have been imported.
	acks[0].offset = -time.Second
	acks[2].offset = -2 * time.Second
	acks[3].offset = time.Hour
	seedImportAcknowledgements(t, f.store, []handoffImportAck{acks[0], acks[1], acks[3]})
	run, err := f.receiver().Import(t.Context(), history)
	requireImportSuccess(t, err, "initial import")
	if run.Checkpoint != acks[1].handoff || run.Processed != 2 {
		t.Fatalf("initial run = %+v", run)
	}
	seedImportAcknowledgements(t, f.store, acks[2:3])
	run, err = f.receiver().Import(t.Context(), history)
	requireImportSuccess(t, err, "import late commit")
	if run.Checkpoint != acks[2].handoff || run.Processed != 1 {
		t.Fatalf("late commit = %+v", run)
	}
	next := f.receiver()
	next.Intake.Clock = clock.NewFixedClock(f.Clock.Now().Add(time.Hour))
	run, err = next.Import(t.Context(), history)
	requireImportSuccess(t, err, "advance cutoff")
	if run.Checkpoint != acks[3].handoff || run.Processed != 1 {
		t.Fatalf("next cutoff = %+v", run)
	}
}

func TestHandoffImportSuppressesLateFilingPenaltyEvent(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	payload := f.lateHandoff("RET-LATE", 200000, 1)
	handoff := payload[handoffReferenceField].(string)
	entry := payload["entries"].([]acctest.Payload)[0]
	history := mapHandoffHistory{handoff: handoffJSON(t, payload)}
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
			payload[handoffReferenceField] = tc.handoff
			if tc.change != nil {
				tc.change(payload)
			}
			entry := payload["entries"].([]acctest.Payload)[0]
			history := mapHandoffHistory{tc.ackRef: handoffJSON(t, payload)}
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

func TestHandoffImportSilencesQueuedRecalculation(t *testing.T) {
	t.Parallel()
	f := newAssessmentFixture(t)
	latePaymentAssessment(t, f, "IMPORT-DEBT", recalculationStart)
	bringInterest(t, f, latePaymentCharges(t, f), "2026-01-20")
	f.payValue(t, "IMPORT-PAY", backdatedValueDay, 400_000)
	const countEvents = "SELECT count(*) FROM outbox"
	before := importCount(t, f.store, countEvents)

	payload := f.Handoff("IMPORT-CREDIT", -10_000)
	payload["period_start"], payload["period_end"] = "2025-12-01", "2026-01-01"
	ack := handoffImportAck{
		handoff: payload[handoffReferenceField].(string), journal: "JRN-000888",
		business: payload["entries"].([]acctest.Payload)[0]["business_reference"].(string),
		payload:  handoffJSON(t, payload),
	}
	seedImportAcknowledgements(t, f.store, []handoffImportAck{ack})
	_, err := f.receiver().Import(t.Context(), mapHandoffHistory{ack.handoff: ack.payload})
	requireImportSuccess(t, err, "import credit")
	assertQuery(t, f, `SELECT EXISTS (SELECT FROM ledger_entry WHERE kind='interest_reversal')
		AND EXISTS (SELECT FROM recalculation WHERE done_at IS NOT NULL)`)
	if after := importCount(t, f.store, countEvents); after != before {
		t.Fatalf("recalculation during import changed outbox size from %d to %d", before, after)
	}
}
