package accounting

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	planCapitalKind  = "plan_capital"
	planInterestKind = "plan_interest"
	planActivated    = "plan_activated"
	planKind         = "plan"
	planMarkerKind   = "plan_marker"
	planStateActive  = "active"
	// The components of plan capital and plan interest on an instalment liability.
	planCapitalComponent  = "RPPISTL"
	planInterestComponent = "RPPIN"
	// The remaining components a plan can re-book.
	planTaxComponent     = "TAXLB"
	planPenaltyComponent = "LRPEN"
	planFeeComponent     = "FEE"
	planAccountUnknown   = "account_unknown"
)

// A plan can re-book only these receivables. Each has a plan capital rule.
var coverableComponents = []string{planTaxComponent, interestComponent, latePaymentPenaltyComponent,
	lateFilingComponent, planPenaltyComponent, planFeeComponent}

// PlanActivations books the plans that Payments has decided.
type PlanActivations struct {
	Store          *Store
	Pack           *countrypack.Pack
	Clock          clock.Clock
	PublishBooked  func(context.Context, pgx.Tx, string, time.Time, PlanBooked) error
	PublishUnwound func(context.Context, pgx.Tx, string, time.Time, PlanJournal) error
	PublishRefusal publishRefusal
}

// PlanHandlers registers the movement kinds of a plan activation and of a
// plan termination. The kinds of each post in the one journal that Activate or
// Terminate builds, so none is dispatched alone. A termination's penalty is
// the ordinary penalty kind, posted on the accelerated liability.
func PlanHandlers() []MovementHandler {
	handle := func(ctx context.Context, in MovementInstruction) error {
		switch {
		case in.plan != nil:
			return in.plan.post(ctx)
		case in.unwind != nil:
			return in.unwind.post(ctx)
		}
		return domain.ErrMalformedPayload
	}
	kinds := []string{planCapitalKind, planInterestKind, planCapitalReversalKind, planInterestReversal, penaltyKind}
	handlers := make([]MovementHandler, len(kinds))
	for i, kind := range kinds {
		handlers[i] = MovementHandler{Kind: kind, Handle: handle}
	}
	return handlers
}

type planCover struct {
	Reference string
	Minor     int64
}

type planInstalment struct {
	Number            int
	DueOn             string
	Capital, Interest int64
}

type planRequest struct {
	Reference, Account string
	Covered            []planCover
	Instalments        []planInstalment
}

func (r planRequest) digest() string {
	data, _ := json.Marshal(r) // Strings and integers always encode.
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (r planRequest) totals() (covered, capital int64) {
	for _, c := range r.Covered {
		covered += c.Minor
	}
	for _, i := range r.Instalments {
		capital += i.Capital
	}
	return covered, capital
}

// parsePlan reads the pack-scale amounts and orders the schedule by number.
// A schedule that does not number its instalments from one in due order, or
// that covers a liability twice, is a malformed instruction, not a refusal.
func parsePlan(pack *countrypack.Pack, in *paymentcontract.PlanActivated) (planRequest, string, error) {
	req := planRequest{Reference: in.PlanReference, Account: in.AccountReference}
	minor := func(amount string) (int64, bool) {
		_, value, err := domain.ParseMoneyInput(amount, pack.FractionalDigits)
		return value, err == nil
	}
	for _, c := range in.CoveredLiabilities {
		value, ok := minor(c.Amount)
		if !ok {
			return req, handoffRefusalAmountScaleInvalid, nil
		}
		req.Covered = append(req.Covered, planCover{c.LiabilityReference, value})
	}
	for _, i := range in.Instalments {
		capital, ok := minor(i.Capital)
		interest, okInterest := minor(i.Interest)
		if !ok || !okInterest {
			return req, handoffRefusalAmountScaleInvalid, nil
		}
		req.Instalments = append(req.Instalments, planInstalment{i.Number, i.DueDate, capital, interest})
	}
	slices.SortFunc(req.Instalments, func(a, b planInstalment) int { return a.Number - b.Number })
	for i, item := range req.Instalments {
		// ISO dates order as text.
		if item.Number != i+1 || (i > 0 && item.DueOn <= req.Instalments[i-1].DueOn) {
			return req, "", domain.ErrMalformedPayload
		}
	}
	seen := make(map[string]bool, len(req.Covered))
	for _, c := range req.Covered {
		if seen[c.Reference] {
			return req, "", domain.ErrMalformedPayload
		}
		seen[c.Reference] = true
	}
	return req, "", nil
}

// Activate re-books the covered receivables as instalment liabilities in one
// journal, lays the plan hold, writes the marker and publishes plan_booked.
// A refusal commits with its reply and books nothing.
func (s PlanActivations) Activate(ctx context.Context, service *Service, eventID string, in *paymentcontract.PlanActivated) error {
	if eventID == "" || in == nil || !paymentcontract.Valid(in) {
		return domain.ErrMalformedPayload
	}
	return s.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.apply(ctx, tx, service, eventID, in)
	})
}

