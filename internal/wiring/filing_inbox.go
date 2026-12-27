package wiring

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/simulated/enforcement"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// filingDestinationGrant controls which event payload fields reach Filing's
// destination. It names the TransitionData fields Filing consumes and the
// legacy Filing destination still delivers.
var filingDestinationGrant = auth.Principal{Fields: []string{
	"/acknowledged_at",
	"/business_references",
	"/handoff_reference",
	"/journal_reference",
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
	"/effective_at",
	"/hold_reference",
	"/schema_id",
	"/schema_version",
	"/segment",
	"/previous_segment",
	"/task_id",
	"/ordering_key",
	"/task_payload",
	"/previous_year_end",
	"/new_year_end",
	"/taxpayer_reference",
	"/tin",
	"/taxpayer_revision",
	"/transitional_period",
	"/actions",
	"/client_reference",
	"/mandate_reference",
	"/representative_principal",
	"/representative_reference",
	"/state",
	"/tax_types",
	"/valid_from",
	"/valid_until",
}}

type registrationSnapshotService interface {
	RegistrationSnapshotForService(ctx context.Context, requestID, ref string) (registration.Snapshot, error)
}

type registrationMandateSnapshotService interface {
	MandateSnapshotForService(ctx context.Context, requestID, reference string) (registration.MandateSnapshot, error)
	MandateSnapshotsForService(ctx context.Context, requestID string) ([]registration.MandateSnapshot, error)
}

type filingSnapshotReader struct {
	svc  registrationSnapshotService
	pack *countrypack.Pack
}

func newFilingSnapshotReader(svc registrationSnapshotService, pack *countrypack.Pack) filing.SnapshotReader {
	if svc == nil {
		return nil
	}
	return filingSnapshotReader{svc: svc, pack: pack}
}

func (r filingSnapshotReader) RegistrationSnapshot(ctx context.Context, ref string) (filing.Snapshot, error) {
	snap, err := r.svc.RegistrationSnapshotForService(ctx, "filing-view:"+ref, ref)
	if err != nil {
		return filing.Snapshot{}, err
	}
	out := filing.Snapshot{
		RegistrationReference: snap.RegistrationReference,
		Date:                  snap.Date,
		Cutoff:                snap.Cutoff,
		Eligibility:           snap.Eligibility,
		TaxpayerReference:     snap.TaxpayerReference,
		TIN:                   snap.TIN,
		Office:                snap.Office,
		Segment:               snap.Segment,
		OwnerPrincipal:        snap.OwnerPrincipal,
		FiscalYearEnd:         snap.FiscalYearEnd,
		PartyReference:        snap.PartyReference,
	}
	if out.FiscalYearEnd == "" && r.pack != nil {
		out.FiscalYearEnd = r.pack.Taxes.FiscalYearEnd
	}
	if snap.DatedFacts != nil {
		out.Facts = &filing.SnapshotFacts{
			ParentState:     snap.ParentState,
			ParentRevision:  snap.ParentRevision,
			EffectiveEnd:    snap.EffectiveEnd,
			DetailsVersion:  snap.DetailsVersion,
			DetailsStart:    snap.DetailsStart,
			DetailsEnd:      snap.DetailsEnd,
			Provisional:     snap.Provisional,
			TaxType:         snap.Type,
			Revision:        snap.Revision,
			State:           snap.State,
			RecordedAt:      snap.RecordedAt,
			EffectiveStart:  snap.EffectiveStart,
			FIN:             snap.FIN,
			BranchReference: snap.BranchReference,
			Frequency:       snap.Frequency,
			Dormant:         snap.Dormant,
			Exempt:          snap.Exempt,
		}
	}
	return out, nil
}

func (r filingSnapshotReader) MandateSnapshot(ctx context.Context, reference string) (filing.MandateSnapshot, error) {
	svc, ok := r.svc.(registrationMandateSnapshotService)
	if !ok {
		return filing.MandateSnapshot{}, fmt.Errorf("mandate snapshot service unavailable")
	}
	snap, err := svc.MandateSnapshotForService(ctx, "filing-mandate:"+reference, reference)
	if err != nil {
		return filing.MandateSnapshot{}, err
	}
	return translateMandateSnapshot(snap), nil
}

func (r filingSnapshotReader) MandateSnapshots(ctx context.Context) ([]filing.MandateSnapshot, error) {
	svc, ok := r.svc.(registrationMandateSnapshotService)
	if !ok {
		return nil, fmt.Errorf("mandate snapshot service unavailable")
	}
	snaps, err := svc.MandateSnapshotsForService(ctx, "filing-mandates")
	if err != nil {
		return nil, err
	}
	out := make([]filing.MandateSnapshot, 0, len(snaps))
	for _, snap := range snaps {
		out = append(out, translateMandateSnapshot(snap))
	}
	return out, nil
}

func translateMandateSnapshot(snap registration.MandateSnapshot) filing.MandateSnapshot {
	return filing.MandateSnapshot{
		MandateReference:        snap.MandateReference,
		ClientReference:         snap.ClientReference,
		RepresentativeReference: snap.RepresentativeReference,
		RepresentativePrincipal: snap.RepresentativePrincipal,
		Actions:                 slices.Clone(snap.Actions),
		TaxTypes:                slices.Clone(snap.TaxTypes),
		ValidFrom:               snap.ValidFrom,
		ValidUntil:              snap.ValidUntil,
		State:                   snap.State,
		EndedAt:                 snap.EndedAt,
		Revision:                snap.Revision,
	}
}

