package accounting

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ChargeRequest supplies a cumulative formula result over inclusive pack days.
// RunID is zero for a charge outside a job.
type ChargeRequest struct {
	LiabilityReference   string
	Component            string
	CoversFrom, CoversTo string
	Basis, Due           domain.Money
	Capped               bool
	RunID                int64
}

func chargeKinds() map[string]string {
	return map[string]string{
		"INTRES": "interest",
		"LPPEN":  "late_payment_penalty",
		"LFPEN":  "late_filing_penalty",
	}
}

type chargePosting struct {
	penaltyKind, taxpayer string
	ChargeRequest
	service                 *Service
	tx                      pgx.Tx
	target                  postingTarget
	taxType                 string
	postedMinor, previousID int64
	entryID                 int64
	silent                  bool
}

// PostCharge brings one component up to date in the caller's transaction.
// It returns the new entry ID, or zero when no money moved.
func (s *Service) PostCharge(ctx context.Context, tx pgx.Tx, req ChargeRequest) (int64, error) {
	kind, ok := chargeKinds()[req.Component]
	if !ok {
		return 0, ErrKindUnknown
	}
	post := chargePosting{ChargeRequest: req, service: s, tx: tx, silent: s.silentCharges}
	if err := post.lockAndRead(ctx); err != nil {
		return 0, err
	}
	if req.Due.MinorUnits() < post.postedMinor {
		kind, _ = s.ReversalKind(kind)
	}
	err := s.DispatchMovement(ctx, MovementInstruction{Kind: kind, Source: accountingSource, charge: &post})
	return post.entryID, err
}

// ChargeHandlers activates the automatic charge kinds and their paired reversals.
func ChargeHandlers(pack *countrypack.Pack, c clock.Clock) []MovementHandler {
	handle := func(ctx context.Context, in MovementInstruction) error {
		if in.charge == nil {
			return domain.ErrMalformedPayload
		}
		p := journalPoster{service: in.charge.service, pack: pack, clock: c}
		return in.charge.post(ctx, p, in.Kind)
	}
	kinds := movementKinds()
	var handlers []MovementHandler
	for _, kind := range chargeKinds() {
		handlers = append(handlers, MovementHandler{Kind: kind, Handle: handle},
			MovementHandler{Kind: kinds[kind].reversal, Handle: handle})
	}
	return handlers
}

func (r ChargeRequest) remainder(pack *countrypack.Pack, posted int64) (domain.Money, error) {
	from, err := time.Parse(time.DateOnly, r.CoversFrom)
	to, endErr := time.Parse(time.DateOnly, r.CoversTo)
	if err != nil || endErr != nil || to.Before(from) || r.Basis.MinorUnits() < 0 || r.Due.MinorUnits() < 0 {
		return domain.Money{}, domain.ErrMalformedPayload
	}
	previous, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, posted)
	if err != nil {
		return domain.Money{}, err
	}
	for _, amount := range []domain.Money{r.Basis, r.Due} {
		if _, err := amount.Compare(previous); err != nil {
			return domain.Money{}, ErrCurrencyNotLedgerCurrency
		}
	}
	return r.Due.Sub(previous)
}

func (c *chargePosting) post(ctx context.Context, p journalPoster, kind string) error {
	delta, err := c.remainder(p.pack, c.postedMinor)
	if err != nil || delta.MinorUnits() == 0 {
		return err
	}
	part := postingPart{Amount: delta, TaxType: c.taxType, Component: c.Component, Debit: c.target}
	// A new result can revisit an earlier value on the same day. Identify
	// this transition by the preceding component entry, not the date alone.
	entry := postingEntry{
		MovementInstruction: MovementInstruction{Kind: kind, Source: accountingSource},
		BusinessReference:   fmt.Sprintf("charge/%s/%s/after/%d", c.LiabilityReference, c.Component, c.previousID),
		EffectiveOn:         c.CoversTo, Reason: "charge_recalculated",
	}
	if delta.MinorUnits() < 0 {
		// Restate the latest cumulative result, even for successive reductions.
		entry.ReversesEntryID = &c.previousID
		part.Credit, part.Debit = c.target, postingTarget{}
		part.Amount, err = domain.NewMoney(p.pack.Currency, p.pack.FractionalDigits, -delta.MinorUnits())
		if err != nil {
			return err
		}
	}
	entry.Parts = []postingPart{part}
	j, err := p.postJournal(ctx, c.tx, journalRequest{Actor: accountingSource, Correlation: c.LiabilityReference, Entries: []postingEntry{entry}, Silent: c.silent})
	if err != nil {
		return err
	}
	if err := c.record(ctx, j, delta); err != nil {
		return err
	}
	c.entryID = j.EntryIDs[0]
	return nil
}

// ChargePosted reports the signed change in the ledger currency at pack scale.
type ChargePosted struct {
	PenaltyKind string `json:"penalty_kind,omitempty"`
	InterestDue string `json:"interest_due,omitempty"`
	Taxpayer    string `json:"taxpayer_reference,omitempty"`
	domain.PayloadSchema
	LiabilityReference string `json:"liability_reference"`
	Component          string `json:"component"`
	Amount             string `json:"amount"`
	CoversFrom         string `json:"covers_from"`
	CoversTo           string `json:"covers_to"`
	Capped             bool   `json:"capped"`
}

// Schema identifies the versioned charge payload for the Accounting outbox.
func (c ChargePosted) Schema() domain.PayloadSchema { return c.PayloadSchema }
