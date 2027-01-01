package accounting

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// generalPosting books one Payments instruction that touches only the general
// ledger, either a bank credit or its linked reversal. Its identity
// is the source, kind and business reference, and its digest covers the money
// and destination independently of delivery metadata.
type generalPosting struct {
	kind, message, reference, bank, digest, eventID string
	minor                                           int64
	reverses                                        int64
	resolve                                         func(*countrypack.Pack, string) (countrypack.PostingRule, string, error)
}

func (p generalPosting) apply(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, now time.Time,
	publish publishRefusal, publishApplied publishInstructionApplied,
) error {
	previous, err := p.priorDigest(ctx, tx)
	if err != nil || previous == p.digest {
		return err
	}
	if previous != "" {
		return p.refuse(ctx, tx, now, "instruction_reference_conflict", publish)
	}
	day := countrypack.StatutoryDay(pack, now)
	rule, reason, err := p.resolve(pack, day)
	if err != nil {
		return err
	}
	if reason != "" {
		return p.refuse(ctx, tx, now, reason, publish)
	}
	id, ref, err := p.insert(ctx, tx, pack, rule, now, day)
	if err != nil {
		return err
	}
	if err := AppendAccountChains(ctx, tx, id); err != nil {
		return err
	}
	writer := audit.NewWriter(clock.NewFixedClock(now))
	if err := writer.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: ref, TargetKind: journalKind, TargetRevision: 1, Action: p.kind,
		Actor: paymentcontract.Source, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		BasisReference: p.reference, CorrelationReference: p.eventID,
	}); err != nil {
		return err
	}
	applied, err := BuildInstructionApplied(p.message, p.reference, p.reference)
	if err != nil {
		return err
	}
	return publishApplied(ctx, tx, now, applied)
}

func (p generalPosting) refuse(ctx context.Context, tx pgx.Tx, now time.Time, reason string, publish publishRefusal) error {
	key := instructionKey{paymentcontract.Source, p.message, p.reference}
	if err := key.recordRefusal(ctx, tx, reason, now); err != nil {
		return err
	}
	r, err := BuildInstructionRefused(paymentcontract.Source, p.message, p.reference, reason)
	if err != nil {
		return err
	}
	if err := publish(ctx, tx, p.eventID, now, r); err != nil {
		return err
	}
	return audit.NewWriter(clock.NewFixedClock(now)).RecordActionFailed(ctx, tx, audit.Event{
		Actor: paymentcontract.Source, Channel: audit.ChannelService, Purpose: r.Message, Correlation: p.eventID,
		TargetKind: p.kind, Target: p.kind, Reason: r.Reason,
	})
}

// Lock before reading so two first deliveries cannot both allocate a journal.
func (p generalPosting) priorDigest(ctx context.Context, tx pgx.Tx) (string, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`,
		"accounting."+p.kind+":"+p.reference); err != nil {
		return "", err
	}
	var digest string
	err := tx.QueryRow(ctx, `SELECT content_sha256 FROM ledger_entry
		WHERE source=$1 AND kind=$2 AND business_reference=$3`, paymentcontract.Source, p.kind, p.reference).Scan(&digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return digest, err
}

func (p generalPosting) insert(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	rule countrypack.PostingRule, now time.Time, day string,
) (int64, string, error) {
	j, err := startJournal(ctx, tx, pack, journalRequest{Actor: paymentcontract.Source}, now, day)
	if err != nil {
		return 0, "", err
	}
	var entryID int64
	err = tx.QueryRow(ctx, `INSERT INTO ledger_entry
		(journal_id, source, kind, business_reference, content_sha256, effective_on, currency, reverses_entry_id)
		VALUES ($1, $2, $3, $4, $5, $6::text::date, $7, NULLIF($8::bigint, 0)) RETURNING id`,
		j.ID, paymentcontract.Source, p.kind, p.reference, p.digest, day, pack.Currency, p.reverses).Scan(&entryID)
	if err != nil {
		return 0, "", err
	}
	debitBank, creditBank := "", p.bank
	if p.reverses != 0 {
		debitBank, creditBank = p.bank, ""
	}
	_, err = tx.Exec(ctx, `INSERT INTO ledger_line
		(entry_id, line_no, ledger_account, side, amount_minor, bank_account)
		VALUES ($1, 1, $2, 'debit', $3, $5), ($1, 2, $4, 'credit', $3, $6)`,
		entryID, rule.Debit, p.minor, rule.Credit, debitBank, creditBank)
	return j.ID, j.Reference, err
}

// Compare the money and its destination independently of delivery metadata,
// decimal formatting and the day of a later retry.
func paidRefundDigest(reference, currency string, minor int64, bank string) string {
	content := fmt.Appendf(nil, "%q %q %d %q", reference, currency, minor, bank)
	return fmt.Sprintf("%x", sha256.Sum256(content))
}
