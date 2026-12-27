package accounting

import (
	"cmp"
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type penaltyPosting struct {
	service *Service
	tx      pgx.Tx
	action  RequestAction
	payload penaltyImposition
}

func (s *Service) postPenalty(ctx context.Context, tx pgx.Tx, action RequestAction, p penaltyImposition) error {
	return s.DispatchMovement(ctx, MovementInstruction{Kind: penaltyKind, Source: accountingSource, penalty: &penaltyPosting{s, tx, action, p}})
}

// Each approved request imposes its own amount, independently of earlier
// charges. Use the same journal and charge writers as automatic charges.
func (s *Requests) applyPenalty(ctx context.Context, in MovementInstruction) error {
	post := in.penalty
	if post == nil {
		return domain.ErrMalformedPayload
	}
	p, action := post.payload, post.action
	r := action.Request
	req, err := s.penaltyCharge(r, p)
	if err != nil {
		return err
	}
	target, err := s.penaltyTarget(ctx, post.tx, cmp.Or(p.Liability, p.Account), action.Actor.Office)
	if err != nil {
		return err
	}
	if target.taxpayer != r.Taxpayer || target.account != p.Account || target.liability != p.Liability {
		return domain.ErrNotFound
	}
	at := s.clock.Now()
	day, err := s.pack.LocalDay(at)
	if err != nil {
		return err
	}
	req.CoversFrom, req.CoversTo = day, day
	c := chargePosting{ChargeRequest: req, tx: post.tx, target: target.postingTarget, taxType: target.taxType,
		penaltyKind: p.Kind, taxpayer: r.Taxpayer}
	journal := journalRequest{Actor: action.Actor.ID, Office: string(action.Actor.Office), Correlation: action.Correlation,
		Voucher: r.VoucherNumber, ReasonCode: p.Kind, Evidence: p.Evidence}
	if p.Liability == "" {
		c.LiabilityReference, err = createOneOffLiability(ctx, c.tx, &c.target, penaltyKind, r.Reference, day)
		if err != nil {
			return err
		}
		journal.NewLiabilities = []initialDueDate{{liabilityID: c.target.LiabilityID, dueOn: day, statutoryDueOn: day, cause: penaltyKind}}
	}
	entry := postingEntry{MovementInstruction: in, BusinessReference: r.Reference, EffectiveOn: day, Reason: p.Kind,
		Parts: []postingPart{{Amount: c.Due, TaxType: c.taxType, Component: c.Component, Debit: c.target}}}
	poster := journalPoster{service: post.service, pack: s.pack, clock: clock.NewFixedClock(at)}
	journal.Entries = []postingEntry{entry}
	j, err := poster.postJournal(ctx, post.tx, journal)
	if err != nil {
		return err
	}
	return c.record(ctx, j, c.Due)
}
