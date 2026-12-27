package accounting

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/allocation"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	creditReallocationKind    = "credit_reallocation"
	reallocationMovementKind  = "reallocation"
	targetAccountPointer      = "/target_account"
	targetPeriodStartPointer  = "/target_period_start"
	targetPeriodEndPointer    = "/target_period_end"
	targetOtherTaxpayerReason = "target_other_taxpayer"
	reservedConflictDetail    = "The requested credit is reserved."
)

type creditReallocationForm struct {
	Amount            string `json:"amount"`
	TargetAccount     string `json:"target_account,omitempty"`
	TargetPeriodStart string `json:"target_period_start,omitempty"`
	TargetPeriodEnd   string `json:"target_period_end,omitempty"`
}

type creditReallocation struct {
	Account string `json:"account_reference"`
	creditReallocationForm
}

type creditReallocationPlan struct {
	sourceAccountID, targetAccountID int64
	amountMinor                      int64
	targetPeriodStart                string
	targetPeriodEnd                  string
	credits                          []SpendableCredit
}

type reallocationPosting struct {
	service *Service
	tx      pgx.Tx
	action  RequestAction
	payload creditReallocation
}

func (s *Requests) validateCreditReallocation(ctx context.Context, tx pgx.Tx, action RequestAction, p creditReallocation) error {
	_, err := s.resolveCreditReallocation(ctx, tx, action, p)
	return err
}

func (s *Requests) resolveCreditReallocation(ctx context.Context, tx pgx.Tx, action RequestAction, p creditReallocation) (creditReallocationPlan, error) {
	account, err := s.adjustmentAccount(ctx, tx, p.Account, action.Actor.Office)
	if err != nil {
		return creditReallocationPlan{}, err
	}
	if account.taxpayer != action.Request.Taxpayer {
		return creditReallocationPlan{}, domain.ErrNotFound
	}
	plan := creditReallocationPlan{sourceAccountID: account.id, targetAccountID: account.id}
	var issues requestIssues
	_, minor, amountErr := domain.ParseMoneyInput(p.Amount, s.pack.FractionalDigits)
	if amountErr != nil || minor <= 0 {
		issues = append(issues, api.FieldError{Pointer: amountPointer, Reason: string(domain.CodeInvalid), Detail: "Supply a positive amount at the pack scale."})
	} else if !s.matchesAmount(minor, action.Request.Amount) {
		issues = append(issues, api.FieldError{Pointer: amountPointer, Reason: string(domain.CodeInvalid), Detail: "The saved amount does not match the reviewed draft."})
	}
	plan.amountMinor = minor
	var targetIssues requestIssues
	var targetErr error
	plan.targetAccountID, plan.targetPeriodStart, plan.targetPeriodEnd, targetIssues, targetErr =
		s.resolveReallocationTarget(ctx, tx, p, account.id, account.taxpayer)
	issues = append(issues, targetIssues...)
	if len(issues) > 0 {
		return plan, issues
	}
	if targetErr != nil {
		return plan, targetErr
	}
	ids := []int64{account.id}
	if plan.targetAccountID != account.id {
		ids = append(ids, plan.targetAccountID)
	}
	if err := lockPostingAccounts(ctx, tx, ids, s.pack.Currency); err != nil {
		return plan, err
	}
	credits, err := s.availableCreditPlan(ctx, tx, account.id, plan.amountMinor)
	if err != nil {
		return plan, err
	}
	plan.credits = credits
	return plan, nil
}

func (s *Requests) resolveReallocationTarget(ctx context.Context, tx pgx.Tx, p creditReallocation, sourceID int64, sourceTaxpayer string) (int64, string, string, requestIssues, error) {
	targetID := sourceID
	var issues requestIssues
	if p.TargetAccount != "" {
		target, err := s.reallocationTarget(ctx, tx, p.TargetAccount)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
			issues = append(issues, api.FieldError{Pointer: targetAccountPointer, Reason: string(domain.CodeInvalid), Detail: "Choose an existing taxpayer account."})
		case err != nil:
			return 0, "", "", nil, err
		case target.taxpayer != sourceTaxpayer:
			issues = append(issues, api.FieldError{Pointer: targetAccountPointer, Reason: targetOtherTaxpayerReason, Detail: "Choose an account of the same taxpayer."})
		default:
			targetID = target.id
		}
	}
	start, end, issues := parseTargetPeriod(p.creditReallocationForm, issues)
	return targetID, start, end, issues, nil
}

func (s *Requests) availableCreditPlan(ctx context.Context, tx pgx.Tx, accountID, amountMinor int64) ([]SpendableCredit, error) {
	unspent, reserved, err := sourceCreditTotals(ctx, tx, accountID, s.pack.Accounting.Allocation.Sweep.ExcludeGenerated)
	if err != nil {
		return nil, err
	}
	if amountMinor > unspent {
		return nil, requestIssues{{Pointer: amountPointer, Reason: reservationRefusal, Detail: "The account holds less unspent credit than the requested amount."}}
	}
	if amountMinor > unspent-reserved {
		return nil, domain.NewConflict(domain.ReasonCreditReserved, amountPointer, reservedConflictDetail)
	}
	credits, err := spendableCredits(ctx, tx, accountID, s.pack)
	if err != nil {
		return nil, err
	}
	var available int64
	for _, credit := range credits {
		available += credit.Available.MinorUnits()
	}
	if available < amountMinor {
		return nil, domain.NewConflict(domain.ReasonCreditReserved, amountPointer, reservedConflictDetail)
	}
	return credits, nil
}

