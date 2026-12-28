package accounting_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

type snapshotPage func(time.Time, string, int) ([]accounting.RegistrationView, error)

func (page snapshotPage) Page(_ context.Context, cutoff time.Time, after string, limit int) ([]accounting.RegistrationView, error) {
	return page(cutoff, after, limit)
}

func TestRegistrationFillResumesWithBufferedChanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := accounting.OpenStore(ctx, storetest.AccountingURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	checkFillStartup(t, st)
	rows := make([]accounting.RegistrationView, 500)
	for i := range rows {
		rows[i] = accounting.RegistrationView{
			RegistrationReference: fmt.Sprintf("reg-%03d", i), TaxpayerReference: fmt.Sprintf("client-%03d", i),
			Office: "A", TaxType: "vat", RegistrationStatus: viewActive, TaxTypeStatus: viewActive, RegistryRevision: i + 1,
		}
	}
	cutoff := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	receiver := accounting.RegistrationReceiver{Store: st}
	stopped := errors.New("source interrupted")
	page := interruptedSnapshot(t, receiver, rows, cutoff, stopped)
	if _, err := receiver.Fill(ctx, clock.NewFixedClock(cutoff), page); !errors.Is(err, stopped) {
		t.Fatalf("interrupted fill = %v, want source error", err)
	}
	restarted := accounting.RegistrationReceiver{Store: st}
	later := clock.NewFixedClock(cutoff.Add(time.Hour))
	if done, err := restarted.Fill(ctx, later, page); err != nil || !done {
		t.Fatalf("resumed fill completed = %t, %v", done, err)
	}
	if done, err := restarted.Fill(ctx, later, nil); err != nil || !done {
		t.Fatalf("completed fill ran again: %v", err)
	}
	var count int
	err = st.QueryRow(ctx, `SELECT count(*) FROM registration_view`).Scan(&count)
	if err != nil || count != len(rows) {
		t.Fatalf("registration count = %d, %v", count, err)
	}
	for _, row := range []accounting.RegistrationView{rows[0], rows[len(rows)-1]} {
		row.Office, row.RegistryRevision = "B", 501
		assertRegistrationView(t, st, row)
	}
	if err := restarted.Receive(ctx, accounting.RegistrationEvent{
		ID: "live", TaxpayerReference: rows[0].TaxpayerReference, Office: "C", Revision: 502,
	}); err != nil {
		t.Fatal(err)
	}
	rows[0].Office, rows[0].RegistryRevision = "C", 502
	assertRegistrationView(t, st, rows[0])
}

func checkFillStartup(t *testing.T, st *accounting.Store) {
	t.Helper()
	ctx := t.Context()
	c := clock.NewFixedClock(time.Date(2026, 6, 14, 12, 0, 0, 0, time.UTC))
	receiver := accounting.RegistrationReceiver{Store: st}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := receiver.Fill(cancelled, c, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled startup = %v", err)
	}
	// Without its runtime grants a store cannot claim the shared job lease.
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, revokeErr := tx.Exec(ctx,
			`SET LOCAL ROLE NONE; REVOKE USAGE ON SCHEMA core FROM civiclevy_accounting_runtime`)
		return revokeErr
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := receiver.Fill(ctx, c, nil); err == nil {
		t.Fatal("claimed a job before runtime grants were applied")
	}
	if err := st.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
}

func interruptedSnapshot(t *testing.T, receiver accounting.RegistrationReceiver, rows []accounting.RegistrationView,
	cutoff time.Time, stopped error,
) snapshotPage {
	t.Helper()
	next := 0
	interrupt := true
	return snapshotPage(func(at time.Time, after string, limit int) ([]accounting.RegistrationView, error) {
		if !at.Equal(cutoff) || next > 0 && after != rows[next-1].RegistrationReference {
			t.Fatalf("unexpected cutoff %v or checkpoint %q at row %d", at, after, next)
		}
		if interrupt && next >= len(rows)/2 {
			interrupt = false
			bufferTransfers(t, receiver, rows)
			assertRegistrationView(t, receiver.Store, rows[0])
			return nil, stopped
		}
		start := next
		next = min(next+limit, len(rows))
		return rows[start:next], nil
	})
}

func bufferTransfers(t *testing.T, receiver accounting.RegistrationReceiver, rows []accounting.RegistrationView) {
	t.Helper()
	for _, i := range []int{0, len(rows) - 1} {
		change := accounting.RegistrationEvent{
			ID: fmt.Sprintf("transfer-%d", i), TaxpayerReference: rows[i].TaxpayerReference, Office: "B", Revision: 501,
		}
		for range 2 {
			if err := receiver.Receive(t.Context(), change); err != nil {
				t.Fatal(err)
			}
		}
	}
}

// An invalid page cannot advance the cursor. A subsequent failure while
// replaying an activation must leave that event available for the next worker.
func TestRegistrationFillRollsBackPageAndReplay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, err := accounting.OpenStore(ctx, storetest.AccountingURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	c := clock.NewFixedClock(time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC))
	row := accounting.RegistrationView{
		RegistrationReference: viewRegistration, TaxpayerReference: viewTaxpayer, Office: "A",
		TaxType: "vat", RegistrationStatus: viewActive, TaxTypeStatus: viewActive, RegistryRevision: 1,
	}
	unavailable := errors.New("snapshot unavailable")
	receiver := accounting.RegistrationReceiver{Store: st, Lookup: func(context.Context, string) (accounting.RegistrationView, error) {
		return row, unavailable
	}}
	invalid := snapshotPage(func(time.Time, string, int) ([]accounting.RegistrationView, error) {
		return []accounting.RegistrationView{row, {}}, nil
	})
	if _, err := receiver.Fill(ctx, c, invalid); err == nil {
		t.Fatal("invalid page accepted")
	}
	start := accounting.RegistrationEvent{ID: "start", RegistrationReference: viewRegistration, Revision: 1, Start: true}
	if err := receiver.Receive(ctx, start); err != nil {
		t.Fatal(err)
	}
	empty := snapshotPage(func(_ time.Time, after string, _ int) ([]accounting.RegistrationView, error) {
		if after != "" {
			t.Fatalf("advanced past failed page to %s", after)
		}
		return nil, nil
	})
	if _, err := receiver.Fill(ctx, c, empty); !errors.Is(err, unavailable) {
		t.Fatalf("replay error = %v", err)
	}
	var count int
	if err := st.QueryRow(ctx, `SELECT count(*) FROM registration_view`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rows after rollback = %d, %v", count, err)
	}
	unavailable = nil
	if done, err := receiver.Fill(ctx, c, empty); err != nil || !done {
		t.Fatalf("activation retry completed = %t, %v", done, err)
	}
	assertRegistrationView(t, st, row)
}
