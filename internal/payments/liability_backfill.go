package payments

import (
	"context"
	"encoding/base64"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const liabilityBackfillPageSize = 100

// LiabilityBackfill walks open liabilities through the ledger's published
// query and writes each fact and standing order with the same rules as live
// settlement events. A run resumes from its committed page checkpoint.
type LiabilityBackfill struct {
	Store    *Store
	Pack     *countrypack.Pack
	Clock    clock.Clock
	Ledger   LedgerFacts
	PageSize int
}

// Name identifies the backfill job in the scheduler and the Payments job
// history.
func (LiabilityBackfill) Name() string { return JobLiabilityBackfill }

// RunDaily runs the backfill once a day until a run has finished.
func (b LiabilityBackfill) RunDaily(ctx context.Context, _ string) error {
	return b.Run(ctx)
}

// Run resumes an unfinished backfill run or starts the first one. Once one run
// has finished, there is nothing left to backfill.
func (b LiabilityBackfill) Run(ctx context.Context) error {
	if b.Store == nil || b.Pack == nil || b.Clock == nil || b.Ledger == nil {
		return domain.ErrUnavailable
	}
	limit := b.PageSize
	if limit <= 0 {
		limit = liabilityBackfillPageSize
	}
	worker, err := NewJobWorker(ctx, b.Store, b.Clock)
	if err != nil {
		return err
	}
	run, done, err := b.runToContinue(ctx, worker)
	if err != nil || done {
		return err
	}
	return worker.Run(ctx, JobLiabilityBackfill, run.ID, b.item(limit))
}

func (b LiabilityBackfill) runToContinue(ctx context.Context, worker *JobWorker) (JobRun, bool, error) {
	latest, err := scanJobRun(worker.db.QueryRow(ctx, `SELECT `+jobRunColumns+`
		FROM `+jobRunTable+` WHERE kind = $1 ORDER BY id DESC LIMIT 1`, JobLiabilityBackfill))
	if errors.Is(err, domain.ErrNotFound) {
		run, startErr := worker.Start(ctx, JobLiabilityBackfill, b.Clock.Now().UTC())
		return run, false, startErr
	}
	if err != nil {
		return JobRun{}, false, err
	}
	return latest, latest.State == jobStateFinished, nil
}

func (b LiabilityBackfill) item(limit int) JobItem {
	return func(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
		page, err := b.Ledger.OpenLiabilities(ctx, run.Checkpoint, limit)
		if err != nil {
			return "", err
		}
		if len(page.Liabilities) == 0 {
			return "", nil
		}
		at := b.Clock.Now().UTC()
		for _, item := range page.Liabilities {
			fact := item.liabilityFact()
			if err := fact.validate(b.Pack.FractionalDigits); err != nil {
				return "", err
			}
			if err := applyLiabilityFactTx(ctx, tx, b.Pack, fact, at); err != nil {
				return "", err
			}
		}
		last := page.Liabilities[len(page.Liabilities)-1].LiabilityReference
		return encodeBackfillCursor(last), nil
	}
}

func (o OpenLiability) liabilityFact() LiabilityFact {
	return LiabilityFact{
		PayloadSchema:         domain.VersionOne(LiabilitySettlementChangedSchema),
		LiabilityReference:    o.LiabilityReference,
		AccountReference:      o.AccountReference,
		RegistrationReference: o.RegistrationReference,
		TaxType:               o.TaxType,
		Currency:              o.Currency,
		Origin:                o.Origin,
		PeriodStart:           o.PeriodStart,
		PeriodEnd:             o.PeriodEnd,
		DueDate:               o.DueDate,
		Settlement:            o.Settlement,
		OpenByComponent:       o.OpenByComponent,
		Revision:              o.Revision,
	}
}

func encodeBackfillCursor(reference string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(reference))
}
