package registration

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// NoticeDestination identifies the durable owner notice receiver.
const NoticeDestination = "owner_notices"

const (
	letterChannel    = "letter"
	portalChannel    = "portal"
	noticeFieldStart = "period_start"
	noticeFieldEnd   = "period_end"
)

const addressPostalUse = "postal"

const noticeReferenceField = "reference"

type noticeOwner struct {
	owner, tin, office string
	profile            party.Profile
}

type noticeBatch struct {
	language, office string
	recordedAt       time.Time
}

type renderedNotice struct {
	channel, recipient, body, reason string
	version                          int
	attachment                       []byte
}

// noticeInput is one notice event normalised from a registry, Filing or
// Accounting envelope. Contact fields are never taken from an event.
type noticeInput struct {
	id, subject, eventType, family string
	time                           time.Time
	noticeNumber                   string
	taxpayerReference              string
	contactCutoff                  *time.Time
	registrationReference          string
	registryTarget                 string
	registryRevision               int
	fields                         map[string]string
	forcedChannel                  string
	explicitRecipient              string
	recipientCipher                []byte
	attachment                     []byte
}

// NoticeReceiver deduplicates registry, Filing and Accounting owner notices
// in one receiver namespace.
type NoticeReceiver struct {
	store *store.Store
	clock clock.Clock
	pack  *countrypack.Pack
}

// NewNoticeReceiver records the entire channel set and the acknowledgement
// atomically. A failed write leaves the event eligible for redelivery.
func NewNoticeReceiver(st *store.Store, c clock.Clock, pack *countrypack.Pack) *NoticeReceiver {
	if c == nil {
		c = clock.RealClock{}
	}
	return &NoticeReceiver{store: st, clock: c, pack: pack}
}

// Receive applies one registry lifecycle event.
func (r *NoticeReceiver) Receive(ctx context.Context, destination string, event outbox.Event) error {
	if err := event.ValidatePayload(); err != nil {
		return err
	}
	input, err := r.registryNoticeInput(event)
	if err != nil {
		return err
	}
	return r.receive(ctx, destination, input)
}

func (r *NoticeReceiver) registryNoticeInput(event outbox.Event) (noticeInput, error) {
	action := event.Data.Action
	_, ok := r.pack.Notices[action]
	if !ok || event.Type != outbox.EventType(action) || event.Time.IsZero() {
		return noticeInput{}, fmt.Errorf("invalid owner notice event")
	}
	return noticeInput{
		id: event.ID, subject: event.Subject, eventType: event.Type,
		family: action, time: event.Time.UTC(),
		registrationReference: event.Data.RegistrationReference,
		registryTarget:        event.Data.Target,
		registryRevision:      event.Data.Revision,
		fields: map[string]string{
			noticeReferenceField: event.Data.Target,
			balanceTaxTypeField:  event.Data.TaxType,
			fieldEffectiveDate:   event.Data.EffectiveDate,
		},
	}, nil
}

func (r *NoticeReceiver) receive(ctx context.Context, destination string, input noticeInput) error {
	if destination == "" {
		destination = NoticeDestination
	}
	now := r.clock.Now().UTC()
	err := r.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`INSERT INTO delivery_receiver_dedup
			 (receiver, event_id, subject, event_type, applied_at)
			 VALUES ($1, $2, $3, $4, $5)
			 ON CONFLICT (receiver, event_id) DO NOTHING`,
			destination, input.id, input.subject, input.eventType, now)
		if err != nil {
			return fmt.Errorf("record receiver dedup: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		return r.apply(ctx, tx, input)
	})
	if err != nil {
		return fmt.Errorf("receive event %s: %w", input.id, err)
	}
	return nil
}

