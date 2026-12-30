package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Payment part outcome states and the ledger actions that produce them.
const (
	PaymentPartStatePending   = "pending"
	PaymentPartStateAllocated = "allocated"
	PaymentPartStateHeld      = "held"
	PaymentPartStateCleared   = "cleared"
	PaymentPartStateRefused   = "refused"

	PaymentAllocatedAction        = "payment_allocated"
	PaymentReversedAction         = "payment_reversed"
	PaymentHeldInSuspenseAction   = "payment_held_in_suspense"
	SuspenseClearedAction         = "suspense_cleared"
	PaymentReversedAction         = "payment_reversed"
	PaymentAllocatedSchema        = "PaymentAllocated"
	PaymentHeldInSuspenseSchema   = "PaymentHeldInSuspense"
	SuspenseClearedSchema         = "SuspenseCleared"
	PaymentReversedSchema         = "PaymentReversed"
	paymentPartOutcomeTable       = "payments.payment_part_outcome"
	paymentPartAllocationTable    = "payments.payment_part_allocation"
	paymentSuspenseClearanceTable = "payments.payment_suspense_clearance"
)

// PaymentPart is one cleared evidence part and the ledger outcome recorded
// for it. AccountReference stays empty while a part is held in suspense.
type PaymentPart struct {
	Reference         string                  `json:"reference"`
	PartNumber        int                     `json:"part_number"`
	Amount            string                  `json:"amount"`
	State             string                  `json:"state"`
	AccountReference  string                  `json:"account_reference"`
	SuspenseReference string                  `json:"suspense_reference"`
	Allocations       []PaymentPartAllocation `json:"allocations"`
	UnspentCredit     string                  `json:"unspent_credit"`
	JournalReference  string                  `json:"journal_reference"`
	Reason            string                  `json:"reason"`
}

// PaymentPartAllocation is one liability component the ledger cleared.
type PaymentPartAllocation struct {
	LiabilityReference string `json:"liability_reference"`
	Component          string `json:"component"`
	Amount             string `json:"amount"`
}

type storedPaymentPartOutcome struct {
	Reference          string
	PaymentReference   string
	PartNumber         int
	AmountMinor        int64
	State              string
	AccountReference   string
	SuspenseReference  string
	JournalReference   string
	UnspentCreditMinor *int64
	Reason             string
	Revision           int
	UpdatedAt          time.Time
	Allocations        []storedPaymentPartAllocation
}

type storedPaymentPartAllocation struct {
	PartNumber         int
	LineNumber         int
	LiabilityReference string
	Component          string
	AmountMinor        int64
}

type storedSuspenseClearance struct {
	SuspenseReference string
	AccountReference  string
	JournalReference  string
	CreatedAt         time.Time
}

type paymentAllocatedEvent struct {
	PaymentReference   string
	AccountReference   string
	JournalReference   string
	UnspentCreditMinor int64
	Allocations        []storedPaymentPartAllocation
}

type paymentHeldEvent struct {
	PaymentReference  string
	SuspenseReference string
}

type suspenseClearedEvent struct {
	SuspenseReference string
	AccountReference  string
	JournalReference  string
}

type paymentReversedEvent struct {
	PaymentReference string
	Class            string
	JournalReference string
}

type paymentAllocatedPayload struct {
	domain.PayloadSchema
	PaymentReference string                  `json:"payment_reference"`
	AccountReference string                  `json:"account_reference"`
	Allocations      []PaymentPartAllocation `json:"allocations"`
	UnspentCredit    string                  `json:"unspent_credit"`
	JournalReference string                  `json:"journal_reference"`
}

type paymentHeldPayload struct {
	domain.PayloadSchema
	PaymentReference  string `json:"payment_reference"`
	SuspenseReference string `json:"suspense_reference"`
}

type suspenseClearedPayload struct {
	domain.PayloadSchema
	SuspenseReference string `json:"suspense_reference"`
	AccountReference  string `json:"account_reference"`
	JournalReference  string `json:"journal_reference"`
}

