package accounting

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	yearCloseKind  = "fiscal_year_close"
	preCloseStage  = "pre_close"
	adjustingStage = "adjusting"
	adjustedStage  = "adjusted"
)

type yearClose struct {
	Year int    `json:"fiscal_year"`
	Last string `json:"last_period"`
}

type yearStage struct {
	Stage    string `json:"stage"`
	Revision int    `json:"revision"`
}

type yearProgress struct {
	yearStage
	Reference string `json:"request_reference"`
}

type yearReport struct {
	yearProgress
	yearClose
	Pre          json.RawMessage `json:"pre_close_trial_balance"`
	PreHash      string          `json:"pre_close_sha256"`
	Adjusted     json.RawMessage `json:"adjusted_trial_balance,omitempty"`
	AdjustedHash string          `json:"adjusted_sha256,omitempty"`
}

func fiscalLastMonth(year int, start time.Month) string {
	last := start - 1
	if last == 0 {
		last = time.December
	}
	return time.Date(year, last, 1, 0, 0, 0, 0, time.UTC).Format(monthLayout)
}

func (s *Requests) validateYear(ctx context.Context, tx pgx.Tx, _ RequestAction, d yearClose) error {
	day, err := s.pack.LocalDay(s.clock.Now())
	if err != nil {
		return err
	}
	if d.Last >= day[:7] {
		return domain.NewConflict(domain.ReasonYearNotEnded, "/year", "Wait until the fiscal year has ended.")
	}
	return checkYearPeriods(ctx, tx, d)
}

func (s *Requests) beginYear(ctx context.Context, tx pgx.Tx, a RequestAction, d yearClose) error {
	// A returned request keeps its fixed balances and stage.
	if a.Request.State == sentBackState {
		return nil
	}
	snapshot, err := s.yearSnapshot(ctx, tx, d.Last)
	if err != nil {
		return err
	}
	if err := insertYearClose(ctx, tx, d, a.Request.ID, snapshot); err != nil {
		return err
	}
	return s.yearHistory(ctx, tx, a, d.Year, "", yearStage{preCloseStage, 1})
}

// A final vote must never complete the request without closing entries and a seal.
func refuseYearCompletion(context.Context, pgx.Tx, RequestAction, yearClose) error {
	return domain.NewConflict(domain.ReasonInvalidState, "/stage", "The fiscal year is not ready for a final decision.")
}

func (s *Requests) yearSnapshot(ctx context.Context, tx pgx.Tx, period string) ([]byte, error) {
	report, err := readTrialBalance(ctx, tx, s.pack, period, true)
	if err != nil {
		return nil, err
	}
	if !report.balanced() {
		return nil, unbalancedTrial()
	}
	return json.Marshal(report)
}

func (s *Requests) changeYear(ctx context.Context, actor auth.Principal, correlation string, year int, command yearStage) (yearProgress, error) {
	if command.Stage == preCloseStage {
		d := yearClose{year, fiscalLastMonth(year, s.pack.Accounting.Vouchers.FiscalYearStartMonth)}
		r, err := s.submitClose(ctx, actor, correlation, yearCloseKind, d)
		return yearProgress{yearStage{preCloseStage, 1}, r.Reference}, err
	}
	a := RequestAction{Actor: actor, Correlation: correlation}
	var progress yearProgress
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.authorize(actor, closePeriod); err != nil {
			return err
		}
		var err error
		progress, err = s.advanceYear(ctx, tx, a, year, command)
		return err
	})
	if err != nil {
		return yearProgress{}, s.recordRefusal(ctx, requestEvent(actor, correlation, closePeriod), err)
	}
	return progress, nil
}

func (current yearStage) transition(command yearStage) (yearStage, error) {
	if command.Revision != current.Revision {
		return yearStage{}, revisionConflict()
	}
	if current.Stage == preCloseStage && command.Stage == adjustingStage ||
		current.Stage == adjustingStage && command.Stage == adjustedStage {
		return yearStage{command.Stage, current.Revision + 1}, nil
	}
	return yearStage{}, domain.NewConflict(domain.ReasonInvalidState, "/stage", "Complete the fiscal year stages in order.")
}

func (s *Requests) advanceYear(ctx context.Context, tx pgx.Tx, a RequestAction, year int, command yearStage) (yearProgress, error) {
	current, err := lockYearClose(ctx, tx, a.Actor, year)
	if err != nil {
		return yearProgress{}, err
	}
	next, err := current.transition(command)
	if err != nil {
		return yearProgress{}, err
	}
	var adjusted []byte
	if next.Stage == adjustedStage {
		adjusted, err = s.yearSnapshot(ctx, tx, current.Last)
		if err != nil {
			return yearProgress{}, err
		}
	}
	if err := saveYearStage(ctx, tx, current, next, adjusted); err != nil {
		return yearProgress{}, err
	}
	a.Request.Reference = current.Reference
	return yearProgress{next, current.Reference}, s.yearHistory(ctx, tx, a, year, current.Stage, next)
}

func (s *Requests) yearHistory(ctx context.Context, tx pgx.Tx, a RequestAction, year int, from string, next yearStage) error {
	return audit.NewWriter(s.clock).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: strconv.Itoa(year), TargetKind: yearCloseKind, Action: "fiscal_year_" + next.Stage, PreviousState: from, NextState: next.Stage,
		PreviousRevision: next.Revision - 1, TargetRevision: next.Revision, Actor: a.Actor.ID, Office: string(a.Actor.Office),
		Channel: audit.ChannelStaff, Outcome: audit.OutcomeSuccess, CorrelationReference: a.Correlation,
		Metadata: map[string]any{"request_reference": a.Request.Reference, packVersionKey: s.pack.Edition},
	})
}
