package filing_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const f2pPrepareThrough = "2028-02-15"

func f2pPrepareClock() *dailyTestClock {
	return newDailyTestClock(time.Date(2026, time.December, 15, 12, 0, 0, 0, time.UTC))
}

func TestF2pPrepareObligationsExtendsHorizonThroughDayAndIsIdempotent(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	before := readDailyFootprint(t, st)
	if before.Obligations != 12 || before.History != 12 || before.Events != 12 {
		t.Fatalf("seed footprint = %+v, want 12 obligations, history rows and events", before)
	}
	existing := readRegistrationObligationFootprint(t, st, "typereg-1")

	created, err := filing.PrepareObligations(t.Context(), st, pack, f2pPrepareClock(),
		filing.PrepareRequest{
			TaxpayerReference: "taxpayer-1", TaxType: "vat", Through: f2pPrepareThrough,
		})
	if err != nil {
		t.Fatalf("PrepareObligations: %v", err)
	}
	want := []struct{ start, end string }{
		{"2027-12-01", "2028-01-01"},
		{"2028-01-01", "2028-02-01"},
		{"2028-02-01", "2028-03-01"},
	}
	if len(created) != len(want) {
		t.Fatalf("created obligations = %d, want %d", len(created), len(want))
	}
	for i, period := range want {
		obligation := created[i]
		if obligation.RegistrationReference != "typereg-1" ||
			obligation.ReturnType != "vat_monthly" ||
			obligation.PeriodStart != period.start || obligation.PeriodEnd != period.end ||
			obligation.State != filing.ObligationScheduled ||
			obligation.Reference != filing.ObligationReference("typereg-1", "vat_monthly", period.start) {
			t.Fatalf("created obligation %d = %+v, want vat_monthly %s..%s scheduled",
				i, obligation, period.start, period.end)
		}
	}
	after := readRegistrationObligationFootprint(t, st, "typereg-1")
	if !strings.HasPrefix(after, existing+",") {
		t.Fatalf("prepare changed existing obligations:\nbefore=%s\nafter=%s", existing, after)
	}
	afterCounts := readDailyFootprint(t, st)
	if afterCounts != (dailyFootprint{Obligations: 15, History: 15, Events: 15}) {
		t.Fatalf("footprint after prepare = %+v, want 15 obligations, history rows and events", afterCounts)
	}

	again, err := filing.PrepareObligations(t.Context(), st, pack, f2pPrepareClock(),
		filing.PrepareRequest{
			TaxpayerReference: "taxpayer-1", TaxType: "vat", Through: f2pPrepareThrough,
		})
	if err != nil {
		t.Fatalf("repeat PrepareObligations: %v", err)
	}
	if again == nil || len(again) != 0 {
		t.Fatalf("repeat prepared obligations = %#v, want empty non-nil", again)
	}
	if got := readDailyFootprint(t, st); got != afterCounts {
		t.Fatalf("repeat prepare changed footprint: got=%+v want=%+v", got, afterCounts)
	}
	if got := readRegistrationObligationFootprint(t, st, "typereg-1"); got != after {
		t.Fatalf("repeat prepare changed obligations: got=%s want=%s", got, after)
	}
}

