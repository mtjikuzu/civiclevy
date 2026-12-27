package registration

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/taxpayer"
)

func newE3dServerAt(t *testing.T, at time.Time, opts ...Option) *testServer {
	t.Helper()
	c := clock.NewFixedClock(at)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	st := storetest.NewRegistry(t, store.WithoutRuntimeRole())
	writer := audit.NewWriter(c)
	partySvc := party.NewService(st, pack, writer, c)
	partySvc.SetEvidenceScanner(func(context.Context, []byte) (string, error) { return "clean", nil })
	dupSvc := duplicate.NewService(st, pack, writer, c)
	tinSvc := taxpayer.NewService(st, pack, writer, c)
	ledger := newSeededLedger()
	opts = append(append([]Option{WithBalancePort(ledger)}, defaultFilingOptions()...), opts...)
	svc := NewService(st, pack, dupSvc, testAllocator{svc: tinSvc}, writer, c, opts...)
	regHandler := NewHandler(svc)
	timelineHandler := audit.NewTimelineHandler(audit.NewTimelineService(st, writer, c))
	handler := server.New(
		c,
		server.ReadinessFunc(func(context.Context) error { return nil }),
		slog.New(slog.DiscardHandler),
		testResolver(),
		server.WithRoute("/api/v1/audit/", timelineHandler),
		server.WithRoute("/api/v1/parties/", party.NewHandler(partySvc)),
		server.WithRoute("/api/v1/registrations/", regHandler),
		server.WithRoute("/api/v1/taxpayers/", regHandler),
		server.WithRoute("/api/v1/profile", regHandler),
		server.WithRoute("/api/v1/", regHandler),
	)
	s := &testServer{
		store: st, svc: svc, partySvc: partySvc, dupSvc: dupSvc,
		tinSvc: tinSvc, handler: handler, clock: c, pack: pack, writer: writer,
		ledger: ledger, civilRecords: make(map[string]map[string]bool),
	}
	civilSimulation := svc.simulations[civil]
	baseMatch := civilSimulation.match
	civilSimulation.match = func(fields map[string]string) bool {
		if baseMatch != nil && baseMatch(fields) {
			return true
		}
		s.civilMu.RLock()
		names := s.civilRecords[fields["document_number"]]
		knownName := names[fields["official_name"]]
		s.civilMu.RUnlock()
		return knownName && fields["issuer"] == "HOME" && fields["document_kind"] == "card" &&
			fields["birth_date"] == "1990-01-01"
	}
	svc.simulations[civil] = civilSimulation
	return s
}

func newE3dFixtureAt(t *testing.T, at time.Time, number, given, family string, types ...string) *e3bFixture {
	t.Helper()
	if len(types) == 0 {
		types = []string{"vat"}
	}
	open := NewLocalOpenCasesAdapter()
	filing := newSuspensionFilingAdapter()
	s := newE3dServerAt(t, at, WithOpenCasesPort(open), WithSuspensionFilingPort(filing))
	clk := useMutableClock(t, s)
	clk.Set(at)
	app := approveBusiness(t, s, number, given, family, "500000.00", []any{})
	today := at.Format("2006-01-02")
	active := activateTypes(t, s, app.Taxpayer.TIN, today, types...)
	target, ok := active["vat"]
	if !ok {
		target = active[types[0]]
	}
	seedZeroBalances(t, s, activeReferences(active)...)
	return &e3bFixture{
		s: s, app: app, active: active, vat: target,
		open: open, filing: filing,
	}
}

func e3dSuspendTarget(t *testing.T, fx *e3bFixture) {
	t.Helper()
	suspended := proposeAndApproveStatus(t, fx.s, fx.app.Taxpayer.TIN, fx.vat.Reference,
		TypeStatusProposalSuspended, "compliance suspension", nil)
	if suspended.State != TypeRegistrationStateSuspended {
		t.Fatalf("suspended registration = %+v", suspended)
	}
}

