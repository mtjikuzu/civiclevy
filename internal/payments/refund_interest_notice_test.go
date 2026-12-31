package payments

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func TestRefundSettlementNoticeShowsInterestAsItsOwnLine(t *testing.T) {
	t.Parallel()
	f := newRefundListFixture(t)
	if _, err := f.store.Exec(t.Context(), `UPDATE payments.refund_claim
		SET state='approved' WHERE reference=$1`, f.claim.Reference); err != nil {
		t.Fatal(err)
	}
	f.ledger.refundLedger.Payable = &RefundLedgerPayable{
		Amount: "200.00", Interest: "17.12", State: "raised",
	}
	claims := refundClaims{db: f.store, pack: f.pack, clock: f.clock,
		registry: f.registry, ledger: f.ledger, writer: audit.NewWriter(f.clock)}
	err := f.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return claims.answerApproval(ctx, tx, InstructionAnswer{
			EventID: "ready-interest", Message: instructionRefundApproved,
			Reference: f.claim.Reference, Outcome: InstructionStateAnswered,
			SetOffs: []paymentcontract.LiabilityAmount{}, NetResidual: "200.00",
			VoucherNumber: "V-INTEREST",
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	var notice RefundSetOffNotified
	if err := f.store.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, RefundSetOffNotifiedType, f.claim.Reference).
		Scan(&notice); err != nil {
		t.Fatal(err)
	}
	if notice.Interest != "17.12" || notice.NetResidual != "200.00" {
		t.Fatalf("notice = %+v", notice)
	}
}
