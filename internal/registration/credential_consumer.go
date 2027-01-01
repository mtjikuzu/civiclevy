package registration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// CredentialConsumer signs registration credentials, replacements and
// closure documents from committed registry events.
// Deliveries are deduplicated by the durable receiver and by the issuance key.
type CredentialConsumer struct {
	store    *store.Store
	clock    clock.Clock
	signer   *credential.Signer
	pack     *countrypack.Pack
	receiver *delivery.LocalReceiver
}

// NewCredentialConsumer builds the local credential issuance consumer. A nil
// clock defaults to real time; a nil signer makes Receive fail cleanly.
func NewCredentialConsumer(st *store.Store, c clock.Clock, signer *credential.Signer, packs ...*countrypack.Pack) *CredentialConsumer {
	if c == nil {
		c = clock.RealClock{}
	}
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	consumer := &CredentialConsumer{store: st, clock: c, signer: signer, pack: pack}
	consumer.receiver = delivery.NewLocalReceiver(st, c,
		delivery.WithReceiverName(outbox.DestinationCredentials),
		delivery.WithApply(consumer.apply),
	)
	return consumer
}

// Receive validates one credential event and applies it at most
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
	data, err := event.CanonicalData()
	if err != nil {
		return err
	}
	event.Data = data
	return c.receiver.Receive(ctx, outbox.DestinationCredentials, event)
}

