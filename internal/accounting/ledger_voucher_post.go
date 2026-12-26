package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type voucherPosting struct {
	tx      pgx.Tx
	action  RequestAction
	payload ledgerVoucher
}

func (s *Service) postLedgerVoucher(ctx context.Context, tx pgx.Tx, action RequestAction, v ledgerVoucher) error {
	return s.DispatchMovement(ctx, MovementInstruction{Kind: ledgerVoucherKind, Source: accountingSource,
		voucher: &voucherPosting{tx, action, v}})
}

// Recheck the chart under the final vote's request lock. No taxpayer
// targets are attached, so only the general chain advances.
func (s *Requests) applyLedgerVoucher(ctx context.Context, in MovementInstruction) error {
	post := in.voucher
	if post == nil {
		return domain.ErrMalformedPayload
	}
	plan, err := s.voucherLines(ctx, post.tx, post.action, post.payload)
	if err != nil {
		return err
	}
	return s.recordOfficerJournal(ctx, post.tx, in, post.action, plan)
}