func (r *NoticeReceiver) apply(ctx context.Context, tx pgx.Tx, input noticeInput) error {
	ctx = audit.WithOrigin(auth.WithPrincipal(ctx, ScheduledServicePrincipal()), "notice_receiver")
	family, ok := r.pack.Notices[input.family]
	if !ok {
		return fmt.Errorf("invalid owner notice event")
	}
	if err := openNoticeRecipient(tx, &input); err != nil {
		return err
	}
	owner, err := loadNoticeOwnerForInput(ctx, tx, input)
	if err != nil {
		if input.explicitRecipient == "" || !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("resolve notice owner: %w", err)
		}
		owner = noticeOwner{}
	}
	language, notices := owner.renderNotice(input, family, r.pack.DefaultLanguage, r.pack)
	batch := noticeBatch{language: language, office: owner.office, recordedAt: r.clock.Now()}
	for _, n := range notices {
		if err := saveOwnerNotice(ctx, tx, input, r.pack, batch, n); err != nil {
			return err
		}
	}
	return nil
}

func openNoticeRecipient(tx pgx.Tx, input *noticeInput) error {
	if len(input.recipientCipher) == 0 {
		return nil
	}
	plain, err := store.ProfileKey(tx).Open(input.recipientCipher)
	if err != nil {
		return fmt.Errorf("open notice recipient: %w", err)
	}
	input.explicitRecipient = strings.TrimSpace(string(plain))
	if input.explicitRecipient == "" {
		return domain.ErrMalformedPayload
	}
	return nil
}

func loadNoticeOwnerForInput(ctx context.Context, tx pgx.Tx, input noticeInput) (noticeOwner, error) {
	if input.taxpayerReference != "" {
		return loadTaxpayerNoticeOwner(ctx, tx, input.taxpayerReference, input.contactCutoff)
	}
	event := outbox.Event{Time: input.time, Data: outbox.TransitionData{
		Action:                input.family,
		Target:                input.registryTarget,
		Revision:              input.registryRevision,
		RegistrationReference: input.registrationReference,
		TaxType:               input.fields[balanceTaxTypeField],
		EffectiveDate:         input.fields[fieldEffectiveDate],
	}}
	return loadNoticeOwner(ctx, tx, event.Data)
}

func (o noticeOwner) render(event outbox.Event, family countrypack.NoticeFamily, defaultLanguage string, packs ...*countrypack.Pack) (string, []renderedNotice) {
	input := noticeInput{
		time: event.Time,
		fields: map[string]string{
			noticeReferenceField: event.Data.Target,
			balanceTaxTypeField:  event.Data.TaxType,
			fieldEffectiveDate:   event.Data.EffectiveDate,
		},
	}
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	return o.renderNotice(input, family, defaultLanguage, pack)
}

func (o noticeOwner) renderNotice(input noticeInput, family countrypack.NoticeFamily, defaultLanguage string, pack *countrypack.Pack) (string, []renderedNotice) {
	contact := o.profile.Contact
	if contact == nil {
		contact = &party.Contact{}
	}
	language := cmp.Or(stringValue(contact.Language), defaultLanguage)
	preference := cmp.Or(stringValue(contact.CorrespondencePreference), stringValue(o.profile.CorrespondencePreference), stringValue(contact.Correspondence))
	language, templates := input.templates(family, language, defaultLanguage, localDay(pack, input.time))
	if input.family == countrypack.NoticePayoutAccountChanged {
		preference = ""
	}
	if len(templates) == 0 {
		return language, []renderedNotice{{reason: "no_template"}}
	}
	fields := o.noticeFields(input, contact)
	recipients, explicitSMS := o.noticeRecipients(input, contact)
	if input.forcedChannel != "" {
		return language, forcedNotice(input, family, templates, recipients, fields)
	}
	notices := renderNoticeChannels(input.family, family, templates, recipients, fields, preference, explicitSMS)
	if len(notices) == 0 {
		return language, []renderedNotice{{reason: "no_recipient"}}
	}
	return language, notices
}

func (o noticeOwner) noticeFields(input noticeInput, contact *party.Contact) map[string]string {
	fields := make(map[string]string, len(input.fields)+3)
	for key, value := range input.fields {
		fields[key] = value
	}
	fields["tin"] = o.tin
	fields["phone"] = stringValue(contact.Phone)
	fields[channelEmail] = stringValue(contact.Email)
	return fields
}

