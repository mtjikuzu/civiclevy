package accounting

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

type problemReceipt struct {
	id          int64
	reference   string
	payment     string
	amountMinor int64
	bankAccount string
	reversed    bool
}

// The credited account owns the receipt even if the sender targeted only a liability.
const receiptOffice = `
		JOIN credit c ON c.id=r.credit_id
		JOIN taxpayer_account a ON a.id=c.account_id
		JOIN registration_view v ON v.registration_reference=a.registration_reference
		AND v.taxpayer_reference=a.taxpayer_reference AND v.tax_type=a.tax_type `

const receiptReversed = `(r.state='reversed' OR EXISTS (
		SELECT 1 FROM ledger_entry e WHERE e.reverses_entry_id=r.entry_id))`

const problemReceiptColumns = `r.id,r.receipt_reference,r.payment_reference,r.amount_minor,r.bank_account,` + receiptReversed

func receiptForReport(ctx context.Context, tx pgx.Tx, ref string, office auth.Office) (problemReceipt, error) {
	return scanProblemReceipt(tx.QueryRow(ctx, `SELECT `+problemReceiptColumns+
		` FROM receipt r `+receiptOffice+` WHERE r.receipt_reference=$1 AND v.office=$2 FOR SHARE OF v`, ref, office))
}

func receiptForEvidence(ctx context.Context, tx pgx.Tx, ref string) (problemReceipt, error) {
	return scanProblemReceipt(tx.QueryRow(ctx, `SELECT `+problemReceiptColumns+
		` FROM receipt r WHERE r.source=$1 AND r.payment_reference=$2`, paymentcontract.Source, ref))
}

func scanProblemReceipt(row pgx.Row) (problemReceipt, error) {
	var r problemReceipt
	err := row.Scan(&r.id, &r.reference, &r.payment, &r.amountMinor, &r.bankAccount, &r.reversed)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, domain.ErrNotFound
	}
	return r, err
}

func (p *problemPayment) insert(ctx context.Context, tx pgx.Tx, receiptID int64) (bool, error) {
	err := tx.QueryRow(ctx, `INSERT INTO problem_payment
		(receipt_id,class,source_party,reported_by,statement_line_reference)
		VALUES ($1,$2,$3,$4,NULLIF($5,'')) ON CONFLICT (receipt_id,class,source_party)
		WHERE reported_by='urn:civiclevy:payments' DO NOTHING
		RETURNING problem_reference,state,revision,audit_referral`,
		receiptID, p.Class, p.SourceParty, p.ReportedBy, p.statementLineReference).
		Scan(&p.Reference, &p.State, &p.Revision, &p.AuditReferral)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func evidenceProblemExists(ctx context.Context, tx pgx.Tx, receiptID int64,
	class, sourceParty string,
) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM problem_payment
		WHERE receipt_id=$1 AND class=$2 AND source_party=$3 AND reported_by=$4)`,
		receiptID, class, sourceParty, paymentcontract.Source).Scan(&exists)
	return exists, err
}

func readProblem(ctx context.Context, tx pgx.Tx, ref string, office auth.Office) (problemPayment, error) {
	var p problemPayment
	err := tx.QueryRow(ctx, `SELECT p.problem_reference,r.receipt_reference,r.payment_reference,
		p.class,p.source_party,p.reported_by,coalesce(p.decided_by,''),coalesce(p.closed_by,''),
		p.evidence,p.reason,p.state,p.revision,p.audit_referral,coalesce(p.statement_line_reference,''),`+receiptReversed+
		` FROM problem_payment p JOIN receipt r ON r.id=p.receipt_id `+receiptOffice+
		` WHERE p.problem_reference=$1 AND v.office=$2 FOR SHARE OF v`, ref, office).
		Scan(&p.Reference, &p.Receipt, &p.payment, &p.Class, &p.SourceParty, &p.ReportedBy, &p.DecidedBy,
			&p.ClosedBy, &p.Evidence, &p.Reason, &p.State, &p.Revision, &p.AuditReferral,
			&p.statementLineReference, &p.reversed)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, domain.ErrNotFound
	}
	return p, err
}

func (p *problemPayment) saveDecision(ctx context.Context, tx pgx.Tx, previous string) error {
	err := tx.QueryRow(ctx, `UPDATE problem_payment SET state=$3,decided_by=$4,reason=$5,
		evidence=$6,closed_by=nullif($7,''),revision=revision+1
		WHERE problem_reference=$1 AND revision=$2 AND state=$8 RETURNING revision,audit_referral`,
		p.Reference, p.Revision, p.State, p.DecidedBy, p.Reason, p.Evidence, p.ClosedBy, previous).Scan(&p.Revision, &p.AuditReferral)
	if errors.Is(err, pgx.ErrNoRows) {
		return revisionConflict()
	}
	return err
}

func (p *problemPayment) markReversed(ctx context.Context, tx pgx.Tx) error {
	err := tx.QueryRow(ctx, `UPDATE problem_payment SET state='reversed', revision=revision+1
		WHERE problem_reference=$1 AND state='verified' AND revision=$2
		RETURNING state, revision, audit_referral`, p.Reference, p.Revision).Scan(&p.State, &p.Revision, &p.AuditReferral)
	if errors.Is(err, pgx.ErrNoRows) {
		return revisionConflict()
	}
	return err
}
