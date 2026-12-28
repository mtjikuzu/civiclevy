package registration

import (
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func f2qFilingActivityCount(t *testing.T, s *testServer, taxpayer string) int64 {
	t.Helper()
	return scalarInt(t, s.store,
		`SELECT count(*) FROM taxpayer_activity WHERE taxpayer = $1 AND kind = $2`,
		taxpayer, ActivityVATFiling)
}

func f2qProjectionCount(t *testing.T, s *testServer) int64 {
	t.Helper()
	return scalarInt(t, s.store, `SELECT count(*) FROM filing_return_activity`)
}

func f2qActivityEvent(app Application, eventID string, nilReturn bool, filedOn string) FilingActivityEvent {
	return FilingActivityEvent{
		EventID:               eventID,
		TaxpayerReference:     app.TaxpayerRef,
		RegistrationReference: "typereg-f2q",
		ReturnReference:       "return-f2q",
		Version:               1,
		Nil:                   nilReturn,
		FiledOn:               filedOn,
		FiledAt:               fixedInstant,
	}
}

func TestF2qFilingActivityConsumerRecordsAcceptedReturnOnceAndWaivesNil(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000251", "Fay", "Filer", "500000.00", []any{})
	consumer := NewFilingActivityConsumer(s.store, s.clock, s.pack)
	event := f2qActivityEvent(app, "return-submitted:return-f2q:v1", false, "2026-12-10")
	if err := consumer.Receive(t.Context(), FilingActivityDestination, event); err != nil {
		t.Fatalf("Receive non-nil return: %v", err)
	}
	if err := consumer.Receive(t.Context(), FilingActivityDestination, event); err != nil {
		t.Fatalf("Receive duplicate non-nil return: %v", err)
	}
	if got := f2qFilingActivityCount(t, s, app.TaxpayerRef); got != 1 {
		t.Fatalf("vat filing activity rows after duplicate = %d, want 1", got)
	}
	if got := f2qProjectionCount(t, s); got != 1 {
		t.Fatalf("filing activity projection rows after duplicate = %d, want 1", got)
	}
	row := scalarString(t, s.store,
		`SELECT kind || ':' || to_char(activity_date, 'YYYY-MM-DD') || ':' ||
		        correlation_reference || ':' || counts_as_activity
		 FROM taxpayer_activity a JOIN filing_return_activity p
		   ON p.event_id = a.correlation_reference
		 WHERE a.taxpayer = $1 AND a.kind = $2`, app.TaxpayerRef, ActivityVATFiling)
	if row != ActivityVATFiling+":2026-12-10:"+event.EventID+":true" {
		t.Fatalf("recorded filing activity = %q", row)
	}

	waived := f2qActivityEvent(app, "return-submitted:return-f2q:v2", true, "2026-12-11")
	for range 2 {
		if err := consumer.Receive(t.Context(), "", waived); err != nil {
			t.Fatalf("Receive waived nil return: %v", err)
		}
	}
	if got := f2qFilingActivityCount(t, s, app.TaxpayerRef); got != 1 {
		t.Fatalf("vat filing activity rows after waived nil = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT counts_as_activity::text FROM filing_return_activity WHERE event_id = $1`,
		waived.EventID); got != "false" {
		t.Fatalf("waived nil counts_as_activity = %q, want false", got)
	}
	if got := f2qProjectionCount(t, s); got != 2 {
		t.Fatalf("filing activity projection rows after nil duplicate = %d, want 2", got)
	}
}

func TestF2qFilingActivityConsumerCountsNilWhenPackKeepsDormantDuties(t *testing.T) {
	t.Parallel()
	c := fixedClockAt(fixedInstant)
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	pack.Filing.DormantPolicy = countrypack.FilingDormantKeep
	s := newTestServerWithPack(t, pack)
	app := approveBusiness(t, s, "000000252", "Gale", "Keeps", "500000.00", []any{})
	consumer := NewFilingActivityConsumer(s.store, s.clock, s.pack)
	event := f2qActivityEvent(app, "return-submitted:return-f2q:v1", true, "2026-12-10")
	if err := consumer.Receive(t.Context(), FilingActivityDestination, event); err != nil {
		t.Fatalf("Receive kept nil return: %v", err)
	}
	if got := f2qFilingActivityCount(t, s, app.TaxpayerRef); got != 1 {
		t.Fatalf("vat filing activity rows for kept nil = %d, want 1", got)
	}
	if got := scalarString(t, s.store,
		`SELECT counts_as_activity::text FROM filing_return_activity WHERE event_id = $1`,
		event.EventID); got != "true" {
		t.Fatalf("kept nil counts_as_activity = %q, want true", got)
	}
}

type f2qInvalidActivityEvent struct {
	name        string
	destination string
	mutate      func(*FilingActivityEvent)
	want        error
}

func TestF2qFilingActivityConsumerRefusesMalformedEventsWithoutWriting(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveBusiness(t, s, "000000253", "Hana", "Held", "500000.00", []any{})
	base := f2qActivityEvent(app, "return-submitted:return-f2q:v1", false, "2026-12-10")
	cases := []f2qInvalidActivityEvent{
		{"wrong destination", "other", func(*FilingActivityEvent) {}, nil},
		{"missing event", "", func(e *FilingActivityEvent) { e.EventID = "" }, domain.ErrMalformedPayload},
		{"missing taxpayer", "", func(e *FilingActivityEvent) { e.TaxpayerReference = "" }, domain.ErrMalformedPayload},
		{"missing registration", "", func(e *FilingActivityEvent) { e.RegistrationReference = "" }, domain.ErrMalformedPayload},
		{"missing return", "", func(e *FilingActivityEvent) { e.ReturnReference = "" }, domain.ErrMalformedPayload},
		{"zero version", "", func(e *FilingActivityEvent) { e.Version = 0 }, domain.ErrMalformedPayload},
		{"zero filed at", "", func(e *FilingActivityEvent) { e.FiledAt = time.Time{} }, domain.ErrMalformedPayload},
		{"bad filed on", "", func(e *FilingActivityEvent) { e.FiledOn = "2026-02-30" }, domain.ErrMalformedPayload},
	}
	consumer := NewFilingActivityConsumer(s.store, s.clock, s.pack)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertF2qRefusedActivityEvent(t, consumer, s, app, base, tc)
		})
	}
	assertF2qUnknownActivityRefused(t, consumer, s, base)
	assertF2qNilActivityConsumersRefused(t, s, base)
}

