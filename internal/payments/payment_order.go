package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/payments/payref"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Payment order kinds, states and published event identifiers.
const (
	PaymentOrderKindLiability = countrypack.OrderKindLiability
	PaymentOrderKindComposed  = countrypack.OrderKindComposed
	PaymentOrderKindPlan      = countrypack.OrderKindPlan
	PaymentOrderKindAdvance   = countrypack.OrderKindAdvance
	PaymentOrderKindAccount   = countrypack.OrderKindAccount
	PaymentOrderKindNonTax    = countrypack.OrderKindNonTax

	PaymentOrderStateIssued    = "issued"
	PaymentOrderStatePartPaid  = "part_paid"
	PaymentOrderStatePaid      = "paid"
	PaymentOrderStateCancelled = "cancelled"
	PaymentOrderStateExpired   = "expired"

	PaymentOrderIssuedAction      = "payment_order_issued"
	PaymentOrderCancelledAction   = "payment_order_cancelled"
	PaymentOrderExpiredAction     = "payment_order_expired"
	paymentOrderReopenedAction    = "payment_order_reopened"
	PaymentOrderIssuedType        = paymentcontract.TypePrefix + PaymentOrderIssuedAction
	SchemaPaymentOrderIssued      = "PaymentOrderIssued"
	paymentOrderNumberPadding     = "%05d"
	paymentOrderIssuedEventPrefix = "payment-order-issued:"
	paymentOrderAccountKindIndex  = "payment_order_account_kind_idx"
)

// paymentOrderMoves lists the states each payment order state may move to.
var paymentOrderMoves = map[string][]string{
	PaymentOrderStateIssued: {
		PaymentOrderStatePaid, PaymentOrderStateCancelled, PaymentOrderStateExpired,
	},
	PaymentOrderStatePartPaid: {PaymentOrderStatePaid, PaymentOrderStateExpired},
}

func paymentOrderCanMove(from, to string) bool {
	for _, candidate := range paymentOrderMoves[from] {
		if candidate == to {
			return true
		}
	}
	return false
}

// PaymentOrder is one payment order for a liability, several liabilities, a
// plan, an advance period or non-tax revenue.
type PaymentOrder struct {
	Reference             string             `json:"reference"`
	Kind                  string             `json:"kind"`
	State                 string             `json:"state"`
	LiabilityReference    string             `json:"liability_reference"`
	AccountReference      string             `json:"account_reference"`
	RegistrationReference string             `json:"registration_reference"`
	TaxType               string             `json:"tax_type"`
	Currency              string             `json:"currency"`
	Amount                string             `json:"amount"`
	OpenByComponent       map[string]string  `json:"open_by_component"`
	DueDate               string             `json:"due_date"`
	PlanReference         string             `json:"plan_reference,omitempty"`
	RevenueCode           string             `json:"revenue_code,omitempty"`
	PayerText             string             `json:"payer_text,omitempty"`
	PeriodStart           string             `json:"period_start,omitempty"`
	PeriodEnd             string             `json:"period_end,omitempty"`
	ValidFrom             string             `json:"valid_from,omitempty"`
	ValidUntil            string             `json:"valid_until,omitempty"`
	EndToEndID            string             `json:"end_to_end_id,omitempty"`
	Lines                 []PaymentOrderLine `json:"lines,omitempty"`
	Revision              int                `json:"revision"`
	CreatedAt             time.Time          `json:"created_at"`
	UpdatedAt             time.Time          `json:"updated_at"`
}

// PaymentOrderLine is one liability and amount taken into a composed order.
type PaymentOrderLine struct {
	LiabilityReference    string `json:"liability_reference"`
	AccountReference      string `json:"account_reference"`
	RegistrationReference string `json:"registration_reference"`
	TaxType               string `json:"tax_type"`
	Amount                string `json:"amount"`
	DueDate               string `json:"due_date"`
}

// PaymentOrderIssued announces one payment order issued for an open liability.
type PaymentOrderIssued struct {
	domain.PayloadSchema
	Reference             string            `json:"reference"`
	LiabilityReference    string            `json:"liability_reference"`
	AccountReference      string            `json:"account_reference"`
	RegistrationReference string            `json:"registration_reference"`
	TaxType               string            `json:"tax_type"`
	Kind                  string            `json:"kind"`
	Currency              string            `json:"currency"`
	Amount                string            `json:"amount"`
	OpenByComponent       map[string]string `json:"open_by_component"`
	DueDate               string            `json:"due_date"`
}