func TestF2pPrepareObligationsRefusesStaleViewWithoutChanges(t *testing.T) {
	t.Parallel()
	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-a", "typereg-b")
	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $2 WHERE registration_reference = $1`,
		"typereg-b", filing.ViewStale); err != nil {
		t.Fatalf("mark typereg-b stale: %v", err)
	}
	before := readDailyFootprint(t, st)
	beforeA := readRegistrationObligationFootprint(t, st, "typereg-a")
	beforeB := readRegistrationObligationFootprint(t, st, "typereg-b")

	_, err := filing.PrepareObligations(t.Context(), st, pack, f2pPrepareClock(),
		filing.PrepareRequest{
			TaxpayerReference: "taxpayer-1", TaxType: "vat", Through: f2pPrepareThrough,
		})
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) ||
		conflict.Conflict().Reason != domain.ReasonRegistrationViewNotReady {
		t.Fatalf("stale prepare error = %v, want registration_view_not_ready", err)
	}
	if got := readDailyFootprint(t, st); got != before {
		t.Fatalf("stale prepare changed footprint: got=%+v want=%+v", got, before)
	}
	if got := readRegistrationObligationFootprint(t, st, "typereg-a"); got != beforeA {
		t.Fatalf("stale prepare changed ready sibling obligations:\ngot=%s\nwant=%s", got, beforeA)
	}
	if got := readRegistrationObligationFootprint(t, st, "typereg-b"); got != beforeB {
		t.Fatalf("stale prepare changed stale obligations:\ngot=%s\nwant=%s", got, beforeB)
	}
}

func TestF2pPrepareObligationsRejectsInvalidRequestsAndClosedStore(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	c := f2pPrepareClock()
	valid := filing.PrepareRequest{
		TaxpayerReference: "taxpayer-1", TaxType: "vat", Through: f2pPrepareThrough,
	}
	for _, tc := range []struct {
		name  string
		st    *store.Store
		pack  *countrypack.Pack
		req   filing.PrepareRequest
		clock *dailyTestClock
		want  string
	}{
		{name: "nil store", pack: pack, req: valid, clock: c, want: "store unavailable"},
		{name: "nil pack", st: &store.Store{}, req: valid, clock: c, want: "pack unavailable"},
		{name: "missing taxpayer", st: &store.Store{}, pack: pack, clock: c,
			req:  filing.PrepareRequest{TaxType: "vat", Through: f2pPrepareThrough},
			want: "taxpayer and tax type"},
		{name: "missing tax type", st: &store.Store{}, pack: pack, clock: c,
			req:  filing.PrepareRequest{TaxpayerReference: "taxpayer-1", Through: f2pPrepareThrough},
			want: "taxpayer and tax type"},
		{name: "invalid through", st: &store.Store{}, pack: pack, clock: c,
			req:  filing.PrepareRequest{TaxpayerReference: "taxpayer-1", TaxType: "vat", Through: "2028-02-30"},
			want: "invalid"},
	} {
		_, err := filing.PrepareObligations(t.Context(), tc.st, tc.pack, tc.clock, tc.req)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s error = %v, want containing %q", tc.name, err, tc.want)
		}
	}

	badPack := f1dReferencePack(t)
	badPack.Filing.ObligationHorizonMonths = 0
	if _, err := filing.PrepareObligations(t.Context(), &store.Store{}, badPack, c,
		valid); err == nil || !strings.Contains(err.Error(), "horizon") {
		t.Fatalf("invalid pack horizon error = %v, want horizon", err)
	}
	badZone := f1dReferencePack(t)
	badZone.Timezone = "Not/AZone"
	if _, err := filing.PrepareObligations(t.Context(), &store.Store{}, badZone, c,
		valid); err == nil || !strings.Contains(err.Error(), "local day") {
		t.Fatalf("invalid pack zone error = %v, want local day", err)
	}
	if _, err := filing.PrepareObligations(t.Context(), &store.Store{}, badZone, nil,
		valid); err == nil || !strings.Contains(err.Error(), "local day") {
		t.Fatalf("nil clock invalid zone error = %v, want local day", err)
	}

	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-1")
	st.Close()
	if _, err := filing.PrepareObligations(t.Context(), st, pack, c,
		valid); err == nil {
		t.Fatal("PrepareObligations succeeded on a closed store")
	}
}

func TestF2pPrepareObligationsRefusesMissingViewAndIgnoresIneligibleView(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := f2pPrepareClock()
	request := filing.PrepareRequest{
		TaxpayerReference: "taxpayer-1", TaxType: "vat", Through: f2pPrepareThrough,
	}

	emptyStore, emptyPack, _ := seedDailyRegistrations(t, 12)
	beforeEmpty := readDailyFootprint(t, emptyStore)
	_, err := filing.PrepareObligations(ctx, emptyStore, emptyPack, c, request)
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) ||
		conflict.Conflict().Reason != domain.ReasonRegistrationViewNotReady {
		t.Fatalf("missing view error = %v, want registration_view_not_ready", err)
	}
	if got := readDailyFootprint(t, emptyStore); got != beforeEmpty {
		t.Fatalf("missing view changed footprint: got=%+v want=%+v", got, beforeEmpty)
	}

	st, pack, _ := seedDailyRegistrations(t, 12, "typereg-closed")
	if _, err := st.Exec(ctx,
		`UPDATE registration_view SET state = 'closed' WHERE registration_reference = $1`,
		"typereg-closed"); err != nil {
		t.Fatalf("close registration view: %v", err)
	}
	beforeClosed := readDailyFootprint(t, st)
	created, err := filing.PrepareObligations(ctx, st, pack, c, request)
	if err != nil || len(created) != 0 {
		t.Fatalf("ineligible registration prepare = %+v, %v; want empty", created, err)
	}
	if got := readDailyFootprint(t, st); got != beforeClosed {
		t.Fatalf("ineligible registration changed footprint: got=%+v want=%+v", got, beforeClosed)
	}
}