func e3dProposeReactivation(t *testing.T, fx *e3bFixture, token, eventDate string) TypeStatusRequest {
	t.Helper()
	rec := fx.s.request(t, token, http.MethodPost, typeStatusRequestsPath(fx.app.Taxpayer.TIN, fx.vat.Reference),
		proposeStatusBody(t, 1, TypeStatusProposalReactivate, "taxable supplies resumed",
			map[string]any{"supporting_reference": "CURE-E3D-1", "event_date": eventDate}), "")
	assertStatus(t, rec, http.StatusOK)
	return decodeTypeStatusRequest(t, rec)
}

func e3dOutboxEventCount(t *testing.T, s *testServer, action, effectiveDate string) int64 {
	t.Helper()
	if effectiveDate == "" {
		return scalarInt(t, s.store,
			`SELECT count(*) FROM domain_events_outbox WHERE event_type = $1`,
			outbox.EventType(action))
	}
	return scalarInt(t, s.store,
		`SELECT count(*) FROM domain_events_outbox
		 WHERE event_type = $1 AND data->>'effective_date' = $2`,
		outbox.EventType(action), effectiveDate)
}

func e3dAssertNoReinstatementOutbox(t *testing.T, s *testServer) {
	t.Helper()
	for _, action := range []string{outbox.ActionFilingResumption, outbox.ActionCertificateReplacement} {
		if got := e3dOutboxEventCount(t, s, action, ""); got != 0 {
			t.Fatalf("%s outbox rows = %d, want 0", action, got)
		}
	}
}

