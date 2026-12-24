package registration

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// NoticeDestination identifies the durable owner notice receiver.
const NoticeDestination = "owner_notices"

const letterChannel = "letter"

const addressPostalUse = "postal"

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
}

// NewNoticeReceiver records the entire channel set and the acknowledgement
// atomically. A failed write leaves the event eligible for redelivery.
func NewNoticeReceiver(st *store.Store, c clock.Clock, pack *countrypack.Pack) delivery.Receiver {
	if c == nil {
		c = clock.RealClock{}
	}
	apply := func(ctx context.Context, tx pgx.Tx, _ string, event outbox.Event) error {
		ctx = audit.WithOrigin(auth.WithPrincipal(ctx, ScheduledServicePrincipal()), "notice_receiver")
		family, ok := pack.Notices[event.Data.Action]
		if !ok || event.Type != outbox.EventType(event.Data.Action) || event.Time.IsZero() {
			return fmt.Errorf("invalid owner notice event")
		}
		owner, err := loadNoticeOwner(ctx, tx, event.Data)
		if err != nil {
			return fmt.Errorf("resolve notice owner: %w", err)
		}
		language, notices := owner.render(event, family, pack.DefaultLanguage, pack)
		batch := noticeBatch{language: language, office: owner.office, recordedAt: c.Now()}
		for _, n := range notices {
			if err := saveOwnerNotice(ctx, tx, event, pack, batch, n); err != nil {
				return err
			}
		}
		return nil
	}
	return delivery.NewLocalReceiver(st, c, delivery.WithReceiverName(NoticeDestination), delivery.WithApply(apply))
}

func (o noticeOwner) render(event outbox.Event, family countrypack.NoticeFamily, defaultLanguage string, packs ...*countrypack.Pack) (string, []renderedNotice) {
	contact := o.profile.Contact
	if contact == nil {
		contact = &party.Contact{}
	}
	language := cmp.Or(stringValue(contact.Language), defaultLanguage)
	preference := cmp.Or(stringValue(contact.CorrespondencePreference), stringValue(o.profile.CorrespondencePreference), stringValue(contact.Correspondence))
	var pack *countrypack.Pack
	if len(packs) > 0 {
		pack = packs[0]
	}
	templates := family.Active(language, localDay(pack, event.Time))
	if len(templates) == 0 {
		return language, []renderedNotice{{reason: "no_template"}}
	}
	const taxTypeField = "tax_type"
	email, phone := stringValue(contact.Email), stringValue(contact.Phone)
	fields := map[string]string{
		"reference": event.Data.Target, taxTypeField: event.Data.TaxType,
		"effective_date": event.Data.EffectiveDate, "tin": o.tin,
		"phone": phone, channelEmail: email,
	}
	recipients := map[string]string{
		channelEmail: email, channelSMS: phone, "portal": o.owner,
		letterChannel: noticeAddress(o.profile.Addresses),
	}
	var notices []renderedNotice
	for channel, t := range templates {
		recipient := strings.TrimSpace(recipients[channel])
		if recipient == "" || !prefersChannel(preference, channel) {
			continue
		}
		notices = append(notices, renderedNotice{channel: channel, recipient: recipient, version: t.Version, body: family.Render(t, fields)})
	}
	if len(notices) == 0 {
		return language, []renderedNotice{{reason: "no_recipient"}}
	}
	return language, notices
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
