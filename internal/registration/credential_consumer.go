package registration

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// CredentialConsumer signs and stores one W3C Verifiable Credential 2.0 for
// each completed registration or activated tax type delivered from the outbox.
// Deliveries are deduplicated by the durable receiver and by the issuance key.
type CredentialConsumer struct {
	store    *store.Store
	clock    clock.Clock
	signer   *credential.Signer
	receiver *delivery.LocalReceiver
}

// NewCredentialConsumer builds the local credential issuance consumer. A nil
// clock defaults to real time; a nil signer makes Receive fail cleanly.
func NewCredentialConsumer(st *store.Store, c clock.Clock, signer *credential.Signer) *CredentialConsumer {
	if c == nil {
		c = clock.RealClock{}
	}
	consumer := &CredentialConsumer{store: st, clock: c, signer: signer}
	consumer.receiver = delivery.NewLocalReceiver(st, c,
		delivery.WithReceiverName(outbox.DestinationCredentials),
		delivery.WithApply(consumer.apply),
	)
	return consumer
}

// Receive validates one completion or activation event and applies it at most
// once for the credentials destination.
func (c *CredentialConsumer) Receive(ctx context.Context, destination string, event outbox.Event) error {
	if c == nil || c.receiver == nil {
		return fmt.Errorf("credential consumer unavailable")
	}
	if destination != "" && destination != outbox.DestinationCredentials {
		return fmt.Errorf("credential consumer received delivery for destination %q", destination)
	}
	if _, _, err := credentialEventAction(event); err != nil {
		return err
	}
	return c.receiver.Receive(ctx, outbox.DestinationCredentials, event)
}

func credentialEventAction(event outbox.Event) (string, string, error) {
	action := event.Data.Action
	kind := ""
	switch action {
	case ActionCompleted:
		kind = credential.KindRegistration
	case ActionTypeRegistrationActivated:
		kind = credential.KindTaxType
	default:
		return "", "", fmt.Errorf("credential consumer: unsupported event action %q", action)
	}
	if event.ID == "" || event.Time.IsZero() {
		return "", "", fmt.Errorf("credential consumer: event missing identity")
	}
	if event.Type != outbox.EventType(action) {
		return "", "", fmt.Errorf("credential consumer: event %s has unexpected type %q", event.ID, event.Type)
	}
	target := strings.TrimSpace(event.Data.Target)
	if target == "" {
		target = strings.TrimSpace(event.Subject)
	}
	if target == "" {
		return "", "", fmt.Errorf("credential consumer: event %s missing target", event.ID)
	}
	return kind, target, nil
}

func (c *CredentialConsumer) apply(ctx context.Context, tx pgx.Tx, _ string, event outbox.Event) error {
	kind, target, err := credentialEventAction(event)
	if err != nil {
		return err
	}
	if c.signer == nil {
		return fmt.Errorf("credential consumer: signer unavailable")
	}
	source, ok, err := loadCredentialSource(ctx, tx, kind, target)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	input := credential.IssueInput{
		IssuanceKey:           kind + ":" + event.ID,
		Kind:                  kind,
		Taxpayer:              source.taxpayer,
		TIN:                   source.tin,
		TaxType:               source.taxType,
		RegistrationReference: target,
		EffectiveDate:         source.effectiveDate,
		IssuedAt:              event.Time.UTC(),
	}
	signed, err := c.signer.Sign(input)
	if err != nil {
		return err
	}
	_, err = credential.IssueSigned(ctx, tx, credential.SignedIssueRequest{
		IssuanceKey:           input.IssuanceKey,
		Taxpayer:              input.Taxpayer,
		TaxType:               input.TaxType,
		Kind:                  input.Kind,
		RegistrationReference: input.RegistrationReference,
		EffectiveDate:         input.EffectiveDate,
		KeyID:                 c.signer.KeyID(),
		Signed:                signed,
		IssuedAt:              input.IssuedAt,
	}, c.clock.Now().UTC())
	return err
}

type credentialSource struct {
	taxpayer      string
	tin           string
	taxType       string
	effectiveDate string
}

func loadCredentialSource(ctx context.Context, tx pgx.Tx, kind, target string) (credentialSource, bool, error) {
	if kind == credential.KindTaxType {
		return loadTaxTypeCredentialSource(ctx, tx, target)
	}
	return loadRegistrationCredentialSource(ctx, tx, target)
}

func loadRegistrationCredentialSource(ctx context.Context, tx pgx.Tx, application string) (credentialSource, bool, error) {
	var source credentialSource
	err := tx.QueryRow(ctx,
		`SELECT COALESCE(a.taxpayer_ref, ''), COALESCE(t.tin, ''),
		        COALESCE(to_char(t.registered_on, 'YYYY-MM-DD'), '')
		 FROM party_application a
		 LEFT JOIN taxpayer t ON t.reference = a.taxpayer_ref
		 WHERE a.reference = $1`, application,
	).Scan(&source.taxpayer, &source.tin, &source.effectiveDate)
	if errors.Is(err, pgx.ErrNoRows) {
		return credentialSource{}, false, fmt.Errorf("credential consumer: application %q not found", application)
	}
	if err != nil {
		return credentialSource{}, false, fmt.Errorf("credential consumer: load application: %w", err)
	}
	if strings.TrimSpace(source.taxpayer) == "" {
		return credentialSource{}, false, nil
	}
	if strings.TrimSpace(source.tin) == "" || strings.TrimSpace(source.effectiveDate) == "" {
		return credentialSource{}, false, fmt.Errorf("credential consumer: taxpayer %q incomplete", source.taxpayer)
	}
	return source, true, nil
}

func loadTaxTypeCredentialSource(ctx context.Context, tx pgx.Tx, registration string) (credentialSource, bool, error) {
	var source credentialSource
	err := tx.QueryRow(ctx,
		`SELECT r.taxpayer, r.type, COALESCE(to_char(r.effective_start, 'YYYY-MM-DD'), ''), t.tin
		 FROM type_registration r
		 JOIN taxpayer t ON t.reference = r.taxpayer
		 WHERE r.reference = $1`, registration,
	).Scan(&source.taxpayer, &source.taxType, &source.effectiveDate, &source.tin)
	if errors.Is(err, pgx.ErrNoRows) {
		return credentialSource{}, false, fmt.Errorf("credential consumer: type registration %q not found", registration)
	}
	if err != nil {
		return credentialSource{}, false, fmt.Errorf("credential consumer: load type registration: %w", err)
	}
	if strings.TrimSpace(source.effectiveDate) == "" || strings.TrimSpace(source.tin) == "" {
		return credentialSource{}, false, fmt.Errorf("credential consumer: type registration %q incomplete", registration)
	}
	return source, true, nil
}
