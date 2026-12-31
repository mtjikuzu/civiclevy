package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	orderLiabilityFactColumns = `liability_reference, account_reference,
		registration_reference, tax_type, currency, due_date::text,
		settlement, open_by_component, revision`
	paymentOrderLineColumns = `order_reference, line_number, liability_reference,
		account_reference, registration_reference, tax_type, currency,
		amount_minor, due_date::text`
)

func loadOrderLiabilityFacts(ctx context.Context, db store.DBTX,
	references []string,
) (map[string]LiabilityFact, error) {
	out := make(map[string]LiabilityFact, len(references))
	seen := make(map[string]bool, len(references))
	for _, reference := range references {
		if reference == "" || seen[reference] {
			continue
		}
		seen[reference] = true
		fact, found, err := loadOrderLiabilityFact(ctx, db, reference)
		if err != nil {
			return nil, err
		}
		if found {
			out[reference] = fact
		}
	}
	return out, nil
}

func loadOrderLiabilityFact(ctx context.Context, db store.DBTX,
	reference string,
) (LiabilityFact, bool, error) {
	var fact LiabilityFact
	var open []byte
	err := db.QueryRow(ctx, `SELECT `+orderLiabilityFactColumns+`
		FROM payments.liability_fact WHERE liability_reference = $1`, reference).Scan(
		&fact.LiabilityReference, &fact.AccountReference, &fact.RegistrationReference,
		&fact.TaxType, &fact.Currency, &fact.DueDate, &fact.Settlement, &open, &fact.Revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return LiabilityFact{}, false, nil
	}
	if err != nil {
		return LiabilityFact{}, false, err
	}
	if err := json.Unmarshal(open, &fact.OpenByComponent); err != nil {
		return LiabilityFact{}, false, fmt.Errorf("decode liability fact %s open amounts: %w", reference, err)
	}
	return fact, true, nil
}

func loadOrderLiabilityFactForAccount(ctx context.Context, db store.DBTX,
	account string,
) (LiabilityFact, bool, error) {
	var reference string
	err := db.QueryRow(ctx, `SELECT liability_reference FROM payments.liability_fact
		WHERE account_reference = $1 ORDER BY liability_reference LIMIT 1`, account).Scan(&reference)
	if errors.Is(err, pgx.ErrNoRows) {
		return LiabilityFact{}, false, nil
	}
	if err != nil {
		return LiabilityFact{}, false, err
	}
	return loadOrderLiabilityFact(ctx, db, reference)
}

func loadPaymentOrderLines(ctx context.Context, db store.DBTX,
	reference string,
) ([]storedPaymentOrderLine, error) {
	rows, err := db.Query(ctx, `SELECT `+paymentOrderLineColumns+`
		FROM payments.payment_order_line WHERE order_reference = $1
		ORDER BY line_number`, reference)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedPaymentOrderLine, error) {
		return scanPaymentOrderLine(row)
	})
}

func scanPaymentOrderLine(scanner rowScanner) (storedPaymentOrderLine, error) {
	var line storedPaymentOrderLine
	err := scanner.Scan(
		&line.OrderReference, &line.LineNumber, &line.LiabilityReference,
		&line.AccountReference, &line.RegistrationReference, &line.TaxType,
		&line.Currency, &line.AmountMinor, &line.DueDate,
	)
	return line, err
}

func insertPaymentOrderLines(ctx context.Context, tx pgx.Tx,
	reference string, lines []orderLinePlan,
) error {
	for _, line := range lines {
		_, err := tx.Exec(ctx, `INSERT INTO payments.payment_order_line
			(order_reference, line_number, liability_reference, account_reference,
			 registration_reference, tax_type, currency, amount_minor, due_date)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9::date)`,
			reference, line.LineNumber, line.LiabilityReference, line.AccountReference,
			line.RegistrationReference, line.TaxType, line.Currency, line.AmountMinor,
			line.DueDate)
		if err != nil {
			return fmt.Errorf("insert payment order line %d for %s: %w",
				line.LineNumber, reference, err)
		}
	}
	return nil
}