func credentialEventAction(event outbox.Event) (string, string, error) {
	action := event.Data.Action
	kind := ""
	switch action {
	case ActionCompleted:
		kind = credential.KindRegistration
	case outbox.ActionDeregistrationNotice, outbox.ActionDeregistrationCertificate:
		kind = action
	case outbox.ActionCertificateReplacement:
		kind = outbox.ActionCertificateReplacement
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
	ctx = auth.WithPrincipal(ctx, auth.Principal{ID: "credential-service", Roles: []auth.Role{auth.RoleService}})
	ctx = audit.WithOrigin(ctx, "credential_consumer")
	ctx = api.WithRequestID(ctx, event.ID)
	kind, target, err := credentialEventAction(event)
	if err != nil {
		return err
	}
	if c.signer == nil {
		return fmt.Errorf("credential consumer: signer unavailable")
	}
	switch kind {
	case outbox.ActionCertificateReplacement:
		return c.replace(ctx, tx, event)
	case credential.KindNotice, credential.KindDeregistration:
		return c.closure(ctx, tx, event)
	}
	source, ok, err := loadCredentialSource(ctx, tx, kind, target)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	status, _, _, err := loadTaxpayerStatusState(ctx, tx, source.taxpayer, true)
	if err != nil || isTerminalTaxpayerStatus(status) {
		return err
	}
	return c.issue(ctx, tx, credential.IssueInput{
		IssuanceKey:           kind + ":" + event.ID,
		Kind:                  kind,
		Taxpayer:              source.taxpayer,
		TIN:                   source.tin,
		TaxType:               source.taxType,
		RegistrationReference: target,
		EffectiveDate:         source.effectiveDate,
		IssuedAt:              event.Time.UTC(),
	})
}

func (c *CredentialConsumer) issue(ctx context.Context, tx pgx.Tx, input credential.IssueInput) error {
	_, err := signAndStore(ctx, tx, c.signer, input, c.clock.Now().UTC())
	return err
}
func signAndStore(ctx context.Context, tx pgx.Tx, signer *credential.Signer, input credential.IssueInput, now time.Time) (credential.SignedRecord, error) {
	var index int64
	if err := tx.QueryRow(ctx, `SELECT nextval('credential_status_index')`).Scan(&index); err != nil {
		return credential.SignedRecord{}, err
	}
	input.StatusIndex = &index
	signed, err := signer.Sign(input)
	if err != nil {
		return credential.SignedRecord{}, err
	}
	return credential.IssueSigned(ctx, tx, credential.SignedIssueRequest{
		IssuanceKey:           input.IssuanceKey,
		Taxpayer:              input.Taxpayer,
		TaxType:               input.TaxType,
		Kind:                  input.Kind,
		RegistrationReference: input.RegistrationReference,
		EffectiveDate:         input.EffectiveDate,
		KeyID:                 signer.KeyID(),
		Signed:                signed,
		IssuedAt:              input.IssuedAt,
	}, now)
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
	var purpose string
	err := tx.QueryRow(ctx,
		`SELECT COALESCE(a.taxpayer_ref, ''), COALESCE(t.tin, ''),
		        COALESCE(to_char(t.registered_on, 'YYYY-MM-DD'), ''), a.purpose
		 FROM party_application a
		 LEFT JOIN taxpayer t ON t.reference = a.taxpayer_ref
		 WHERE a.reference = $1`, application,
	).Scan(&source.taxpayer, &source.tin, &source.effectiveDate, &purpose)
	if errors.Is(err, pgx.ErrNoRows) {
		return credentialSource{}, false, fmt.Errorf("credential consumer: application %q not found", application)
	}
	if err != nil {
		return credentialSource{}, false, fmt.Errorf("credential consumer: load application: %w", err)
	}
	// An amendment completes a profile change, not a registration. Its
	// certificate replacement event owns reissuing the registration credential.
	if purpose == PurposeProfileAmendment {
		return credentialSource{}, false, nil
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
	// Terminal decisions lock the taxpayer before closing its registrations.
	// Re-read the registration after any wait so a late event sees closure.
	if err := lockRegistrationTaxpayer(ctx, tx, registration); err != nil {
		return credentialSource{}, false, err
	}
	var source credentialSource
	var state string
	err := tx.QueryRow(ctx,
		`SELECT r.state, r.taxpayer, r.type, COALESCE(to_char(r.effective_start, 'YYYY-MM-DD'), ''), t.tin
		 FROM type_registration r
		 JOIN taxpayer t ON t.reference = r.taxpayer
		 WHERE r.reference = $1 FOR UPDATE OF r`, registration,
	).Scan(&state, &source.taxpayer, &source.taxType, &source.effectiveDate, &source.tin)
	if errors.Is(err, pgx.ErrNoRows) {
		return credentialSource{}, false, fmt.Errorf("credential consumer: type registration %q not found", registration)
	}
	if err != nil {
		return credentialSource{}, false, fmt.Errorf("credential consumer: load type registration: %w", err)
	}
	if state == TypeRegistrationStateClosed {
		return credentialSource{}, false, nil
	}
	if strings.TrimSpace(source.effectiveDate) == "" || strings.TrimSpace(source.tin) == "" {
		return credentialSource{}, false, fmt.Errorf("credential consumer: type registration %q incomplete", registration)
	}
	return source, true, nil
}

func (c *CredentialConsumer) closure(ctx context.Context, tx pgx.Tx, event outbox.Event) error {
	data := event.Data
	// Resolve the subject from the case, including notices queued before
	// status lists were enabled. Never use the delivery recipient as the subject.
	var taxpayer, tin string
	err := tx.QueryRow(ctx, `SELECT t.reference,t.tin FROM taxpayer t
 WHERE t.reference = (
  SELECT taxpayer FROM taxpayer_status_request WHERE reference=$1 AND $2=''
  UNION ALL
  SELECT r.taxpayer FROM type_registration_status_request q
  JOIN type_registration r ON r.reference=q.registration
  WHERE q.reference=$1 AND q.registration=$2
 )`, data.CaseReference, data.RegistrationReference).Scan(&taxpayer, &tin)
	if err != nil {
		return err
	}
	return c.issue(ctx, tx, credential.IssueInput{
		IssuanceKey: data.Action + ":" + event.ID, Kind: data.Action,
		Taxpayer: taxpayer, TIN: tin, TaxType: data.TaxType, RegistrationReference: data.CaseReference,
		Reason: data.Reason, EffectiveDate: data.EffectiveDate, IssuedAt: event.Time.UTC(),
	})
}

func (c *CredentialConsumer) replace(ctx context.Context, tx pgx.Tx, event outbox.Event) error {
	data := event.Data
	taxpayer := data.TaxpayerReference
	registration := data.RegistrationReference
	if registration != "" {
		source, ok, err := loadTaxTypeCredentialSource(ctx, tx, registration)
		if err != nil || !ok {
			return err
		}
		taxpayer = source.taxpayer
	}
	status, _, _, err := loadTaxpayerStatusState(ctx, tx, taxpayer, true)
	if err != nil || isTerminalTaxpayerStatus(status) {
		return err
	}
	date := data.EffectiveDate
	if date == "" {
		date = localDay(c.pack, event.Time)
	}
	inputs, err := credential.SupersedeTx(ctx, tx, taxpayer, registration, date, c.clock.Now())
	if err != nil {
		return err
	}
	return c.issueReplacements(ctx, tx, event, inputs, date)
}

func (c *CredentialConsumer) issueReplacements(ctx context.Context, tx pgx.Tx, event outbox.Event, inputs []credential.IssueInput, date string) error {
	for _, input := range inputs {
		if input.Kind == credential.KindRegistration {
			address, err := replacementAddress(ctx, tx, event.Data.Target, input.Taxpayer)
			if err != nil {
				return err
			}
			input.PhysicalAddress = address
		}
		input.IssuanceKey = event.ID + ":" + input.RegistrationReference
		input.IssuedAt = event.Time.UTC()
		if event.Data.RegistrationReference != "" {
			input.EffectiveDate = date
		}
		if err := c.issue(ctx, tx, input); err != nil {
			return err
		}
	}
	return nil
}
