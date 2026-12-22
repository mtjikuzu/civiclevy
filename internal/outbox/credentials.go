package outbox

import (
	"context"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// DestinationCredentials receives committed registration completion and tax
// type activation events for local credential signing.
const DestinationCredentials = "credentials"

// AppendProfileReplacement routes one durable profile or transfer request
// through the same receiver as tax type reinstatements.
func AppendProfileReplacement(ctx context.Context, db store.DBTX, key, taxpayer string, at time.Time) error {
	event := Event{SpecVersion: SpecVersion, ID: key, Source: Source, Type: EventType(ActionCertificateReplacement),
		Subject: "certificate:" + key, Sequence: 1, Time: at.UTC(),
		Data: TransitionData{
			SchemaID: transitionSchema, SchemaVersion: 1,
			Action: ActionCertificateReplacement, Target: key, TargetKind: "outbound-request",
			TaxpayerReference: taxpayer, Revision: 1, PreviousState: pendingState, NextState: "queued", ChangedFields: []string{}}}
	return writeEvent(ctx, db, event, 1, true)
}
