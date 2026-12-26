package accounting

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// The final vote holds the request lock. Recheck the current chart and the
// target account before appending the exact lines that the officers reviewed.
func (s *Requests) postAdjustment(ctx context.Context, tx pgx.Tx, action RequestAction, a adjustment) error {
	plan, err := s.resolveAdjustment(ctx, tx, action, a)
	if err != nil {
		return err
	}
	r := action.Request
	entry := postingEntry{
		MovementInstruction: MovementInstruction{Kind: adjustmentKind, Source: accountingSource},
		BusinessReference:   r.Reference, Reason: a.Reason,
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(r.Payload))
	digests := []string{digest}
	req := journalRequest{Actor: action.Actor.ID, Office: string(action.Actor.Office), Correlation: action.Correlation,
		Entries: []postingEntry{entry}, Voucher: r.VoucherNumber, ReasonCode: a.Reason, Evidence: a.Evidence}
	previous, err := replayJournal(ctx, tx, req.Entries, digests)
	if err != nil || previous.ID != 0 {
		return err
	}
	if err := lockPostingAccounts(ctx, tx, []int64{plan.accountID}, s.pack.Currency); err != nil {
		return err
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
	rule, err := s.pack.ResolvePostingRule(countrypack.PostingKey{Kind: adjustmentKind}, day)
	if err != nil {
		return err
	}
	resolved := resolvedEntry{postingEntry: entry, effective: effective, lines: plan.lines}
	poster := journalPoster{pack: s.pack, clock: s.clock}
	_, err = poster.recordJournal(ctx, tx, req, resolvedJournal{at, day, []resolvedEntry{resolved}, digests, []string{rule.ID}})
	return err
}
