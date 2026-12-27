package accounting

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	periodCloseKind = "period_close"
	closePeriod     = "close_period"
	periodPointer   = "/period"
	closingPeriod   = "closing"
)

type periodClose struct {
	Period   string `json:"period"`
	Revision int    `json:"revision"`
}

// Draft creation and submission are one command. Even a failed submission
// leaves neither a private draft nor a voucher number behind.
func (s *Requests) submitClose(ctx context.Context, actor auth.Principal, correlation, kind string, d any) (Request, error) {
	c := requestChange{actor: actor, correlation: correlation, kind: kind, next: draftState}
	var result Request
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.authorize(actor, closePeriod); err != nil {
			return err
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		c.payload = raw
		draft, err := s.advance(ctx, tx, Request{}, c)
		if err != nil {
			return err
		}
		c.next, c.revision = pendingState, draft.Revision
		result, err = s.advance(ctx, tx, draft, c)
		return err
	})
	if err != nil {
		return Request{}, s.refuse(ctx, c, err)
	}
	return result, nil
}

func (s *Requests) validateClose(ctx context.Context, tx pgx.Tx, a RequestAction, d periodClose) error {
	p, err := readPeriod(ctx, tx, d.Period)
	if err != nil {
		return err
	}
	day, err := s.pack.LocalDay(s.clock.Now())
	if err != nil {
		return err
	}
	if d.Period >= day[:7] {
		return domain.NewConflict(domain.ReasonPeriodNotEnded, periodPointer, "Wait until the posting month has ended.")
	}
	start, err := time.Parse(monthLayout, d.Period)
	if err != nil {
		return err
	}
	if start.AddDate(0, 1, 0).Month() == s.pack.Accounting.Vouchers.FiscalYearStartMonth {
		return domain.NewConflict(domain.ReasonInvalidState, periodPointer, "The last month closes with its fiscal year.")
	}
	if a.Request.State == sentBackState {
		return d.checkClosing(p)
	}
	if p.Revision != d.Revision {
		return revisionConflict()
	}
	if p.State != openPeriodState {
		return domain.NewConflict(domain.ReasonInvalidState, periodPointer, "Only an open period can enter closing.")
	}
	return nil
}

func (d periodClose) checkClosing(p Period) error {
	if p.State != closingPeriod || p.Revision != d.Revision+1 {
		return revisionConflict()
	}
	return nil
}

func (s *Requests) beginClose(ctx context.Context, tx pgx.Tx, a RequestAction, d periodClose) error {
	// A send-back keeps this request's hold until cancellation or rejection.
	if a.Request.State == sentBackState {
		return nil
	}
	return s.movePeriod(ctx, tx, a, d, closingPeriod, "period_closing")
}

func (s *Requests) releaseClose(ctx context.Context, tx pgx.Tx, a RequestAction, d periodClose) error {
	return s.movePeriod(ctx, tx, a, d, openPeriodState, "period_close_withdrawn")
}

func (s *Requests) movePeriod(ctx context.Context, tx pgx.Tx, a RequestAction, d periodClose, next, action string) error {
	from, revision := closingPeriod, d.Revision+1
	if next == closingPeriod {
		from, revision = openPeriodState, d.Revision
	}
	tag, err := tx.Exec(ctx, `UPDATE accounting_period SET state=$4,revision=revision+1
	WHERE period=$1 AND state=$2 AND revision=$3`, d.Period, from, revision, next)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return revisionConflict()
	}
	return audit.NewWriter(s.clock).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: d.Period, TargetKind: periodKind, Action: action, PreviousState: from, NextState: next,
		PreviousRevision: revision, TargetRevision: revision + 1, Actor: a.Actor.ID, Office: string(a.Actor.Office),
		Channel: audit.ChannelStaff, Outcome: audit.OutcomeSuccess, CorrelationReference: a.Correlation,
		Metadata: map[string]any{"request_reference": a.Request.Reference, packVersionKey: s.pack.Edition},
	})
}

// Wait for posting transactions holding a shared period lock before taking a
// fresh snapshot of the books. A refusal rolls back the vote as well.
func (s *Requests) completeClose(ctx context.Context, tx pgx.Tx, a RequestAction, d periodClose) error {
	var p Period
	err := tx.QueryRow(ctx, `SELECT state,revision FROM accounting_period WHERE period=$1 FOR UPDATE`, d.Period).Scan(&p.State, &p.Revision)
	if err != nil {
		return err
	}
	if err := d.checkClosing(p); err != nil {
		return err
	}
	previous, err := priorSeal(ctx, tx, d.Period)
	if err != nil {
		return err
	}
	if err := s.checkClose(ctx, tx, d.Period, nil); err != nil {
		return err
	}
	seal, err := sealPeriod(ctx, tx, d.Period, previous)
	if err != nil {
		return err
	}
	if err := s.movePeriod(ctx, tx, a, d, "closed", "period_closed"); err != nil {
		return err
	}
	return s.publishPeriodClosed(ctx, tx, d.Period, p.Revision+1, seal)
}

func (s *Requests) checkClose(ctx context.Context, tx pgx.Tx, month string, adjusted []byte) error {
	var banks []string
	for _, bank := range s.pack.Accounting.BankAccounts {
		banks = append(banks, bank.Code)
	}
	var difference, missing, alert bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT FROM reconciliation_difference WHERE state='open'),
	EXISTS(SELECT FROM unnest($1::text[]) AS banks(code) WHERE NOT EXISTS (
	  SELECT FROM bank_reconciliation b WHERE b.bank_account=banks.code AND b.state='approved_locked'
	   AND ($2 || '-01')::date + interval '1 month - 1 day' BETWEEN b.from_on AND b.to_on)),
	EXISTS(SELECT FROM suspense_item WHERE alerted_at IS NOT NULL AND state='unallocated')`, banks, month).Scan(&difference, &missing, &alert)
	if err != nil {
		return err
	}
	if difference {
		return domain.NewConflict(domain.ReasonDifferenceOpen, periodPointer, "Resolve the open reconciliation difference.")
	}
	snapshot, err := s.balancedSnapshot(ctx, tx, month)
	if err != nil {
		return err
	}
	if adjusted != nil && !bytes.Equal(snapshot, adjusted) {
		return unbalancedTrial()
	}
	if missing {
		return domain.NewConflict(domain.ReasonBankReconciliationMissing, periodPointer, "Each bank account needs approved reconciliation through month end.")
	}
	if alert {
		return domain.NewConflict(domain.ReasonSuspenseUnreviewed, periodPointer, "Review the outstanding suspense alert.")
	}
	return nil
}

func unbalancedTrial() error {
	return domain.NewConflict(domain.ReasonTrialBalanceUnbalanced, periodPointer, "The trial balance or its taxpayer controls do not agree.")
}

func (b TrialBalance) balanced() bool {
	for _, leaf := range b.Accounts {
		if leaf.Control != nil && !leaf.Control.Matches {
			return false
		}
	}
	return b.TotalDebit == b.TotalCredit
}