func newFilingInbox(filingStore *store.Store, c clock.Clock, pack *countrypack.Pack, reader filing.SnapshotReader) *filing.ViewReceiver {
	if filingStore == nil {
		return nil
	}
	projector := filing.NewViewProjector(reader, c, pack)
	if r, ok := reader.(filingSnapshotReader); ok {
		if _, supported := r.svc.(registrationMandateSnapshotService); supported {
			projector.SetMandateSnapshotSource(r)
		}
	} else if source, ok := reader.(filing.MandateSnapshotSource); ok {
		projector.SetMandateSnapshotSource(source)
	}
	reliefHolds := filing.NewReliefHoldProjector()
	acknowledgements := filing.NewHandoffAcknowledgements(pack)
	refusals := filing.NewHandoffRefusals()
	inbox := filing.NewInbox(filingStore, c, filing.WithInboxApply(
		func(ctx context.Context, tx pgx.Tx, event filing.Event) error {
			if filing.IsReliefHoldEventType(event.Type) {
				return reliefHolds.Apply(ctx, tx, event)
			}
			if filing.IsAccountingEventType(event.Type) {
				if event.Type == filing.EventTypeLiabilityHandoffRefused {
					return refusals.Apply(ctx, tx, event)
				}
				return acknowledgements.Apply(ctx, tx, event)
			}
			return projector.Apply(ctx, tx, event)
		}))
	return filing.NewViewReceiver(inbox)
}

func newFilingInstructionReceiver(filingStore *store.Store, c clock.Clock,
	pack *countrypack.Pack,
) *filing.InstructionReceiver {
	if filingStore == nil {
		return nil
	}
	return filing.NewInstructionReceiver(filingStore, c, pack)
}

func filingDestinationSetup(subscriptions []delivery.Subscription, router delivery.Sender,
	inbox *filing.ViewReceiver, instructions *filing.InstructionReceiver,
) ([]delivery.Subscription, delivery.Sender, auth.Principal) {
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
		subscriptions = append(subscriptions,
			delivery.Subscription{
				Source:    enforcement.SourceName,
				EventType: filing.EventTypeReliefHoldPlaced,
			},
			delivery.Subscription{
				Source:    enforcement.SourceName,
				EventType: filing.EventTypeReliefHoldLifted,
			},
			delivery.Subscription{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(accountingcontract.ActionLiabilityHandoffAcknowledged),
			},
			delivery.Subscription{
				Source:    accountingcontract.SourceName,
				EventType: accountingcontract.EventType(accountingcontract.ActionLiabilityHandoffRefused),
			},
		)
	}
	return subscriptions, filingDestinationSender{
		router: router, inbox: inbox, instructions: instructions,
	}, filingDestinationGrant
}

type filingEventSender struct {
	inbox *filing.ViewReceiver
}

// SendEvent converts a transport-neutral event from another outbox source,
// such as Enforcement, into Filing's inbox event and applies it once.
func (s filingEventSender) SendEvent(ctx context.Context, destination string, event delivery.Event) error {
	if s.inbox == nil {
		return fmt.Errorf("filing inbox unavailable for %s", event.Type)
	}
	return s.inbox.Receive(ctx, destination, filing.Event{
		ID:      event.ID,
		Source:  event.Source,
		Type:    event.Type,
		Subject: event.Subject,
		Time:    event.Time,
		Data:    event.Data,
	})
}

func registrationViewSubscriptions() []delivery.Subscription {
	return []delivery.Subscription{
		{EventType: filing.EventTypeFilingRegistrationStart},
		{EventType: filing.EventTypeTypeRegistrationActivated},
		{EventType: filing.EventTypeTypeRegistrationSuspended},
		{EventType: filing.EventTypeTypeRegistrationReactivated},
		{EventType: filing.EventTypeTypeStatusProposed},
		{EventType: filing.EventTypeTypeStatusRejected},
		{EventType: filing.EventTypeTypeStatusCancelled},
		{EventType: filing.EventTypeTaxpayerStatusProposed},
		{EventType: filing.EventTypeTaxpayerStatusRejected},
		{EventType: filing.EventTypeTaxpayerStatusWithdrawn},
		{EventType: filing.EventTypeTypeRegistrationClosed},
		{EventType: filing.EventTypeTaxpayerDeregistered},
		{EventType: filing.EventTypeTaxpayerDeceased},
		{EventType: filing.EventTypeSuspensionExecuted},
		{EventType: filing.EventTypeTaxpayerSuspended},
		{EventType: filing.EventTypeTaxpayerDormant},
		{EventType: filing.EventTypeTaxpayerReactivated},
		{EventType: filing.EventTypeOfficeAssigned},
		{EventType: filing.EventTypeTransferAccepted},
		{EventType: filing.EventTypeSegmentationRecorded},
		{EventType: filing.EventTypeAnnualSegmentation},
		{EventType: filing.EventTypeTransferSegmentChanged},
	}
}

func filingInboxSubscriptions() []delivery.Subscription {
	return append(registrationViewSubscriptions(), []delivery.Subscription{
		{Action: "accreditation_*"},
		{EventType: filing.EventTypeAccountBound},
		{EventType: filing.EventTypeDetailsApproved},
		{EventType: filing.EventTypeFrequencyApprove},
		{EventType: filing.EventTypeMandateAccepted},
		{EventType: filing.EventTypeMandateEnded},
		{EventType: filing.EventTypeMandateExpired},
		{EventType: filing.EventTypeMandateRevoked},
		{EventType: filing.EventTypeMandateRenounced},
		{EventType: filing.EventTypeMandateWithdrawn},
		{EventType: filing.EventTypeRepresentativeRoleSuspended},
		{EventType: filing.EventTypeRepresentativeRoleClosed},
		{EventType: filing.EventTypeRepresentativeRoleReinstated},
	}...)
}