func e3dAssertSuspendedWithoutOutbox(t *testing.T, fx *e3bFixture, registrationRef string) {
	t.Helper()
	if got := e3bRegistrationState(t, fx, registrationRef); got != TypeRegistrationStateSuspended {
		t.Fatalf("tax type state = %q, want suspended", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM type_registration_status_request
		 WHERE registration = $1 AND proposed_state = 'active' AND decision_state = 'approved'`,
		registrationRef); got != 0 {
		t.Fatalf("approved reactivation requests = %d, want 0", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT COALESCE(to_char(decided_at AT TIME ZONE 'UTC', 'YYYY-MM-DD'), '')
		 FROM type_registration_status_request
		 WHERE registration = $1 AND proposed_state = 'active'
		 ORDER BY created_at DESC, reference DESC LIMIT 1`, registrationRef); got != "" {
		t.Fatalf("reactivation decided_at = %q, want no recorded effective date", got)
	}
	e3dAssertNoReinstatementOutbox(t, fx.s)
}

func e3dAgeBankEvidence(t *testing.T, s *testServer, partyRef string, days int) {
	t.Helper()
	execR7bSQL(t, s,
		`UPDATE verification_check c
		 SET attempted_at = c.attempted_at - make_interval(days => $2),
		     resolved_at = COALESCE(c.resolved_at, c.attempted_at) - make_interval(days => $2)
		 FROM party_application a
		 WHERE c.application = a.reference
		   AND c.provider = 'bank'
		   AND (a.party_ref = $1 OR a.reference = (SELECT application FROM party WHERE reference = $1))`,
		partyRef, days)
}

func e3dAgeProfileEvidence(t *testing.T, s *testServer, partyRef string, days int) {
	t.Helper()
	execR7bSQL(t, s,
		`UPDATE party_profile_version v
		 SET recorded_at = v.recorded_at - make_interval(days => $2)
		 FROM party p
		 WHERE v.party = p.reference AND v.revision = p.revision AND p.reference = $1`,
		partyRef, days)
}

func e3dRemoveProfileField(t *testing.T, s *testServer, partyRef, field string) {
	t.Helper()
	execR7bSQL(t, s,
		`UPDATE party_profile_version v
		 SET profile = v.profile - $2
		 FROM party p
		 WHERE v.party = p.reference AND v.revision = p.revision AND p.reference = $1`,
		partyRef, field)
}

func TestE3dCase1StaleBankEvidenceBlocksReactivation(t *testing.T) {
	t.Parallel()
	fx := newE3dFixtureAt(t, fixedInstant, "000000801", "Nora", "North")
	e3dSuspendTarget(t, fx)
	e3dAgeBankEvidence(t, fx.s, fx.app.Party, 60)
	today := fixedInstant.Format("2006-01-02")
	statusReq := e3dProposeReactivation(t, fx, tokenMakerA, today)

	rec := fx.s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, statusReq.Reference, "approve"),
		actionBody(t, 1, "stale bank evidence"), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	if issue, ok := findIssue(decodeProblem(t, rec).Errors, "/profile/bank_reference"); !ok || issue.Reason != reinstatementEvidenceStale {
		t.Fatalf("stale bank evidence issues = %+v", decodeProblem(t, rec).Errors)
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateSuspended {
		t.Fatalf("VAT state after blocked approval = %q, want suspended", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT decision_state FROM type_registration_status_request WHERE reference = $1`,
		statusReq.Reference); got != TypeStatusRequestPending {
		t.Fatalf("status request state after blocked approval = %q, want pending", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM type_registration_status_request
		 WHERE reference = $1 AND decided_at IS NOT NULL`, statusReq.Reference); got != 0 {
		t.Fatalf("blocked approval recorded a decision timestamp = %d, want 0", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT COALESCE(to_char(effective_start, 'YYYY-MM-DD'), '') FROM type_registration WHERE reference = $1`,
		fx.vat.Reference); got != today {
		t.Fatalf("effective_start changed after blocked approval = %q, want %q", got, today)
	}
	e3dAssertNoReinstatementOutbox(t, fx.s)
}

func TestE3dCase2ApprovalQueuesEffectiveDatedEventsAndReplayIsIdempotent(t *testing.T) {
	t.Parallel()
	const effective = "2026-07-01"
	at := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	fx := newE3dFixtureAt(t, at, "000000802", "Omar", "Oak")
	e3dSuspendTarget(t, fx)
	statusReq := e3dProposeReactivation(t, fx, tokenMakerA, effective)

	decisionPath := typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, statusReq.Reference, "approve")
	approve := fx.s.request(t, tokenCheckerA, http.MethodPost, decisionPath, actionBody(t, 1, "verified"), "")
	assertStatus(t, approve, http.StatusOK)
	reg := decodeTypeRegistration(t, approve)
	e3dAssertReactivationApproved(t, reg, effective, statusReq)
	e3dAssertReinstatementQueued(t, fx, effective, "initial")

	decidedBefore := e3dReadOutboxStatusDecidedAt(t, fx, statusReq.Reference)
	replay := fx.s.request(t, tokenCheckerA, http.MethodPost, decisionPath, actionBody(t, 1, "verified"), "")
	assertStatus(t, replay, http.StatusOK)
	again := decodeTypeRegistration(t, replay)
	if again.Reference != reg.Reference || again.State != TypeRegistrationStateActive || again.EffectiveDate != effective {
		t.Fatalf("replayed registration = %+v, want active effective %s", again, effective)
	}
	if decidedAfter := e3dReadOutboxStatusDecidedAt(t, fx, statusReq.Reference); decidedAfter != decidedBefore {
		t.Fatalf("replay changed decided_at = %q, want %q", decidedAfter, decidedBefore)
	}
	e3dAssertReinstatementQueued(t, fx, effective, "replay")
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.vat.Reference, ActionTypeRegistrationReactivated); got != 1 {
		t.Fatalf("reactivation history rows after replay = %d, want 1", got)
	}
}

func e3dAssertReactivationApproved(t *testing.T, reg TypeRegistration, effective string, statusReq TypeStatusRequest) {
	t.Helper()
	if reg.State != TypeRegistrationStateActive || reg.EffectiveDate != effective {
		t.Fatalf("reactivated registration = %+v, want active effective %s", reg, effective)
	}
	foundStatus := false
	for _, request := range reg.StatusRequests {
		if request.Reference == statusReq.Reference {
			foundStatus = true
			if request.DecisionState != TypeStatusRequestApproved || request.EffectiveDate != effective {
				t.Fatalf("approved status request = %+v", request)
			}
		}
	}
	if !foundStatus {
		t.Fatalf("approved status request missing from registration: %+v", reg.StatusRequests)
	}
}

func e3dAssertReinstatementQueued(t *testing.T, fx *e3bFixture, effective, stage string) {
	t.Helper()
	if got := e3dOutboxEventCount(t, fx.s, outbox.ActionFilingResumption, effective); got != 1 {
		t.Fatalf("filing resumption events after %s = %d, want 1", stage, got)
	}
	if got := e3dOutboxEventCount(t, fx.s, outbox.ActionCertificateReplacement, effective); got != 1 {
		t.Fatalf("certificate replacement events after %s = %d, want 1", stage, got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM domain_events_outbox WHERE event_type IN ($1, $2)`,
		outbox.EventType(outbox.ActionFilingResumption), outbox.EventType(outbox.ActionCertificateReplacement)); got != 2 {
		t.Fatalf("reinstatement outbox rows after %s = %d, want 2", stage, got)
	}
}

func e3dReadOutboxStatusDecidedAt(t *testing.T, fx *e3bFixture, reference string) string {
	t.Helper()
	return scalarString(t, fx.s.store,
		`SELECT COALESCE(to_char(decided_at AT TIME ZONE 'UTC', 'YYYY-MM-DD HH24:MI:SS'), '')
		 FROM type_registration_status_request WHERE reference = $1`, reference)
}

func TestE3dReactivationRejectsInactiveParent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		parent func(t *testing.T, fx *e3bFixture)
	}{
		{name: "suspended parent", parent: func(t *testing.T, fx *e3bFixture) {
			t.Helper()
			suspendParent(t, fx.s, fx.app.Taxpayer.TIN, "parent review")
		}},
		{name: "closed parent", parent: func(t *testing.T, fx *e3bFixture) {
			t.Helper()
			execR7bSQL(t, fx.s, `UPDATE taxpayer SET status = 'deregistered' WHERE reference = $1`,
				fx.app.TaxpayerRef)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newE3dFixtureAt(t, fixedInstant, "000000803", "Pia", "Pine")
			e3dSuspendTarget(t, fx)
			tc.parent(t, fx)
			today := fixedInstant.Format("2006-01-02")
			statusReq := e3dProposeReactivation(t, fx, tokenMakerA, today)
			rec := fx.s.request(t, tokenCheckerA, http.MethodPost,
				typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, statusReq.Reference, "approve"),
				actionBody(t, 1, "parent checked"), "")
			assertStatus(t, rec, http.StatusUnprocessableEntity)
			e3dAssertSuspendedWithoutOutbox(t, fx, fx.vat.Reference)
		})
	}
}

