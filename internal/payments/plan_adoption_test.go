package payments

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type senderFamilyPlanStub struct {
	positions map[string]PlanPosition
	err       error
	calls     []string
}

func (s *senderFamilyPlanStub) PlanPosition(_ context.Context,
	planReference string,
) (PlanPosition, error) {
	s.calls = append(s.calls, planReference)
	if s.err != nil {
		return PlanPosition{}, s.err
	}
	position, ok := s.positions[planReference]
	if !ok {
		return PlanPosition{}, domain.ErrNotFound
	}
	return position, nil
}

func planAdoptionOfficer() auth.Principal {
	return auth.Principal{
		ID: "principal-payments", Roles: []auth.Role{RolePaymentsOfficer},
		Office: "A", Offices: []auth.Office{"A"},
	}
}

func planAdoptionPosition(state string) PlanPosition {
	return PlanPosition{
		AccountReference: "ACC-1", RegistrationReference: "REG-1",
		TaxpayerReference: "TP-1", TaxType: "vat", Currency: "example",
		State: state,
		Instalments: []PlanInstalmentFact{
			{Number: 1, LiabilityReference: "LIAB-1", DueDate: "2027-01-01", Amount: "500.00", State: "open"},
			{Number: 2, LiabilityReference: "LIAB-2", DueDate: "2027-02-01", Amount: "550.00", State: "open"},
		},
	}
}

func newPlanAdoptionService(t *testing.T, stub *senderFamilyPlanStub,
) (*SenderFamilyService, *Store, time.Time) {
	t.Helper()
	pack, c := planTestPack(t)
	st := openHistoryStore(t)
	svc := NewSenderFamilyService(SenderFamilyDeps{
		Store: st, Clock: c, Ledger: &senderFamilyLedgerStub{}, PlanLedger: stub, Pack: pack,
	})
	return svc, st, c.Now().UTC()
}

func takeOverPlanFamily(t *testing.T, svc *SenderFamilyService) {
	t.Helper()
	if _, err := svc.Takeover(t.Context(), planAdoptionOfficer(), "req-takeover", "plan"); err != nil {
		t.Fatalf("plan takeover: %v", err)
	}
}

func adoptPlanForTest(t *testing.T, svc *SenderFamilyService, reference string) SenderFamilyAdoption {
	t.Helper()
	adoption, err := svc.Adopt(t.Context(), planAdoptionOfficer(), "req-adopt", "plan",
		SenderFamilyAdoptionRequest{Reference: reference})
	if err != nil {
		t.Fatalf("adopt plan %s: %v", reference, err)
	}
	return adoption
}

func loadAdoptedPlan(t *testing.T, st *Store, reference string) Plan {
	t.Helper()
	row, found, err := loadPlanByReference(t.Context(), st, reference)
	if err != nil || !found {
		t.Fatalf("load adopted plan %s: found=%t err=%v", reference, found, err)
	}
	record, err := loadPlanRecord(t.Context(), st, row)
	if err != nil {
		t.Fatal(err)
	}
	view, err := record.view()
	if err != nil {
		t.Fatal(err)
	}
	return view
}

func TestPlanFamilyTakeoverAdoptsActivePlanAndCompletesOnce(t *testing.T) {
	t.Parallel()
	stub := &senderFamilyPlanStub{positions: map[string]PlanPosition{
		"PLAN-1": planAdoptionPosition("active"),
	}}
	svc, st, instant := newPlanAdoptionService(t, stub)
	takeOverPlanFamily(t, svc)
	adoption := adoptPlanForTest(t, svc, "PLAN-1")
	if adoption.Family != "plan" || adoption.Reference != "PLAN-1" || !adoption.AdoptedAt.Equal(instant) {
		t.Fatalf("adoption = %+v, want PLAN-1 at %s", adoption, instant)
	}
	plan := loadAdoptedPlan(t, st, "PLAN-1")
	if plan.State != PlanStateActive || plan.Instalments != 2 || plan.Arrears != "1050.00" ||
		len(plan.Schedule) != 2 || plan.Schedule[0].Capital != "500.00" ||
		plan.Schedule[1].Capital != "550.00" || plan.Track != planAdoptedTrack ||
		plan.Method != planAdoptedMethod || !plan.AcceptedTerms {
		t.Fatalf("adopted plan = %+v", plan)
	}
	if len(plan.InstalmentLiabilityReferences) != 2 ||
		plan.InstalmentLiabilityReferences[0] != "LIAB-1" ||
		plan.InstalmentLiabilityReferences[1] != "LIAB-2" {
		t.Fatalf("adopted references = %v", plan.InstalmentLiabilityReferences)
	}
	consumePlanSettledForAdoption(t, st, instant, "PLAN-1")
	assertCompletedAdoptedPlan(t, st, "PLAN-1")
	consumePlanSettledForAdoption(t, st, instant.Add(time.Minute), "PLAN-1")
	assertCompletedAdoptedPlan(t, st, "PLAN-1")
	repeat := adoptPlanForTest(t, svc, "PLAN-1")
	if repeat != adoption || len(stub.calls) != 1 {
		t.Fatalf("repeat adoption = %+v calls=%v", repeat, stub.calls)
	}
}