type storedPaymentOrder struct {
	Reference             string
	Kind                  string
	State                 string
	LiabilityReference    string
	AccountReference      string
	RegistrationReference string
	TaxType               string
	Currency              string
	AmountMinor           int64
	OpenByComponent       []byte
	DueDate               string
	PlanReference         string
	RevenueCode           string
	PayerText             string
	PeriodStart           string
	PeriodEnd             string
	ValidFrom             string
	ValidUntil            string
	EndToEndID            string
	AccountRevision       int
	Revision              int
	CreatedAt             time.Time
	UpdatedAt             time.Time
	Lines                 []storedPaymentOrderLine
}

type storedPaymentOrderLine struct {
	OrderReference        string
	LineNumber            int
	LiabilityReference    string
	AccountReference      string
	RegistrationReference string
	TaxType               string
	Currency              string
	AmountMinor           int64
	DueDate               string
}

const paymentOrderColumns = `reference, kind, state,
	coalesce(liability_reference, ''), coalesce(account_reference, ''),
	coalesce(registration_reference, ''), coalesce(tax_type, ''), currency,
	amount_minor, open_by_component, due_date::text, coalesce(plan_reference, ''),
	coalesce(revenue_code, ''), coalesce(payer_text, ''),
	coalesce(to_char(period_start, 'YYYY-MM-DD'), ''),
	coalesce(to_char(period_end, 'YYYY-MM-DD'), ''),
	coalesce(to_char(valid_from, 'YYYY-MM-DD'), ''),
	coalesce(to_char(valid_until, 'YYYY-MM-DD'), ''),
	account_revision, revision, created_at, updated_at, coalesce(end_to_end_id, '')`

func sumOpenComponents(open map[string]string, scale int) (int64, error) {
	var total int64
	for component, amount := range open {
		_, minor, err := domain.ParseMoneyInput(amount, scale)
		if err != nil {
			return 0, malformed("payment order component %q amount %q: %v", component, amount, err)
		}
		if minor < 0 || total > math.MaxInt64-minor {
			return 0, malformed("payment order component %q amount out of range", component)
		}
		total += minor
	}
	return total, nil
}

func paymentOrderStateForSettlement(settlement string) (string, error) {
	switch settlement {
	case liabilitySettlementOpen:
		return PaymentOrderStateIssued, nil
	case liabilitySettlementPartSettled:
		return PaymentOrderStatePartPaid, nil
	case liabilitySettlementSettled:
		return PaymentOrderStatePaid, nil
	case liabilitySettlementVoid:
		return PaymentOrderStateCancelled, nil
	default:
		return "", malformed("unknown liability settlement %q", settlement)
	}
}

func shouldIssuePaymentOrder(settlement string, amountMinor int64) bool {
	state, err := paymentOrderStateForSettlement(settlement)
	return err == nil &&
		(state == PaymentOrderStateIssued || state == PaymentOrderStatePartPaid) &&
		amountMinor > 0
}

func paymentOrderOpen(state string) bool {
	return state == PaymentOrderStateIssued || state == PaymentOrderStatePartPaid
}

func buildPaymentOrderReference(pack *countrypack.Pack, taxType string, number int64) (string, error) {
	if pack == nil {
		return "", fmt.Errorf("payment order reference: pack unavailable")
	}
	if number < 1 {
		return "", fmt.Errorf("payment order reference: invalid number %d", number)
	}
	refs := pack.Payments.References
	kind := paymentReferenceSchemeKind(pack)
	hints := refs.TaxTypeHints
	if hints == nil {
		hints = refs.Hints
	}
	reference, err := payref.Build(kind, refs.Prefix, hints[taxType],
		fmt.Sprintf(paymentOrderNumberPadding, number))
	if err != nil {
		return "", fmt.Errorf("build payment order reference: %w", err)
	}
	return reference, nil
}

const paymentOrderTable = "payments.payment_order"

func encodeOpenComponents(liability string, open map[string]string) ([]byte, error) {
	data, err := json.Marshal(open)
	if err != nil {
		return nil, fmt.Errorf("encode open amounts for %s: %w", liability, err)
	}
	return data, nil
}

