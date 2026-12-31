package payments

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Accounting's liability settlement changed event and payload schema.
const (
	LiabilitySettlementChangedAction    = "liability_settlement_changed"
	LiabilitySettlementChangedSchema    = "LiabilitySettlementChanged"
	LiabilitySettlementChangedEventType = "io.civiclevy.accounting." + LiabilitySettlementChangedAction
)

const (
	liabilitySettlementOpen        = "open"
	liabilitySettlementPartSettled = "part_settled"
	liabilitySettlementSettled     = "settled"
	liabilitySettlementVoid        = "void"
)

var (
	liabilityOrigins = map[string]struct{}{
		"return": {}, "deemed": {}, "plan": {}, "plan_acceleration": {}, "penalty": {}, "fee": {},
	}
	liabilitySettlements = map[string]struct{}{
		liabilitySettlementOpen: {}, liabilitySettlementPartSettled: {},
		liabilitySettlementSettled: {}, liabilitySettlementVoid: {},
	}
)

// LiabilityFact is one liability's published open state at an account
// revision: its account, registration and tax type, the period it covers and
// when it is due, the open amount by component, and whether it is settled.
type LiabilityFact struct {
	domain.PayloadSchema
	LiabilityReference    string            `json:"liability_reference"`
	AccountReference      string            `json:"account_reference"`
	RegistrationReference string            `json:"registration_reference"`
	TaxType               string            `json:"tax_type"`
	Currency              string            `json:"currency"`
	Origin                string            `json:"origin"`
	PeriodStart           string            `json:"period_start"`
	PeriodEnd             string            `json:"period_end"`
	DueDate               string            `json:"due_date"`
	Settlement            string            `json:"settlement"`
	OpenByComponent       map[string]string `json:"open_by_component"`
	Revision              int               `json:"revision"`
}

// ParseLiabilityFact decodes and validates one liability settlement payload,
// checking amounts at the pack's fractional scale.
func ParseLiabilityFact(data []byte, scale int) (LiabilityFact, error) {
	var fact LiabilityFact
	if err := json.Unmarshal(data, &fact); err != nil {
		return LiabilityFact{}, malformed("decode liability settlement: %v", err)
	}
	if err := fact.CheckSchema(LiabilitySettlementChangedSchema); err != nil {
		return LiabilityFact{}, fmt.Errorf("%w: liability settlement schema %q version %d",
			err, fact.SchemaID, fact.SchemaVersion)
	}
	if fact.SchemaID == "" || fact.SchemaVersion == 0 {
		return LiabilityFact{}, malformed("liability settlement is missing its schema marker")
	}
	if err := fact.validate(scale); err != nil {
		return LiabilityFact{}, err
	}
	return fact, nil
}

func (f LiabilityFact) validate(scale int) error {
	if err := f.validateReferences(); err != nil {
		return err
	}
	if _, ok := liabilityOrigins[f.Origin]; !ok {
		return malformed("liability settlement has unknown origin %q", f.Origin)
	}
	if _, ok := liabilitySettlements[f.Settlement]; !ok {
		return malformed("liability settlement has unknown settlement %q", f.Settlement)
	}
	if f.Revision < 0 {
		return malformed("liability settlement has negative revision %d", f.Revision)
	}
	if err := validateLiabilityDates(f); err != nil {
		return err
	}
	return f.validateOpenByComponent(scale)
}

func (f LiabilityFact) validateReferences() error {
	required := []struct{ name, value string }{
		{"liability_reference", f.LiabilityReference},
		{accountReferenceField, f.AccountReference},
		{"registration_reference", f.RegistrationReference},
		{"tax_type", f.TaxType},
		{"currency", f.Currency},
	}
	for _, field := range required {
		if strings.TrimSpace(field.value) == "" {
			return malformed("liability settlement is missing %s", field.name)
		}
	}
	return nil
}

func validateLiabilityDates(f LiabilityFact) error {
	dates := []struct{ name, value string }{
		{"period_start", f.PeriodStart},
		{"period_end", f.PeriodEnd},
		{"due_date", f.DueDate},
	}
	for _, field := range dates {
		if !validLiabilityDay(field.value) {
			return malformed("liability settlement has invalid %s %q", field.name, field.value)
		}
	}
	return nil
}

func validLiabilityDay(value string) bool {
	parsed, err := time.Parse(time.DateOnly, value)
	return err == nil && parsed.Format(time.DateOnly) == value
}