func consumePlanSettledForAdoption(t *testing.T, st *Store, instant time.Time,
	reference string,
) {
	t.Helper()
	c := clock.NewFixedClock(instant)
	consumer := NewAnswerConsumer(st, c, PlanAnswerHandlers(st, c))
	event := planAnswerEvent("evt-settle-"+instant.Format(time.RFC3339), PlanSettledAction,
		reference, planSettledEventBody(t, reference, "JRN-ADOPTED"))
	if err := consumer.Consume(t.Context(), event); err != nil {
		t.Fatalf("consume plan_settled: %v", err)
	}
}

func assertCompletedAdoptedPlan(t *testing.T, st *Store, reference string) {
	t.Helper()
	plan := loadAdoptedPlan(t, st, reference)
	if plan.State != PlanStateCompleted || planOutboxCount(t, st, PlanCompletedType, reference) != 1 ||
		planCompletionHistoryCount(t, testPlanFixtureForStore(t, st), reference) != 1 {
		t.Fatalf("completed adopted plan = %+v", plan)
	}
}

func testPlanFixtureForStore(t *testing.T, st *Store) *planServiceFixture {
	t.Helper()
	return &planServiceFixture{st: st}
}

func TestPlanAdoptionOfSettledPlanUsesLedgerSchedule(t *testing.T) {
	t.Parallel()
	position := planAdoptionPosition("settled")
	position.Instalments[0].State = "settled"
	position.Instalments[1].State = "settled"
	stub := &senderFamilyPlanStub{positions: map[string]PlanPosition{"PLAN-DONE": position}}
	svc, st, _ := newPlanAdoptionService(t, stub)
	takeOverPlanFamily(t, svc)
	adoptPlanForTest(t, svc, "PLAN-DONE")
	plan := loadAdoptedPlan(t, st, "PLAN-DONE")
	if plan.State != PlanStateCompleted || len(plan.Schedule) != 2 ||
		plan.Schedule[1].DueDate != "2027-02-01" || plan.Schedule[1].Capital != "550.00" ||
		len(plan.InstalmentLiabilityReferences) != 2 {
		t.Fatalf("settled adopted plan = %+v", plan)
	}
}

func TestPlanAdoptionSyncsExistingPlanRecord(t *testing.T) {
	t.Parallel()
	f := newPlanServiceFixture(t, "5000.00")
	draft := createPlanThroughHTTP(t, NewPlanHandler(f.svc), planOwner(), planCreateBody(10, true))
	position := planAdoptionPosition("active")
	position.Instalments = make([]PlanInstalmentFact, draft.Instalments)
	for index := range position.Instalments {
		number := index + 1
		position.Instalments[index] = PlanInstalmentFact{
			Number: number, LiabilityReference: "LIAB-" + strings.Repeat("0", number-1) + "1",
			DueDate: time.Date(2027, time.Month(number), 1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly),
			Amount:  "500.00", State: "open",
		}
	}
	stub := &senderFamilyPlanStub{positions: map[string]PlanPosition{draft.Reference: position}}
	svc := NewSenderFamilyService(SenderFamilyDeps{
		Store: f.st, Clock: f.clock, Ledger: &senderFamilyLedgerStub{},
		PlanLedger: stub, Pack: f.pack,
	})
	takeOverPlanFamily(t, svc)
	adoptPlanForTest(t, svc, draft.Reference)
	plan := loadAdoptedPlan(t, f.st, draft.Reference)
	if plan.State != PlanStateActive || len(plan.InstalmentLiabilityReferences) != 10 ||
		plan.Revision != draft.Revision+1 || len(plan.Schedule) != 10 ||
		plan.Schedule[0].Capital == "" {
		t.Fatalf("synced plan = %+v", plan)
	}
	entries, err := audit.ReadHistory(t.Context(), f.st, draft.Reference)
	if err != nil || !hasPlanHistoryAction(entries, planActionAdopted) {
		t.Fatalf("adoption history = %+v, %v", entries, err)
	}
	err = f.st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		row, found, loadErr := loadPlanByReference(ctx, tx, draft.Reference)
		if loadErr != nil || !found {
			return loadErr
		}
		return svc.syncAdoptedPlan(ctx, tx, planAdoptionOfficer(), "req-again", row, position)
	})
	if err != nil {
		t.Fatalf("sync already adopted plan: %v", err)
	}
}