func TestE3dReactivationRejectsIneligibleTaxType(t *testing.T) {
	t.Parallel()
	fx := newE3dFixtureAt(t, fixedInstant, "000000804", "Quinn", "Quest", "paye")
	e3dSuspendTarget(t, fx)
	execR7bSQL(t, fx.s,
		`UPDATE party_profile_version v
		 SET profile = jsonb_set(v.profile, '{employee_count}', '0'::jsonb)
		 FROM party p
		 WHERE v.party = p.reference AND v.revision = p.revision AND p.reference = $1`,
		fx.app.Party)
	today := fixedInstant.Format("2006-01-02")
	statusReq := e3dProposeReactivation(t, fx, tokenMakerA, today)
	rec := fx.s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, statusReq.Reference, "approve"),
		actionBody(t, 1, "eligibility checked"), "")
	assertStatus(t, rec, http.StatusUnprocessableEntity)
	e3dAssertSuspendedWithoutOutbox(t, fx, fx.vat.Reference)
}

func TestE3dReactivationEvidenceRejections(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		mutate  func(t *testing.T, fx *e3bFixture)
		pointer string
		reason  string
	}{
		{
			name: "stale address evidence",
			mutate: func(t *testing.T, fx *e3bFixture) {
				t.Helper()
				e3dAgeProfileEvidence(t, fx.s, fx.app.Party, 60)
			},
			pointer: "/profile/addresses", reason: reinstatementEvidenceStale,
		},
		{
			name: "missing address evidence",
			mutate: func(t *testing.T, fx *e3bFixture) {
				t.Helper()
				e3dRemoveProfileField(t, fx.s, fx.app.Party, "addresses")
			},
			pointer: "/profile/addresses", reason: reinstatementEvidenceMissing,
		},
		{
			name: "missing bank evidence",
			mutate: func(t *testing.T, fx *e3bFixture) {
				t.Helper()
				e3dRemoveProfileField(t, fx.s, fx.app.Party, "bank_reference")
			},
			pointer: "/profile/bank_reference", reason: reinstatementEvidenceMissing,
		},
		{
			name: "stale bank evidence",
			mutate: func(t *testing.T, fx *e3bFixture) {
				t.Helper()
				e3dAgeBankEvidence(t, fx.s, fx.app.Party, 60)
			},
			pointer: "/profile/bank_reference", reason: reinstatementEvidenceStale,
		},
		{
			name: "failed bank verification",
			mutate: func(t *testing.T, fx *e3bFixture) {
				t.Helper()
				execR7bSQL(t, fx.s,
					`UPDATE verification_check c
					 SET outcome = 'failed'
					 FROM party_application a
					 WHERE c.application = a.reference AND c.provider = 'bank'
					   AND (a.party_ref = $1 OR a.reference = (SELECT application FROM party WHERE reference = $1))`,
					fx.app.Party)
			},
			pointer: "/profile/bank_reference", reason: reinstatementEvidenceMissing,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newE3dFixtureAt(t, fixedInstant, "000000805", "Rami", "River")
			e3dSuspendTarget(t, fx)
			tc.mutate(t, fx)
			today := fixedInstant.Format("2006-01-02")
			statusReq := e3dProposeReactivation(t, fx, tokenMakerA, today)
			rec := fx.s.request(t, tokenCheckerA, http.MethodPost,
				typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, statusReq.Reference, "approve"),
				actionBody(t, 1, "evidence checked"), "")
			assertStatus(t, rec, http.StatusUnprocessableEntity)
			if issue, ok := findIssue(decodeProblem(t, rec).Errors, tc.pointer); !ok || issue.Reason != tc.reason {
				t.Fatalf("evidence issues = %+v, want %s=%s", decodeProblem(t, rec).Errors, tc.pointer, tc.reason)
			}
			e3dAssertSuspendedWithoutOutbox(t, fx, fx.vat.Reference)
		})
	}
}

