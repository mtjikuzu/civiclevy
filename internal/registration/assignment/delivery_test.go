package assignment

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestDeliveryEventsOnlyUseDirectOfficeForUnlinkedDrafts(t *testing.T) {
	t.Parallel()
	st := storetest.NewRegistry(t)
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		draft := outbox.Transition{Subject: "draft", Office: "A", Revision: 1, Action: "application_submitted",
			PreviousState: "draft", NextState: "submitted", Time: time.Unix(1, 0)}
		event, err := outbox.AppendTransition(ctx, tx, draft)
		if err != nil {
			return err
		}
		draft.TaxpayerReference = "absent"
		linked, err := outbox.AppendTransition(ctx, tx, draft)
		if err != nil {
			return err
		}
		for _, tc := range []struct {
			office, subject, eventID string
			want                     []string
		}{
			{"A", draft.Subject, "", []string{event.ID}},
			{"A", "", event.ID, []string{event.ID}},
			{"A", "", linked.ID, nil},
			{"B", "", "", nil},
		} {
			ids, err := DeliveryEvents(ctx, tx, tc.office, tc.subject, tc.eventID)
			if err != nil || !slices.Equal(ids, tc.want) {
				t.Errorf("%+v: got %v, %v", tc, ids, err)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