func newStoredPaymentOrder(reference string, fact LiabilityFact, amountMinor int64,
	at time.Time,
) (storedPaymentOrder, error) {
	open, err := encodeOpenComponents(fact.LiabilityReference, fact.OpenByComponent)
	if err != nil {
		return storedPaymentOrder{}, err
	}
	state, err := paymentOrderStateForSettlement(fact.Settlement)
	if err != nil {
		return storedPaymentOrder{}, err
	}
	return storedPaymentOrder{
		Reference: reference, Kind: PaymentOrderKindLiability, State: state,
		LiabilityReference: fact.LiabilityReference, AccountReference: fact.AccountReference,
		RegistrationReference: fact.RegistrationReference, TaxType: fact.TaxType,
		Currency: fact.Currency, AmountMinor: amountMinor, OpenByComponent: open,
		DueDate: fact.DueDate, AccountRevision: fact.Revision, Revision: 1,
		CreatedAt: at, UpdatedAt: at,
	}, nil
}

func applyLiabilityFactToPaymentOrder(existing storedPaymentOrder, fact LiabilityFact,
	amountMinor int64, at time.Time,
) (storedPaymentOrder, bool, error) {
	if !paymentOrderOpen(existing.State) || fact.Revision <= existing.AccountRevision {
		return existing, false, nil
	}
	state, err := paymentOrderStateForSettlement(fact.Settlement)
	if err != nil {
		return existing, false, err
	}
	open, err := encodeOpenComponents(fact.LiabilityReference, fact.OpenByComponent)
	if err != nil {
		return storedPaymentOrder{}, false, err
	}
	updated := existing
	updated.State = state
	updated.AmountMinor = amountMinor
	updated.OpenByComponent = open
	updated.DueDate = fact.DueDate
	updated.AccountRevision = fact.Revision
	updated.Revision++
	updated.UpdatedAt = at
	return updated, true, nil
}

func reopenedOrderFromSettlementFact(existing storedPaymentOrder, fact LiabilityFact,
	amountMinor int64, at time.Time,
) (storedPaymentOrder, bool, error) {
	state, err := paymentOrderStateForSettlement(fact.Settlement)
	if err != nil {
		return existing, false, err
	}
	if fact.Revision <= existing.AccountRevision || state != PaymentOrderStateIssued {
		return existing, false, nil
	}
	open, err := encodeOpenComponents(fact.LiabilityReference, fact.OpenByComponent)
	if err != nil {
		return storedPaymentOrder{}, false, err
	}
	updated := existing
	updated.State = state
	updated.AmountMinor = amountMinor
	updated.OpenByComponent = open
	updated.DueDate = fact.DueDate
	updated.AccountRevision = fact.Revision
	updated.Revision++
	updated.UpdatedAt = at
	return updated, true, nil
}

func scanPaymentOrder(scanner rowScanner) (storedPaymentOrder, error) {
	var out storedPaymentOrder
	err := scanner.Scan(
		&out.Reference, &out.Kind, &out.State, &out.LiabilityReference,
		&out.AccountReference, &out.RegistrationReference, &out.TaxType,
		&out.Currency, &out.AmountMinor, &out.OpenByComponent, &out.DueDate,
		&out.PlanReference, &out.RevenueCode, &out.PayerText, &out.PeriodStart, &out.PeriodEnd,
		&out.ValidFrom, &out.ValidUntil,
		&out.AccountRevision, &out.Revision, &out.CreatedAt, &out.UpdatedAt, &out.EndToEndID,
	)
	return out, err
}

func loadPaymentOrderByReference(ctx context.Context, db store.DBTX, reference string,
) (storedPaymentOrder, bool, error) {
	row, err := scanPaymentOrder(db.QueryRow(ctx,
		`SELECT `+paymentOrderColumns+` FROM `+paymentOrderTable+` WHERE reference = $1`, reference))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return storedPaymentOrder{}, false, nil
		}
		return storedPaymentOrder{}, false, err
	}
	return row, true, nil
}

func lockPaymentOrderByReference(ctx context.Context, tx pgx.Tx, reference string,
) (storedPaymentOrder, bool, error) {
	row, err := scanPaymentOrder(tx.QueryRow(ctx,
		`SELECT `+paymentOrderColumns+` FROM `+paymentOrderTable+` WHERE reference = $1 FOR UPDATE`, reference))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return storedPaymentOrder{}, false, nil
		}
		return storedPaymentOrder{}, false, err
	}
	return row, true, nil
}

