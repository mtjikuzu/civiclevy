package accounting

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

type refundPayable struct {
	minor         int64
	revision      int
	state, digest string
}

// lockRefund serializes all instructions for this reference, including a
// concurrent approval. Read the payable and any committed settlement together.
func settlementPayable(ctx context.Context, tx pgx.Tx, key instructionKey) (refundPayable, error) {
	var p refundPayable
	err := tx.QueryRow(ctx, `SELECT f.amount_minor,f.revision,f.state,coalesce(i.content_sha256,'')
		FROM refund_payable f LEFT JOIN instruction i
		ON i.source=$1 AND i.message=$2 AND i.reference=f.refund_reference
		WHERE f.refund_reference=$3 FOR UPDATE OF f`, key.source, key.message, key.reference).
		Scan(&p.minor, &p.revision, &p.state, &p.digest)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil
	}
	return p, err
}

func (p *refundResolution) updatePayable(ctx context.Context, next string) error {
	tag, err := p.tx.Exec(ctx, `UPDATE refund_payable SET state=$5,revision=revision+1
		WHERE refund_reference=$1 AND state=$4 AND revision=$2 AND amount_minor=$3`,
		p.key.reference, p.payable.revision, p.payable.minor, p.payable.state, next)
	if err == nil && tag.RowsAffected() != 1 {
		return revisionConflict()
	}
	return err
}

// A redelivery after commit must not turn success into a refusal. A fresh
// recall has a different event ID even though it names the same refund.
func (p *refundResolution) sameReturnDelivery(ctx context.Context) (bool, error) {
	var replay bool
	err := p.tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT FROM core.history_record h JOIN ledger_journal j ON j.journal_reference=h.basis_reference
		JOIN ledger_entry e ON e.journal_id=j.id
		WHERE h.target_kind='refund_payable' AND h.target=$1 AND h.action='refund_payable_returned'
		AND h.correlation_reference=$2 AND e.reason=$3)`, p.key.reference, p.eventID, p.key.message).Scan(&replay)
	return replay, err
}

func (p *refundResolution) reverseRefundEntry(ctx context.Context, ref string) (postingEntry, error) {
	var id int64
	entry := postingEntry{MovementInstruction: MovementInstruction{Kind: refundReversalKind, Source: p.key.source},
		BusinessReference: ref, Reason: p.key.message, ReversesEntryID: &id}
	err := p.tx.QueryRow(ctx, `SELECT id,effective_on::text FROM ledger_entry
		WHERE source=$1 AND kind='refund' AND business_reference=$2 AND currency=$3`,
		p.key.source, ref, p.poster.pack.Currency).Scan(&id, &entry.EffectiveOn)
	if err != nil {
		return entry, err
	}
	lines, err := loadReversalLines(ctx, p.tx, id)
	if err != nil {
		return entry, err
	}
	// resolveEntries writes all debits, followed by their credits in the
	// same order. Mirror each original grant and the exact chart leaves.
	n := len(lines) / 2
	if len(lines)%2 != 0 || reversalDebitTotal(lines) != p.payable.minor {
		return entry, errors.New("refund journal does not match payable")
	}
	for i, debit := range lines[:n] {
		credit := lines[n+i]
		if debit.side != debitSide || credit.side != creditSide || debit.amountMinor != credit.amountMinor {
			return entry, errors.New("unpaired refund lines")
		}
		amount, err := packMoney(p.poster.pack, debit.amountMinor)
		if err != nil {
			return entry, err
		}
		entry.Parts = append(entry.Parts, postingPart{Amount: amount, TaxType: debit.taxType, BankAccount: debit.bankAccount,
			Credit:   postingTarget{AccountID: debit.accountID, CreditID: debit.creditID},
			original: &originalAccounts{debit: debit.ledgerAccount, credit: credit.ledgerAccount}})
	}
	return entry, nil
}
