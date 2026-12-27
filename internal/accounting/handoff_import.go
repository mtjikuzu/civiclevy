package accounting

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	importPending     = "pending"
	handoffImportKind = "import"
)

// HandoffHistory returns the original Filing instruction, including any
// additive fields covered by the simulation's request digest.
type HandoffHistory interface {
	HandoffRequest(ctx context.Context, handoffReference string) ([]byte, error)
}

// ImportProgress combines the replay watermark with the closing comparison.
type ImportProgress struct {
	State                     string `json:"state"`
	HandoffReference          string `json:"handoff_reference"`
	JournalReference          string `json:"journal_reference"`
	HandoffsImported          int64  `json:"handoffs_imported"`
	EntriesImported           int64  `json:"entries_imported"`
	SimulatedHandoffs         int64  `json:"simulated_handoffs"`
	SimulatedEntries          int64  `json:"simulated_entries"`
	SimulatedAcknowledgements int64  `json:"simulated_acknowledgements"`
	RealHandoffs              int64  `json:"real_handoffs"`
	RealEntries               int64  `json:"real_entries"`
	RealAcknowledgements      int64  `json:"real_acknowledgements"`
	MismatchBusinessReference string `json:"mismatch_business_reference,omitempty"`
	Revision                  int    `json:"revision"`
}

type acknowledgedHandoff struct {
	reference, journalReference string
}

