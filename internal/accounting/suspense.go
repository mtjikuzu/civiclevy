package accounting

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	suspenseKind      = "suspense_item"
	suspenseComponent = "SUSPS"
)

// PaymentHeldInSuspense identifies the receipt outcome without disclosing payer text.
type PaymentHeldInSuspense struct {
	PaymentReply
	PaymentReference  string `json:"payment_reference"`
	SuspenseReference string `json:"suspense_reference"`
}

func openSuspense(ctx context.Context, tx pgx.Tx, writer *audit.Writer, receipt audit.HistoryRecord, at time.Time) error {
	data := PaymentHeldInSuspense{
		PaymentReply:     PaymentReply{PayloadSchema: domain.VersionOne("PaymentHeldInSuspense")},
		PaymentReference: receipt.CorrelationReference,
	}
	var sequence int
	err := tx.QueryRow(ctx, `INSERT INTO suspense_item (receipt_id, amount_minor, value_on, payer_text, opened_at)
		SELECT id, amount_minor, value_on, payer_text, $2 FROM receipt
		WHERE receipt_reference=$1 AND state='suspense'
		RETURNING suspense_reference,nextval('outbox_sequence_seq')`, receipt.Target, at).Scan(&data.SuspenseReference, &sequence)
	if err != nil {
		return err
	}
	if err := writer.WriteLocalHistory(ctx, tx, audit.HistoryRecord{
		TargetKind: suspenseKind, Target: data.SuspenseReference, TargetRevision: 1, NextState: "unallocated",
		Action: "suspense_opened", Actor: receipt.Actor, Channel: receipt.Channel, CorrelationReference: data.PaymentReference,
		BasisReference: receipt.Target, Outcome: audit.OutcomeSuccess,
	}); err != nil {
		return err
	}
	return appendPostingEvents(ctx, tx, []accountingEvent[PaymentHeldInSuspense]{{
		SpecVersion: cloudEventsVersion, Source: accountingSource, Type: "io.civiclevy.accounting.payment_held_in_suspense",
		ID: "payment-held-in-suspense:" + data.SuspenseReference, Subject: data.PaymentReference,
		Revision: 1, Sequence: sequence, Time: at, Data: data,
	}})
}

type suspenseItem struct {
	SuspenseReference string     `json:"suspense_reference"`
	ReceiptReference  string     `json:"receipt_reference"`
	PaymentReference  string     `json:"payment_reference"`
	Amount            string     `json:"amount"`
	Currency          string     `json:"currency"`
	ValueOn           string     `json:"value_on"`
	PayerText         string     `json:"payer_text,omitempty"`
	State             string     `json:"state"`
	Revision          int        `json:"revision"`
	AlertedAt         *time.Time `json:"alerted_at,omitempty"`
	Reason            string     `json:"reason,omitempty"`
}

func readSuspense(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack, key, after string) (any, error) {
	const columns = `SELECT i.suspense_reference,r.receipt_reference,r.payment_reference,i.amount_minor,
		e.currency,to_char(i.value_on,'YYYY-MM-DD'),coalesce(i.payer_text,''),i.state,i.revision,i.alerted_at,
		coalesce(e.reason,'')
		FROM suspense_item i JOIN receipt r ON r.id=i.receipt_id JOIN ledger_entry e ON e.id=r.entry_id `
	query := columns + `WHERE i.state='unallocated' AND ($1='' OR (i.value_on,i.id) >
		 (SELECT value_on,id FROM suspense_item WHERE suspense_reference=$1))
		 ORDER BY i.value_on,i.id LIMIT 100`
	arg := after
	if key != "" {
		query = columns + "WHERE i.suspense_reference=$1"
		arg = key
	}
	rows, err := tx.Query(ctx, query, arg)
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (suspenseItem, error) {
		var item suspenseItem
		var minor int64
		if err := row.Scan(&item.SuspenseReference, &item.ReceiptReference, &item.PaymentReference, &minor,
			&item.Currency, &item.ValueOn, &item.PayerText, &item.State, &item.Revision, &item.AlertedAt,
			&item.Reason); err != nil {
			return item, err
		}
		money, err := domain.NewMoney(item.Currency, pack.FractionalDigits, minor)
		item.Amount = money.String()
		return item, err
	})
	if err != nil || key == "" {
		return items, err
	}
	if len(items) == 0 {
		return nil, domain.ErrNotFound
	}
	return items[0], nil
}