func assertF2qRefusedActivityEvent(t *testing.T, consumer *FilingActivityConsumer, s *testServer,
	app Application, base FilingActivityEvent, tc f2qInvalidActivityEvent,
) {
	t.Helper()
	event := base
	tc.mutate(&event)
	err := consumer.Receive(t.Context(), tc.destination, event)
	if err == nil || (tc.want != nil && !strings.Contains(err.Error(), tc.want.Error())) {
		t.Fatalf("Receive = %v, want error %v", err, tc.want)
	}
	if got := f2qProjectionCount(t, s); got != 0 {
		t.Fatalf("projection rows after refused event = %d, want 0", got)
	}
	if got := f2qFilingActivityCount(t, s, app.TaxpayerRef); got != 0 {
		t.Fatalf("filing activity rows after refused event = %d, want 0", got)
	}
}

func assertF2qUnknownActivityRefused(t *testing.T, consumer *FilingActivityConsumer, s *testServer, base FilingActivityEvent) {
	t.Helper()
	unknown := base
	unknown.EventID = "return-submitted:return-missing:v1"
	unknown.TaxpayerReference = "taxpayer-missing"
	if err := consumer.Receive(t.Context(), "", unknown); err == nil {
		t.Fatal("Receive unknown taxpayer = nil, want error")
	}
	if got := f2qProjectionCount(t, s); got != 0 {
		t.Fatalf("projection rows after unknown taxpayer = %d, want 0", got)
	}
}

