package registration

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

func e6eDeliverFilingStart(t *testing.T, s *testServer, at time.Time, registration string) []FilingBackPeriod {
	t.Helper()
	startEvent := e6aLoadEvent(t, s, outbox.ActionFilingRegistrationStart)
	if startEvent.Data.RegistrationReference != registration {
		// Select the event for this registration explicitly when several exist.
		var raw []byte
		if err := s.store.QueryRow(t.Context(),
			`SELECT envelope FROM domain_events_outbox
			 WHERE event_type = $1 AND data->>'registration_reference' = $2
			 ORDER BY id LIMIT 1`,
			outbox.EventType(outbox.ActionFilingRegistrationStart), registration).Scan(&raw); err != nil {
			t.Fatalf("load filing start event for %s: %v", registration, err)
		}
		startEvent = e6aDecodeEnvelope(t, raw)
	}
	consumer := NewFilingRegistrationConsumer(s.store, clock.NewFixedClock(at))
	for attempt := 0; attempt < 2; attempt++ {
		if err := consumer.Receive(t.Context(), outbound.DestinationFiling, startEvent); err != nil {
			t.Fatalf("filing start delivery %d: %v", attempt, err)
		}
	}
	periods, err := consumer.BackPeriods(t.Context(), registration)
	if err != nil {
		t.Fatalf("list filing back periods: %v", err)
	}
	return periods
}

// Given a business liable from 1 April and approved on 1 June, when Filing
// receives the order twice, then the first monthly period is April and none
// precedes April.
func TestE6eCase1BackPeriodsStartAtStatutoryAprilApprovedJune(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	approvedAt := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	mc.Set(approvedAt)
	app := e6aSubmittedCompulsoryApp(t, s, tokenMakerA, "000000002")
	rec := s.request(t, tokenSupervisor, http.MethodPost, approvePath(app.Reference), approveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	approved := decodeApp(t, rec)
	registration := scalarString(t, s.store,
		`SELECT reference FROM type_registration WHERE taxpayer = $1 AND type = 'vat'`, approved.TaxpayerRef)

	periods := e6eDeliverFilingStart(t, s, approvedAt, registration)
	if len(periods) == 0 {
		t.Fatal("filing back periods = empty, want monthly periods from April")
	}
	if periods[0].Period != "2026-04" || periods[0].PeriodStart != "2026-04-01" ||
		periods[0].EffectiveDate != e6aStatutoryDate || periods[0].TaxType != "vat" {
		t.Fatalf("first filing back period = %+v, want April 2026 from statutory start", periods[0])
	}
	for _, period := range periods {
		if period.Period < "2026-04" || period.PeriodStart < e6aStatutoryDate || period.EffectiveDate != e6aStatutoryDate {
			t.Fatalf("back period precedes statutory April: %+v", period)
		}
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM filing_back_period WHERE registration = $1 AND period < '2026-04'`,
		registration); got != 0 {
		t.Fatalf("back periods before April = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM filing_registration_start WHERE registration = $1 AND tin = $2`,
		registration, approved.Taxpayer.TIN); got != 1 {
		t.Fatalf("stored filing start with TIN rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM filing_back_period WHERE registration = $1 AND period = '2026-04'`,
		registration); got != 1 {
		t.Fatalf("April back period rows after replay = %d, want 1", got)
	}
}

// Given 1 existing TIN with audit proof and no consent, when an independent
// supervisor adds VAT, then the authority source persists and 1 formal notice
// uses the existing TIN.
func TestE6eCase2ExistingTINAuditProofNoConsentAddsVAT(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	mc := useMutableClock(t, s)
	approvedAt := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	mc.Set(approvedAt)
	existing := approveBusiness(t, s, "000000082", "Liam", "Lima", "500000.00", []any{})
	existingTIN := existing.Taxpayer.TIN
	req := s.request(t, tokenMakerA, http.MethodPost, laterTaxTypesPath(existingTIN),
		mustJSON(t, map[string]any{
			"selections": []any{map[string]any{"type": "vat"}},
			"compulsory": map[string]any{
				"source": "audit", "evidence_reference": e6aEvidence, "statutory_start": "2026-04-01",
			},
		}), "")
	assertStatus(t, req, http.StatusOK)
	batch := decodeTypeBatch(t, req)
	ref := batch.Registrations[0].Reference

	approve := s.request(t, tokenSupervisor, http.MethodPost, typeActionPath(existingTIN, ref, "approve"), approveBody(t, 1), "")
	assertStatus(t, approve, http.StatusOK)
	approved := decodeTypeRegistration(t, approve)
	if approved.State != TypeRegistrationStateActive || approved.Compulsory == nil ||
		approved.Compulsory.Source != "audit" || approved.Compulsory.EvidenceReference != e6aEvidence {
		t.Fatalf("approved compulsory VAT = %+v", approved)
	}
	if got := scalarString(t, s.store,
		`SELECT compulsory_source || '|' || compulsory_evidence_reference || '|' || approved_by
		 FROM type_registration WHERE reference = $1`, ref); got != "audit|"+e6aEvidence+"|principal-supervisor-a" {
		t.Fatalf("persisted authority source = %q", got)
	}
	if got := scalarString(t, s.store,
		`SELECT tin FROM taxpayer WHERE reference = $1`, existing.TaxpayerRef); got != existingTIN {
		t.Fatalf("existing TIN changed to %q, want %q", got, existingTIN)
	}
	if got := e6aOutboxCount(t, s, outbox.ActionCompulsoryRegistrationNotice); got != 1 {
		t.Fatalf("formal notices = %d, want 1", got)
	}
	notice := e6aLoadEvent(t, s, outbox.ActionCompulsoryRegistrationNotice)
	if notice.Data.TIN != existingTIN || notice.Data.Recipient != "principal-owner" ||
		notice.Data.TaxType != "vat" || notice.Data.Reason != "audit" ||
		notice.Data.EffectiveDate != "2026-04-01" {
		t.Fatalf("formal notice = %+v, want existing TIN %s", notice, existingTIN)
	}
	startEvent := e6aLoadEvent(t, s, outbox.ActionFilingRegistrationStart)
	if startEvent.Data.TIN != existingTIN || startEvent.Data.EffectiveDate != "2026-04-01" {
		t.Fatalf("filing start event = %+v, want existing TIN %s", startEvent, existingTIN)
	}
	periods := e6eDeliverFilingStart(t, s, approvedAt, ref)
	if len(periods) == 0 || periods[0].Period != "2026-04" || periods[0].TIN != existingTIN ||
		periods[0].Taxpayer != existing.TaxpayerRef {
		t.Fatalf("filing back periods = %+v, want April on existing TIN %s", periods, existingTIN)
	}
}

func TestE6eFilingBackPeriodHelpersRejectInvalidInputs(t *testing.T) {
	t.Parallel()
	if err := recordFilingRegistrationInstruction(t.Context(), nil, FilingRegistrationInstruction{}); err == nil {
		t.Fatal("nil transaction error = nil, want error")
	}
	cases := []FilingRegistrationInstruction{
		{Reference: "ref"},
		{Reference: "ref", EventID: "evt", Registration: "r", Taxpayer: "t", TaxType: "vat", EffectiveDate: "bad-date"},
		{Reference: "ref", EventID: "evt", Registration: "r", Taxpayer: "t", TaxType: "vat", EffectiveDate: "2026-04-01"},
	}
	for i, tc := range cases {
		err := newTestServer(t).store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			return recordFilingRegistrationInstruction(ctx, tx, tc)
		})
		if err == nil {
			t.Fatalf("invalid instruction %d error = nil, want error", i)
		}
	}
	start := time.Date(2026, 4, 1, 0, 0, 0, 0, time.UTC)
	instruction := FilingRegistrationInstruction{
		Reference: "ref", EventID: "evt", Registration: "typereg-e6e", Taxpayer: "taxpayer-e6e",
		TaxType: "vat", EffectiveDate: "2026-04-01", TIN: "12345678",
	}
	if _, err := backPeriodsForStart(instruction, start); err == nil {
		t.Fatal("missing applied time error = nil, want error")
	}
	instruction.AppliedAt = time.Date(2026, 3, 31, 0, 0, 0, 0, time.UTC)
	if _, err := backPeriodsForStart(instruction, start); err == nil {
		t.Fatal("applied before effective error = nil, want error")
	}
	instruction.AppliedAt = time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC)
	instruction.TIN = ""
	if _, err := backPeriodsForStart(instruction, start); err != nil {
		// Empty TIN remains allowed for legacy events; only inputs above error.
		t.Fatalf("valid back period input = %v", err)
	}
	s := newTestServer(t)
	consumer := NewFilingRegistrationConsumer(nil, nil)
	if _, err := consumer.BackPeriods(context.Background(), "typereg-e6e"); err == nil {
		t.Fatal("nil store back periods error = nil, want error")
	}
	consumer = NewFilingRegistrationConsumer(s.store, s.clock)
	if _, err := consumer.BackPeriods(t.Context(), "missing-registration"); err != nil {
		t.Fatalf("empty back period listing = %v, want nil", err)
	}
}

func TestE6eFilingConsumerStoreErrorPaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ctx := t.Context()
	boom := errors.New("boom")
	failingTx := &e12eScriptedTx{execErr: boom}
	if err := recordCompulsoryApplicationApproval(ctx, failingTx, "draft-1", "actor", fixedInstant); err == nil {
		t.Fatal("recordCompulsoryApplicationApproval failing tx = nil, want error")
	}
	if err := setTypeRegistrationApproval(ctx, failingTx, "typereg-1", "actor", nil); err == nil {
		t.Fatal("setTypeRegistrationApproval failing tx = nil, want error")
	}
	instruction := FilingRegistrationInstruction{
		Reference: "ref", EventID: "evt", Registration: "typereg-e6e", Taxpayer: "taxpayer-e6e",
		TaxType: "vat", EffectiveDate: "2026-04-01", TIN: "12345678",
	}
	if err := recordFilingRegistrationInstruction(ctx, failingTx, instruction); err == nil {
		t.Fatal("recordFilingRegistrationInstruction failing tx = nil, want error")
	}
	data := typeActionContext{
		partyInfo: partyRecord{Owner: "", Office: "A"},
		taxpayer:  TaxpayerSummary{Reference: "taxpayer-e6e", TIN: "12345678"},
		reg:       TypeRegistration{Compulsory: &CompulsoryRegistration{Source: "audit"}},
	}
	if err := s.svc.applyCompulsoryTypeApprovalEffects(ctx, failingTx, data, "actor", "req", "2026-04-01", fixedInstant); err == nil {
		t.Fatal("applyCompulsoryTypeApprovalEffects failing tx = nil, want error")
	}
	consumer := NewFilingRegistrationConsumer(s.store, s.clock)
	s.store.Close()
	if _, err := consumer.BackPeriods(ctx, "typereg-e6e"); err == nil {
		t.Fatal("BackPeriods on closed store = nil, want error")
	}
	if _, err := consumer.Instructions(ctx); err == nil {
		t.Fatal("Instructions on closed store = nil, want error")
	}
}
