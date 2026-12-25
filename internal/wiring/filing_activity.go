package wiring

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const returnSubmittedSchema = "ReturnSubmitted"

// registerNoticeAndFilingDestinations registers the registry's notice receiver
// and, when real Filing is selected, its return activity consumer.
func registerNoticeAndFilingDestinations(registry *delivery.Registry, st *store.Store,
	c clock.Clock, pack *countrypack.Pack, filingStore *store.Store,
) error {
	if err := registry.Register(ownerNoticeDestination(st, c, pack)); err != nil {
		return fmt.Errorf("configure owner notices: %w", err)
	}
	if filingStore == nil {
		return nil
	}
	if err := registry.Register(filingActivityDestination(st, c, pack)); err != nil {
		return fmt.Errorf("configure filing activity: %w", err)
	}
	return nil
}

// filingActivityDestination registers the registry's consumer of accepted
// Filing returns. Only real Filing publishes return_submitted, so the
// destination is wired only when the Filing store is selected.
func filingActivityDestination(st *store.Store, c clock.Clock,
	pack *countrypack.Pack,
) delivery.Destination {
	consumer := registration.NewFilingActivityConsumer(st, c, pack)
	return delivery.Destination{
		ID: registration.FilingActivityDestination,
		Subscriptions: []delivery.Subscription{{
			Source:    filing.SourceName,
			EventType: filing.EventType(filing.ActionReturnSubmitted),
		}},
		Grant: auth.Principal{Fields: []string{"*"}},
		EventSender: delivery.EventSenderFunc(
			func(ctx context.Context, destination string, event delivery.Event) error {
				activity, err := decodeFilingReturnActivity(event)
				if err != nil {
					return err
				}
				return consumer.Receive(ctx, destination, activity)
			},
		),
	}
}

type returnSubmittedWire struct {
	SchemaID              string    `json:"schema_id"`
	SchemaVersion         int       `json:"schema_version"`
	Return                string    `json:"return"`
	Version               int       `json:"version"`
	Kind                  string    `json:"kind"`
	Channel               string    `json:"channel"`
	FiledAt               time.Time `json:"filed_at"`
	FiledOn               string    `json:"filed_on"`
	Digest                string    `json:"digest"`
	Nil                   *bool     `json:"nil"`
	TaxpayerReference     string    `json:"taxpayer_reference"`
	RegistrationReference string    `json:"registration_reference"`
}

func decodeFilingReturnActivity(event delivery.Event) (registration.FilingActivityEvent, error) {
	if event.Source != filing.Source || event.Type != filing.EventType(filing.ActionReturnSubmitted) {
		return registration.FilingActivityEvent{}, fmt.Errorf(
			"%w: unsupported filing activity event %q from %q",
			domain.ErrMalformedPayload, event.Type, event.Source)
	}
	var payload returnSubmittedWire
	if err := json.Unmarshal(event.Data, &payload); err != nil {
		return registration.FilingActivityEvent{}, fmt.Errorf(
			"%w: decode return_submitted payload: %w", domain.ErrMalformedPayload, err)
	}
	if err := validateReturnSubmitted(payload); err != nil {
		return registration.FilingActivityEvent{}, err
	}
	return registration.FilingActivityEvent{
		EventID:               event.ID,
		TaxpayerReference:     payload.TaxpayerReference,
		RegistrationReference: payload.RegistrationReference,
		ReturnReference:       payload.Return,
		Version:               payload.Version,
		Nil:                   *payload.Nil,
		FiledOn:               payload.FiledOn,
		FiledAt:               payload.FiledAt.UTC(),
	}, nil
}

func validateReturnSubmitted(p returnSubmittedWire) error {
	if p.SchemaID != returnSubmittedSchema || p.SchemaVersion != 1 {
		return fmt.Errorf("%w: schema %q version %d",
			domain.ErrMalformedPayload, p.SchemaID, p.SchemaVersion)
	}
	if !validReturnKind(p.Kind) {
		return fmt.Errorf("%w: unknown return kind %q", domain.ErrMalformedPayload, p.Kind)
	}
	if p.Return == "" || p.Version < 1 || p.Channel == "" || p.FiledAt.IsZero() ||
		p.Nil == nil || p.TaxpayerReference == "" || p.RegistrationReference == "" {
		return fmt.Errorf("%w: incomplete return_submitted payload", domain.ErrMalformedPayload)
	}
	if !registration.ValidDay(p.FiledOn) {
		return fmt.Errorf("%w: invalid filed_on %q", domain.ErrMalformedPayload, p.FiledOn)
	}
	if !validReturnDigest(p.Digest) {
		return fmt.Errorf("%w: invalid digest %q", domain.ErrMalformedPayload, p.Digest)
	}
	return nil
}

func validReturnKind(kind string) bool {
	switch kind {
	case "original", "taxpayer_amendment", "officer_revision",
		"auto_correction", "deemed", "copy":
		return true
	default:
		return false
	}
}

func validReturnDigest(digest string) bool {
	if len(digest) != 64 || strings.ToLower(digest) != digest {
		return false
	}
	_, err := hex.DecodeString(digest)
	return err == nil
}
