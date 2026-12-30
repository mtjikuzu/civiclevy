package payments

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// LedgerParity reconciles one value day per checkpoint on the Payments worker pool.
type LedgerParity struct {
	Store  *Store
	Pack   *countrypack.Pack
	Clock  clock.Clock
	Ledger LedgerFacts
}

// Name identifies the daily comparison in the job history.
func (LedgerParity) Name() string { return JobLedgerParity }

// RunDaily checks net amounts and counts, with a full evidence pass on Sundays.
func (j LedgerParity) RunDaily(ctx context.Context, _ string) error {
	if j.Store == nil || j.Pack == nil || j.Clock == nil || j.Ledger == nil {
		return domain.ErrUnavailable
	}
	return runDailyItems(ctx, j.Store, j.Clock, j.Name(), j.next)
}

func (j LedgerParity) next(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	day, err := j.nextParityDay(ctx, tx, run)
	if err != nil || day == "" {
		return "", err
	}
	parts, err := loadParityParts(ctx, tx, day)
	if err != nil {
		return "", err
	}
	previous, err := readParityChecks(ctx, tx, day)
	if err != nil {
		return "", err
	}
	byBank := make(map[string]ParityCheck)
	for _, bank := range j.Pack.Accounting.BankAccounts {
		byBank[bank.Code] = ParityCheck{}
	}
	for bank := range parts {
		byBank[bank] = ParityCheck{}
	}
	for _, check := range previous {
		byBank[check.BankAccount] = check
	}
	for _, bank := range slices.Sorted(maps.Keys(byBank)) {
		q := ReceiptQuery{Source: Source, BankAccount: bank, FromOn: day, ToOn: day}
		if err := j.compare(ctx, tx, run, q, parts[bank], byBank[bank]); err != nil {
			return "", err
		}
	}
	return day, nil
}

// nextParityDay starts with the next local day and narrows the gap before
// it using Accounting's range totals. This also finds receipts on days with
// no local records, without making one query per empty calendar day.
func (j LedgerParity) nextParityDay(ctx context.Context, tx pgx.Tx, run JobRun) (string, error) {
	today := countrypack.StatutoryDay(j.Pack, run.Cutoff)
	if run.Checkpoint >= today {
		return "", nil
	}
	var first time.Time
	if run.Checkpoint != "" {
		last, err := time.Parse(time.DateOnly, run.Checkpoint)
		if err != nil {
			return "", err
		}
		first = last.AddDate(0, 0, 1)
	}
	day, err := nextLocalDay(ctx, tx, first, today)
	if err != nil {
		return "", err
	}
	for _, bank := range j.Pack.Accounting.BankAccounts {
		day, err = j.firstLedgerDay(ctx, bank.Code, first, day)
		if err != nil {
			return "", err
		}
	}
	return day.Format(time.DateOnly), nil
}

// Search [first, limit), returning limit if the range has no activity.
// Probe the entire gap first so an empty range costs a single lookup.
func (j LedgerParity) firstLedgerDay(ctx context.Context, bank string, first, limit time.Time) (time.Time, error) {
	end := limit.AddDate(0, 0, -1)
	for first.Before(limit) {
		query := ReceiptQuery{Source: Source, BankAccount: bank, FromOn: first.Format(time.DateOnly), ToOn: end.Format(time.DateOnly)}
		totals, err := j.Ledger.ReceiptTotals(ctx, query)
		if err != nil {
			return time.Time{}, err
		}
		if !validParityTotals(j.Pack, query, totals) {
			return time.Time{}, domain.ErrUnavailable
		}
		if totals.Received.Count == 0 && totals.Reversed.Count == 0 {
			first = end.AddDate(0, 0, 1)
		} else {
			limit = end
		}
		// These are date-only midnights. time.Duration cannot span all valid years.
		days := (limit.Unix() - first.Unix()) / 86400
		end = first.AddDate(0, 0, int(days/2))
	}
	return limit, nil
}

