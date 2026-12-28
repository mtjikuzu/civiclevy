package accounting

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

// TouristRefundKind books a paid claim entirely on the general ledger.
const TouristRefundKind = "tourist_refund"

const touristRefundPaid = "tourist_refund_paid"

type publishRefusal func(context.Context, pgx.Tx, string, time.Time, InstructionRefused) error

// TouristRefundHandler consumes paid evidence from Payments. The instruction
// supplies no value date, so use the recording day in the pack's zone.
func TouristRefundHandler(st *Store, c clock.Clock, pack *countrypack.Pack, publish publishRefusal,
	publishApplied publishInstructionApplied,
) MovementHandler {
	return MovementHandler{Kind: TouristRefundKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		paid, ok := in.Payment.(*paymentcontract.TouristRefundPaid)
		if !ok || paid == nil || in.EventID == "" || !paymentcontract.Valid(paid) {
			return domain.ErrMalformedPayload
		}
		_, minor, err := domain.ParseMoneyInput(paid.Amount, pack.FractionalDigits)
		if err != nil {
			return domain.ErrMalformedPayload
		}
		claim := touristPosting{reference: paid.ClaimReference, bank: paid.BankAccount, minor: minor,
			digest: paidRefundDigest(paid.ClaimReference, pack.Currency, minor, paid.BankAccount), eventID: in.EventID}
		return st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return claim.apply(ctx, tx, pack, c.Now(), publish, publishApplied)
		})
	}}
}

// Compare the money and its destination independently of delivery metadata,
// decimal formatting and the day of a later retry.
func paidRefundDigest(reference, currency string, minor int64, bank string) string {
	content := fmt.Appendf(nil, "%q %q %d %q", reference, currency, minor, bank)
	return fmt.Sprintf("%x", sha256.Sum256(content))
}

func refundBankMatches(pack *countrypack.Pack, code, cash string) bool {
	return slices.ContainsFunc(pack.Accounting.BankAccounts, func(bank countrypack.BankAccount) bool {
		return bank.Code == code && bank.Purpose == refundKind && bank.ChartAccount == cash
	})
}

type touristPosting struct {
	reference, bank, digest, eventID string
	minor                            int64
}

func (p touristPosting) apply(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, now time.Time,
	publish publishRefusal, publishApplied publishInstructionApplied,
) error {
	previous, err := p.priorDigest(ctx, tx)
	if err != nil || previous == p.digest {
		return err
	}
	writer := audit.NewWriter(clock.NewFixedClock(now))
	if previous != "" {
		return p.refuse(ctx, tx, now, writer, publish)
	}
	day := countrypack.StatutoryDay(pack, now)
	key := countrypack.PostingKey{Kind: TouristRefundKind, BankAccount: p.bank}
	rule, err := pack.ResolvePostingRule(key, day)
	if err != nil {
		return err
	}
	if !refundBankMatches(pack, p.bank, rule.Credit) {
		return countrypack.ErrMissingPolicy
	}
	id, ref, err := p.insert(ctx, tx, pack, rule, now, day)
	if err != nil {
		return err
	}
	if err := AppendAccountChains(ctx, tx, id); err != nil {
		return err
	}
	if err := writer.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: ref, TargetKind: journalKind, TargetRevision: 1, Action: TouristRefundKind,
		Actor: paymentcontract.Source, Channel: audit.ChannelService, Outcome: audit.OutcomeSuccess,
		BasisReference: p.reference, CorrelationReference: p.eventID,
	}); err != nil {
		return err
	}
	applied, err := BuildInstructionApplied(touristRefundPaid, p.reference, p.reference)
	if err != nil {
		return err
	}
	return publishApplied(ctx, tx, now, applied)
}

func (p touristPosting) refuse(ctx context.Context, tx pgx.Tx, now time.Time, writer *audit.Writer, publish publishRefusal) error {
	r, err := BuildInstructionRefused(paymentcontract.Source, touristRefundPaid, p.reference, "instruction_reference_conflict")
	if err != nil {
		return err
	}
	if err := publish(ctx, tx, p.eventID, now, r); err != nil {
		return err
	}
	return writer.RecordActionFailed(ctx, tx, audit.Event{
		Actor: paymentcontract.Source, Channel: audit.ChannelService, Purpose: r.Message, Correlation: p.eventID,
		TargetKind: TouristRefundKind, Target: TouristRefundKind, Reason: r.Reason,
	})
}

// Lock before reading so two first deliveries cannot both allocate a journal.
func (p touristPosting) priorDigest(ctx context.Context, tx pgx.Tx) (string, error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "accounting.tourist_refund:"+p.reference); err != nil {
		return "", err
	}
	var digest string
	err := tx.QueryRow(ctx, `SELECT content_sha256 FROM ledger_entry
		WHERE source=$1 AND kind=$2 AND business_reference=$3`, paymentcontract.Source, TouristRefundKind, p.reference).Scan(&digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return digest, err
}

func (p touristPosting) insert(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	rule countrypack.PostingRule, now time.Time, day string,
) (int64, string, error) {
	j, err := startJournal(ctx, tx, pack, journalRequest{Actor: paymentcontract.Source}, now, day)
	if err != nil {
		return 0, "", err
	}
	var entryID int64
	err = tx.QueryRow(ctx, `INSERT INTO ledger_entry
		(journal_id, source, kind, business_reference, content_sha256, effective_on, currency)
		VALUES ($1, $2, $3, $4, $5, $6::text::date, $7) RETURNING id`,
		j.ID, paymentcontract.Source, TouristRefundKind, p.reference, p.digest, day, pack.Currency).Scan(&entryID)
	if err != nil {
		return 0, "", err
	}
	_, err = tx.Exec(ctx, `INSERT INTO ledger_line
		(entry_id, line_no, ledger_account, side, amount_minor, bank_account)
		VALUES ($1, 1, $2, 'debit', $3, ''), ($1, 2, $4, 'credit', $3, $5)`,
		entryID, rule.Debit, p.minor, rule.Credit, p.bank)
	return j.ID, j.Reference, err
}
