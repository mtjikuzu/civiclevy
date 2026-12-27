package accounting

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// PaymentAllocation is one liability component cleared by an applied receipt.
type PaymentAllocation struct {
	LiabilityReference string `json:"liability_reference"`
	Component          string `json:"component"`
	Amount             string `json:"amount"`
}

// PaymentAllocated reports where an applied receipt cleared debt and the credit left.
type PaymentAllocated struct {
	PaymentReply
	PaymentReference string              `json:"payment_reference"`
	AccountReference string              `json:"account_reference"`
	Allocations      []PaymentAllocation `json:"allocations"`
	UnspentCredit    string              `json:"unspent_credit"`
	JournalReference string              `json:"journal_reference"`
}

func publishPaymentAllocated(ctx context.Context, tx pgx.Tx, j postedJournal, creditID int64, pack *countrypack.Pack) error {
	var paymentReference, accountReference string
	var revision, sequence int
	var granted, spent int64
	err := tx.QueryRow(ctx, `SELECT r.payment_reference, a.account_reference, r.revision,
		       coalesce(b.granted_minor,0), coalesce(b.spent_minor,0), nextval('outbox_sequence_seq')
		  FROM receipt r
		  JOIN credit c ON c.id=r.credit_id
		  JOIN taxpayer_account a ON a.id=c.account_id
		  LEFT JOIN credit_balance b ON b.credit_id=r.credit_id
		 WHERE r.credit_id=$1`, creditID).
		Scan(&paymentReference, &accountReference, &revision, &granted, &spent, &sequence)
	if err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `SELECT l.liability_reference, al.component, al.amount_minor
		  FROM allocation al
		  JOIN liability l ON l.id=al.liability_id
		  JOIN ledger_entry e ON e.id=al.entry_id
		 WHERE al.credit_id=$1 AND e.journal_id=$2 AND al.reverses_allocation_id IS NULL
		 ORDER BY al.id`, creditID, j.ID)
	if err != nil {
		return err
	}
	allocations := make([]PaymentAllocation, 0)
	var item PaymentAllocation
	var minor int64
	_, err = pgx.ForEachRow(rows, []any{&item.LiabilityReference, &item.Component, &minor}, func() error {
		amount, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
		if err != nil {
			return err
		}
		item.Amount = amount.String()
		allocations = append(allocations, item)
		item = PaymentAllocation{}
		return nil
	})
	if err != nil {
		return err
	}
	unspent, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, granted-spent)
	if err != nil {
		return err
	}
	data := PaymentAllocated{
		PaymentReply:     PaymentReply{PayloadSchema: domain.VersionOne("PaymentAllocated")},
		PaymentReference: paymentReference,
		AccountReference: accountReference,
		Allocations:      allocations,
		UnspentCredit:    unspent.String(),
		JournalReference: j.Reference,
	}
	return appendPostingEvents(ctx, tx, []accountingEvent[PaymentAllocated]{{
		SpecVersion: cloudEventsVersion, Source: accountingSource,
		Type: "io.civiclevy.accounting.payment_allocated",
		ID:   "payment-allocated:" + paymentReference, Subject: paymentReference,
		Revision: revision, Sequence: sequence, Time: j.RecordedAt, Data: data,
	}})
}