func TestE3dOutboxFailureRollsBackReactivation(t *testing.T) {
	t.Parallel()
	for _, action := range []string{outbox.ActionFilingResumption, outbox.ActionCertificateReplacement} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			e3dAssertOutboxFailureRollsBack(t, action)
		})
	}
}

func e3dAssertOutboxFailureRollsBack(t *testing.T, action string) {
	t.Helper()
	fx := newE3dFixtureAt(t, fixedInstant, "000000806", "Sara", "Sierra")
	e3dSuspendTarget(t, fx)
	today := fixedInstant.Format("2006-01-02")
	statusReq := e3dProposeReactivation(t, fx, tokenMakerA, today)
	eventType := outbox.EventType(action)
	execR7bSQL(t, fx.s, `CREATE FUNCTION fail_e3d_outbox() RETURNS trigger LANGUAGE plpgsql AS $$
	BEGIN
		IF NEW.event_type = '`+eventType+`' THEN
			RAISE EXCEPTION 'forced outbox failure';
		END IF;
		RETURN NEW;
	END; $$`)
	execR7bSQL(t, fx.s, `CREATE TRIGGER fail_e3d_outbox BEFORE INSERT ON domain_events_outbox
		FOR EACH ROW EXECUTE FUNCTION fail_e3d_outbox()`)
	decisionPath := typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, statusReq.Reference, "approve")
	rec := fx.s.request(t, tokenCheckerA, http.MethodPost, decisionPath, actionBody(t, 1, "verified"), "")
	assertStatus(t, rec, http.StatusInternalServerError)
	dropTrigger(t, fx.s, "fail_e3d_outbox", "domain_events_outbox")
	e3dAssertOutboxFailureLeftPending(t, fx, statusReq)
	retry := fx.s.request(t, tokenCheckerA, http.MethodPost, decisionPath, actionBody(t, 1, "verified"), "")
	assertStatus(t, retry, http.StatusOK)
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("tax type state after retry = %q, want active", got)
	}
	if got := e3dOutboxEventCount(t, fx.s, outbox.ActionFilingResumption, today); got != 1 {
		t.Fatalf("filing resumption events after retry = %d, want 1", got)
	}
	if got := e3dOutboxEventCount(t, fx.s, outbox.ActionCertificateReplacement, today); got != 1 {
		t.Fatalf("certificate replacement events after retry = %d, want 1", got)
	}
}

