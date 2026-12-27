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
	return NewService(func(kind string) bool {
		return slices.ContainsFunc(s.pack.Accounting.PostingRules, func(rule countrypack.PostingRule) bool {
			return rule.Kind == kind
		})
	}, AllocationHandler(), MovementHandler{Kind: adjustmentKind, Handle: s.applyAdjustment},
		MovementHandler{Kind: reallocationMovementKind, Handle: s.applyReallocation},
		MovementHandler{Kind: penaltyKind, Handle: s.applyPenalty},
		MovementHandler{Kind: waiverKind, Handle: s.applyWaiver},
		MovementHandler{Kind: writeOffKind, Handle: s.applyWriteOff},
		MovementHandler{Kind: ledgerVoucherKind, Handle: s.applyLedgerVoucher},
		MovementHandler{Kind: suspenseClearanceKind, Handle: s.applySuspenseClearance})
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
		Entries: []postingEntry{entry}, Voucher: r.VoucherNumber, ReasonCode: plan.reason, Evidence: plan.evidence}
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
