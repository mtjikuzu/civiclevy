package outbox

import (
	"context"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// AppendSuccessionDebt routes a single alert per purchase, irrespective of
// the number of tax types with unpaid debit balances.
func AppendSuccessionDebt(ctx context.Context, db store.DBTX, reference, taxpayer, requestID string, now time.Time) error {
	const action = "succession_debt"
	event := Event{SpecVersion: SpecVersion, Source: Source, Type: EventType(action),
		ID: "debt-" + reference, Subject: "compliance:" + reference, Sequence: 1, Time: now.UTC(),
		Data: TransitionData{
			SchemaID: transitionSchema, SchemaVersion: 1,
			Target: reference, TargetKind: "business_succession", Revision: 1,
			Action: action, CaseReference: reference, TaxpayerReference: taxpayer, Destination: "compliance",
			CorrelationReference: requestID, ChangedFields: []string{}},
	}
	return writeEvent(ctx, db, event, 1, true)
}