func hasPlanHistoryAction(entries []audit.HistoryEntry, action string) bool {
	for _, entry := range entries {
		if entry.Action == action && entry.TargetKind == planTargetKind {
			return true
		}
	}
	return false
}

func TestPlanAdoptionRequiresLedgerAndValidPosition(t *testing.T) {
	t.Parallel()
	svc, _, _ := newPlanAdoptionService(t, &senderFamilyPlanStub{})
	takeOverPlanFamily(t, svc)
	if _, err := svc.Adopt(t.Context(), planAdoptionOfficer(), "req", "plan",
		SenderFamilyAdoptionRequest{Reference: "PLAN-UNKNOWN"}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown plan adoption = %v", err)
	}
	noPlanLedger := NewSenderFamilyService(SenderFamilyDeps{
		Store: svc.store, Clock: svc.clock, Ledger: &senderFamilyLedgerStub{},
	})
	if _, err := noPlanLedger.Adopt(t.Context(), planAdoptionOfficer(), "req", "plan",
		SenderFamilyAdoptionRequest{Reference: "PLAN-1"}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("plan adoption without ledger = %v", err)
	}
}

func planAdoptionNow() time.Time {
	return time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
}

func TestPlanAdoptionPureHelpers(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	officer := planAdoptionOfficer()
	now := planAdoptionNow()
	position := planAdoptionPosition("active")
	record, err := buildAdoptedPlanRecord(pack, officer, "PLAN-1", position, now)
	if err != nil || record.row.State != PlanStateActive || record.row.TermMonths != 2 ||
		record.row.ArrearsMinor != 105_000 || len(record.instalments) != 2 ||
		len(record.instalments[0].DueDate) == 0 {
		t.Fatalf("adopted record = %+v, %v", record, err)
	}
	settled := position
	settled.State = "settled"
	record, err = buildAdoptedPlanRecord(pack, officer, "PLAN-1", settled, now)
	if err != nil || record.row.State != PlanStateCompleted {
		t.Fatalf("settled record = %+v, %v", record, err)
	}
	for _, tc := range planAdoptionInvalidCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bad := tc.mutate(position)
			if _, err := buildAdoptedPlanRecord(pack, officer, "PLAN-1", bad, now); !errors.Is(err, domain.ErrUnavailable) {
				t.Fatalf("invalid position accepted: %v", err)
			}
		})
	}
}

func TestPlanAdoptionPureRejectsBadPackAndSchedule(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	officer := planAdoptionOfficer()
	now := planAdoptionNow()
	position := planAdoptionPosition("active")
	badPack := *pack
	badPack.Currency = ""
	badPosition := position
	badPosition.Currency = ""
	cases := []struct {
		name string
		call func() error
	}{
		{"nil pack", func() error {
			_, err := buildAdoptedPlanRecord(nil, officer, "PLAN-1", position, now)
			return err
		}},
		{"blank actor", func() error {
			_, err := buildAdoptedPlanRecord(pack, auth.Principal{}, "PLAN-1", position, now)
			return err
		}},
		{"nil schedule pack", func() error {
			_, err := buildAdoptedPlanSchedule(nil, "PLAN-1", position.Instalments)
			return err
		}},
		{"empty schedule", func() error {
			_, err := buildAdoptedPlanSchedule(pack, "PLAN-1", nil)
			return err
		}},
		{"blank currency", func() error {
			_, err := buildAdoptedPlanRecord(&badPack, officer, "PLAN-1", badPosition, now)
			return err
		}},
		{"instalment money unit", func() error {
			_, err := adoptedPlanInstalment(&badPack, "PLAN-1", 0, position.Instalments[0],
				map[string]bool{}, "0.00")
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := tc.call(); !errors.Is(err, domain.ErrUnavailable) {
				t.Fatalf("%s = %v", tc.name, err)
			}
		})
	}
	if state, ok := adoptedPlanState("unwound"); ok || state != "" {
		t.Fatalf("unwound state accepted = %q", state)
	}
}