func lockPaymentOrderByLiability(ctx context.Context, tx pgx.Tx, liability string,
) (storedPaymentOrder, bool, error) {
	row, err := scanPaymentOrder(tx.QueryRow(ctx,
		`SELECT `+paymentOrderColumns+` FROM `+paymentOrderTable+`
		 WHERE liability_reference = $1 FOR UPDATE`, liability))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return storedPaymentOrder{}, false, nil
		}
		return storedPaymentOrder{}, false, err
	}
	return row, true, nil
}

func listPaymentOrdersByAccount(ctx context.Context, db store.DBTX, account string,
) ([]storedPaymentOrder, error) {
	rows, err := db.Query(ctx,
		`SELECT `+paymentOrderColumns+` FROM `+paymentOrderTable+`
		 WHERE account_reference = $1 ORDER BY created_at, reference`, account)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedPaymentOrder, error) {
		return scanPaymentOrder(row)
	})
}

func insertPaymentOrder(ctx context.Context, tx pgx.Tx, row storedPaymentOrder) error {
	_, err := tx.Exec(ctx, `INSERT INTO `+paymentOrderTable+`
		(reference, kind, state, liability_reference, account_reference,
		 registration_reference, tax_type, currency, amount_minor,
		 open_by_component, due_date, plan_reference, revenue_code, payer_text,
		 period_start, period_end, valid_from, valid_until, account_revision,
		 revision, created_at, updated_at)
		VALUES ($1, $2, $3, NULLIF($4, ''), NULLIF($5, ''), NULLIF($6, ''),
		 NULLIF($7, ''), $8, $9, $10::jsonb, $11::date, NULLIF($12, ''),
		 NULLIF($13, ''), NULLIF($14, ''), NULLIF($15, '')::date, NULLIF($16, '')::date,
		 NULLIF($17, '')::date, NULLIF($18, '')::date, $19, $20, $21, $22)`,
		row.Reference, row.Kind, row.State, row.LiabilityReference, row.AccountReference,
		row.RegistrationReference, row.TaxType, row.Currency, row.AmountMinor,
		string(row.OpenByComponent), row.DueDate, row.PlanReference, row.RevenueCode, row.PayerText,
		row.PeriodStart, row.PeriodEnd, row.ValidFrom, row.ValidUntil, row.AccountRevision,
		row.Revision, row.CreatedAt, row.UpdatedAt)
	if err != nil {
		return fmt.Errorf("insert payment order %s: %w", row.Reference, err)
	}
	return nil
}