func decodePaymentAllocated(event delivery.Event, scale int) (paymentAllocatedEvent, error) {
	var payload paymentAllocatedPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return paymentAllocatedEvent{}, fmt.Errorf("%w: decode payment_allocated: %w",
			domain.ErrMalformedPayload, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion, PaymentAllocatedSchema); err != nil {
		return paymentAllocatedEvent{}, err
	}
	if strings.TrimSpace(payload.PaymentReference) == "" ||
		payload.PaymentReference != event.Subject ||
		strings.TrimSpace(payload.AccountReference) == "" ||
		strings.TrimSpace(payload.JournalReference) == "" ||
		strings.TrimSpace(payload.UnspentCredit) == "" ||
		payload.Allocations == nil {
		return paymentAllocatedEvent{}, malformed("incomplete payment_allocated payload")
	}
	_, unspent, err := domain.ParseMoneyInput(strings.TrimSpace(payload.UnspentCredit), scale)
	if err != nil || unspent < 0 {
		return paymentAllocatedEvent{}, malformed("payment_allocated has invalid unspent credit %q",
			payload.UnspentCredit)
	}
	allocations := make([]storedPaymentPartAllocation, 0, len(payload.Allocations))
	for i, item := range payload.Allocations {
		allocation, err := decodeAllocationPart(i+1, item, scale)
		if err != nil {
			return paymentAllocatedEvent{}, err
		}
		allocations = append(allocations, allocation)
	}
	return paymentAllocatedEvent{
		PaymentReference:   payload.PaymentReference,
		AccountReference:   strings.TrimSpace(payload.AccountReference),
		JournalReference:   strings.TrimSpace(payload.JournalReference),
		UnspentCreditMinor: unspent,
		Allocations:        allocations,
	}, nil
}

func decodeAllocationPart(line int, item PaymentPartAllocation, scale int) (storedPaymentPartAllocation, error) {
	liability := strings.TrimSpace(item.LiabilityReference)
	component := strings.TrimSpace(item.Component)
	if liability == "" || component == "" || strings.TrimSpace(item.Amount) == "" {
		return storedPaymentPartAllocation{}, malformed("payment_allocated has an incomplete allocation")
	}
	_, minor, err := domain.ParseMoneyInput(strings.TrimSpace(item.Amount), scale)
	if err != nil || minor <= 0 {
		return storedPaymentPartAllocation{}, malformed("payment_allocated allocation amount %q is invalid",
			item.Amount)
	}
	return storedPaymentPartAllocation{
		LineNumber: line, LiabilityReference: liability, Component: component, AmountMinor: minor,
	}, nil
}

func decodePaymentHeld(event delivery.Event) (paymentHeldEvent, error) {
	var payload paymentHeldPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return paymentHeldEvent{}, fmt.Errorf("%w: decode payment_held_in_suspense: %w",
			domain.ErrMalformedPayload, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion, PaymentHeldInSuspenseSchema); err != nil {
		return paymentHeldEvent{}, err
	}
	if strings.TrimSpace(payload.PaymentReference) == "" ||
		payload.PaymentReference != event.Subject ||
		strings.TrimSpace(payload.SuspenseReference) == "" {
		return paymentHeldEvent{}, malformed("incomplete payment_held_in_suspense payload")
	}
	return paymentHeldEvent{
		PaymentReference:  payload.PaymentReference,
		SuspenseReference: strings.TrimSpace(payload.SuspenseReference),
	}, nil
}

func decodeSuspenseCleared(event delivery.Event) (suspenseClearedEvent, error) {
	var payload suspenseClearedPayload
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return suspenseClearedEvent{}, fmt.Errorf("%w: decode suspense_cleared: %w",
			domain.ErrMalformedPayload, err)
	}
	if err := checkAnswerSchema(payload.SchemaID, payload.SchemaVersion, SuspenseClearedSchema); err != nil {
		return suspenseClearedEvent{}, err
	}
	if strings.TrimSpace(payload.SuspenseReference) == "" ||
		payload.SuspenseReference != event.Subject ||
		strings.TrimSpace(payload.AccountReference) == "" ||
		strings.TrimSpace(payload.JournalReference) == "" {
		return suspenseClearedEvent{}, malformed("incomplete suspense_cleared payload")
	}
	return suspenseClearedEvent{
		SuspenseReference: strings.TrimSpace(payload.SuspenseReference),
		AccountReference:  strings.TrimSpace(payload.AccountReference),
		JournalReference:  strings.TrimSpace(payload.JournalReference),
	}, nil
}

func applyAllocatedPartOutcome(existing storedPaymentPartOutcome,
	event paymentAllocatedEvent, at time.Time,
) (storedPaymentPartOutcome, bool, error) {
	if existing.State == PaymentPartStateRefused {
		return existing, false, malformed("payment part %s was refused and cannot be allocated",
			existing.Reference)
	}
	unspent := event.UnspentCreditMinor
	desired := existing
	desired.State = PaymentPartStateAllocated
	desired.AccountReference = event.AccountReference
	desired.JournalReference = event.JournalReference
	desired.UnspentCreditMinor = &unspent
	desired.Reason = ""
	desired.Allocations = append([]storedPaymentPartAllocation(nil), event.Allocations...)
	if existing.State == PaymentPartStateAllocated {
		if sameOutcomeAllocation(existing, desired) {
			return existing, false, nil
		}
		return existing, false, malformed("payment part %s is already allocated with another outcome",
			existing.Reference)
	}
	desired.Revision = existing.Revision + 1
	desired.UpdatedAt = at
	return desired, true, nil
}