func (s PlanActivations) apply(ctx context.Context, tx pgx.Tx, service *Service, eventID string, in *paymentcontract.PlanActivated) error {
	at := s.Clock.Now().UTC().Truncate(time.Microsecond)
	key := instructionKey{paymentcontract.Source, planActivated, in.PlanReference}
	req, reason, err := parsePlan(s.Pack, in)
	if err != nil {
		return err
	}
	if reason == "" {
		var replay bool
		if replay, reason, err = key.planReplay(ctx, tx, req.digest()); err != nil || replay {
			return err
		}
	}
	var admitted planAdmission
	if reason == "" {
		if admitted, reason, err = s.admit(ctx, tx, req); err != nil {
			return err
		}
	}
	if reason != "" {
		return key.refuse(ctx, tx, eventID, reason, planMarkerKind, at, s.PublishRefusal)
	}
	post := &planPosting{poster: journalPoster{service, s.Pack, clock.NewFixedClock(at)}, tx: tx,
		eventID: eventID, request: req, account: admitted.account, credits: admitted.credits}
	if err := service.DispatchMovement(ctx, MovementInstruction{Kind: planCapitalKind, Source: paymentcontract.Source, plan: post}); err != nil {
		return err
	}
	if err := key.recordApplied(ctx, tx, req.digest(), post.journal.ID, at); err != nil {
		return err
	}
	if err := s.markActive(ctx, tx, post, at); err != nil {
		return err
	}
	return s.PublishBooked(ctx, tx, eventID, at, PlanBooked{PaymentReply: PaymentReply{domain.VersionOne("PlanBooked")},
		PlanReference: req.Reference, InstalmentLiabilityReferences: post.references()})
}

// A redelivery of the booked plan changes nothing. The reference with other
// content is a conflict.
func (k instructionKey) planReplay(ctx context.Context, tx pgx.Tx, digest string) (bool, string, error) {
	applied, err := k.lookup(ctx, tx)
	switch {
	case err != nil:
		return false, "", err
	case applied.digest == digest:
		return true, "", nil
	case applied.digest != "":
		return false, "instruction_reference_conflict", nil
	}
	return false, "", nil
}

type planAdmission struct {
	account planAccount
	credits []planCredit
}

// admit decides whether the plan can be booked now. It takes the account lock
// before it reads the open amounts, so a payment cannot slip in afterwards.
func (s PlanActivations) admit(ctx context.Context, tx pgx.Tx, req planRequest) (planAdmission, string, error) {
	if covered, capital := req.totals(); covered != capital {
		return planAdmission{}, "plan_schedule_unbalanced", nil
	}
	account, err := lockPlanAccount(ctx, tx, req.Account, s.Pack.Currency)
	if err != nil {
		return planAdmission{}, "", err
	}
	if account.id == 0 {
		return planAdmission{}, planAccountUnknown, nil
	}
	open, err := openJournalRequest(ctx, tx, account.taxpayer, 0)
	if err != nil || open != "" {
		return planAdmission{}, string(domain.ReasonJournalLockActive), err
	}
	credits, reason, err := s.coverCredits(ctx, tx, account, req)
	return planAdmission{account, credits}, reason, err
}

