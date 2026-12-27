package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Enforcement events consumed by Accounting.
const (
	ReliefHoldPlacedType = "io.civiclevy.enforcement.relief_hold_placed"
	ReliefHoldLiftedType = "io.civiclevy.enforcement.relief_hold_lifted"
	enforcementSource    = "urn:civiclevy:enforcement"
	reliefKind           = "relief"
)

// ReliefHoldEvent is the common v1 body for a placement or lift.
type ReliefHoldEvent struct {
	SchemaID              string    `json:"schema_id"`
	SchemaVersion         int       `json:"schema_version"`
	HoldReference         string    `json:"hold_reference"`
	RegistrationReference string    `json:"registration_reference,omitempty"`
	TaxpayerReference     string    `json:"taxpayer_reference,omitempty"`
	TaxType               string    `json:"tax_type,omitempty"`
	EffectiveAt           time.Time `json:"effective_at"`
}

func (r *ReliefHoldEvent) decode(event delivery.Event) error {
	if event.Source != enforcementSource {
		return ErrSourceNotAuthorised
	}
	var schema string
	switch event.Type {
	case ReliefHoldPlacedType:
		schema = "ReliefHoldPlaced"
	case ReliefHoldLiftedType:
		schema = "ReliefHoldLifted"
	default:
		return domain.ErrMalformedPayload
	}
	if event.ID == "" || json.Unmarshal(event.Data, r) != nil || r.SchemaID == "" {
		return domain.ErrMalformedPayload
	}
	marker := domain.PayloadSchema{SchemaID: r.SchemaID, SchemaVersion: r.SchemaVersion}
	if err := marker.CheckSchema(schema); err != nil {
		return err
	}
	_, offset := r.EffectiveAt.Zone()
	if strings.TrimSpace(r.HoldReference) == "" || r.EffectiveAt.IsZero() || offset != 0 || !r.validScope(event.Data) {
		return domain.ErrMalformedPayload
	}
	return nil
}

func (r ReliefHoldEvent) validScope(raw []byte) bool {
	// Optional scope fields must be omitted when absent. Decoding a JSON
	// null into a string would otherwise make it look omitted.
	var fields map[string]*json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for _, name := range []string{"registration_reference", "taxpayer_reference", "tax_type"} {
		if field, present := fields[name]; present && field == nil {
			return false
		}
	}
	if r.RegistrationReference != "" {
		return strings.TrimSpace(r.RegistrationReference) != "" && r.TaxpayerReference == "" && r.TaxType == ""
	}
	return strings.TrimSpace(r.TaxpayerReference) != "" && strings.TrimSpace(r.TaxType) != ""
}

// ReceiveRelief claims the event with the transition so a retry after a lift
// cannot reapply the original open-ended placement.
func (h Holds) ReceiveRelief(ctx context.Context, event delivery.Event) error {
	var r ReliefHoldEvent
	if err := r.decode(event); err != nil {
		return err
	}
	if h.Store == nil || h.Pack == nil || h.Clock == nil {
		return domain.ErrUnavailable
	}
	return h.Store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, "INSERT INTO inbox_event (event_id) VALUES ($1) ON CONFLICT DO NOTHING", event.Source+":"+event.ID)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		account, err := r.account(ctx, tx, h.Pack.Currency)
		if err != nil {
			return err
		}
		at := h.Clock.Now()
		if event.Type == ReliefHoldPlacedType {
			_, err = placeHold(ctx, tx, h.Pack, HoldPlacement{
				Source: event.Source, Reference: r.HoldReference, Kind: reliefKind,
				Account: account.Reference, EffectiveFrom: r.EffectiveAt,
			}, at)
			return err
		}
		row, err := findHold(ctx, tx, h.Pack, event.Source, r.HoldReference)
		if err != nil {
			return err
		}
		if row.AccountID != account.ID || row.Kind != reliefKind {
			return domain.ErrMalformedPayload
		}
		_, err = row.lift(ctx, tx, h.Pack, r.EffectiveAt, event.Source, r.HoldReference, at)
		return err
	})
}

// Both wire scopes must resolve to a single account. Leave an early delivery
// unclaimed until registration activation or the first posting opens it.
func (r ReliefHoldEvent) account(ctx context.Context, tx pgx.Tx, currency string) (TaxpayerAccount, error) {
	rows, err := tx.Query(ctx, `SELECT id, account_reference, revision FROM taxpayer_account
		WHERE currency=$1 AND (registration_reference=$2 OR (taxpayer_reference=$3 AND tax_type=$4))
		LIMIT 2`, currency, r.RegistrationReference, r.TaxpayerReference, r.TaxType)
	if err != nil {
		return TaxpayerAccount{}, err
	}
	account, err := pgx.CollectExactlyOneRow(rows, pgx.RowToStructByPos[TaxpayerAccount])
	if errors.Is(err, pgx.ErrNoRows) {
		return TaxpayerAccount{}, domain.ErrNotFound
	}
	return account, err
}