// Import replays the simulation's acknowledged handoffs through the same
// intake and movement handlers as SendEvent, without sending replies.
func (r HandoffReceiver) Import(ctx context.Context, history HandoffHistory) (JobRun, error) {
	if r.Store == nil || r.Intake.Pack == nil || r.Intake.Clock == nil || r.Service == nil || history == nil {
		return JobRun{}, domain.ErrUnavailable
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w, err := NewJobWorker(ctx, r.Store, r.Intake.Clock)
	if err != nil {
		return JobRun{}, err
	}
	// A resumed job keeps its original cutoff. Recheck at the current
	// cutoff once it finishes, including acknowledgements made since then.
	start := w.clock.Now().Truncate(time.Microsecond)
	for {
		run, err := r.importRun(ctx, w)
		if err != nil || run.State == finished {
			return run, err
		}
		if err := w.Run(ctx, handoffImportKind, run.ID, r.importItem(history)); err != nil {
			return JobRun{}, err
		}
		if !run.Cutoff.Before(start) {
			return loadJob(ctx, w.db, run.ID)
		}
	}
}

func (r HandoffReceiver) importRun(ctx context.Context, w *JobWorker) (JobRun, error) {
	if err := CheckImportMismatch(ctx, w.db); err != nil {
		return JobRun{}, err
	}
	last, err := scanJob(w.db.QueryRow(ctx, "SELECT "+jobColumns+
		" FROM accounting.job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1", handoffImportKind))
	if err == nil {
		if last.State != finished {
			return last, nil
		}
		// Recheck even an idle import. The simulation may have committed
		// evidence behind the watermark, or this run may predate the check.
		report, err := r.compareImport(ctx, w.db, w.clock.Now())
		if err != nil {
			return JobRun{}, err
		}
		progress, err := readImportProgress(ctx, w.db)
		if err != nil || (report.MismatchBusinessReference == "" && progress.State == finished) {
			return last, err
		}
	} else if !errors.Is(err, domain.ErrNotFound) {
		return JobRun{}, err
	}
	pack := r.Intake.Pack
	day, err := pack.LocalDay(r.Intake.Clock.Now())
	if err != nil {
		return JobRun{}, err
	}
	return w.Start(ctx, handoffImportKind, day, pack.Edition)
}

// The worker fences each state change and commits it with the job transition.
// A competing importer cannot mark a live run stopped.
func setImportState(ctx context.Context, tx pgx.Tx, state string) error {
	if state == finished {
		_, err := tx.Exec(ctx, `UPDATE import_progress SET state=$1, revision=revision+1 WHERE singleton`, state)
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO import_progress (state) VALUES ($1)
		ON CONFLICT (singleton) DO UPDATE SET state=excluded.state,
		simulated_handoffs=0, simulated_entries=0, simulated_acknowledgements=0,
		real_handoffs=0, real_entries=0, real_acknowledgements=0,
		revision=import_progress.revision+1`, state)
	return err
}

func readImportProgress(ctx context.Context, q store.DBTX) (ImportProgress, error) {
	var p ImportProgress
	err := q.QueryRow(ctx, `SELECT state, handoff_reference, journal_reference, handoffs_imported,
		entries_imported, revision, simulated_handoffs, simulated_entries, simulated_acknowledgements,
		real_handoffs, real_entries, real_acknowledgements, mismatch_business_reference
		FROM import_progress WHERE singleton`).Scan(&p.State, &p.HandoffReference,
		&p.JournalReference, &p.HandoffsImported, &p.EntriesImported, &p.Revision,
		&p.SimulatedHandoffs, &p.SimulatedEntries, &p.SimulatedAcknowledgements,
		&p.RealHandoffs, &p.RealEntries, &p.RealAcknowledgements, &p.MismatchBusinessReference)
	if errors.Is(err, pgx.ErrNoRows) {
		return ImportProgress{State: importPending}, nil
	}
	return p, err
}

func (r HandoffReceiver) importItem(history HandoffHistory) JobItem {
	var page []acknowledgedHandoff
	return func(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
		if len(page) == 0 {
			var err error
			page, err = r.nextImportPage(ctx, tx, run)
			if err != nil || len(page) == 0 {
				return "", err
			}
		}
		ack := page[0]
		page = page[1:]
		if err := r.importHandoff(ctx, tx, history, ack); err != nil {
			return "", fmt.Errorf("import handoff %s: %w", ack.reference, err)
		}
		return ack.reference, nil
	}
}

const unimported = `a.acknowledged_at <= $3 AND NOT EXISTS (SELECT FROM instruction i
	WHERE i.source=$1 AND i.message=$2 AND i.reference=a.handoff_reference)`

// Seek from the durable watermark. The journal sequence breaks timestamp
// ties, including after it grows beyond six digits. At the end, look for
// transactions that committed behind the watermark while the sender was live.
func acknowledgementPage(ctx context.Context, tx pgx.Tx, run JobRun) ([]acknowledgedHandoff, error) {
	const after = ` AND (a.acknowledged_at,length(a.journal_reference),a.journal_reference) >
		(SELECT h.acknowledged_at,length(h.journal_reference),h.journal_reference
		 FROM import_progress p JOIN handoff_acknowledgement h USING (handoff_reference))`
	const order = ` ORDER BY a.acknowledged_at,length(a.journal_reference),a.journal_reference LIMIT 64`
	// A new catch-up run may include both earlier and later arrivals.
	// Start it at the earliest outstanding row, then use the saved key.
	seeks := []string{after, ""}
	if run.Processed == 0 {
		seeks = seeks[1:]
	}
	for _, seek := range seeks {
		rows, err := tx.Query(ctx, `SELECT a.handoff_reference,a.journal_reference
			FROM handoff_acknowledgement a WHERE `+unimported+seek+order, handoffSource, handoffMessage, run.Cutoff)
		if err != nil {
			return nil, err
		}
		page, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (acknowledgedHandoff, error) {
			var ack acknowledgedHandoff
			err := row.Scan(&ack.reference, &ack.journalReference)
			return ack, err
		})
		if err != nil || len(page) > 0 {
			return page, err
		}
	}
	return nil, nil
}

func (r HandoffReceiver) importHandoff(ctx context.Context, tx pgx.Tx, history HandoffHistory, ack acknowledgedHandoff) error {
	payload, err := history.HandoffRequest(ctx, ack.reference)
	if err != nil {
		return err
	}
	result, err := r.Intake.Apply(ctx, tx, payload, func(ctx context.Context, tx pgx.Tx, request LiabilityHandoffRequested) (int64, error) {
		// Keep nested charge postings silent without changing the live receiver.
		service := *r.Service
		service.silentCharges = true
		return service.postHandoff(ctx, tx, request, ack.journalReference)
	})
	if err != nil {
		return err
	}
	if result.Refusal != "" {
		return fmt.Errorf("refused: %s", result.Refusal)
	}
	// Only count the exact instruction acknowledged by the simulation. A
	// different payload or an existing conflicting journal rolls back the item.
	tag, err := tx.Exec(ctx, `UPDATE import_progress SET
		handoff_reference=a.handoff_reference, journal_reference=a.journal_reference,
		handoffs_imported=handoffs_imported+1, entries_imported=entries_imported+$1, revision=revision+1
		FROM handoff_acknowledgement a JOIN instruction i
		  ON i.reference=a.handoff_reference AND i.source=a.source AND i.content_sha256=a.request_digest
		JOIN ledger_journal j ON j.id=i.journal_id AND j.journal_reference=a.journal_reference
		WHERE a.handoff_reference=$2 AND i.message=$3 AND j.id=$4`,
		len(result.Request.Entries), ack.reference, handoffMessage, result.JournalID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("instruction differs from simulated acknowledgement")
	}
	return nil
}
