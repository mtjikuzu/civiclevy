package wiring

import (
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// filingDestinationGrant controls which event payload fields reach Filing's
// destination. It names the TransitionData fields Filing consumes and the
// legacy Filing destination still delivers.
var filingDestinationGrant = auth.Principal{Fields: []string{
	"/detail_change",
	"/taxpayer",
	"/registration",
	"/case_ref",
	"/amendment",
	"/target",
	"/target_kind",
	"/revision",
	"/action",
	"/previous_state",
	"/next_state",
	"/changed_fields",
	"/actor",
	"/office",
	"/outcome",
	"/reason",
	"/purpose",
	"/basis_reference",
	"/channel",
	"/correlation_reference",
	"/idempotency_key",
	"/case_reference",
	"/destination",
	"/task_action",
	"/task_notice_id",
	"/task_deadline",
	"/recipient",
	"/request_reference",
	"/registration_reference",
	"/tax_type",
	"/outstanding_periods",
	"/filing_cadence",
	"/fiscal_year_start",
	"/effective_date",
	"/schema_id",
	"/schema_version",
	"/task_id",
	"/ordering_key",
	"/task_payload",
	"/previous_year_end",
	"/new_year_end",
	"/taxpayer_reference",
	"/tin",
	"/taxpayer_revision",
	"/transitional_period",
}}

func newFilingInbox(filingStore *store.Store, c clock.Clock) *filing.Inbox {
	if filingStore == nil {
		return nil
	}
	return filing.NewInbox(filingStore, c)
}

func filingDestinationSetup(subscriptions []delivery.Subscription, router delivery.Sender,
	yearEnd, resumption delivery.Receiver, inbox *filing.Inbox) ([]delivery.Subscription, delivery.Sender, auth.Principal) {
	subscriptions = append(subscriptions,
		delivery.Subscription{
			EventType:   outbox.EventType(outbox.ActionYearEndChange),
			Destination: outbox.DestinationFiling,
		},
		delivery.Subscription{
			EventType: outbox.EventType(outbox.ActionFilingResumption),
		},
	)
	if inbox != nil {
		subscriptions = append(subscriptions, filingInboxSubscriptions()...)
	}
	return subscriptions, filingDestinationSender{
		router: router, yearEnd: yearEnd, resumption: resumption, inbox: inbox,
	}, filingDestinationGrant
}

func filingInboxSubscriptions() []delivery.Subscription {
	return []delivery.Subscription{
		{EventType: filing.EventTypeFilingRegistrationStart},
		{EventType: filing.EventTypeTypeRegistrationActivated},
		{EventType: filing.EventTypeAccountBound},
		{EventType: filing.EventTypeDetailsApproved},
	}
}