func (h paymentOrderHandler) createOrder(ctx context.Context, actor auth.Principal,
	requestID string, req CreatePaymentOrderRequest,
) (PaymentOrder, error) {
	if err := h.available(); err != nil {
		return PaymentOrder{}, err
	}
	if h.writer == nil {
		return PaymentOrder{}, domain.ErrUnavailable
	}
	req = normalizeCreatePaymentOrder(req)
	kind, issues := validatePaymentOrderKind(req.Kind)
	if len(issues) > 0 {
		return PaymentOrder{}, newPaymentOrderValidationError(issues...)
	}
	now := h.clock.Now().UTC()
	switch kind {
	case PaymentOrderKindComposed:
		return h.createComposedOrder(ctx, actor, requestID, req, now)
	case PaymentOrderKindPlan:
		return h.createPlanOrder(ctx, actor, requestID, req, now)
	case PaymentOrderKindNonTax:
		return h.createNonTaxOrder(ctx, actor, requestID, req, now)
	case PaymentOrderKindAccount:
		return h.createAccountOrder(ctx, actor, requestID, req, now)
	default:
		return h.createAdvanceOrder(ctx, actor, requestID, req, now)
	}
}

func (h paymentOrderHandler) createNonTaxOrder(ctx context.Context, actor auth.Principal,
	requestID string, req CreatePaymentOrderRequest, now time.Time,
) (PaymentOrder, error) {
	input, issues := validateNonTaxOrderRequest(h.pack, req)
	if len(issues) > 0 {
		return PaymentOrder{}, newPaymentOrderValidationError(issues...)
	}
	validFrom, validUntil, err := orderValidity(h.pack, PaymentOrderKindNonTax, now)
	if err != nil {
		return PaymentOrder{}, err
	}
	row := storedPaymentOrder{
		Kind: PaymentOrderKindNonTax, State: PaymentOrderStateIssued,
		Currency: h.pack.Currency, AmountMinor: input.AmountMinor,
		OpenByComponent: []byte("{}"), DueDate: validFrom,
		RevenueCode: input.RevenueCode, PayerText: input.PayerText,
		ValidFrom: validFrom, ValidUntil: validUntil,
		AccountRevision: 0, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	return h.persistOrder(ctx, actor, requestID, "", row, nil)
}

func (h paymentOrderHandler) createComposedOrder(ctx context.Context, actor auth.Principal,
	requestID string, req CreatePaymentOrderRequest, now time.Time,
) (PaymentOrder, error) {
	references := make([]string, len(req.Lines))
	for i, line := range req.Lines {
		references[i] = line.LiabilityReference
	}
	facts, err := loadOrderLiabilityFacts(ctx, h.db, references)
	if err != nil {
		return PaymentOrder{}, err
	}
	lines, issues, err := validateComposedOrderLines(h.pack, req.Lines, facts)
	if err != nil {
		return PaymentOrder{}, err
	}
	if len(issues) > 0 {
		return PaymentOrder{}, newPaymentOrderValidationError(issues...)
	}
	if err := h.authorizeComposedLines(ctx, actor, lines, facts); err != nil {
		return PaymentOrder{}, err
	}
	total, err := sumLineAmounts(lines)
	if err != nil {
		return PaymentOrder{}, err
	}
	validFrom, validUntil, err := orderValidity(h.pack, PaymentOrderKindComposed, now)
	if err != nil {
		return PaymentOrder{}, err
	}
	dueDates := make([]string, len(lines))
	for i, line := range lines {
		dueDates[i] = line.DueDate
	}
	first := lines[0]
	row := storedPaymentOrder{
		Kind: PaymentOrderKindComposed, State: PaymentOrderStateIssued,
		AccountReference:      first.AccountReference,
		RegistrationReference: first.RegistrationReference,
		TaxType:               first.TaxType, Currency: h.pack.Currency,
		AmountMinor: total, OpenByComponent: []byte("{}"),
		DueDate: earliestOrderDay(dueDates), ValidFrom: validFrom, ValidUntil: validUntil,
		AccountRevision: 0, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	return h.persistOrder(ctx, actor, requestID, first.TaxType, row, lines)
}

func (h paymentOrderHandler) createPlanOrder(ctx context.Context, actor auth.Principal,
	requestID string, req CreatePaymentOrderRequest, now time.Time,
) (PaymentOrder, error) {
	input, issues := validatePlanOrderRequest(h.pack, req)
	if len(issues) > 0 {
		return PaymentOrder{}, newPaymentOrderValidationError(issues...)
	}
	if h.plans == nil {
		return PaymentOrder{}, domain.ErrUnavailable
	}
	instalments, err := h.plans.PlanInstalments(ctx, input.PlanReference)
	if err != nil {
		return PaymentOrder{}, err
	}
	open := openPlanInstalments(instalments)
	if len(open) == 0 {
		return PaymentOrder{}, domain.NewConflict(domain.ReasonPlanNotPayable,
			orderPlanPointer, "The plan is not payable.")
	}
	facts, header, err := h.planOrderFacts(ctx, open)
	if err != nil {
		return PaymentOrder{}, err
	}
	if err := h.authorizePlanOrder(ctx, actor, open, facts); err != nil {
		return PaymentOrder{}, err
	}
	validFrom, validUntil, err := orderValidity(h.pack, PaymentOrderKindPlan, now)
	if err != nil {
		return PaymentOrder{}, err
	}
	dueDates := make([]string, len(open))
	for i, instalment := range open {
		dueDates[i] = instalment.DueDate
	}
	row := storedPaymentOrder{
		Kind: PaymentOrderKindPlan, State: PaymentOrderStateIssued,
		AccountReference:      header.AccountReference,
		RegistrationReference: header.RegistrationReference, TaxType: header.TaxType,
		Currency: h.pack.Currency, AmountMinor: input.AmountMinor,
		OpenByComponent: []byte("{}"), DueDate: earliestOrderDay(dueDates),
		PlanReference: input.PlanReference, ValidFrom: validFrom, ValidUntil: validUntil,
		AccountRevision: 0, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	return h.persistOrder(ctx, actor, requestID, header.TaxType, row, nil)
}

type planOrderHeader struct {
	AccountReference      string
	RegistrationReference string
	TaxType               string
}

func (h paymentOrderHandler) planOrderFacts(ctx context.Context,
	open []PlanInstalmentFact,
) (map[string]LiabilityFact, planOrderHeader, error) {
	references := make([]string, len(open))
	for i, instalment := range open {
		references[i] = instalment.LiabilityReference
	}
	facts, err := loadOrderLiabilityFacts(ctx, h.db, references)
	if err != nil {
		return nil, planOrderHeader{}, err
	}
	var header planOrderHeader
	for _, instalment := range open {
		fact, ok := facts[instalment.LiabilityReference]
		if !ok {
			continue
		}
		header = planOrderHeader{
			AccountReference:      fact.AccountReference,
			RegistrationReference: fact.RegistrationReference,
			TaxType:               fact.TaxType,
		}
		break
	}
	return facts, header, nil
}

func (h paymentOrderHandler) createAdvanceOrder(ctx context.Context, actor auth.Principal,
	requestID string, req CreatePaymentOrderRequest, now time.Time,
) (PaymentOrder, error) {
	input, issues := validateAdvanceOrderRequest(req)
	if len(issues) > 0 {
		return PaymentOrder{}, newPaymentOrderValidationError(issues...)
	}
	fact, found, err := loadOrderLiabilityFactForAccount(ctx, h.db, input.AccountReference)
	if err != nil {
		return PaymentOrder{}, err
	}
	if err := h.authorizeAdvanceOrder(ctx, actor, fact, found); err != nil {
		return PaymentOrder{}, err
	}
	validFrom, validUntil, err := orderValidity(h.pack, PaymentOrderKindAdvance, now)
	if err != nil {
		return PaymentOrder{}, err
	}
	row := storedPaymentOrder{
		Kind: PaymentOrderKindAdvance, State: PaymentOrderStateIssued,
		AccountReference: input.AccountReference, Currency: h.pack.Currency,
		AmountMinor: 0, OpenByComponent: []byte("{}"), DueDate: input.PeriodEnd,
		PeriodStart: input.PeriodStart, PeriodEnd: input.PeriodEnd,
		ValidFrom: validFrom, ValidUntil: validUntil,
		AccountRevision: 0, Revision: 1, CreatedAt: now, UpdatedAt: now,
	}
	if found {
		row.RegistrationReference = fact.RegistrationReference
		row.TaxType = fact.TaxType
	}
	return h.persistOrder(ctx, actor, requestID, row.TaxType, row, nil)
}

func (h paymentOrderHandler) persistOrder(ctx context.Context, actor auth.Principal,
	requestID, taxHint string, row storedPaymentOrder, lines []orderLinePlan,
) (PaymentOrder, error) {
	var view PaymentOrder
	err := h.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		number, err := nextPaymentOrderNumber(ctx, tx)
		if err != nil {
			return err
		}
		reference, err := buildPaymentOrderReference(h.pack, taxHint, number)
		if err != nil {
			return err
		}
		row.Reference = reference
		if err := insertPaymentOrder(ctx, tx, row); err != nil {
			return err
		}
		if err := insertPaymentOrderLines(ctx, tx, reference, lines); err != nil {
			return err
		}
		storedLines, err := storedOrderLines(reference, lines)
		if err != nil {
			return err
		}
		row.Lines = storedLines
		view, err = row.view(h.pack.FractionalDigits)
		if err != nil {
			return err
		}
		return WriteHistory(ctx, tx, h.writer, HistoryChange{
			Record: audit.HistoryRecord{
				Target: reference, TargetKind: paymentOrderTargetKind,
				TargetRevision: row.Revision, Action: paymentOrderIssuedHistoryAction,
				Actor: actor.ID, Office: string(actor.Office),
				NextState: row.State, ChangedFields: paymentOrderChangedFields(row, lines),
				Purpose: paymentOrderPurpose, BasisReference: h.pack.Edition,
				Channel: channelForPaymentActor(actor), CorrelationReference: requestID,
			},
			After: view,
		})
	})
	if err != nil {
		return PaymentOrder{}, err
	}
	return view, nil
}

func storedOrderLines(reference string,
	lines []orderLinePlan,
) ([]storedPaymentOrderLine, error) {
	if len(lines) == 0 {
		return nil, nil
	}
	out := make([]storedPaymentOrderLine, len(lines))
	for i, line := range lines {
		if line.LineNumber < 1 {
			return nil, fmt.Errorf("payment order %s line number %d", reference, line.LineNumber)
		}
		out[i] = storedPaymentOrderLine{
			OrderReference: reference, LineNumber: line.LineNumber,
			LiabilityReference: line.LiabilityReference, AccountReference: line.AccountReference,
			RegistrationReference: line.RegistrationReference, TaxType: line.TaxType,
			Currency: line.Currency, AmountMinor: line.AmountMinor, DueDate: line.DueDate,
		}
	}
	return out, nil
}

func paymentOrderChangedFields(row storedPaymentOrder, lines []orderLinePlan) []string {
	fields := []string{"kind", paymentOrderFieldState, paymentOrderFieldAmount, "valid_from"}
	if row.ValidUntil != "" {
		fields = append(fields, "valid_until")
	}
	if len(lines) > 0 {
		fields = append(fields, "lines")
	}
	if row.PlanReference != "" {
		fields = append(fields, "plan_reference")
	}
	if row.PeriodStart != "" {
		fields = append(fields, "period_start", "period_end")
	}
	if row.RevenueCode != "" {
		fields = append(fields, "revenue_code")
	}
	if row.PayerText != "" {
		fields = append(fields, "payer_text")
	}
	return fields
}

func (h paymentOrderHandler) authorizeComposedLines(ctx context.Context,
	actor auth.Principal, lines []orderLinePlan, facts map[string]LiabilityFact,
) error {
	if hasPaymentStaffRole(actor) {
		return nil
	}
	for _, line := range lines {
		if err := h.authorizeLiabilityFact(ctx, actor, facts[line.LiabilityReference]); err != nil {
			return err
		}
	}
	return nil
}

func (h paymentOrderHandler) authorizePlanOrder(ctx context.Context, actor auth.Principal,
	open []PlanInstalmentFact, facts map[string]LiabilityFact,
) error {
	if hasPaymentStaffRole(actor) {
		return nil
	}
	for _, instalment := range open {
		fact, ok := facts[instalment.LiabilityReference]
		if !ok {
			return domain.ErrNotFound
		}
		if err := h.authorizeLiabilityFact(ctx, actor, fact); err != nil {
			return err
		}
	}
	return nil
}

func (h paymentOrderHandler) authorizeAdvanceOrder(ctx context.Context, actor auth.Principal,
	fact LiabilityFact, found bool,
) error {
	if hasPaymentStaffRole(actor) {
		return nil
	}
	if !found {
		return domain.ErrNotFound
	}
	return h.authorizeLiabilityFact(ctx, actor, fact)
}

func (h paymentOrderHandler) authorizeLiabilityFact(ctx context.Context, actor auth.Principal,
	fact LiabilityFact,
) error {
	return h.authorizeScope(ctx, actor, storedPaymentOrder{
		RegistrationReference: fact.RegistrationReference, TaxType: fact.TaxType,
	})
}

func (h paymentOrderHandler) loadOrderWithLines(ctx context.Context,
	reference string,
) (storedPaymentOrder, bool, error) {
	row, found, err := loadPaymentOrderByReference(ctx, h.db, reference)
	if err != nil || !found {
		return storedPaymentOrder{}, found, err
	}
	lines, err := loadPaymentOrderLines(ctx, h.db, row.Reference)
	if err != nil {
		return storedPaymentOrder{}, false, err
	}
	row.Lines = lines
	return row, true, nil
}
