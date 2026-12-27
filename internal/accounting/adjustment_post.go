package accounting

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type adjustmentPosting struct {
	tx      pgx.Tx
	action  RequestAction
	payload adjustment
}

func (s *Requests) officerService() (*Service, error) {
	handlers := []MovementHandler{
		AllocationHandler(),
		{Kind: paymentReversalKind, Handle: s.applyPaymentReversal},
		{Kind: dishonourKind, Handle: s.applyDishonourPenalty},
		{Kind: adjustmentKind, Handle: s.applyAdjustment},
		{Kind: reallocationMovementKind, Handle: s.applyReallocation},
		{Kind: penaltyKind, Handle: s.applyPenalty},
		{Kind: waiverKind, Handle: s.applyWaiver},
		{Kind: writeOffKind, Handle: s.applyWriteOff},
		{Kind: reinstatementMovement, Handle: s.applyReinstatement},
		{Kind: ledgerVoucherKind, Handle: s.applyLedgerVoucher},
		{Kind: closingKind, Handle: s.applyClosing},
		planRecognitionReversalHandler(),
		{Kind: suspenseClearanceKind, Handle: s.applySuspenseClearance},
	}
	var reversals []string
	for _, movement := range movementKinds() {
		if movement.officerReversible && movement.reversal != "" {
			reversals = append(reversals, movement.reversal)
		}
	}
	slices.Sort(reversals)
	for _, kind := range reversals {
		handlers = append(handlers, MovementHandler{Kind: kind, Handle: s.applyReversal})
	}
	return NewService(func(kind string) bool {
		return slices.ContainsFunc(s.pack.Accounting.PostingRules, func(rule countrypack.PostingRule) bool {
			return rule.Kind == kind
		})
	}, handlers...)
}

func (s *Service) postAdjustment(ctx context.Context, tx pgx.Tx, action RequestAction, a adjustment) error {
	return s.DispatchMovement(ctx, MovementInstruction{Kind: adjustmentKind, Source: accountingSource,
		adjustment: &adjustmentPosting{tx, action, a}})
}

// The final vote holds the request lock. Recheck the current chart and the
// target account before appending the exact lines that the officers reviewed.
func (s *Requests) applyAdjustment(ctx context.Context, in MovementInstruction) error {
	post := in.adjustment
	if post == nil {
		return domain.ErrMalformedPayload
	}
	tx, action, a := post.tx, post.action, post.payload
	plan, err := s.resolveAdjustment(ctx, tx, action, a)
	if err != nil {
		return err
	}
	return s.recordOfficerJournal(ctx, tx, in, action, plan)
}

// Adjustments and general vouchers post the lines reviewed by the officers.
func (s *Requests) recordOfficerJournal(ctx context.Context, tx pgx.Tx, in MovementInstruction, action RequestAction, plan manualJournal) error {
	r := action.Request
	entry := postingEntry{
		MovementInstruction: in,
		BusinessReference:   r.Reference, Reason: plan.reason,
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(r.Payload))
	digests := []string{digest}
	req := journalRequest{Actor: action.Actor.ID, Office: string(action.Actor.Office), Correlation: action.Correlation,
		yearEndPeriod: plan.yearEndPeriod, Entries: []postingEntry{entry}, Voucher: r.VoucherNumber, ReasonCode: plan.reason, Evidence: plan.evidence}
	previous, err := replayJournal(ctx, tx, req.Entries, digests)
	if err != nil || previous.ID != 0 {
		return err
	}
	if plan.accountID != 0 {
		if err := lockPostingAccounts(ctx, tx, []int64{plan.accountID}, s.pack.Currency); err != nil {
			return err
		}
	}
	at := s.clock.Now().UTC().Truncate(time.Microsecond)
	day, err := s.pack.LocalDay(at)
	if err != nil {
		return err
	}
	effective, err := time.Parse(time.DateOnly, day)
	if err != nil {
		return err
	}
	rule, err := s.pack.ResolvePostingRule(countrypack.PostingKey{Kind: in.Kind}, day)
	if err != nil {
		return err
	}
	resolved := resolvedEntry{postingEntry: entry, effective: effective, lines: plan.lines}
	poster := journalPoster{pack: s.pack, clock: s.clock}
	_, err = poster.recordJournal(ctx, tx, req, resolvedJournal{at, day, []resolvedEntry{resolved}, digests, []string{rule.ID}})
	return err
}