func parseTargetPeriod(p creditReallocationForm, issues requestIssues) (string, string, requestIssues) {
	start, end := p.TargetPeriodStart, p.TargetPeriodEnd
	if (start == "") != (end == "") {
		pointer := targetPeriodStartPointer
		if start != "" {
			pointer = targetPeriodEndPointer
		}
		issues = append(issues, api.FieldError{Pointer: pointer, Reason: string(domain.CodeInvalid), Detail: "Supply both target period dates or neither."})
		return "", "", issues
	}
	if start == "" {
		return "", "", issues
	}
	first, err := time.Parse(time.DateOnly, start)
	if err != nil {
		issues = append(issues, api.FieldError{Pointer: targetPeriodStartPointer, Reason: string(domain.CodeInvalid), Detail: "Supply a valid target period start day."})
		return "", "", issues
	}
	last, err := time.Parse(time.DateOnly, end)
	if err != nil {
		issues = append(issues, api.FieldError{Pointer: targetPeriodEndPointer, Reason: string(domain.CodeInvalid), Detail: "Supply a valid target period end day."})
		return "", "", issues
	}
	if !last.After(first) {
		issues = append(issues, api.FieldError{Pointer: targetPeriodEndPointer, Reason: string(domain.CodeInvalid), Detail: "Choose a target period end day after its start day."})
		return "", "", issues
	}
	return start, end, issues
}

func (s *Service) postCreditReallocation(ctx context.Context, tx pgx.Tx, action RequestAction, p creditReallocation) error {
	return s.DispatchMovement(ctx, MovementInstruction{Kind: reallocationMovementKind, Source: accountingSource,
		reallocation: &reallocationPosting{service: s, tx: tx, action: action, payload: p}})
}

func (s *Requests) applyReallocation(ctx context.Context, in MovementInstruction) error {
	post := in.reallocation
	if post == nil {
		return domain.ErrMalformedPayload
	}
	return s.postReallocation(ctx, post.tx, post.action, post.payload, post.service)
}

func (s *Requests) postReallocation(ctx context.Context, tx pgx.Tx, action RequestAction, p creditReallocation, movements *Service) error {
	plan, err := s.resolveCreditReallocation(ctx, tx, action, p)
	if err != nil {
		return err
	}
	at := s.clock.Now().UTC().Truncate(time.Microsecond)
	day, err := s.pack.LocalDay(at)
	if err != nil {
		return err
	}
	if _, err := time.Parse(time.DateOnly, day); err != nil {
		return err
	}
	var targetCreditID int64
	err = tx.QueryRow(ctx, `INSERT INTO credit (account_id,origin,origin_reference,effective_on,period_start,period_end,swept)
		VALUES ($1,'reallocation',$2,$3::text::date,NULLIF($4,'')::date,NULLIF($5,'')::date,true)
		RETURNING id`, plan.targetAccountID, action.Request.Reference, day, plan.targetPeriodStart, plan.targetPeriodEnd).Scan(&targetCreditID)
	if err != nil {
		return err
	}
	var targetPeriod *allocation.Earmark
	if plan.targetPeriodStart != "" {
		targetPeriod = &allocation.Earmark{PeriodStart: plan.targetPeriodStart, PeriodEnd: plan.targetPeriodEnd}
	}
	var parts []postingPart
	remaining := plan.amountMinor
	for _, credit := range plan.credits {
		if remaining == 0 {
			break
		}
		take := min(remaining, credit.Available.MinorUnits())
		amount, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, take)
		if err != nil {
			return err
		}
		parts = append(parts, postingPart{
			Amount:       amount,
			Debit:        postingTarget{AccountID: plan.sourceAccountID, CreditID: credit.ID},
			Credit:       postingTarget{AccountID: plan.targetAccountID, CreditID: targetCreditID},
			TargetPeriod: targetPeriod,
		})
		remaining -= take
	}
	if remaining != 0 {
		return domain.NewConflict(domain.ReasonCreditReserved, amountPointer, reservedConflictDetail)
	}
	entry := postingEntry{
		MovementInstruction: MovementInstruction{Kind: reallocationMovementKind, Source: accountingSource},
		BusinessReference:   action.Request.Reference,
		EffectiveOn:         day,
		Parts:               parts,
	}
	poster := journalPoster{service: movements, pack: s.pack, clock: s.clock}
	_, err = poster.postJournal(ctx, tx, journalRequest{
		Actor: action.Actor.ID, Office: string(action.Actor.Office), Correlation: action.Correlation,
		Voucher: action.Request.VoucherNumber, Entries: []postingEntry{entry}, AllocateCredits: true,
	})
	return err
}