func (f LiabilityFact) validateOpenByComponent(scale int) error {
	if f.OpenByComponent == nil {
		return malformed("liability settlement is missing open_by_component")
	}
	for component, amount := range f.OpenByComponent {
		if strings.TrimSpace(component) == "" {
			return malformed("liability settlement has a blank component")
		}
		if _, _, err := domain.ParseMoneyInput(amount, scale); err != nil {
			return malformed("liability settlement component %q amount %q: %v", component, amount, err)
		}
	}
	return nil
}

func malformed(format string, args ...any) error {
	return fmt.Errorf("%w: %s", domain.ErrMalformedPayload, fmt.Sprintf(format, args...))
}

// LiabilityFactReceiver stores Accounting's liability settlement events in
// payments.liability_fact and keeps one payment order for each open liability.
// An event replaces a fact and its order only when its account revision is
// higher, so redelivery and out-of-order delivery leave the latest reported
// state in place.
type LiabilityFactReceiver struct {
	db    *Store
	pack  *countrypack.Pack
	clock clock.Clock
}

// NewLiabilityFactReceiver builds a receiver that validates open amounts at
// the pack's fractional scale and issues payment orders from the pack's
// reference settings.
func NewLiabilityFactReceiver(db *Store, pack *countrypack.Pack, c clock.Clock) *LiabilityFactReceiver {
	return &LiabilityFactReceiver{db: db, pack: pack, clock: c}
}

// Receive validates and stores one liability_settlement_changed payload.
func (r *LiabilityFactReceiver) Receive(ctx context.Context, data json.RawMessage) error {
	if r == nil || r.db == nil || r.pack == nil || r.clock == nil {
		return domain.ErrUnavailable
	}
	fact, err := ParseLiabilityFact(data, r.pack.FractionalDigits)
	if err != nil {
		return err
	}
	return r.apply(ctx, fact)
}

const upsertLiabilityFactSQL = `
	INSERT INTO payments.liability_fact (
		liability_reference, account_reference, registration_reference, tax_type,
		currency, origin, period_start, period_end, due_date, settlement,
		open_by_component, revision
	) VALUES ($1, $2, $3, $4, $5, $6, $7::date, $8::date, $9::date, $10, $11::jsonb, $12)
	ON CONFLICT (liability_reference) DO UPDATE SET
		account_reference = EXCLUDED.account_reference,
		registration_reference = EXCLUDED.registration_reference,
		tax_type = EXCLUDED.tax_type,
		currency = EXCLUDED.currency,
		origin = EXCLUDED.origin,
		period_start = EXCLUDED.period_start,
		period_end = EXCLUDED.period_end,
		due_date = EXCLUDED.due_date,
		settlement = EXCLUDED.settlement,
		open_by_component = EXCLUDED.open_by_component,
		revision = EXCLUDED.revision
	WHERE EXCLUDED.revision > payments.liability_fact.revision`

func (r *LiabilityFactReceiver) apply(ctx context.Context, fact LiabilityFact) error {
	now := r.clock.Now().UTC()
	return r.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return applyLiabilityFactTx(ctx, tx, r.pack, fact, now)
	})
}

func applyLiabilityFactTx(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	fact LiabilityFact, at time.Time,
) error {
	open, err := encodeOpenComponents(fact.LiabilityReference, fact.OpenByComponent)
	if err != nil {
		return err
	}
	applied, err := upsertLiabilityFact(ctx, tx, fact, open)
	if err != nil || !applied {
		return err
	}
	if err := syncPlanInstalmentSettlement(ctx, tx, pack, fact, at); err != nil {
		return err
	}
	if fact.Settlement == liabilitySettlementSettled && fact.Origin == "plan" {
		if err := reducePlansForSetOff(ctx, tx, at, []string{fact.LiabilityReference}); err != nil {
			return err
		}
	}
	return syncPaymentOrder(ctx, tx, pack, fact, at)
}

func upsertLiabilityFact(ctx context.Context, tx pgx.Tx, fact LiabilityFact, open []byte) (bool, error) {
	tag, err := tx.Exec(ctx, upsertLiabilityFactSQL,
		fact.LiabilityReference, fact.AccountReference, fact.RegistrationReference,
		fact.TaxType, fact.Currency, fact.Origin, fact.PeriodStart, fact.PeriodEnd,
		fact.DueDate, fact.Settlement, string(open), fact.Revision)
	if err != nil {
		return false, fmt.Errorf("store liability fact %s: %w", fact.LiabilityReference, err)
	}
	return tag.RowsAffected() > 0, nil
}
