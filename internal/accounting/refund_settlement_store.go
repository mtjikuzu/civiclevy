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

func (p *refundSettlement) settlePayable(ctx context.Context) error {
	tag, err := p.tx.Exec(ctx, `UPDATE refund_payable SET state='settled',revision=revision+1
		WHERE refund_reference=$1 AND state='raised' AND revision=$2 AND amount_minor=$3`,
		p.key.reference, p.revision, p.part.Amount.MinorUnits())
	if err == nil && tag.RowsAffected() != 1 {
		return revisionConflict()
	}
	return err
}