func sameOutcomeAllocation(existing, desired storedPaymentPartOutcome) bool {
	if existing.AccountReference != desired.AccountReference ||
		existing.JournalReference != desired.JournalReference ||
		!sameMinor(existing.UnspentCreditMinor, desired.UnspentCreditMinor) ||
		len(existing.Allocations) != len(desired.Allocations) {
		return false
	}
	for i := range existing.Allocations {
		left, right := existing.Allocations[i], desired.Allocations[i]
		if left.LineNumber != right.LineNumber ||
			left.LiabilityReference != right.LiabilityReference ||
			left.Component != right.Component ||
			left.AmountMinor != right.AmountMinor {
			return false
		}
	}
	return true
}

func sameMinor(left, right *int64) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	return *left == *right
}

func applyHeldPartOutcome(existing storedPaymentPartOutcome, event paymentHeldEvent,
	clearance *storedSuspenseClearance, at time.Time,
) (storedPaymentPartOutcome, bool, error) {
	if existing.State == PaymentPartStateRefused {
		return existing, false, malformed("payment part %s was refused and cannot be held in suspense",
			existing.Reference)
	}
	if existing.SuspenseReference != "" && existing.SuspenseReference != event.SuspenseReference {
		return existing, false, malformed("payment part %s already names another suspense item",
			existing.Reference)
	}
	if existing.State == PaymentPartStateAllocated || existing.State == PaymentPartStateCleared {
		return existing, false, nil
	}
	desired := existing
	desired.SuspenseReference = event.SuspenseReference
	desired.Reason = ""
	desired.UnspentCreditMinor = nil
	desired.Allocations = nil
	if clearance != nil {
		desired.State = PaymentPartStateCleared
		desired.AccountReference = clearance.AccountReference
		desired.JournalReference = clearance.JournalReference
	} else {
		desired.State = PaymentPartStateHeld
		desired.AccountReference = ""
		desired.JournalReference = ""
	}
	if desired.State == existing.State &&
		desired.SuspenseReference == existing.SuspenseReference &&
		desired.AccountReference == existing.AccountReference &&
		desired.JournalReference == existing.JournalReference &&
		desired.Reason == existing.Reason &&
		existing.UnspentCreditMinor == nil && len(existing.Allocations) == 0 {
		return existing, false, nil
	}
	desired.Revision = existing.Revision + 1
	desired.UpdatedAt = at
	return desired, true, nil
}

func applyClearedPartOutcome(existing storedPaymentPartOutcome,
	event suspenseClearedEvent, at time.Time,
) (storedPaymentPartOutcome, bool, error) {
	if existing.SuspenseReference != event.SuspenseReference {
		return existing, false, malformed("payment part %s does not name suspense item %s",
			existing.Reference, event.SuspenseReference)
	}
	if existing.State == PaymentPartStateAllocated {
		if existing.AccountReference != event.AccountReference ||
			existing.JournalReference != event.JournalReference {
			return existing, false, malformed("payment part %s is already allocated to another account",
				existing.Reference)
		}
		return existing, false, nil
	}
	if existing.State != PaymentPartStateHeld && existing.State != PaymentPartStateCleared {
		return existing, false, malformed("payment part %s is not held in suspense", existing.Reference)
	}
	if existing.State == PaymentPartStateCleared {
		if existing.AccountReference == event.AccountReference &&
			existing.JournalReference == event.JournalReference {
			return existing, false, nil
		}
		return existing, false, malformed("payment part %s was already cleared to another account",
			existing.Reference)
	}
	desired := existing
	desired.State = PaymentPartStateCleared
	desired.AccountReference = event.AccountReference
	desired.JournalReference = event.JournalReference
	desired.Revision = existing.Revision + 1
	desired.UpdatedAt = at
	return desired, true, nil
}

func applyRefusedPartOutcome(existing storedPaymentPartOutcome, reason string,
	at time.Time,
) (storedPaymentPartOutcome, bool, error) {
	reason = strings.TrimSpace(reason)
	if reason == "" {
		return existing, false, malformed("payment part refusal needs a reason")
	}
	if existing.State == PaymentPartStateRefused {
		if existing.Reason != reason {
			return existing, false, malformed("payment part %s was refused with another reason",
				existing.Reference)
		}
		return existing, false, nil
	}
	if existing.State != PaymentPartStatePending {
		return existing, false, malformed("payment part %s was already answered by the ledger",
			existing.Reference)
	}
	desired := existing
	desired.State = PaymentPartStateRefused
	desired.Reason = reason
	desired.AccountReference = ""
	desired.SuspenseReference = ""
	desired.JournalReference = ""
	desired.UnspentCreditMinor = nil
	desired.Allocations = nil
	desired.Revision = existing.Revision + 1
	desired.UpdatedAt = at
	return desired, true, nil
}

