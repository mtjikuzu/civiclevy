package accounting

import (
	"context"
	"errors"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	arrearsEscalationKind = "arrears_escalation"
	arrearsEscalatedType  = "io.civiclevy.accounting.arrears_escalated"
)

// ArrearsEscalated reports collectable debt whose payment notice has passed a
// pack age band. The event fires once per account and band until the debt is
// paid and a later notice raises it again.
type ArrearsEscalated struct {
	domain.PayloadSchema
	AccountReference  string `json:"account_reference"`
	Amount            string `json:"amount"`
	OldestDueDate     string `json:"oldest_due_date"`
	PaymentNoticeDate string `json:"payment_notice_date"`
	AgeBandDays       int    `json:"age_band_days"`
}

// Schema identifies the versioned escalation payload for the Accounting outbox.
func (a ArrearsEscalated) Schema() domain.PayloadSchema { return a.PayloadSchema }

type arrearsEvent = accountingEvent[ArrearsEscalated]

// ArrearsEscalation scans accounts daily and escalates unpaid collectable debt
// to Enforcement for every age band it has passed.
type ArrearsEscalation struct {
	Store *Store
	Pack  *countrypack.Pack
	Clock clock.Clock
}

// Name identifies the job in the scheduler and the Accounting job history.
func (ArrearsEscalation) Name() string { return arrearsEscalationKind }

// RunDaily resumes an unfinished run at its original cutoff, then escalates
// the current pack-local day.
func (a ArrearsEscalation) RunDaily(ctx context.Context, _ string) error {
	if a.Store == nil || a.Pack == nil || a.Clock == nil {
		return domain.ErrUnavailable
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	day, err := a.Pack.LocalDay(a.Clock.Now())
	if err != nil {
		return err
	}
	w, err := NewJobWorker(ctx, a.Store, a.Clock)
	if err != nil {
		return err
	}
	run, err := scanJob(w.db.QueryRow(ctx, "SELECT "+jobColumns+
		" FROM accounting.job_run WHERE kind=$1 ORDER BY id DESC LIMIT 1", a.Name()))
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		return err
	}
	if run.ID != 0 && run.State != finished {
		if err := w.Run(ctx, a.Name(), run.ID, a.escalateNext); err != nil {
			return err
		}
	}
	if run.AsOf == day {
		return nil
	}
	run, err = w.Start(ctx, a.Name(), day, a.Pack.Edition)
	if err != nil {
		return err
	}
	return w.Run(ctx, a.Name(), run.ID, a.escalateNext)
}

func (a ArrearsEscalation) escalateNext(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
		return "", err
	}
	account, found, err := scanSnapshotAccount(tx.QueryRow(ctx, `SELECT a.id,a.account_reference,a.registration_reference,a.tax_type,a.currency
		FROM taxpayer_account a
		WHERE a.id > coalesce(nullif($1,'')::bigint,0)
		  AND EXISTS (SELECT FROM liability l JOIN liability_balance b ON b.liability_id=l.id
			WHERE l.account_id=a.id AND b.debit_minor > b.credit_minor)
		  AND NOT EXISTS (SELECT FROM hold h
			WHERE h.account_id=a.id AND h.state='active' AND h.stops_collection
			  AND h.effective_from <= $2 AND (h.effective_to IS NULL OR h.effective_to > $2))
		ORDER BY a.id LIMIT 1`, run.Checkpoint, run.Cutoff))
	if err != nil || !found {
		return "", err
	}
	err = a.escalateAccount(ctx, tx, run, account)
	// Never refer an account on incomplete evidence. Revisit it next day.
	if errors.Is(err, ErrBalanceIncomplete) {
		err = nil
	}
	return strconv.FormatInt(account.ID, 10), err
}

func (a ArrearsEscalation) escalateAccount(ctx context.Context, tx pgx.Tx, run JobRun, account snapshotAccount) error {
	state, err := readBalanceSources(ctx, tx)
	if err != nil {
		return err
	}
	b := BalanceSnapshot{Reference: account.Reference, Registration: account.Registration,
		TaxType: account.TaxType, Currency: account.Currency}
	ledger, err := b.read(ctx, tx, a.Pack, run.Cutoff, state)
	if err != nil || !b.Unpaid || b.ActivePlan != "" {
		return err
	}
	amount, err := ledger.CollectableArrears()
	if err != nil || amount.MinorUnits() <= 0 {
		return err
	}
	events, err := a.pendingEscalations(ctx, tx, account.ID, b, run.AsOf, amount.String())
	if err != nil {
		return err
	}
	return appendPostingEvents(ctx, tx, events)
}

// A payment can change the oldest open notice without clearing the account.
// Key each band by the last fully paid revision, even when settlement and
// the next debt both occurred between scans. Only liability lines affect
// that boundary. Unallocated credit is not a payment against the debt.
func (a ArrearsEscalation) pendingEscalations(ctx context.Context, tx pgx.Tx, accountID int64,
	b BalanceSnapshot, day, amount string) ([]arrearsEvent, error) {
	rows, err := tx.Query(ctx, `WITH changes AS (
		SELECT h.revision, sum(CASE l.side WHEN 'debit' THEN l.amount_minor ELSE -l.amount_minor END) AS delta
		FROM account_chain h JOIN ledger_entry e ON e.journal_id=h.journal_id
		JOIN ledger_line l ON l.entry_id=e.id AND l.account_id=h.account_id
		WHERE h.account_id=$1 AND h.revision <= $2 AND l.liability_id IS NOT NULL
		  AND e.effective_on <= $3::text::date
		GROUP BY h.revision
	), balances AS (
		SELECT revision, sum(delta) OVER (ORDER BY revision) AS outstanding FROM changes
	), bands AS (
		SELECT age, 'arrears-escalated:' || $4::text || ':' || age || ':' ||
			(SELECT coalesce(max(revision),0) FROM balances WHERE outstanding=0) AS event_id
		FROM unnest($5::bigint[]) AS age WHERE $3::text::date - $6::text::date > age
	)
	SELECT age, event_id, nextval('outbox_sequence_seq') FROM bands
	WHERE NOT EXISTS (SELECT FROM outbox o WHERE o.event_id=bands.event_id)
	ORDER BY age`, accountID, b.Revision, day, b.Reference, a.Pack.Accounting.Arrears.EscalationAges, b.PaymentNoticeDate)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (arrearsEvent, error) {
		event := arrearsEvent{
			SpecVersion: cloudEventsVersion, Source: accountingSource, Type: arrearsEscalatedType,
			Subject: b.Reference, Revision: b.Revision, Time: b.Cutoff,
			Data: ArrearsEscalated{
				PayloadSchema: domain.VersionOne("ArrearsEscalated"), AccountReference: b.Reference,
				Amount: amount, OldestDueDate: b.oldestDueDate, PaymentNoticeDate: b.PaymentNoticeDate,
			},
		}
		err := row.Scan(&event.Data.AgeBandDays, &event.ID, &event.Sequence)
		return event, err
	})
}