func updatePaymentOrderState(ctx context.Context, tx pgx.Tx, row storedPaymentOrder) error {
	tag, err := tx.Exec(ctx, `UPDATE `+paymentOrderTable+`
		SET state = $2, revision = $3, updated_at = $4
		WHERE reference = $1 AND revision = $5`,
		row.Reference, row.State, row.Revision, row.UpdatedAt, row.Revision-1)
	if err != nil {
		return fmt.Errorf("update payment order %s: %w", row.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("update payment order %s: revision conflict", row.Reference)
	}
	return nil
}

func updatePaymentOrderRow(ctx context.Context, tx pgx.Tx, row storedPaymentOrder) error {
	tag, err := tx.Exec(ctx, `UPDATE `+paymentOrderTable+`
		SET state = $2, amount_minor = $3, open_by_component = $4::jsonb,
		    due_date = $5::date, account_revision = $6, revision = $7, updated_at = $8
		WHERE liability_reference = $1 AND revision = $9`,
		row.LiabilityReference, row.State, row.AmountMinor, string(row.OpenByComponent),
		row.DueDate, row.AccountRevision, row.Revision, row.UpdatedAt, row.Revision-1)
	if err != nil {
		return fmt.Errorf("update payment order %s: %w", row.LiabilityReference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("update payment order %s: revision conflict", row.LiabilityReference)
	}
	return nil
}

func nextPaymentOrderNumber(ctx context.Context, tx pgx.Tx) (int64, error) {
	var number int64
	if err := tx.QueryRow(ctx, `SELECT nextval('payments.payment_order_number_seq')`).Scan(&number); err != nil {
		return 0, fmt.Errorf("next payment order number: %w", err)
	}
	return number, nil
}

func syncPaymentOrder(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	fact LiabilityFact, at time.Time,
) error {
	amountMinor, err := sumOpenComponents(fact.OpenByComponent, pack.FractionalDigits)
	if err != nil {
		return err
	}
	existing, found, err := lockPaymentOrderByLiability(ctx, tx, fact.LiabilityReference)
	if err != nil {
		return err
	}
	if found {
		updated, changed, err := applyLiabilityFactToPaymentOrder(existing, fact, amountMinor, at)
		if err != nil || !changed {
			return err
		}
		return updatePaymentOrderRow(ctx, tx, updated)
	}
	if !shouldIssuePaymentOrder(fact.Settlement, amountMinor) {
		return nil
	}
	number, err := nextPaymentOrderNumber(ctx, tx)
	if err != nil {
		return err
	}
	reference, err := buildPaymentOrderReference(pack, fact.TaxType, number)
	if err != nil {
		return err
	}
	row, err := newStoredPaymentOrder(reference, fact, amountMinor, at)
	if err != nil {
		return err
	}
	if err := insertPaymentOrder(ctx, tx, row); err != nil {
		return err
	}
	return publishPaymentOrderIssued(ctx, tx, row, pack.FractionalDigits, at)
}

func (o storedPaymentOrder) view(scale int) (PaymentOrder, error) {
	money, err := domain.NewMoney(o.Currency, scale, o.AmountMinor)
	if err != nil {
		return PaymentOrder{}, err
	}
	var open map[string]string
	if err := json.Unmarshal(o.OpenByComponent, &open); err != nil {
		return PaymentOrder{}, fmt.Errorf("decode payment order open amounts %s: %w", o.Reference, err)
	}
	if open == nil {
		open = map[string]string{}
	}
	lines, err := o.lineViews(scale)
	if err != nil {
		return PaymentOrder{}, err
	}
	return PaymentOrder{
		Reference: o.Reference, Kind: o.Kind, State: o.State,
		LiabilityReference: o.LiabilityReference, AccountReference: o.AccountReference,
		RegistrationReference: o.RegistrationReference, TaxType: o.TaxType,
		Currency: o.Currency, Amount: money.String(), OpenByComponent: open,
		DueDate: o.DueDate, PlanReference: o.PlanReference,
		RevenueCode: o.RevenueCode, PayerText: o.PayerText,
		PeriodStart: o.PeriodStart, PeriodEnd: o.PeriodEnd,
		ValidFrom: o.ValidFrom, ValidUntil: o.ValidUntil, EndToEndID: o.EndToEndID, Lines: lines,
		Revision: o.Revision, CreatedAt: o.CreatedAt, UpdatedAt: o.UpdatedAt,
	}, nil
}

func (o storedPaymentOrder) lineViews(scale int) ([]PaymentOrderLine, error) {
	if len(o.Lines) == 0 {
		return nil, nil
	}
	lines := make([]PaymentOrderLine, len(o.Lines))
	for i, line := range o.Lines {
		money, err := domain.NewMoney(line.Currency, scale, line.AmountMinor)
		if err != nil {
			return nil, err
		}
		lines[i] = PaymentOrderLine{
			LiabilityReference: line.LiabilityReference,
			AccountReference:   line.AccountReference, RegistrationReference: line.RegistrationReference,
			TaxType: line.TaxType, Amount: money.String(), DueDate: line.DueDate,
		}
	}
	return lines, nil
}

func paymentOrderIssuedPayload(order PaymentOrder) PaymentOrderIssued {
	return PaymentOrderIssued{
		PayloadSchema: domain.VersionOne(SchemaPaymentOrderIssued),
		Reference:     order.Reference, LiabilityReference: order.LiabilityReference,
		AccountReference: order.AccountReference, RegistrationReference: order.RegistrationReference,
		TaxType: order.TaxType, Kind: order.Kind, Currency: order.Currency,
		Amount: order.Amount, OpenByComponent: order.OpenByComponent, DueDate: order.DueDate,
	}
}

func publishPaymentOrderIssued(ctx context.Context, tx pgx.Tx, row storedPaymentOrder,
	scale int, at time.Time,
) error {
	order, err := row.view(scale)
	if err != nil {
		return err
	}
	data, err := json.Marshal(paymentOrderIssuedPayload(order))
	if err != nil {
		return fmt.Errorf("encode payment order issued payload: %w", err)
	}
	return appendPaymentEvent(ctx, tx, Event{
		ID: paymentOrderIssuedEventPrefix + order.Reference, Type: PaymentOrderIssuedType,
		Subject: order.Reference, Time: at.UTC(), Data: data,
	}, 0)
}
