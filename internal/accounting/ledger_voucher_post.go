package accounting

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
)

// The request lock serializes completion. Recheck the chart at approval and
// post exactly the approved lines, including splits on either side.
func (s *Requests) postLedgerVoucher(ctx context.Context, tx pgx.Tx, posting RequestPosting, v ledgerVoucher) error {
	lines, err := s.voucherLines(ctx, tx, v)
	if err != nil {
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
	entry := postingEntry{
		MovementInstruction: MovementInstruction{Source: movementKinds()[ledgerVoucherKind].source, Kind: ledgerVoucherKind},
		BusinessReference:   posting.Reference,
	}
	content, err := json.Marshal(v)
	if err != nil {
		return err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(content))
	previous, err := replayJournal(ctx, tx, []postingEntry{entry}, []string{digest})
	if err != nil || previous.ID != 0 {
		return err
	}
	j, err := startNumberedJournal(ctx, tx, s.pack, posting.Actor, at, day, posting.VoucherNumber)
	if err != nil {
		return err
	}
	resolved := resolvedEntry{postingEntry: entry, effective: effective, lines: lines}
	if _, err := insertPostingEntry(ctx, tx, j.ID, resolved, s.pack.Currency, digest); err != nil {
		return err
	}
	if err := AppendAccountChains(ctx, tx, j.ID); err != nil {
		return err
	}
	return audit.NewWriter(clock.NewFixedClock(at)).WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: j.Reference, TargetKind: journalTarget, TargetRevision: 1, Action: "journal_posted",
		Actor: posting.Actor, Office: posting.Office, Channel: audit.ChannelStaff, Outcome: audit.OutcomeSuccess,
		BasisReference: posting.Reference, CorrelationReference: posting.Correlation,
		Metadata: map[string]any{"voucher_number": posting.VoucherNumber, packVersionKey: s.pack.Edition},
	})
}
