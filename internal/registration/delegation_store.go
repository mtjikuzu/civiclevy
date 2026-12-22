package registration

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Lock every mutable authority row until the action commits. In particular a
// concurrent revocation must either precede the check or follow the action.
func lockDelegation(ctx context.Context, tx pgx.Tx, in delegation) (RepresentativeMandate, error) {
	m, err := scanMandate(tx.QueryRow(ctx, mandateSelect+`
 JOIN party cp ON cp.reference=ct.party
 JOIN party rp ON rp.reference=rt.party
 WHERE m.reference=$1 AND ct.tin=$2 AND rp.owner=$3
 AND ra.taxpayer=rt.reference AND ra.kind=m.kind
 AND ct.status=$4 AND rt.status=$4
 FOR UPDATE OF ct,rt,cp,rp,ra,m`, in.Mandate, in.TIN, string(in.actor.ID), TaxpayerStatusActive))
	if errors.Is(err, pgx.ErrNoRows) {
		return m, domain.ErrForbidden
	}
	if err != nil {
		return m, fmt.Errorf("lock delegation: %w", err)
	}
	return m, nil
}