func assertF2qNilActivityConsumersRefused(t *testing.T, s *testServer, base FilingActivityEvent) {
	t.Helper()
	var nilConsumer *FilingActivityConsumer
	if err := nilConsumer.Receive(t.Context(), "", base); err == nil {
		t.Fatal("nil consumer Receive = nil, want error")
	}
	if err := NewFilingActivityConsumer(nil, s.clock, s.pack).Receive(t.Context(), "", base); err == nil {
		t.Fatal("consumer without store Receive = nil, want error")
	}
}

func TestF2qFilingActivityPreventsDormancyAtBoundary(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	base := fixedInstant
	day := func(offset int) time.Time { return base.AddDate(0, 0, offset) }
	filingTaxpayer := approveBusiness(t, s, "000000254", "Iris", "Idle", "500000.00", []any{})
	idle := approveBusiness(t, s, "000000255", "Jude", "Away", "500000.00", []any{})
	consumer := NewFilingActivityConsumer(s.store, clk, s.pack)
	event := f2qActivityEvent(filingTaxpayer, "return-submitted:return-f2q:v1", false,
		day(360).Format("2006-01-02"))
	event.FiledAt = day(360)
	if err := consumer.Receive(t.Context(), FilingActivityDestination, event); err != nil {
		t.Fatalf("Receive accepted return: %v", err)
	}
	clk.Set(day(724))
	result := r9bRunDailyHTTP(t, s)
	if result.DormantCount != 1 || len(result.Dormant) != 1 || result.Dormant[0].Taxpayer != idle.TaxpayerRef {
		t.Fatalf("dormancy run = %+v, want only idle taxpayer dormant", result)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE reference = $1`,
		filingTaxpayer.TaxpayerRef); got != TaxpayerStatusActive {
		t.Fatalf("filing taxpayer status = %q, want active", got)
	}
	if got := r9bDormantEventCount(t, s, filingTaxpayer.TaxpayerRef); got != 0 {
		t.Fatalf("filing taxpayer dormancy events = %d, want 0", got)
	}
	if got := r9bDormantEventCount(t, s, idle.TaxpayerRef); got != 1 {
		t.Fatalf("idle taxpayer dormancy events = %d, want 1", got)
	}
}

func TestF2qWaivedNilReturnDoesNotPreventDormancy(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	clk := useMutableClock(t, s)
	base := fixedInstant
	day := func(offset int) time.Time { return base.AddDate(0, 0, offset) }
	app := approveBusiness(t, s, "000000256", "Kyle", "Nil", "500000.00", []any{})
	consumer := NewFilingActivityConsumer(s.store, clk, s.pack)
	event := f2qActivityEvent(app, "return-submitted:return-f2q:v1", true,
		day(360).Format("2006-01-02"))
	event.FiledAt = day(360)
	if err := consumer.Receive(t.Context(), FilingActivityDestination, event); err != nil {
		t.Fatalf("Receive waived nil return: %v", err)
	}
	clk.Set(day(724))
	result := r9bRunDailyHTTP(t, s)
	if result.DormantCount != 1 || len(result.Dormant) != 1 || result.Dormant[0].Taxpayer != app.TaxpayerRef {
		t.Fatalf("dormancy run after waived nil = %+v, want taxpayer dormant", result)
	}
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE reference = $1`,
		app.TaxpayerRef); got != TaxpayerStatusDormant {
		t.Fatalf("waived nil taxpayer status = %q, want dormant", got)
	}
	if got := f2qFilingActivityCount(t, s, app.TaxpayerRef); got != 0 {
		t.Fatalf("waived nil activity rows = %d, want 0", got)
	}
}

type fixedClockAt time.Time

func (c fixedClockAt) Now() time.Time { return time.Time(c) }