func e3dAssertOutboxFailureLeftPending(t *testing.T, fx *e3bFixture, statusReq TypeStatusRequest) {
	t.Helper()
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateSuspended {
		t.Fatalf("tax type state after outbox failure = %q, want suspended", got)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT decision_state FROM type_registration_status_request WHERE reference = $1`,
		statusReq.Reference); got != TypeStatusRequestPending {
		t.Fatalf("status request state after outbox failure = %q, want pending", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.vat.Reference, ActionTypeRegistrationReactivated); got != 0 {
		t.Fatalf("reactivation history rows after failure = %d, want 0", got)
	}
	e3dAssertNoReinstatementOutbox(t, fx.s)
}

func TestE3dConcurrentDuplicateApprovalsQueueOnce(t *testing.T) {
	t.Parallel()
	fx := newE3dFixtureAt(t, fixedInstant, "000000807", "Tara", "Tango")
	e3dSuspendTarget(t, fx)
	today := fixedInstant.Format("2006-01-02")
	statusReq := e3dProposeReactivation(t, fx, tokenMakerA, today)

	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	actors := []auth.Principal{
		{ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker}, Office: "A", Offices: []auth.Office{"A"}},
		e3bOtherChecker,
	}
	for i, actor := range actors {
		wg.Add(1)
		go func(index int, actor auth.Principal) {
			defer wg.Done()
			<-start
			_, err := fx.s.svc.ApproveTypeStatus(t.Context(), actor,
				fmt.Sprintf("req-e3d-concurrent-%d", index), fx.app.Taxpayer.TIN,
				fx.vat.Reference, statusReq.Reference, TypeStatusDecisionRequest{
					Revision: e3bIntPtr(1), Reason: e3bStringPtr("independent approval"),
				})
			errs <- err
		}(i, actor)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent approval error = %v, want nil", err)
		}
	}
	if got := e3bRegistrationState(t, fx, fx.vat.Reference); got != TypeRegistrationStateActive {
		t.Fatalf("tax type state after concurrent approvals = %q, want active", got)
	}
	if got := e3dOutboxEventCount(t, fx.s, outbox.ActionFilingResumption, today); got != 1 {
		t.Fatalf("filing resumption events = %d, want 1", got)
	}
	if got := e3dOutboxEventCount(t, fx.s, outbox.ActionCertificateReplacement, today); got != 1 {
		t.Fatalf("certificate replacement events = %d, want 1", got)
	}
	if got := scalarInt(t, fx.s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`,
		fx.vat.Reference, ActionTypeRegistrationReactivated); got != 1 {
		t.Fatalf("reactivation history rows = %d, want 1", got)
	}
}

func TestE3dRequestsShareDecisionEffects(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		token     string
		wantMaker string
	}{
		{name: "owner", token: tokenOwner, wantMaker: "principal-owner"},
		{name: "officer", token: tokenMakerA, wantMaker: "principal-maker-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fx := newE3dFixtureAt(t, fixedInstant, "000000808", "Uma", "Uniform")
			e3dSuspendTarget(t, fx)
			today := fixedInstant.Format("2006-01-02")
			statusReq := e3dProposeReactivation(t, fx, tc.token, today)
			if statusReq.Maker != tc.wantMaker {
				t.Fatalf("proposal maker = %q, want %q", statusReq.Maker, tc.wantMaker)
			}
			rec := fx.s.request(t, tokenCheckerA, http.MethodPost,
				typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, statusReq.Reference, "approve"),
				actionBody(t, 1, "verified"), "")
			assertStatus(t, rec, http.StatusOK)
			reg := decodeTypeRegistration(t, rec)
			if reg.State != TypeRegistrationStateActive || reg.EffectiveDate != today {
				t.Fatalf("reactivated registration = %+v", reg)
			}
			if got := e3dOutboxEventCount(t, fx.s, outbox.ActionFilingResumption, today); got != 1 {
				t.Fatalf("filing resumption events = %d, want 1", got)
			}
			if got := e3dOutboxEventCount(t, fx.s, outbox.ActionCertificateReplacement, today); got != 1 {
				t.Fatalf("certificate replacement events = %d, want 1", got)
			}
		})
	}
}

