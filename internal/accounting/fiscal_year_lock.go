package accounting

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	closingKind = "closing"
	lockedStage = "closed_locked"
)

type closingPosting struct {
	tx     pgx.Tx
	action RequestAction
	year   yearClose
}

func (s *Service) postClosing(ctx context.Context, tx pgx.Tx, a RequestAction, d yearClose) error {
	return s.DispatchMovement(ctx, MovementInstruction{Kind: closingKind, Source: accountingSource,
		closing: &closingPosting{tx, a, d}})
}

// The vote already holds the request lock. Freeze the year and its periods
// before checking that the books still match the accepted trial balance.
func (s *Requests) applyClosing(ctx context.Context, in MovementInstruction) error {
	post := in.closing
	if post == nil {
		return domain.ErrMalformedPayload
	}
	tx, a, d := post.tx, post.action, post.year
	var adjusted []byte
	var revision int
	err := tx.QueryRow(ctx, `SELECT adjusted,revision FROM fiscal_year_close
	WHERE fiscal_year=$1 AND request_id=$2 AND last_period=$3 AND stage='adjusted' FOR UPDATE`, d.Year, a.Request.ID, d.Last).Scan(&adjusted, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return refuseYearCompletion(ctx, tx, a, d)
	}
	if err != nil {
		return err
	}
	if err := checkYearPeriods(ctx, tx, d); err != nil {
		return err
	}
	p, err := readPeriod(ctx, tx, d.Last)
	if err != nil {
		return err
	}
	month := periodClose{d.Last, p.Revision}
	if err := s.beginClose(ctx, tx, a, month); err != nil {
		return err
	}
	previous, err := priorSeal(ctx, tx, d.Last)
	if err != nil {
		return err
	}
	if err := s.checkClose(ctx, tx, d.Last, adjusted); err != nil {
		return err
	}
	j, err := s.closingJournal(ctx, in, adjusted)
	if err != nil {
		return err
	}
	seal, err := sealPeriod(ctx, tx, d.Last, previous)
	if err != nil {
		return err
	}
	if err := s.movePeriod(ctx, tx, a, month, "closed", "period_closed"); err != nil {
		return err
	}
	return s.finishYear(ctx, post, revision, j.ID, seal)
}

func (s *Requests) finishYear(ctx context.Context, post *closingPosting, revision int, journal int64, seal []byte) error {
	tx, a, d := post.tx, post.action, post.year
	next := yearStage{lockedStage, revision + 1}
	tag, err := tx.Exec(ctx, `UPDATE fiscal_year_close SET stage=$1,revision=revision+1,closing_journal_id=$2
	WHERE fiscal_year=$3 AND stage='adjusted' AND revision=$4`, next.Stage, journal, d.Year, revision)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return revisionConflict()
	}
	if err := s.yearHistory(ctx, tx, a, d.Year, adjustedStage, next); err != nil {
		return err
	}
	return s.publishYearClosed(ctx, tx, d.Year, next.Revision, journal, seal)
}

func (s *Requests) closingJournal(ctx context.Context, in MovementInstruction, adjusted []byte) (postedJournal, error) {
	post := in.closing
	a, d := post.action, post.year
	at := s.clock.Now().UTC().Truncate(time.Microsecond)
	first, err := time.Parse(monthLayout, d.Last)
	if err != nil {
		return postedJournal{}, err
	}
	effective := first.AddDate(0, 1, -1)
	day, err := s.pack.LocalDay(at)
	if err != nil {
		return postedJournal{}, err
	}
	rule, err := s.pack.ResolvePostingRule(countrypack.PostingKey{Kind: closingKind}, day)
	if err != nil {
		return postedJournal{}, err
	}
	if !slices.ContainsFunc(s.pack.Accounting.Chart, func(leaf countrypack.ChartAccount) bool {
		return leaf.Code == rule.Credit && leaf.Class == "net_assets" && leaf.Active && leaf.Leaf && !leaf.TaxpayerLevel
	}) {
		return postedJournal{}, countrypack.ErrMissingPolicy
	}
	lines, err := closingLines(ctx, post.tx, d.Last, rule.Credit)
	if err != nil {
		return postedJournal{}, err
	}
	entry := postingEntry{MovementInstruction: in, BusinessReference: a.Request.Reference, EffectiveOn: effective.Format(time.DateOnly)}
	req := journalRequest{Actor: a.Actor.ID, Office: string(a.Actor.Office), Correlation: a.Correlation,
		Voucher: a.Request.VoucherNumber, yearEndPeriod: d.Last, Entries: []postingEntry{entry}}
	resolved := resolvedJournal{at: at, day: day, rules: []string{rule.ID}, digests: []string{fmt.Sprintf("%x", sha256.Sum256(adjusted))},
		entries: []resolvedEntry{{postingEntry: entry, effective: effective, lines: lines}}}
	return (journalPoster{pack: s.pack, clock: s.clock}).recordJournal(ctx, post.tx, req, resolved)
}

// Positive net credits require debits, including on contra balances. The
// pack's closing credit leaf receives the net result, reversed for a deficit.
// An inactive year still has one nil entry and a general chain link.
func closingLines(ctx context.Context, tx pgx.Tx, last, surplus string) ([]postingLine, error) {
	rows, err := tx.Query(ctx, `WITH nominal AS (
	SELECT a.code,sum(t.credit_minor-t.debit_minor) AS net
	FROM period_total t JOIN ledger_account a ON a.code=t.ledger_account
	WHERE t.period <= $1 AND a.leaf AND a.class IN ('revenue','expense')
	GROUP BY a.code
	), closing AS (
	SELECT code,net FROM nominal UNION ALL SELECT $2::text,-sum(net) FROM nominal
	)
	SELECT code,CASE WHEN net>0 THEN 'debit' ELSE 'credit' END,abs(net)::bigint
	FROM closing WHERE net<>0 ORDER BY (net>0) DESC,code COLLATE "C"`, last, surplus)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (postingLine, error) {
		var l postingLine
		err := row.Scan(&l.code, &l.side, &l.minor)
		return l, err
	})
}