func TestPlanAdoptionPureRejectsOverflowingSchedule(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	many := make([]PlanInstalmentFact, 1200)
	for index := range many {
		many[index] = PlanInstalmentFact{
			Number: index + 1, LiabilityReference: "LIAB-OVERFLOW-" + strconv.Itoa(index),
			DueDate: "2027-01-01", Amount: "99999999999999.99", State: "open",
		}
	}
	if _, err := buildAdoptedPlanSchedule(pack, "PLAN-1", many); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("overflowing schedule = %v", err)
	}
}

type planAdoptionInvalidCase struct {
	name   string
	mutate func(PlanPosition) PlanPosition
}

func planAdoptionInvalidCases() []planAdoptionInvalidCase {
	return []planAdoptionInvalidCase{
		{"unwound plan", func(p PlanPosition) PlanPosition { p.State = "unwound"; return p }},
		{"wrong currency", func(p PlanPosition) PlanPosition { p.Currency = "other"; return p }},
		{"blank account", func(p PlanPosition) PlanPosition { p.AccountReference = " "; return p }},
		{"blank registration", func(p PlanPosition) PlanPosition { p.RegistrationReference = ""; return p }},
		{"blank taxpayer", func(p PlanPosition) PlanPosition { p.TaxpayerReference = ""; return p }},
		{"blank tax type", func(p PlanPosition) PlanPosition { p.TaxType = ""; return p }},
		{"no instalments", func(p PlanPosition) PlanPosition { p.Instalments = nil; return p }},
		{"number gap", func(p PlanPosition) PlanPosition { p.Instalments[0].Number = 2; return p }},
		{"duplicate reference", func(p PlanPosition) PlanPosition {
			p.Instalments[1].LiabilityReference = p.Instalments[0].LiabilityReference
			return p
		}},
		{"blank reference", func(p PlanPosition) PlanPosition { p.Instalments[0].LiabilityReference = " "; return p }},
		{"bad date", func(p PlanPosition) PlanPosition { p.Instalments[0].DueDate = "not-a-day"; return p }},
		{"bad amount", func(p PlanPosition) PlanPosition { p.Instalments[0].Amount = "x"; return p }},
		{"zero amount", func(p PlanPosition) PlanPosition { p.Instalments[0].Amount = "0.00"; return p }},
		{"overflowing total", func(p PlanPosition) PlanPosition {
			p.Instalments[0].Amount = "92233720368547758.07"
			p.Instalments[1].Amount = "92233720368547758.07"
			return p
		}},
	}
}

func TestPlanAdoptionHandlerReturnsCreatedAndMapsLedgerFailure(t *testing.T) {
	t.Parallel()
	position := planAdoptionPosition("active")
	stub := &senderFamilyPlanStub{positions: map[string]PlanPosition{"PLAN-1": position}}
	svc, _, _ := newPlanAdoptionService(t, stub)
	takeOverPlanFamily(t, svc)
	handler := NewSenderFamilyHandler(svc)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/payment-sender-families/plan/adoptions",
		strings.NewReader(`{"reference":"PLAN-1"}`))
	req = req.WithContext(auth.WithPrincipal(req.Context(), planAdoptionOfficer()))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("plan adoption handler = %d %s", rec.Code, rec.Body)
	}
	stub.err = errors.New("ledger unavailable")
	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		"/api/v1/payment-sender-families/plan/adoptions",
		strings.NewReader(`{"reference":"PLAN-2"}`))
	req = req.WithContext(auth.WithPrincipal(req.Context(), planAdoptionOfficer()))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("plan adoption ledger failure = %d %s", rec.Code, rec.Body)
	}
}
