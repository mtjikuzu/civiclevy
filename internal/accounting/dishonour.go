package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const dishonourKind = "dishonour_penalty"

type dishonourPosting struct {
	tx             pgx.Tx
	receipt        appliedReceipt
	reference, day string
	journal        *journalRequest
	amount         domain.Money
}

// Only a locked receipt reversal can supply this posting. The receipt
// reference is the fee's unique movement key, independent of the report.
func (s *Requests) applyDishonourPenalty(ctx context.Context, in MovementInstruction) error {
	post := in.dishonour
	if post == nil {
		return domain.ErrMalformedPayload
	}
	fee, rule, err := s.pack.DishonourPenalty(post.day, post.receipt.amount)
	if err != nil {
		return err
	}
	post.amount = fee
	if fee.MinorUnits() == 0 {
		return nil
	}
	target := postingTarget{AccountID: post.receipt.accountID}
	if _, err := createOneOffLiability(ctx, post.tx, &target, "fee", post.reference, post.day); err != nil {
		return err
	}
	j := post.journal
	j.NewLiabilities = append(j.NewLiabilities, initialDueDate{liabilityID: target.LiabilityID, dueOn: post.day, statutoryDueOn: post.day, cause: in.Kind})
	j.Entries = append(j.Entries, postingEntry{
		MovementInstruction: in, BusinessReference: post.reference, EffectiveOn: post.day, Reason: rule,
		Parts: []postingPart{{Amount: fee, TaxType: post.receipt.taxType, Component: "FEE", Debit: target}},
	})
	return nil
}