func (j LedgerParity) compare(ctx context.Context, tx pgx.Tx, run JobRun, q ReceiptQuery, parts parityParts, before ParityCheck) error {
	totals, err := j.Ledger.ReceiptTotals(ctx, q)
	if err != nil {
		return err
	}
	check, err := compareTotals(j.Pack, q, parts, totals)
	if err != nil {
		return err
	}
	if parts.received == 0 && totals.Received.Count == 0 && totals.Reversed.Count == 0 && before.Day == "" {
		return nil
	}
	check.CheckedAt = run.Cutoff
	if check.State == parityDifferent || before.State == parityDifferent || j.weeklyDue(before, run.Cutoff) {
		if err := j.compareReferences(ctx, tx, q, &check); err != nil {
			return err
		}
	}
	if err := saveParityCheck(ctx, tx, check, run.ID); err != nil {
		return err
	}
	return j.recordChange(ctx, tx, run, before, check)
}

// A catch-up run also covers a Sunday missed while the service was down.
func (j LedgerParity) weeklyDue(before ParityCheck, cutoff time.Time) bool {
	today, _ := time.Parse(time.DateOnly, countrypack.StatutoryDay(j.Pack, cutoff))
	sunday := today.AddDate(0, 0, -int(today.Weekday())).Format(time.DateOnly)
	return today.Weekday() == time.Sunday || (!before.CheckedAt.IsZero() &&
		countrypack.StatutoryDay(j.Pack, before.CheckedAt) < sunday)
}

func (j LedgerParity) compareReferences(ctx context.Context, tx pgx.Tx, q ReceiptQuery, check *ParityCheck) error {
	local, err := loadParityEvidence(ctx, tx, q)
	if err != nil {
		return err
	}
	ledger, err := j.ledgerEvidence(ctx, ReceiptDayQuery{Source: q.Source, BankAccount: q.BankAccount, Day: q.FromOn, Limit: 500})
	if err != nil {
		return err
	}
	check.compareEvidence(local, ledger)
	return nil
}

func (j LedgerParity) ledgerEvidence(ctx context.Context, q ReceiptDayQuery) (evidenceSet, error) {
	refs := make(evidenceSet)
	seen := make(map[string]bool)
	for {
		if seen[q.Cursor] {
			return nil, domain.ErrUnavailable
		}
		seen[q.Cursor] = true
		page, err := j.Ledger.ReceiptReferences(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, ref := range page.References {
			refs[ref] = struct{}{}
		}
		if page.NextCursor == "" {
			return refs, nil
		}
		q.Cursor = page.NextCursor
	}
}

func (j LedgerParity) recordChange(ctx context.Context, tx pgx.Tx, run JobRun, before, after ParityCheck) error {
	if before.State == after.State && before.Payments == after.Payments && before.Ledger == after.Ledger &&
		slices.Equal(before.PaymentsOnly, after.PaymentsOnly) && slices.Equal(before.LedgerOnly, after.LedgerOnly) {
		return nil
	}
	action := "ledger_parity_checked"
	if after.State == parityDifferent {
		action = parityAlertAction
	}
	id := strconv.FormatInt(run.ID, 10)
	return WriteHistory(ctx, tx, audit.NewWriter(j.Clock), HistoryChange{
		Record: audit.HistoryRecord{
			Target: after.Day + "/" + after.BankAccount, TargetKind: parityTarget, Action: action,
			Actor: domain.PrincipalID(Source), Channel: audit.ChannelService,
			PreviousState: before.State, NextState: after.State, ChangedFields: []string{paymentFieldState, "difference"},
			Purpose: JobLedgerParity, BasisReference: j.Pack.Edition, CorrelationReference: "payments-job-" + id,
			Metadata: map[string]any{"difference": after.Difference, "payments_only": after.PaymentsOnly, "ledger_only": after.LedgerOnly},
		},
		Before: before, After: after, JobRun: id,
	})
}