func (o noticeOwner) noticeRecipients(input noticeInput, contact *party.Contact) (map[string]string, string) {
	recipients := map[string]string{
		channelEmail: stringValue(contact.Email), channelSMS: stringValue(contact.Phone),
		portalChannel: o.owner, letterChannel: noticeAddress(o.profile.Addresses),
	}
	explicitSMS := ""
	if input.family == countrypack.NoticePaymentReceipted {
		explicitSMS = strings.TrimSpace(input.explicitRecipient)
		if explicitSMS != "" {
			recipients[channelSMS] = explicitSMS
		}
	}
	return recipients, explicitSMS
}

func renderNoticeChannels(familyName string, family countrypack.NoticeFamily,
	templates map[string]countrypack.NoticeTemplate, recipients, fields map[string]string,
	preference, explicitSMS string,
) []renderedNotice {
	var notices []renderedNotice
	for channel, t := range templates {
		if !noticeChannelSelected(familyName, channel, explicitSMS) {
			continue
		}
		recipient := strings.TrimSpace(recipients[channel])
		if recipient == "" {
			continue
		}
		if (explicitSMS == "" || channel != channelSMS) && !prefersChannel(preference, channel) {
			continue
		}
		notices = append(notices, renderedNotice{channel: channel, recipient: recipient, version: t.Version, body: family.Render(t, fields)})
	}
	return notices
}

// noticeChannelSelected keeps SMS receipt notices bound to an explicit paying
// number. Other receipt channels still follow the taxpayer's profile.
func noticeChannelSelected(family, channel, explicitSMS string) bool {
	return family != countrypack.NoticePaymentReceipted || channel != channelSMS || explicitSMS != ""
}

func (input noticeInput) templates(family countrypack.NoticeFamily, language, fallback, day string) (string, map[string]countrypack.NoticeTemplate) {
	templates := family.Active(language, day)
	switch input.family {
	case countrypack.NoticePayoutAccountRequired:
		if templates[portalChannel].Version == 0 {
			return fallback, family.Active(fallback, day)
		}
	case countrypack.NoticePayoutAccountChanged:
		if templates[channelEmail].Version == 0 || templates[channelSMS].Version == 0 {
			return fallback, family.Active(fallback, day)
		}
	}
	return language, templates
}

func forcedNotice(input noticeInput, family countrypack.NoticeFamily,
	templates map[string]countrypack.NoticeTemplate, recipients, fields map[string]string,
) []renderedNotice {
	t, ok := templates[input.forcedChannel]
	if !ok {
		return []renderedNotice{{reason: "no_template"}}
	}
	recipient := strings.TrimSpace(recipients[input.forcedChannel])
	if recipient == "" {
		return []renderedNotice{{reason: "no_recipient"}}
	}
	notice := renderedNotice{
		channel: input.forcedChannel, recipient: recipient, version: t.Version,
		body: family.Render(t, fields),
	}
	if input.forcedChannel == letterChannel {
		notice.attachment = input.attachment
	}
	return []renderedNotice{notice}
}

func prefersChannel(preference, channel string) bool {
	switch strings.ToLower(strings.TrimSpace(preference)) {
	case "", "both", "all":
		return true
	case addressPostalUse, "post":
		return channel == letterChannel
	default:
		return strings.EqualFold(strings.TrimSpace(preference), channel)
	}
}

func noticeAddress(addresses []party.Address) string {
	var physical string
	for _, a := range addresses {
		if strings.TrimSpace(stringValue(a.FirstLine)) == "" {
			continue
		}
		switch stringValue(a.Use) {
		case addressPostalUse:
			return formatNoticeAddress(a)
		case addressPhysicalUse:
			if physical == "" {
				physical = formatNoticeAddress(a)
			}
		}
	}
	return physical
}

func formatNoticeAddress(a party.Address) string {
	var parts []string
	for _, part := range []*string{a.FirstLine, a.SecondLine, a.Locality, a.Region, a.PostalCode, a.Country} {
		if value := strings.TrimSpace(stringValue(part)); value != "" {
			parts = append(parts, value)
		}
	}
	return strings.Join(parts, ", ")
}
