package accounting

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const reallocationMovementKind = "reallocation"

// reallocationTarget is one account that receives moved credit and the amount
// it will receive.
type reallocationTarget struct {
	accountID        int64
	accountReference string
	taxType          string
	amount           domain.Money
}

// reallocationPosting moves credit from one account to others of the same
// taxpayer. The created target credit is marked generated and spent at once.
type reallocationPosting struct {
	poster            journalPoster
	tx                pgx.Tx
	givingAccountID   int64
	givingCreditID    int64
	givingEffectiveOn string
	businessReference string
	targets           []reallocationTarget
}

// ReallocationHandler moves credit between accounts of one taxpayer.
func ReallocationHandler() MovementHandler {
	return MovementHandler{Kind: reallocationMovementKind, Handle: func(ctx context.Context, in MovementInstruction) error {
		if in.reallocation == nil {
			return domain.ErrMalformedPayload
		}
		return in.reallocation.post(ctx)
	}}
}

func (r *reallocationPosting) post(ctx context.Context) error {
	if r.tx == nil {
		return domain.ErrMalformedPayload
	}
	if len(r.targets) == 0 {
		return nil
	}
	entry := postingEntry{
		MovementInstruction: MovementInstruction{Kind: reallocationMovementKind, Source: accountingSource},
		BusinessReference:   r.businessReference,
		EffectiveOn:         r.givingEffectiveOn,
	}
	for _, target := range r.targets {
		creditID, err := r.grantTarget(ctx, target)
		if err != nil {
			return err
		}
		entry.Parts = append(entry.Parts, postingPart{
			Amount: target.amount, TaxType: target.taxType,
			Debit:  postingTarget{AccountID: r.givingAccountID, CreditID: r.givingCreditID},
			Credit: postingTarget{AccountID: target.accountID, CreditID: creditID},
		})
	}
	_, err := r.poster.postJournal(ctx, r.tx, journalRequest{
		Actor: accountingSource, Correlation: r.businessReference,
		Entries: []postingEntry{entry}, AllocateCredits: true,
	})
	return err
}

// A generated credit is marked swept so no later sweep picks it up again.
func (r *reallocationPosting) grantTarget(ctx context.Context, target reallocationTarget) (int64, error) {
	var id int64
	originReference := fmt.Sprintf("%s:%s", r.businessReference, target.accountReference)
	err := r.tx.QueryRow(ctx, `INSERT INTO credit
		(account_id,origin,origin_reference,effective_on,swept)
		VALUES ($1,'reallocation',$2,$3::text::date,true) RETURNING id`,
		target.accountID, originReference, r.givingEffectiveOn).Scan(&id)
	return id, err
}
