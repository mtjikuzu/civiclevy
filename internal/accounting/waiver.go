package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const waiverKind = "waiver"

type waiverForm struct {
	Component string `json:"component"`
	Amount    string `json:"amount,omitempty"`
	Share     string `json:"share,omitempty"`
}

type waiver struct {
	waiverForm
	Liability string `json:"liability_reference"`
	Account   string `json:"account_reference"`
	Open      string `json:"open_amount"`
}

func aboveOpen() error {
	return requestIssues{{Pointer: amountPointer, Reason: "waiver_above_open", Detail: "The waiver exceeds the open amount of this component."}}
}

// A share fixes a money amount when the maker saves the draft. A later
// charge cannot silently increase the sum reviewed by the officers.
func (w waiver) amount(pack *countrypack.Pack) (domain.Money, error) {
	switch w.Component {
	case "LFPEN", "LPPEN", "LRPEN", "INTRES", "RPPIN":
	default:
		return domain.Money{}, requestIssues{{Pointer: "/component", Reason: "component_not_waivable", Detail: "Choose a penalty or interest component."}}
	}
	if (w.Amount == "") == (w.Share == "") {
		return domain.Money{}, invalidWaiverAmount()
	}
	if w.Amount != "" {
		m, err := pack.Money(w.Amount)
		if err != nil || m.MinorUnits() <= 0 {
			return domain.Money{}, invalidWaiverAmount()
		}
		return m, nil
	}
	return w.shareAmount(pack)
}

func invalidWaiverAmount() error {
	return requestIssues{{Pointer: amountPointer, Reason: string(domain.CodeInvalid), Detail: "Supply one positive amount or share."}}
}

func (w waiver) shareAmount(pack *countrypack.Pack) (domain.Money, error) {
	const precision = 9
	share, units, err := domain.ParseMoneyInput(w.Share, precision)
	if err != nil || units == 0 {
		return domain.Money{}, requestIssues{{Pointer: "/share", Reason: string(domain.CodeInvalid), Detail: "Supply a decimal share greater than zero and at most one."}}
	}
	if units > 1_000_000_000 {
		return domain.Money{}, aboveOpen()
	}
	open, err := pack.Money(w.Open)
	if err != nil {
		return domain.Money{}, err
	}
	if open.MinorUnits() == 0 {
		return domain.Money{}, aboveOpen()
	}
	m, err := open.Multiply(share, pack.Rounding)
	if err == nil && m.MinorUnits() == 0 {
		return domain.Money{}, invalidWaiverAmount()
	}
	return m, err
}

func (s *Requests) validateWaiver(ctx context.Context, tx pgx.Tx, action RequestAction, w waiver) error {
	_, err := s.waiverPart(ctx, tx, action, w)
	return err
}

func (s *Requests) waiverPart(ctx context.Context, tx pgx.Tx, action RequestAction, w waiver) (postingPart, error) {
	t, err := s.waiverTarget(ctx, tx, w.Liability, action.Actor.Office)
	if err != nil {
		return postingPart{}, err
	}
	if t.account != w.Account || t.taxpayer != action.Request.Taxpayer {
		return postingPart{}, domain.ErrNotFound
	}
	m, err := w.amount(s.pack)
	if err != nil {
		return postingPart{}, err
	}
	if m.String() != action.Request.Amount {
		return postingPart{}, invalidWaiverAmount()
	}
	open, err := t.openMinor(ctx, tx, w.Component)
	if err != nil {
		return postingPart{}, err
	}
	if m.MinorUnits() > open {
		return postingPart{}, aboveOpen()
	}
	return postingPart{Credit: t.postingTarget, Component: w.Component, TaxType: t.taxType, Amount: m}, nil
}

type waiverPosting struct {
	service *Service
	tx      pgx.Tx
	action  RequestAction
	payload waiver
}

func (s *Service) postWaiver(ctx context.Context, tx pgx.Tx, action RequestAction, w waiver) error {
	return s.DispatchMovement(ctx, MovementInstruction{Kind: waiverKind, Source: accountingSource,
		waiver: &waiverPosting{s, tx, action, w}})
}

func (s *Requests) applyWaiver(ctx context.Context, in MovementInstruction) error {
	post := in.waiver
	if post == nil {
		return domain.ErrMalformedPayload
	}
	action := post.action
	part, err := s.waiverPart(ctx, post.tx, action, post.payload)
	if err != nil {
		return err
	}
	at := s.clock.Now()
	day, err := s.pack.LocalDay(at)
	if err != nil {
		return err
	}
	entry := postingEntry{MovementInstruction: in, BusinessReference: action.Request.Reference,
		EffectiveOn: day, Parts: []postingPart{part}}
	p := journalPoster{service: post.service, pack: s.pack, clock: clock.NewFixedClock(at)}
	_, err = p.postJournal(ctx, post.tx, journalRequest{Actor: action.Actor.ID, Office: string(action.Actor.Office),
		Correlation: action.Correlation, Voucher: action.Request.VoucherNumber, Entries: []postingEntry{entry}})
	return err
}
