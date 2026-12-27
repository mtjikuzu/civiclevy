package accounting

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func (c *chargePosting) lockAndRead(ctx context.Context) error {
	err := c.tx.QueryRow(ctx, `SELECT l.id,a.id,a.tax_type FROM liability l
		JOIN taxpayer_account a ON a.id=l.account_id
		WHERE l.liability_reference=$1 FOR NO KEY UPDATE OF a`, c.LiabilityReference).
		Scan(&c.target.LiabilityID, &c.target.AccountID, &c.taxType)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	if err != nil {
		return err
	}
	// Use a fresh snapshot after waiting for the account. Only charges count:
	// allocations and waivers change the balance but not the amount charged.
	return c.tx.QueryRow(ctx, `SELECT coalesce(sum(posted_minor),0)::bigint,coalesce(max(entry_id),0)
		FROM charge WHERE liability_id=$1 AND component=$2`, c.target.LiabilityID, c.Component).
		Scan(&c.postedMinor, &c.previousID)
}

func (c *chargePosting) record(ctx context.Context, j postedJournal, delta domain.Money) error {
	var revision, sequence int
	err := c.tx.QueryRow(ctx, `INSERT INTO charge
		(entry_id,liability_id,component,covers_from,covers_to,basis_minor,due_minor,posted_minor,capped,run_id)
		VALUES ($1,$2,$3,$4::text::date,$5::text::date,$6,$7,$8,$9,nullif($10::bigint,0))
		RETURNING (SELECT revision FROM taxpayer_account WHERE id=$11),
		CASE WHEN $12 THEN 0 ELSE nextval('outbox_sequence_seq') END`,
		j.EntryIDs[0], c.target.LiabilityID, c.Component, c.CoversFrom, c.CoversTo, c.Basis.MinorUnits(),
		c.Due.MinorUnits(), delta.MinorUnits(), c.Capped, c.RunID, c.target.AccountID, c.silent).Scan(&revision, &sequence)
	if err != nil || c.silent {
		return err
	}
	event := accountingEvent[ChargePosted]{
		SpecVersion: cloudEventsVersion, Source: accountingSource, Type: "io.civiclevy.accounting.charge_posted",
		ID: "charge-posted:" + j.Reference, Subject: c.LiabilityReference, Revision: revision, Sequence: sequence, Time: j.RecordedAt,
		Data: ChargePosted{
			PenaltyKind: c.penaltyKind, Taxpayer: c.taxpayer,
			PayloadSchema: domain.VersionOne("ChargePosted"), LiabilityReference: c.LiabilityReference,
			Component: c.Component, Amount: delta.String(), CoversFrom: c.CoversFrom, CoversTo: c.CoversTo, Capped: c.Capped,
		},
	}
	var batch pgx.Batch
	event.enqueue(&batch)
	return c.tx.SendBatch(ctx, &batch).Close()
}