func (s PlanActivations) markActive(ctx context.Context, tx pgx.Tx, post *planPosting, at time.Time) error {
	if _, err := placeHold(ctx, tx, s.Pack, HoldPlacement{Source: paymentcontract.Source, Reference: post.request.Reference,
		Kind: planKind, Account: post.request.Account, EffectiveFrom: at}, at); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO plan_marker (plan_reference,account_id,activated_on)
		VALUES ($1,$2,$3::text::date)`, post.request.Reference, post.account.id, post.day); err != nil {
		return err
	}
	return audit.NewWriter(post.poster.clock).WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		Target: post.request.Reference, TargetKind: planMarkerKind, TargetRevision: 1, NextState: planStateActive,
		Action: planActivated, Actor: paymentcontract.Source, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		CorrelationReference: post.eventID, BasisReference: post.journal.Reference,
	})
}

type planAccount struct {
	id                                  int64
	taxpayer, taxType, accountReference string
}

// Take the account lock before reading any balance the plan depends on.
func lockPlanAccount(ctx context.Context, tx pgx.Tx, reference, currency string) (planAccount, error) {
	account := planAccount{accountReference: reference}
	err := tx.QueryRow(ctx, `SELECT id,taxpayer_reference,tax_type FROM taxpayer_account
		WHERE account_reference=$1 AND currency=$2 FOR NO KEY UPDATE`, reference, currency).
		Scan(&account.id, &account.taxpayer, &account.taxType)
	if errors.Is(err, pgx.ErrNoRows) {
		return planAccount{}, nil
	}
	return account, err
}

// planCredit is the part of a covered liability's open amount that one
// component gives up to the plan.
type planCredit struct {
	liabilityID int64
	component   string
	minor       int64
}

type coveredLiability struct {
	id         int64
	origin     string
	components []allocation.Component
}

// coverCredits splits each covered amount across the liability's open
// components in the pack's waterfall. A covered amount that is no longer fully
// open means the plan was drawn up against a debt that has since changed.
func (s PlanActivations) coverCredits(ctx context.Context, tx pgx.Tx, account planAccount, req planRequest) ([]planCredit, string, error) {
	references := make([]string, len(req.Covered))
	for i, c := range req.Covered {
		references[i] = c.Reference
	}
	found, err := s.openLiabilities(ctx, tx, account, references)
	if err != nil {
		return nil, "", err
	}
	order := journalPoster{pack: s.Pack}.allocationOrder()
	var credits []planCredit
	for _, c := range req.Covered {
		liability, ok := found[c.Reference]
		if !ok {
			return nil, "liability_unknown", nil
		}
		amount, err := packMoney(s.Pack, c.Minor)
		if err != nil {
			return nil, "", err
		}
		result, err := allocation.Allocate(liability.components, amount, order)
		if err != nil {
			return nil, "", err
		}
		unsupported := slices.ContainsFunc(liability.components, func(c allocation.Component) bool {
			return !slices.Contains(coverableComponents, c.Code)
		})
		if liability.origin == planKind || unsupported || result.Remainder.MinorUnits() != 0 {
			return nil, "plan_cover_changed", nil
		}
		for _, item := range result.Allocations {
			credits = append(credits, planCredit{liability.id, item.Component, item.Amount.MinorUnits()})
		}
	}
	return credits, "", nil
}

func (s PlanActivations) openLiabilities(ctx context.Context, tx pgx.Tx, account planAccount, references []string) (map[string]*coveredLiability, error) {
	rows, err := tx.Query(ctx, `SELECT l.id,l.liability_reference,l.origin,l.period_start::text,l.period_end::text,
		coalesce((SELECT due_on::text FROM liability_due_date WHERE liability_id=l.id ORDER BY recorded_at DESC,id DESC LIMIT 1),''),
		coalesce(b.component,''),coalesce(b.debit_minor-b.credit_minor,0)
		FROM liability l LEFT JOIN liability_balance b ON b.liability_id=l.id AND b.debit_minor>b.credit_minor
		WHERE l.account_id=$1 AND l.liability_reference=ANY($2) ORDER BY l.id,b.component`, account.id, references)
	if err != nil {
		return nil, err
	}
	found := make(map[string]*coveredLiability)
	return found, s.collectOpen(rows, account, found)
}

func (s PlanActivations) collectOpen(rows pgx.Rows, account planAccount, found map[string]*coveredLiability) error {
	defer rows.Close()
	for rows.Next() {
		var reference, start, end, due string
		var item allocation.Component
		var liability coveredLiability
		var open int64
		if err := rows.Scan(&liability.id, &reference, &liability.origin, &start, &end, &due, &item.Code, &open); err != nil {
			return err
		}
		known, ok := found[reference]
		if !ok {
			known = &liability
			found[reference] = known
		}
		if item.Code == "" {
			continue
		}
		money, err := packMoney(s.Pack, open)
		if err != nil {
			return err
		}
		item.AccountReference, item.LiabilityReference, item.LiabilityType = account.accountReference, reference, known.origin
		item.TaxType, item.DueDate, item.PeriodStart, item.PeriodEnd, item.Open = account.taxType, due, start, end, money
		known.components = append(known.components, item)
	}
	return rows.Err()
}
