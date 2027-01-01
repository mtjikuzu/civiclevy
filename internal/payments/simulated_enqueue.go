package payments

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// EnqueueSimulated verifies the event's family and holds its shared lock until
// the append commits, so takeover cannot slip between the check and the write.
func EnqueueSimulated(ctx context.Context, st *store.Store, family string, event Event) error {
	expected, ok := paymentcontract.FamilyForMessage(event.Type)
	if !ok || expected != family {
		return fmt.Errorf("%w: invalid sender family", domain.ErrMalformedPayload)
	}
	return st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		record, found, err := lockSenderFamily(ctx, tx, family, false)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("%w: unknown sender family %q", domain.ErrMalformedPayload, family)
		}
		if record.State != SenderFamilyStateSimulated {
			return domain.NewForbidden(domain.ReasonFamilySwitched, "/family",
				"The simulated sender no longer owns this message family.")
		}
		return appendPaymentEvent(ctx, tx, event, 0)
	})
}
