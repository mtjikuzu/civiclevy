package wiring

import (
	"cmp"
	"context"
	"fmt"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const accountingRegistrationDestination = "accounting-registration"

func accountingRegistrationRow(snap registration.Snapshot) (accounting.RegistrationView, error) {
	if snap.DatedFacts == nil {
		return accounting.RegistrationView{}, fmt.Errorf("missing registration facts")
	}
	return accounting.RegistrationView{
		RegistrationReference: snap.RegistrationReference, TaxpayerReference: snap.TaxpayerReference,
		Office: snap.Office, TaxType: snap.Type, RegistrationStatus: snap.ParentState,
		TaxTypeStatus: snap.State, RegistryRevision: snap.Revision,
	}, nil
}

func accountingRegistrationReceiver(st *store.Store, svc registrationSnapshotService, pack *countrypack.Pack) accounting.RegistrationReceiver {
	return accounting.RegistrationReceiver{
		Store: st,
		Pack:  pack,
		Lookup: func(ctx context.Context, ref string) (accounting.RegistrationView, error) {
			if svc == nil {
				return accounting.RegistrationView{}, fmt.Errorf("registration service unavailable")
			}
			snap, err := svc.RegistrationSnapshotForService(ctx, "accounting-view:"+ref, ref)
			if err != nil {
				return accounting.RegistrationView{}, err
			}
			return accountingRegistrationRow(snap)
		},
	}
}

// Keep registration facts separate from clearance tasks and simulated handoffs.
func accountingRegistrationView(st *store.Store, svc registrationSnapshotService, pack *countrypack.Pack) delivery.Destination {
	receiver := accountingRegistrationReceiver(st, svc, pack)
	return delivery.Destination{
		ID:            accountingRegistrationDestination,
		Subscriptions: registrationViewSubscriptions(),
		Grant: auth.Principal{Fields: []string{
			"/data/schema_id", "/data/schema_version", "/data/action", "/data/target", "/data/target_kind", "/data/revision",
			"/data/changed_fields", "/data/next_state", "/data/registration_reference", "/data/taxpayer_reference",
			"/data/registration", "/data/taxpayer", "/data/tax_type", "/data/office",
		}},
		Sender: delivery.SenderFunc(func(ctx context.Context, _ string, event outbox.Event) error {
			change, err := accountingRegistrationChange(event)
			if err != nil {
				return err
			}
			return receiver.Receive(ctx, change)
		}),
	}
}

func accountingRegistrationChange(event outbox.Event) (accounting.RegistrationEvent, error) {
	data, err := event.CanonicalData()
	if err != nil {
		return accounting.RegistrationEvent{}, err
	}
	change := accounting.RegistrationEvent{
		ID: event.ID, Revision: data.Revision, TaxType: data.TaxType,
		RegistrationReference: data.RegistrationReference, TaxpayerReference: data.TaxpayerReference,
	}
	switch event.Type {
	case filing.EventTypeFilingRegistrationStart, filing.EventTypeTypeRegistrationActivated:
		change.Start = event.Type == filing.EventTypeFilingRegistrationStart
		change.Activated = event.Type == filing.EventTypeTypeRegistrationActivated
		change.RegistrationReference = cmp.Or(data.RegistrationReference, data.Target)
	case filing.EventTypeTaxpayerStatusProposed, filing.EventTypeTaxpayerStatusRejected,
		filing.EventTypeTaxpayerStatusWithdrawn, filing.EventTypeTaxpayerSuspended,
		filing.EventTypeTaxpayerDormant, filing.EventTypeTaxpayerReactivated,
		filing.EventTypeTaxpayerDeregistered, filing.EventTypeTaxpayerDeceased:
		change.RegistrationStatus = data.NextState
		change.TaxpayerReference = cmp.Or(data.TaxpayerReference, data.Target)
	case filing.EventTypeTypeRegistrationSuspended, filing.EventTypeTypeRegistrationReactivated,
		filing.EventTypeTypeRegistrationClosed, filing.EventTypeTypeStatusProposed,
		filing.EventTypeTypeStatusRejected, filing.EventTypeTypeStatusCancelled:
		change.TaxTypeStatus = data.NextState
		change.RegistrationReference = cmp.Or(data.RegistrationReference, data.Target)
	case filing.EventTypeSuspensionExecuted:
		// The notice's next state is "notified", not a registration state.
		change.TaxTypeStatus = registration.TypeRegistrationStateSuspended
	case filing.EventTypeOfficeAssigned, filing.EventTypeTransferAccepted,
		filing.EventTypeSegmentationRecorded, filing.EventTypeAnnualSegmentation,
		filing.EventTypeTransferSegmentChanged:
		change.Office = data.Office
		if change.RegistrationReference == "" && change.TaxpayerReference == "" {
			// A segmentation decision can precede taxpayer registration.
			change.RegistrationReference = data.Target
		}
	default:
		return accounting.RegistrationEvent{}, domain.ErrMalformedPayload
	}
	return change, nil
}