const paymentPartOutcomeColumns = `reference, payment_reference, part_number, amount_minor,
	state, account_reference, suspense_reference, journal_reference,
	unspent_credit_minor, reason, revision, updated_at`

func scanPaymentPartOutcome(scanner rowScanner) (storedPaymentPartOutcome, error) {
	var out storedPaymentPartOutcome
	var account, suspense, journal, reason *string
	err := scanner.Scan(&out.Reference, &out.PaymentReference, &out.PartNumber,
		&out.AmountMinor, &out.State, &account, &suspense, &journal,
		&out.UnspentCreditMinor, &reason, &out.Revision, &out.UpdatedAt)
	if err != nil {
		return storedPaymentPartOutcome{}, err
	}
	if account != nil {
		out.AccountReference = *account
	}
	if suspense != nil {
		out.SuspenseReference = *suspense
	}
	if journal != nil {
		out.JournalReference = *journal
	}
	if reason != nil {
		out.Reason = *reason
	}
	out.UpdatedAt = out.UpdatedAt.UTC()
	return out, nil
}

func lockPartOutcomeByReference(ctx context.Context, tx pgx.Tx, reference string,
) (storedPaymentPartOutcome, bool, error) {
	row, err := scanPaymentPartOutcome(tx.QueryRow(ctx, `SELECT `+paymentPartOutcomeColumns+`
		FROM `+paymentPartOutcomeTable+` WHERE reference = $1 FOR UPDATE`, reference))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPaymentPartOutcome{}, false, nil
	}
	if err != nil {
		return storedPaymentPartOutcome{}, false, err
	}
	return row, true, nil
}

func lockPartOutcomeBySuspense(ctx context.Context, tx pgx.Tx, suspense string,
) (storedPaymentPartOutcome, bool, error) {
	row, err := scanPaymentPartOutcome(tx.QueryRow(ctx, `SELECT `+paymentPartOutcomeColumns+`
		FROM `+paymentPartOutcomeTable+` WHERE suspense_reference = $1 FOR UPDATE`, suspense))
	if errors.Is(err, pgx.ErrNoRows) {
		return storedPaymentPartOutcome{}, false, nil
	}
	if err != nil {
		return storedPaymentPartOutcome{}, false, err
	}
	return row, true, nil
}

func loadOutcomeAllocations(ctx context.Context, db store.DBTX, payment string,
	partNumber int,
) ([]storedPaymentPartAllocation, error) {
	rows, err := db.Query(ctx, `SELECT part_number, line_number, liability_reference,
		component, amount_minor FROM `+paymentPartAllocationTable+`
		WHERE payment_reference = $1 AND part_number = $2 ORDER BY line_number`,
		payment, partNumber)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedPaymentPartAllocation, error) {
		var item storedPaymentPartAllocation
		err := row.Scan(&item.PartNumber, &item.LineNumber, &item.LiabilityReference,
			&item.Component, &item.AmountMinor)
		return item, err
	})
}

func loadPaymentPartOutcomes(ctx context.Context, db store.DBTX,
	payment string,
) ([]storedPaymentPartOutcome, error) {
	rows, err := db.Query(ctx, `SELECT `+paymentPartOutcomeColumns+`
		FROM `+paymentPartOutcomeTable+` WHERE payment_reference = $1
		ORDER BY part_number`, payment)
	if err != nil {
		return nil, err
	}
	outcomes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (storedPaymentPartOutcome, error) {
		return scanPaymentPartOutcome(row)
	})
	if err != nil || len(outcomes) == 0 {
		return outcomes, err
	}
	allocations, err := db.Query(ctx, `SELECT part_number, line_number, liability_reference,
		component, amount_minor FROM `+paymentPartAllocationTable+`
		WHERE payment_reference = $1 ORDER BY part_number, line_number`, payment)
	if err != nil {
		return nil, err
	}
	items, err := pgx.CollectRows(allocations, func(row pgx.CollectableRow) (storedPaymentPartAllocation, error) {
		var item storedPaymentPartAllocation
		err := row.Scan(&item.PartNumber, &item.LineNumber, &item.LiabilityReference,
			&item.Component, &item.AmountMinor)
		return item, err
	})
	if err != nil {
		return nil, err
	}
	byPart := make(map[int][]storedPaymentPartAllocation, len(outcomes))
	for _, item := range items {
		byPart[item.PartNumber] = append(byPart[item.PartNumber], item)
	}
	for i := range outcomes {
		outcomes[i].Allocations = byPart[outcomes[i].PartNumber]
		if outcomes[i].Allocations == nil {
			outcomes[i].Allocations = []storedPaymentPartAllocation{}
		}
	}
	return outcomes, nil
}

