package accounting

import (
	"context"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// RefundLedgerQuery publishes what the ledger holds for one refund reference:
// its credit reservation, the payable raised for its residual, and the
// taxpayer journal lock. It reads without changing anything.
type RefundLedgerQuery struct {
	Store *Store
	Pack  *countrypack.Pack
}

// RefundLedger is the ledger side of one refund reference.
type RefundLedger struct {
	RefundReference string                   `json:"refund_reference"`
	Reservation     *RefundLedgerReservation `json:"reservation,omitempty"`
	SetOffs         []RefundLedgerSetOff     `json:"set_offs"`
	Payable         *RefundLedgerPayable     `json:"payable,omitempty"`
	JournalLock     JournalLockFacts         `json:"journal_lock"`
}

// RefundLedgerReservation is the credit reserved for a refund reference,
// carrying the reservation state.
type RefundLedgerReservation struct {
	Amount string `json:"amount"`
	State  string `json:"state"`
}

// RefundLedgerSetOff is one liability the refund's set-off cleared and the
// amount applied across its components.
type RefundLedgerSetOff struct {
	LiabilityReference string `json:"liability_reference"`
	TaxType            string `json:"tax_type"`
	Amount             string `json:"amount"`
}

// RefundLedgerPayable is the payable raised for a refund's net residual,
// its delay interest and its settlement state.
type RefundLedgerPayable struct {
	Amount   string `json:"amount"`
	Interest string `json:"interest"`
	State    string `json:"state"`
}

// RefundLedger reads the reservation, payable and journal lock held for one
// refund reference. An unknown reference is not found.
func (q RefundLedgerQuery) RefundLedger(ctx context.Context, refundReference string) (RefundLedger, error) {
	if q.Store == nil || q.Pack == nil || strings.TrimSpace(refundReference) == "" {
		return RefundLedger{}, ErrBalanceUnavailable
	}
	var result RefundLedger
	err := q.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, balanceIsolation); err != nil {
			return err
		}
		var err error
		result, err = q.read(ctx, tx, refundReference)
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return RefundLedger{}, domain.ErrNotFound
	}
	if err != nil {
		return RefundLedger{}, balanceFailure(err)
	}
	return result, nil
}

func (q RefundLedgerQuery) read(ctx context.Context, tx pgx.Tx, reference string) (RefundLedger, error) {
	var root, taxpayer string
	err := tx.QueryRow(ctx, `SELECT request_reference,coalesce(taxpayer_reference,'')
		FROM request WHERE kind=$1 AND parent_request_id IS NULL AND payload->>'refund_reference'=$2`,
		refundKind, reference).Scan(&root, &taxpayer)
	if err != nil {
		return RefundLedger{}, err
	}
	open, err := openJournalRequest(ctx, tx, taxpayer, 0)
	if err != nil {
		return RefundLedger{}, err
	}
	result := RefundLedger{
		RefundReference: reference,
		JournalLock:     JournalLockFacts{Taxpayer: taxpayer, Held: open == root},
	}
	if result.JournalLock.Held {
		result.JournalLock.Request = root
	}
	if result.Reservation, err = q.readReservation(ctx, tx, reference); err != nil {
		return RefundLedger{}, err
	}
	if result.SetOffs, err = q.readSetOffs(ctx, tx, reference); err != nil {
		return RefundLedger{}, err
	}
	if result.Payable, err = q.readPayable(ctx, tx, reference); err != nil {
		return RefundLedger{}, err
	}
	return result, nil
}

func (q RefundLedgerQuery) readReservation(ctx context.Context, tx pgx.Tx, reference string) (*RefundLedgerReservation, error) {
	var amount int64
	var count int
	var state string
	err := tx.QueryRow(ctx, `SELECT coalesce(sum(amount_minor),0)::bigint,count(*),
			CASE WHEN bool_or(state='active') THEN 'active'
			     WHEN bool_or(state='consumed') THEN 'consumed' ELSE 'released' END
		FROM credit_reservation WHERE reference=$1 AND purpose IN ($2,$3)`,
		reference, refundKind, refundResidualPurpose).Scan(&amount, &count, &state)
	if err != nil || count == 0 {
		return nil, err
	}
	reservation := &RefundLedgerReservation{State: state}
	if err := formatLedgerAmounts(q.Pack, ledgerAmount{amount, &reservation.Amount}); err != nil {
		return nil, err
	}
	return reservation, nil
}

func (q RefundLedgerQuery) readSetOffs(ctx context.Context, tx pgx.Tx, reference string) ([]RefundLedgerSetOff, error) {
	rows, err := tx.Query(ctx, `SELECT li.liability_reference,ta.tax_type,sum(l.amount_minor)::bigint
		FROM ledger_entry e
		JOIN ledger_line l ON l.entry_id=e.id AND l.side='credit' AND l.liability_id IS NOT NULL
		JOIN liability li ON li.id=l.liability_id
		JOIN taxpayer_account ta ON ta.id=li.account_id
		WHERE e.source=$2 AND e.kind=$3 AND e.business_reference=$1
		GROUP BY li.id,li.liability_reference,ta.tax_type
		ORDER BY min(l.id)`, reference, accountingSource, setOffKind)
	if err != nil {
		return nil, err
	}
	type setOffRow struct {
		item  RefundLedgerSetOff
		minor int64
	}
	found, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (setOffRow, error) {
		var stored setOffRow
		err := row.Scan(&stored.item.LiabilityReference, &stored.item.TaxType, &stored.minor)
		return stored, err
	})
	if err != nil {
		return nil, err
	}
	out := make([]RefundLedgerSetOff, len(found))
	amounts := make([]ledgerAmount, len(found))
	for i := range found {
		out[i] = found[i].item
		amounts[i] = ledgerAmount{found[i].minor, &out[i].Amount}
	}
	if err := formatLedgerAmounts(q.Pack, amounts...); err != nil {
		return nil, err
	}
	return out, nil
}

func (q RefundLedgerQuery) readPayable(ctx context.Context, tx pgx.Tx, reference string) (*RefundLedgerPayable, error) {
	var amount, interest int64
	var state string
	err := tx.QueryRow(ctx, `SELECT amount_minor,interest_minor,state FROM refund_payable WHERE refund_reference=$1`,
		reference).Scan(&amount, &interest, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	payable := &RefundLedgerPayable{State: state}
	if err := formatLedgerAmounts(q.Pack, ledgerAmount{amount, &payable.Amount},
		ledgerAmount{interest, &payable.Interest}); err != nil {
		return nil, err
	}
	return payable, nil
}
