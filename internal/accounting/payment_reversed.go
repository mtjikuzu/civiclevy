package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// PaymentReversed reports that a verified problem reversed a receipt.
type PaymentReversed struct {
	PaymentReply
	PaymentReference string `json:"payment_reference"`
	Class            string `json:"class"`
	PenaltyAmount    string `json:"penalty_amount"`
	JournalReference string `json:"journal_reference"`
}

func (r appliedReceipt) publishReversed(ctx context.Context, tx pgx.Tx, j postedJournal, class string, pack *countrypack.Pack) error {
	var sequence int
	if err := tx.QueryRow(ctx, `SELECT nextval('outbox_sequence_seq')`).Scan(&sequence); err != nil {
		return err
	}
	penalty, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 0)
	if err != nil {
		return err
	}
	data := PaymentReversed{
		PaymentReply:     PaymentReply{PayloadSchema: domain.VersionOne("PaymentReversed")},
		PaymentReference: r.payment,
		Class:            class,
		PenaltyAmount:    penalty.String(),
		JournalReference: j.Reference,
	}
	return appendPostingEvents(ctx, tx, []accountingEvent[PaymentReversed]{{
		SpecVersion: cloudEventsVersion, Source: accountingSource,
		Type: "io.civiclevy.accounting.payment_reversed",
		ID:   "payment-reversed:" + r.payment, Subject: r.payment,
		Revision: r.revision + 1, Sequence: sequence, Time: j.RecordedAt, Data: data,
	}})
}