func pendingPartOutcome(payment string, part paymentClearPart, at time.Time) storedPaymentPartOutcome {
	return storedPaymentPartOutcome{
		Reference:        partEvidenceReference(payment, part.Number),
		PaymentReference: payment, PartNumber: part.Number,
		AmountMinor: part.AmountMinor, State: PaymentPartStatePending,
		Revision: 1, UpdatedAt: at,
	}
}

func insertPendingPartOutcome(ctx context.Context, tx pgx.Tx,
	row storedPaymentPartOutcome,
) error {
	_, err := tx.Exec(ctx, `INSERT INTO `+paymentPartOutcomeTable+`
		(reference, payment_reference, part_number, amount_minor, state, revision, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		row.Reference, row.PaymentReference, row.PartNumber, row.AmountMinor,
		row.State, row.Revision, row.UpdatedAt)
	if err != nil {
		return fmt.Errorf("insert payment part outcome %s: %w", row.Reference, err)
	}
	return nil
}

func updatePartOutcome(ctx context.Context, tx pgx.Tx,
	existing, desired storedPaymentPartOutcome,
) error {
	tag, err := tx.Exec(ctx, `UPDATE `+paymentPartOutcomeTable+`
		SET state = $3, account_reference = NULLIF($4, ''),
		    suspense_reference = COALESCE(NULLIF($5, ''), suspense_reference),
		    journal_reference = NULLIF($6, ''), unspent_credit_minor = $7,
		    reason = NULLIF($8, ''), revision = $9, updated_at = $10
		WHERE reference = $1 AND revision = $2`,
		desired.Reference, existing.Revision, desired.State, desired.AccountReference,
		desired.SuspenseReference, desired.JournalReference, desired.UnspentCreditMinor,
		desired.Reason, desired.Revision, desired.UpdatedAt)
	if err != nil {
		return fmt.Errorf("update payment part outcome %s: %w", desired.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("update payment part outcome %s: revision conflict", desired.Reference)
	}
	return nil
}

func insertOutcomeAllocations(ctx context.Context, tx pgx.Tx,
	row storedPaymentPartOutcome,
) error {
	for _, item := range row.Allocations {
		_, err := tx.Exec(ctx, `INSERT INTO `+paymentPartAllocationTable+`
			(payment_reference, part_number, line_number, liability_reference, component, amount_minor)
			VALUES ($1, $2, $3, $4, $5, $6)`,
			row.PaymentReference, row.PartNumber, item.LineNumber,
			item.LiabilityReference, item.Component, item.AmountMinor)
		if err != nil {
			return fmt.Errorf("insert payment part allocation %s/%d: %w",
				row.Reference, item.LineNumber, err)
		}
	}
	return nil
}

func loadSuspenseClearance(ctx context.Context, db store.DBTX,
	suspense string,
) (storedSuspenseClearance, bool, error) {
	var row storedSuspenseClearance
	err := db.QueryRow(ctx, `SELECT suspense_reference, account_reference,
		journal_reference, created_at FROM `+paymentSuspenseClearanceTable+`
		WHERE suspense_reference = $1`, suspense).Scan(&row.SuspenseReference,
		&row.AccountReference, &row.JournalReference, &row.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedSuspenseClearance{}, false, nil
	}
	if err != nil {
		return storedSuspenseClearance{}, false, err
	}
	return row, true, nil
}

func recordSuspenseClearance(ctx context.Context, tx pgx.Tx,
	event suspenseClearedEvent, at time.Time,
) error {
	_, err := tx.Exec(ctx, `INSERT INTO `+paymentSuspenseClearanceTable+`
		(suspense_reference, account_reference, journal_reference, created_at)
		VALUES ($1, $2, $3, $4) ON CONFLICT (suspense_reference) DO NOTHING`,
		event.SuspenseReference, event.AccountReference, event.JournalReference, at)
	if err != nil {
		return fmt.Errorf("record suspense clearance %s: %w", event.SuspenseReference, err)
	}
	row, found, err := loadSuspenseClearance(ctx, tx, event.SuspenseReference)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("record suspense clearance %s: row missing", event.SuspenseReference)
	}
	if row.AccountReference != event.AccountReference || row.JournalReference != event.JournalReference {
		return malformed("suspense item %s was cleared to another account or journal",
			event.SuspenseReference)
	}
	return nil
}

func markPaymentPartInstructionAnswered(ctx context.Context, tx pgx.Tx,
	reference, eventID string, at time.Time,
) error {
	record, found, err := lockInstruction(ctx, tx, Source, ActionPaymentCleared, reference)
	if err != nil || !found || record.State != InstructionStateSent {
		return err
	}
	return recordInstructionAnswer(ctx, tx, record, InstructionAnswer{
		EventID: eventID, Outcome: InstructionStateAnswered, Source: Source,
	}, at)
}

// PaymentOutcomeConsumer records the ledger's outcome for each cleared
// payment part. Replayed events match the stored outcome and change nothing.
type PaymentOutcomeConsumer struct {
	db        *Store
	pack      *countrypack.Pack
	clock     clock.Clock
	signer    PaymentReceiptSigner
	taxpayers PaymentReceiptTaxpayers
}

// NewPaymentOutcomeConsumer builds a consumer over the Payments store.
func NewPaymentOutcomeConsumer(db *Store, pack *countrypack.Pack, c clock.Clock,
	signer PaymentReceiptSigner, taxpayers PaymentReceiptTaxpayers,
) *PaymentOutcomeConsumer {
	return &PaymentOutcomeConsumer{
		db: db, pack: pack, clock: c, signer: signer, taxpayers: taxpayers,
	}
}

// Consume handles one Accounting outcome for a cleared payment part.
func (c *PaymentOutcomeConsumer) Consume(ctx context.Context, event delivery.Event) error {
	if !c.available() {
		return domain.ErrUnavailable
	}
	if event.Source != accountingcontract.Source {
		return malformed("unsupported ledger outcome source %q", event.Source)
	}
	action := eventAction(event)
	now := c.clock.Now().UTC()
	switch action {
	case PaymentReversedAction:
		return c.recordReversal(ctx, event, now)
	case PaymentAllocatedAction:
		return c.consumeAllocated(ctx, event, now)
	case PaymentHeldInSuspenseAction:
		return c.consumeHeld(ctx, event, now)
	case SuspenseClearedAction:
		return c.consumeSuspenseCleared(ctx, event, now)
	case PaymentReversedAction:
		return c.consumeReversed(ctx, event, now)
	default:
		return malformed("unsupported ledger outcome %q", event.Type)
	}
}

func (c *PaymentOutcomeConsumer) available() bool {
	return c != nil && c.db != nil && c.pack != nil && c.clock != nil
}

func eventAction(event delivery.Event) string {
	if event.Action != "" {
		return event.Action
	}
	action, _ := strings.CutPrefix(event.Type, accountingcontract.EventType(""))
	return action
}

func (c *PaymentOutcomeConsumer) consumeAllocated(ctx context.Context,
	event delivery.Event, now time.Time,
) error {
	data, err := decodePaymentAllocated(event, c.pack.FractionalDigits)
	if err != nil {
		return err
	}
	return c.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return c.applyAllocatedOutcome(ctx, tx, event.ID, data, now)
	})
}

func (c *PaymentOutcomeConsumer) consumeHeld(ctx context.Context,
	event delivery.Event, now time.Time,
) error {
	data, err := decodePaymentHeld(event)
	if err != nil {
		return err
	}
	return c.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return c.applyHeldOutcome(ctx, tx, event.ID, data, now)
	})
}

func (c *PaymentOutcomeConsumer) consumeSuspenseCleared(ctx context.Context,
	event delivery.Event, now time.Time,
) error {
	data, err := decodeSuspenseCleared(event)
	if err != nil {
		return err
	}
	return c.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return c.applySuspenseClearedOutcome(ctx, tx, data, now)
	})
}

func (c *PaymentOutcomeConsumer) consumeReversed(ctx context.Context,
	event delivery.Event, now time.Time,
) error {
	data, err := decodePaymentReversed(event)
	if err != nil {
		return err
	}
	at := event.Time
	if at.IsZero() {
		at = now
	}
	return c.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return c.applyReversedOutcome(ctx, tx, event.ID, data, at)
	})
}

func (c *PaymentOutcomeConsumer) issueReceipt(ctx context.Context, tx pgx.Tx,
	payment string, at time.Time,
) error {
	_, err := paymentReceiptIssuer{
		pack: c.pack, signer: c.signer, taxpayers: c.taxpayers,
	}.issueTx(ctx, tx, payment, at)
	return err
}

func (c *PaymentOutcomeConsumer) applyAllocatedOutcome(ctx context.Context, tx pgx.Tx,
	eventID string, data paymentAllocatedEvent, at time.Time,
) error {
	existing, found, err := lockPartOutcomeByReference(ctx, tx, data.PaymentReference)
	if err != nil || !found {
		return err
	}
	existing.Allocations, err = loadOutcomeAllocations(ctx, tx,
		existing.PaymentReference, existing.PartNumber)
	if err != nil {
		return err
	}
	desired, changed, err := applyAllocatedPartOutcome(existing, data, at)
	if err != nil {
		return err
	}
	if changed {
		if err := updatePartOutcome(ctx, tx, existing, desired); err != nil {
			return err
		}
		if err := insertOutcomeAllocations(ctx, tx, desired); err != nil {
			return err
		}
		if err := markPaymentPartInstructionAnswered(ctx, tx, desired.Reference, eventID, at); err != nil {
			return err
		}
	}
	return c.issueReceipt(ctx, tx, existing.PaymentReference, at)
}

func (c *PaymentOutcomeConsumer) applyHeldOutcome(ctx context.Context, tx pgx.Tx,
	eventID string, data paymentHeldEvent, at time.Time,
) error {
	existing, found, err := lockPartOutcomeByReference(ctx, tx, data.PaymentReference)
	if err != nil || !found {
		return err
	}
	clearanceRow, hasClearance, err := loadSuspenseClearance(ctx, tx, data.SuspenseReference)
	if err != nil {
		return err
	}
	var clearance *storedSuspenseClearance
	if hasClearance {
		clearance = &clearanceRow
	}
	desired, changed, err := applyHeldPartOutcome(existing, data, clearance, at)
	if err != nil {
		return err
	}
	if changed {
		if err := updatePartOutcome(ctx, tx, existing, desired); err != nil {
			return err
		}
		if err := markPaymentPartInstructionAnswered(ctx, tx, desired.Reference, eventID, at); err != nil {
			return err
		}
	}
	return c.issueReceipt(ctx, tx, existing.PaymentReference, at)
}

func (c *PaymentOutcomeConsumer) applySuspenseClearedOutcome(ctx context.Context, tx pgx.Tx,
	data suspenseClearedEvent, at time.Time,
) error {
	if err := recordSuspenseClearance(ctx, tx, data, at); err != nil {
		return err
	}
	existing, found, err := lockPartOutcomeBySuspense(ctx, tx, data.SuspenseReference)
	if err != nil || !found {
		return err
	}
	desired, changed, err := applyClearedPartOutcome(existing, data, at)
	if err != nil {
		return err
	}
	if changed {
		if err := updatePartOutcome(ctx, tx, existing, desired); err != nil {
			return err
		}
	}
	return c.issueReceipt(ctx, tx, existing.PaymentReference, at)
}

func (c *PaymentOutcomeConsumer) applyReversedOutcome(ctx context.Context, tx pgx.Tx,
	eventID string, data paymentReversedEvent, at time.Time,
) error {
	existing, found, err := lockPartOutcomeByReference(ctx, tx, data.PaymentReference)
	if err != nil {
		return err
	}
	paymentReference := data.PaymentReference
	if found {
		paymentReference = existing.PaymentReference
	}
	row, found, err := lockPaymentByReference(ctx, tx, paymentReference)
	if err != nil || !found {
		return err
	}
	if row.State == PaymentStateReversed {
		return nil
	}
	if row.State != PaymentStateCleared {
		return malformed("payment %s is not cleared and cannot be reversed", row.Reference)
	}
	before, err := paymentView(row)
	if err != nil {
		return err
	}
	reversedOn := countrypack.StatutoryDay(c.pack, at)
	if err := markPaymentReversed(ctx, tx, row, reversedOn, at); err != nil {
		return err
	}
	after := before
	after.State = PaymentStateReversed
	after.Revision = row.Revision + 1
	after.UpdatedAt = at.UTC()
	return WriteHistory(ctx, tx, audit.NewWriter(clock.NewFixedClock(at)), HistoryChange{
		Record: audit.HistoryRecord{
			Target: row.Reference, TargetKind: paymentTargetKind,
			TargetRevision: row.Revision, PreviousRevision: row.Revision - 1,
			Action: paymentReceiptReversedAction, Actor: domain.PrincipalID(Source),
			Channel: audit.ChannelService, PreviousState: before.State,
			NextState: after.State, ChangedFields: []string{paymentFieldState, paymentReceiptReversedField},
			Purpose: paymentPurpose, BasisReference: row.PackVersion,
			CorrelationReference: eventID,
		},
		Before: before, After: after,
	})
}

func markPaymentReversed(ctx context.Context, tx pgx.Tx, row storedPayment, reversedOn string,
	at time.Time,
) error {
	tag, err := tx.Exec(ctx, `UPDATE payments.payment
		SET state = $2, reversed_on = $3::date, revision = $4, updated_at = $5
		WHERE reference = $1 AND revision = $6`,
		row.Reference, PaymentStateReversed, reversedOn, row.Revision+1, at.UTC(), row.Revision)
	if err != nil {
		return fmt.Errorf("reverse payment %s: %w", row.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("reverse payment %s: revision conflict", row.Reference)
	}
	return nil
}

// PaymentAnswerHandlers binds payment part refusals to the transaction that
// records the refused instruction and its outcome.
func PaymentAnswerHandlers(c clock.Clock, pack *countrypack.Pack,
	signer PaymentReceiptSigner, taxpayers PaymentReceiptTaxpayers,
) map[string]InstructionAnswerHandler {
	return map[string]InstructionAnswerHandler{
		ActionPaymentCleared: answerPaymentRefusal(c, pack, signer, taxpayers),
	}
}

func answerPaymentRefusal(c clock.Clock, pack *countrypack.Pack,
	signer PaymentReceiptSigner, taxpayers PaymentReceiptTaxpayers,
) InstructionAnswerHandler {
	return func(ctx context.Context, tx pgx.Tx, answer InstructionAnswer) error {
		if c == nil {
			return domain.ErrUnavailable
		}
		if answer.Outcome != InstructionStateRefused {
			return nil
		}
		at := c.Now().UTC()
		existing, err := refusePaymentPart(ctx, tx, answer, at)
		if err != nil {
			return err
		}
		if pack == nil || signer == nil {
			return nil
		}
		_, err = paymentReceiptIssuer{
			pack: pack, signer: signer, taxpayers: taxpayers,
		}.issueTx(ctx, tx, existing.PaymentReference, at)
		return err
	}
}

func refusePaymentPart(ctx context.Context, tx pgx.Tx, answer InstructionAnswer,
	at time.Time,
) (storedPaymentPartOutcome, error) {
	existing, found, err := lockPartOutcomeByReference(ctx, tx, answer.Reference)
	if err != nil || !found {
		return existing, err
	}
	desired, changed, err := applyRefusedPartOutcome(existing, answer.Reason, at)
	if err != nil || !changed {
		return existing, err
	}
	if err := updatePartOutcome(ctx, tx, existing, desired); err != nil {
		return existing, err
	}
	return existing, nil
}

func paymentPartViews(row storedPayment) ([]PaymentPart, error) {
	parts := make([]PaymentPart, 0, len(row.Outcomes))
	for _, outcome := range row.Outcomes {
		view, err := paymentPartView(row, outcome)
		if err != nil {
			return nil, err
		}
		parts = append(parts, view)
	}
	return parts, nil
}

func paymentPartView(row storedPayment, outcome storedPaymentPartOutcome) (PaymentPart, error) {
	amount, err := domain.NewMoney(row.Currency, row.FractionalDigits, outcome.AmountMinor)
	if err != nil {
		return PaymentPart{}, err
	}
	allocations := make([]PaymentPartAllocation, 0, len(outcome.Allocations))
	for _, item := range outcome.Allocations {
		money, err := domain.NewMoney(row.Currency, row.FractionalDigits, item.AmountMinor)
		if err != nil {
			return PaymentPart{}, err
		}
		allocations = append(allocations, PaymentPartAllocation{
			LiabilityReference: item.LiabilityReference, Component: item.Component,
			Amount: money.String(),
		})
	}
	unspent := ""
	if outcome.UnspentCreditMinor != nil {
		money, err := domain.NewMoney(row.Currency, row.FractionalDigits, *outcome.UnspentCreditMinor)
		if err != nil {
			return PaymentPart{}, err
		}
		unspent = money.String()
	}
	return PaymentPart{
		Reference: outcome.Reference, PartNumber: outcome.PartNumber,
		Amount: amount.String(), State: outcome.State,
		AccountReference:  outcome.AccountReference,
		SuspenseReference: outcome.SuspenseReference,
		Allocations:       allocations, UnspentCredit: unspent,
		JournalReference: outcome.JournalReference, Reason: outcome.Reason,
	}, nil
}

// Reversals refer to the original part, including when delivery precedes
// its allocation event. Only the first delivery advances the revision.
func (c *PaymentOutcomeConsumer) recordReversal(ctx context.Context, event delivery.Event, now time.Time) error {
	var data struct {
		domain.PayloadSchema
		PaymentReference string `json:"payment_reference"`
		JournalReference string `json:"journal_reference"`
	}
	if err := json.Unmarshal(event.Data, &data); err != nil {
		return malformed("invalid payment reversal payload")
	}
	if err := checkAnswerSchema(data.SchemaID, data.SchemaVersion, "PaymentReversed"); err != nil {
		return err
	}
	if strings.TrimSpace(data.PaymentReference) == "" || data.PaymentReference != event.Subject ||
		strings.TrimSpace(data.JournalReference) == "" {
		return malformed("incomplete payment reversal")
	}
	return c.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE payments.payment_part_outcome
			SET reversal_journal=$2, updated_at=$3, revision=revision+1
			WHERE reference=$1 AND reversal_journal IS NULL`, data.PaymentReference, data.JournalReference, now)
		return err
	})
}
