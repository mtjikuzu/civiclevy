package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// BankReconciliationRequest selects an inclusive range of booked statements.
type BankReconciliationRequest struct {
	BankAccount string `json:"bank_account"`
	From        string `json:"from_on"`
	To          string `json:"to_on"`
}

// BankReconciliation links the treasury evidence to its approval request.
type BankReconciliation struct {
	BankReconciliationRequest
	Reference        string `json:"reconciliation_reference"`
	RequestReference string `json:"request_reference"`
	RequestRevision  int    `json:"request_revision"`
	State            string `json:"state"`
	BookBalance      string `json:"book_balance"`
	BankBalance      string `json:"bank_balance"`
	Unexplained      string `json:"unexplained"`
	reconciliationItems
}

type reconciliationItems struct {
	Matched   []BankStatementLine `json:"matched_items"`
	Explained []BankStatementLine `json:"explained_differences"`
}

type bankEvidence struct {
	book, bank, unexplained int64
	items                   reconciliationItems
}

func (b *BankReconciliation) describe(pack *countrypack.Pack, e bankEvidence) error {
	b.reconciliationItems = e.items
	return formatLedgerAmounts(pack, ledgerAmount{e.book, &b.BookBalance},
		ledgerAmount{e.bank, &b.BankBalance}, ledgerAmount{e.unexplained, &b.Unexplained})
}

func (d BankReconciliationRequest) validate(pack *countrypack.Pack) error {
	if _, ok := bankLedgerAccount(pack, d.BankAccount); !ok {
		return unknownBankIssue()
	}
	if _, err := time.Parse(time.DateOnly, d.From); err != nil || d.From < "0001-01-01" {
		return requestIssues{{Pointer: "/from_on", Reason: string(domain.CodeInvalid), Detail: "Supply the first statement date."}}
	}
	if _, err := time.Parse(time.DateOnly, d.To); err != nil || d.To < d.From {
		return requestIssues{{Pointer: "/to_on", Reason: string(domain.CodeInvalid), Detail: "Supply a last statement date on or after the first."}}
	}
	return nil
}

func (s *Requests) openBankReconciliation(ctx context.Context, p auth.Principal, correlation string, d BankReconciliationRequest) (BankReconciliation, error) {
	b := BankReconciliation{BankReconciliationRequest: d}
	c := requestChange{actor: p, correlation: correlation, kind: bankReconciliationKind, next: draftState}
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.authorize(p, reconcileBank); err != nil {
			return err
		}
		if err := d.validate(s.pack); err != nil {
			return err
		}
		evidence, err := d.evidence(ctx, tx, s.pack)
		if err != nil {
			return err
		}
		c.payload, err = json.Marshal(d)
		if err != nil {
			return err
		}
		request, err := s.advance(ctx, tx, Request{}, c)
		if err != nil {
			return err
		}
		b.RequestReference, b.RequestRevision = request.Reference, request.Revision
		if err := b.insert(ctx, tx, request.ID, evidence); err != nil {
			return err
		}
		return b.describe(s.pack, evidence)
	})
	if err != nil {
		return BankReconciliation{}, s.refuse(ctx, c, err)
	}
	return b, nil
}

func (s ledgerReader) readBankReconciliation(ctx context.Context, tx pgx.Tx, r ledgerRequest) (BankReconciliation, error) {
	var b BankReconciliation
	var e bankEvidence
	err := tx.QueryRow(ctx, `SELECT b.reconciliation_reference, r.request_reference, r.revision, b.state,
    b.bank_account, to_char(b.from_on,'YYYY-MM-DD'),to_char(b.to_on,'YYYY-MM-DD'),
    b.book_balance_minor,b.bank_balance_minor,b.unexplained_minor,b.items
    FROM bank_reconciliation b JOIN request r ON r.id=b.request_id
    WHERE b.reconciliation_reference=$1 AND r.office=$2
      AND (r.maker=$3 OR r.state IN ('pending_approval','completed'))`, r.key, r.actor.Office, r.actor.ID).Scan(
		&b.Reference, &b.RequestReference, &b.RequestRevision, &b.State, &b.BankAccount, &b.From, &b.To, &e.book, &e.bank, &e.unexplained, &e.items)
	if errors.Is(err, pgx.ErrNoRows) {
		return b, domain.ErrNotFound
	}
	if err != nil {
		return b, err
	}
	if b.State == "open" || b.State == "reconciling" {
		e, err = b.evidence(ctx, tx, s.pack)
		if err != nil {
			return b, err
		}
	}
	err = b.describe(s.pack, e)
	return b, err
}

func (s *Requests) checkedEvidence(ctx context.Context, tx pgx.Tx, d BankReconciliationRequest) (bankEvidence, error) {
	e, err := d.evidence(ctx, tx, s.pack)
	if errors.Is(err, errUnknownBank) {
		return e, unknownBankIssue()
	}
	if err != nil {
		return e, err
	}
	tolerance, err := s.pack.MoneyMinor(s.pack.Accounting.BankReconciliation.AmountTolerance.String())
	if err != nil {
		return e, err
	}
	if e.unexplained < -tolerance || e.unexplained > tolerance {
		return e, domain.NewConflict(domain.ReasonUnexplainedDifference, "/unexplained", "The unexplained difference exceeds the bank reconciliation tolerance.")
	}
	return e, nil
}

func (s *Requests) submitBankReconciliation(ctx context.Context, tx pgx.Tx, a RequestAction, d BankReconciliationRequest) error {
	e, err := s.checkedEvidence(ctx, tx, d)
	if err != nil {
		return err
	}
	if err := beginReconciling(ctx, tx, a.Request.ID); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE bank_reconciliation SET state='pending_approval',revision=revision+1,
  book_balance_minor=$2,bank_balance_minor=$3,unexplained_minor=$4,items=$5
  WHERE request_id=$1 AND state='reconciling'`, a.Request.ID, e.book, e.bank, e.unexplained, e.items)
	if err == nil && tag.RowsAffected() != 1 {
		return revisionConflict()
	}
	return err
}

// The checker approves exactly the evidence that was submitted. A changed
// match or balance requires a send-back, even if the net variance is unchanged.
func (s *Requests) approveBankReconciliation(ctx context.Context, tx pgx.Tx, a RequestAction, d BankReconciliationRequest) error {
	e, err := s.checkedEvidence(ctx, tx, d)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE bank_reconciliation SET state='approved_locked',revision=revision+1
  WHERE request_id=$1 AND state='pending_approval'
    AND book_balance_minor=$2 AND bank_balance_minor=$3 AND unexplained_minor=$4 AND items=$5`,
		a.Request.ID, e.book, e.bank, e.unexplained, e.items)
	if err == nil && tag.RowsAffected() != 1 {
		return revisionConflict()
	}
	return err
}

func returnBankReconciliation(ctx context.Context, tx pgx.Tx, id int64) error {
	tag, err := tx.Exec(ctx, `UPDATE bank_reconciliation SET state='reconciling',revision=revision+1
  WHERE request_id=$1 AND state='pending_approval'`, id)
	if err == nil && tag.RowsAffected() != 1 {
		return revisionConflict()
	}
	return err
}