func TestE3dRejectReactivationLeavesSuspendedWithoutOutbox(t *testing.T) {
	t.Parallel()
	fx := newE3dFixtureAt(t, fixedInstant, "000000809", "Vera", "Vale")
	e3dSuspendTarget(t, fx)
	today := fixedInstant.Format("2006-01-02")
	statusReq := e3dProposeReactivation(t, fx, tokenMakerA, today)
	rec := fx.s.request(t, tokenCheckerA, http.MethodPost,
		typeStatusDecisionPath(fx.app.Taxpayer.TIN, fx.vat.Reference, statusReq.Reference, "reject"),
		actionBody(t, 1, "evidence not sufficient"), "")
	assertStatus(t, rec, http.StatusOK)
	rejected := decodeTypeRegistration(t, rec)
	if rejected.State != TypeRegistrationStateSuspended || rejected.EffectiveDate != "" {
		t.Fatalf("rejected reactivation = %+v", rejected)
	}
	if got := scalarString(t, fx.s.store,
		`SELECT decision_state FROM type_registration_status_request WHERE reference = $1`,
		statusReq.Reference); got != TypeStatusRequestRejected {
		t.Fatalf("status request state = %q, want rejected", got)
	}
	e3dAssertNoReinstatementOutbox(t, fx.s)
}

func TestE3dFreshnessAndEvidenceHelpers(t *testing.T) {
	t.Parallel()
	now := fixedInstant
	if got := checkFreshness(now, now, time.Hour); got != "" {
		t.Fatalf("fresh timestamp = %q, want empty", got)
	}
	if got := checkFreshness(time.Time{}, now, time.Hour); got != freshnessMissingTimestamp {
		t.Fatalf("zero timestamp = %q, want missing", got)
	}
	if got := checkFreshness(now.Add(time.Hour), now, time.Hour); got != freshnessFuture {
		t.Fatalf("future timestamp = %q, want future", got)
	}
	if got := checkFreshness(now.Add(-2*time.Hour), now, time.Hour); got != freshnessStale {
		t.Fatalf("stale timestamp = %q, want stale", got)
	}
	if got := checkFreshness(now.Add(-time.Hour), now, 0); got != "" {
		t.Fatalf("unbounded timestamp = %q, want empty", got)
	}
	if got := reinstatementFreshnessDetail(freshnessMissingTimestamp); got != "has no evidence timestamp" {
		t.Fatalf("missing detail = %q", got)
	}
	if got := reinstatementFreshnessDetail(freshnessFuture); got != "is recorded in the future" {
		t.Fatalf("future detail = %q", got)
	}
	if got := reinstatementFreshnessDetail(freshnessStale); got != "exceeds freshness window" {
		t.Fatalf("stale detail = %q", got)
	}
	first := "1 Main St"
	locality := "Town"
	country := "HOME"
	use := "physical"
	if !hasPhysicalAddressEvidence(party.Profile{Addresses: []party.Address{{
		Use: &use, FirstLine: &first, Locality: &locality, Country: &country,
	}}}) {
		t.Fatal("complete physical address was not accepted")
	}
	if hasPhysicalAddressEvidence(party.Profile{Addresses: []party.Address{{
		Use: &use, FirstLine: &first, Country: &country,
	}}}) {
		t.Fatal("physical address without locality was accepted")
	}
	postal := "postal"
	if hasPhysicalAddressEvidence(party.Profile{Addresses: []party.Address{{
		Use: &postal, FirstLine: &first, Locality: &locality, Country: &country,
	}}}) {
		t.Fatal("postal address counted as physical evidence")
	}
	if got := typeStatusEffectiveDate(TypeStatusRequest{
		ProposedState: TypeStatusProposalReactivate, DecisionState: TypeStatusRequestApproved,
		DecidedAt: &now,
	}); got != now.Format("2006-01-02") {
		t.Fatalf("derived effective date = %q", got)
	}
	if got := typeStatusEffectiveDate(TypeStatusRequest{
		ProposedState: TypeStatusProposalReactivate, DecisionState: TypeStatusRequestPending,
		DecidedAt: &now,
	}); got != "" {
		t.Fatalf("pending effective date = %q, want empty", got)
	}
}
