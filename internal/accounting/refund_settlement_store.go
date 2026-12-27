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

type refundLeg struct {
	id             int64
	reference, day string
	lines          []reversalLine
}

// An interest transfer shares its business reference with the grant in
// the same journal. Find those grants by refund reference, never by prefix.
func (p *refundResolution) refundLegs(ctx context.Context) ([]refundLeg, error) {
	refs := []string{refundEntryReference(refundApproved, p.key.reference)}
	if p.payable.state == payableSettled {
		refs = append(refs, refundEntryReference(refundDisbursed, p.key.reference))
	}
	rows, err := p.tx.Query(ctx, `WITH refs AS (
		SELECT unnest($1::text[]) AS ref
		UNION ALL
		SELECT i.business_reference FROM credit c JOIN ledger_line g ON g.credit_id=c.id
		JOIN ledger_entry i ON i.id=g.entry_id
		WHERE c.origin='refund_interest' AND c.origin_reference=$2 AND i.kind='refund_interest' AND i.source=$3
	)
	SELECT e.id,e.business_reference,e.effective_on::text,l.ledger_account,l.side,l.amount_minor,
		coalesce(l.account_id,0),coalesce(l.credit_id,0),l.bank_account,l.tax_type
	FROM refs LEFT JOIN ledger_entry e ON e.business_reference=refs.ref
		AND e.kind='refund' AND e.source=$3 AND e.currency=$4
	LEFT JOIN ledger_line l ON l.entry_id=e.id
	ORDER BY e.id DESC,l.line_no`,
		refs, p.key.reference, p.key.source, p.poster.pack.Currency)
	if err != nil {
		return nil, err
	}
	var legs []refundLeg
	var leg refundLeg
	var l reversalLine
	_, err = pgx.ForEachRow(rows, []any{&leg.id, &leg.reference, &leg.day, &l.ledgerAccount, &l.side, &l.amountMinor,
		&l.accountID, &l.creditID, &l.bankAccount, &l.taxType}, func() error {
		if len(legs) == 0 || legs[len(legs)-1].id != leg.id {
			legs = append(legs, leg)
		}
		last := &legs[len(legs)-1]
		last.lines = append(last.lines, l)
		return nil
	})
	// Missing entries or lines fail the scan of their non-null fields.
	return legs, err
}
