package registration

import (
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// e8efBreak installs a trigger that raises on the matching write, so the
// failure reaches the code under test as a real database error.
func e8efBreak(t *testing.T, s *testServer, table, event, condition string) {
	t.Helper()
	statement := `CREATE FUNCTION e8ef_break() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'broken for test'; END $$;
		CREATE TRIGGER e8ef_break BEFORE ` + event + ` ON ` + table + `
		FOR EACH ROW WHEN (` + condition + `) EXECUTE FUNCTION e8ef_break();`
	if _, err := s.store.Exec(t.Context(), statement); err != nil {
		t.Fatalf("install failing trigger: %v", err)
	}
}

func e8efRename(t *testing.T, s *testServer, table string) {
	t.Helper()
	if _, err := s.store.Exec(t.Context(), `ALTER TABLE `+table+` RENAME TO `+table+`_gone`); err != nil {
		t.Fatalf("rename %s: %v", table, err)
	}
}

func e8fDecide(t *testing.T, sc *e8fScene, request, action, body string, want int) {
	t.Helper()
	assertStatus(t, sc.s.request(t, tokenCheckerA, http.MethodPost, e8fDecisionPath(sc.rep.Taxpayer.TIN, sc.agent.Reference, request, action), body, ""), want)
}

// TestE8fProposalFailuresLeaveNoRequest proves each write of a proposal is
// reported as a server error and leaves nothing behind.
func TestE8fProposalFailuresLeaveNoRequest(t *testing.T) {
	t.Parallel()
	propose := func(sc *e8fScene) int {
		rec := sc.s.request(t, tokenMakerA, http.MethodPost, e8fRolePath(sc.rep.Taxpayer.TIN, sc.agent.Reference),
			mustJSON(t, map[string]any{"proposed_state": RepresentativeStateSuspended, "reason": "licence under review"}), "")
		return rec.Code
	}
	t.Run("pending lookup", func(t *testing.T) {
		t.Parallel()
		sc := e8fNewScene(t, 0)
		e8efRename(t, sc.s, "representative_role_request")
		if got := propose(sc); got != http.StatusInternalServerError {
			t.Fatalf("status = %d", got)
		}
	})
	t.Run("insert", func(t *testing.T) {
		t.Parallel()
		sc := e8fNewScene(t, 0)
		e8efBreak(t, sc.s, "representative_role_request", "INSERT", "true")
		if got := propose(sc); got != http.StatusInternalServerError {
			t.Fatalf("status = %d", got)
		}
	})
	t.Run("history", func(t *testing.T) {
		t.Parallel()
		sc := e8fNewScene(t, 0)
		e8efBreak(t, sc.s, "history_record", "INSERT", "NEW.action = 'representative_role_change_proposed'")
		if got := propose(sc); got != http.StatusInternalServerError {
			t.Fatalf("status = %d", got)
		}
		if got := scalarInt(t, sc.s.store, `SELECT count(*) FROM representative_role_request`); got != 0 {
			t.Fatalf("requests left behind = %d", got)
		}
	})
	t.Run("refusal audit", func(t *testing.T) {
		t.Parallel()
		sc := e8fNewScene(t, 0)
		e8efBreak(t, sc.s, "audit_record", "INSERT", "true")
		rec := sc.s.request(t, tokenMakerA, http.MethodPost, e8fRolePath(sc.rep.Taxpayer.TIN, sc.agent.Reference), `{"proposed_state":"closed","reason":"x"}`, "")
		assertStatus(t, rec, http.StatusInternalServerError)
	})
}

// TestE8fDecisionFailuresRollBack proves a failure at any write of a decision
// leaves the role, the mandates and the request as they were.
func TestE8fDecisionFailuresRollBack(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		state    string
		action   string
		body     string
		prepare  func(*testing.T, *e8fScene)
		wantRole string
	}{
		{name: "request update on approval", state: RepresentativeStateSuspended, action: "approve", body: `{}`,
			prepare: func(t *testing.T, sc *e8fScene) {
				t.Helper()
				e8efBreak(t, sc.s, "representative_role_request", "UPDATE", "NEW.decision_state <> 'pending'")
			}},
		{name: "agent update", state: RepresentativeStateSuspended, action: "approve", body: `{}`,
			prepare: func(t *testing.T, sc *e8fScene) {
				t.Helper()
				e8efBreak(t, sc.s, "representative_agent", "UPDATE", "true")
			}},
		{name: "role history", state: RepresentativeStateSuspended, action: "approve", body: `{}`,
			prepare: func(t *testing.T, sc *e8fScene) {
				t.Helper()
				e8efBreak(t, sc.s, "history_record", "INSERT", "NEW.action = 'representative_role_suspended'")
			}},
		{name: "open mandate lookup on withdrawal", state: RepresentativeStateWithdrawn, action: "approve", body: `{}`,
			prepare: func(t *testing.T, sc *e8fScene) { t.Helper(); e8efRename(t, sc.s, "representative_mandate") }},
		{name: "request update on rejection", state: RepresentativeStateSuspended, action: "reject", body: `{"reason":"no"}`,
			prepare: func(t *testing.T, sc *e8fScene) {
				t.Helper()
				e8efBreak(t, sc.s, "representative_role_request", "UPDATE", "NEW.decision_state <> 'pending'")
			}},
		{name: "rejection history", state: RepresentativeStateSuspended, action: "reject", body: `{"reason":"no"}`,
			prepare: func(t *testing.T, sc *e8fScene) {
				t.Helper()
				e8efBreak(t, sc.s, "history_record", "INSERT", "NEW.action = 'representative_role_change_rejected'")
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sc := e8fNewScene(t, 1)
			change := e8fPropose(t, sc.s, sc.rep.Taxpayer.TIN, sc.agent, tc.state, "licence under review")
			tc.prepare(t, sc)
			e8fDecide(t, sc, change.Reference, tc.action, tc.body, http.StatusInternalServerError)
			if got := e8fAgentState(t, sc.s, sc.agent); got != RepresentativeStateVerified {
				t.Fatalf("role after failed decision = %q", got)
			}
			if got := scalarString(t, sc.s.store, `SELECT decision_state FROM representative_role_request WHERE reference = $1`, change.Reference); got != RoleRequestPending {
				t.Fatalf("request after failed decision = %q", got)
			}
		})
	}
}

// TestE8fClosureFailuresRollBack proves the representative part of a closure is
// part of the closure transaction.
func TestE8fClosureFailuresRollBack(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		prepare func(*testing.T, *e8fScene)
	}{
		{name: "role lookup", prepare: func(t *testing.T, sc *e8fScene) { t.Helper(); e8efRename(t, sc.s, "representative_agent") }},
		{name: "role update", prepare: func(t *testing.T, sc *e8fScene) {
			t.Helper()
			e8efBreak(t, sc.s, "representative_agent", "UPDATE", "true")
		}},
		{name: "role history", prepare: func(t *testing.T, sc *e8fScene) {
			t.Helper()
			e8efBreak(t, sc.s, "history_record", "INSERT", "NEW.action = 'representative_role_closed'")
		}},
		{name: "mandate history", prepare: func(t *testing.T, sc *e8fScene) {
			t.Helper()
			e8efBreak(t, sc.s, "history_record", "INSERT", "NEW.action = 'mandate_ended'")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sc := e8fNewScene(t, 1)
			tin := sc.rep.Taxpayer.TIN
			sc.mc.Set(sc.mc.Now().AddDate(0, 1, 0))
			today := sc.mc.Now().Format("2006-01-02")
			propose := sc.s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
				proposeTerminalBody(t, 1, TaxpayerStatusDeregistered, "cessation confirmed", "CESS-1", today), "")
			assertStatus(t, propose, http.StatusOK)
			statusReq := decodeTaxpayerStatusRequest(t, propose)
			tc.prepare(t, sc)
			assertStatus(t, sc.s.request(t, tokenCheckerA, http.MethodPost, taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
				actionBody(t, 1, "cessation verified"), ""), http.StatusInternalServerError)
			if got := scalarString(t, sc.s.store, `SELECT status FROM taxpayer WHERE tin = $1`, tin); got != TaxpayerStatusActive {
				t.Fatalf("taxpayer status after failed closure = %q", got)
			}
		})
	}
}

// TestE8fClientClosureFailsWhenMandatesCannotBeRead covers the mandate lookup of
// a closure for a taxpayer that holds no role.
func TestE8fClientClosureFailsWhenMandatesCannotBeRead(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 1)
	tin := sc.clients[0].Taxpayer.TIN
	sc.mc.Set(sc.mc.Now().AddDate(0, 1, 0))
	today := sc.mc.Now().Format("2006-01-02")
	propose := sc.s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeTerminalBody(t, 1, TaxpayerStatusDeregistered, "cessation confirmed", "CESS-1", today), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	e8efRename(t, sc.s, "representative_mandate")
	assertStatus(t, sc.s.request(t, tokenCheckerA, http.MethodPost, taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "cessation verified"), ""), http.StatusInternalServerError)
}

// TestE8eStoreAndEligibilityErrorPaths drives the failure branches of the
// eligibility checks with a failing connection.
func TestE8eStoreAndEligibilityErrorPaths(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	boom := errors.New("boom")
	errDB := errDBTX{err: boom}
	noRows := e12eRow(func(...any) error { return pgx.ErrNoRows })
	s := newTestServer(t)
	kind := countrypack.MandateKind{Code: "bookkeeper", MaxAcceptedPerClient: 1}

	if _, found, err := loadRepresentativeRoleProfile(ctx, errDB, "agent-1"); err == nil || found {
		t.Fatalf("role profile error = %v found=%v", err, found)
	}
	if _, found, err := loadRepresentativeRoleProfile(ctx, &e12eScriptedTx{rows: []e12eRow{noRows}}, "agent-1"); err != nil || found {
		t.Fatalf("role profile missing = %v found=%v", err, found)
	}
	if err := lockMandateClientKind(ctx, errDB, "client", "bookkeeper"); err == nil {
		t.Fatal("lock client kind error = nil")
	}
	if _, err := countAcceptedMandatesForClientKind(ctx, errDB, "client", "bookkeeper", "2026-05-01", ""); err == nil {
		t.Fatal("count accepted error = nil")
	}
	if err := s.svc.checkClientKindCap(ctx, &e12eScriptedTx{execErr: boom}, kind, "client", ""); err == nil {
		t.Fatal("cap check lock error = nil")
	}
	if err := s.svc.checkClientKindCap(ctx, &e12eScriptedTx{rows: []e12eRow{rowErrForE8b()}}, kind, "client", ""); err == nil {
		t.Fatal("cap check count error = nil")
	}
	atCap := e12eRow(func(dest ...any) error { return e12eAssign(dest, 1) })
	if err := s.svc.checkClientKindCap(ctx, &e12eScriptedTx{rows: []e12eRow{atCap}}, kind, "client", ""); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("cap check at cap = %v", err)
	}
	role := RepresentativeMandate{Reference: "m", RepresentativeAgent: "agent-1", Kind: "bookkeeper", Client: "client"}
	if err := s.svc.recheckMandateAcceptance(ctx, &e12eScriptedTx{rows: []e12eRow{rowErrForE8b()}}, "individual", role); err == nil {
		t.Fatal("recheck profile error = nil")
	}
	if err := s.svc.recheckMandateAcceptance(ctx, &e12eScriptedTx{rows: []e12eRow{noRows}}, "individual", role); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("recheck missing role = %v", err)
	}
	suspended := e12eRow(func(dest ...any) error { return e12eAssign(dest, RepresentativeStateSuspended, "individual") })
	if err := s.svc.recheckMandateAcceptance(ctx, &e12eScriptedTx{rows: []e12eRow{suspended}}, "individual", role); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("recheck suspended role = %v", err)
	}
	verified := e12eRow(func(dest ...any) error { return e12eAssign(dest, RepresentativeStateVerified, "individual") })
	role.Kind = "unconfigured"
	if err := s.svc.recheckMandateAcceptance(ctx, &e12eScriptedTx{rows: []e12eRow{verified}}, "individual", role); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("recheck unconfigured kind = %v", err)
	}
	role.Kind = "public_officer"
	if err := s.svc.recheckMandateAcceptance(ctx, &e12eScriptedTx{rows: []e12eRow{verified}}, "individual", role); !isValidationFailure(err) {
		t.Fatalf("recheck ineligible pairing = %v", err)
	}
	if err := checkRepresentativeKindEligibility(countrypack.MandateKind{OrganisationOnly: true, RepresentativeIndividual: true}, "individual", "organisation"); err == nil {
		t.Fatal("both flags violated = nil")
	}
}

// TestE8fRoleStoreErrorPaths drives the failure branches of the role store.
func TestE8fRoleStoreErrorPaths(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	boom := errors.New("boom")
	errDB := errDBTX{err: boom}
	noRows := e12eRow(func(...any) error { return pgx.ErrNoRows })
	found := e12eStringRow("found")

	if _, ok, err := loadRoleRequest(ctx, errDB, "r", true); err == nil || ok {
		t.Fatalf("load request error = %v ok=%v", err, ok)
	}
	if _, ok, err := loadRoleRequest(ctx, &e12eScriptedTx{rows: []e12eRow{noRows}}, "r", false); err != nil || ok {
		t.Fatalf("load request missing = %v ok=%v", err, ok)
	}
	if err := insertRoleRequest(ctx, errDB, RepresentativeRoleChange{}); err == nil {
		t.Fatal("insert request error = nil")
	}
	if _, err := decideRoleRequest(ctx, errDB, roleRequestDecision{}); err == nil {
		t.Fatal("decide request error = nil")
	}
	if ok, err := decideRoleRequest(ctx, &e12eScriptedTx{}, roleRequestDecision{}); err != nil || ok {
		t.Fatalf("decide request zero rows = %v %v", ok, err)
	}
	if _, err := loadRolePendingRequest(ctx, errDB, "agent"); err == nil {
		t.Fatal("pending lookup error = nil")
	}
	if ok, err := loadRolePendingRequest(ctx, &e12eScriptedTx{rows: []e12eRow{noRows}}, "agent"); err != nil || ok {
		t.Fatalf("pending lookup missing = %v %v", ok, err)
	}
	if ok, err := loadRolePendingRequest(ctx, &e12eScriptedTx{rows: []e12eRow{found}}, "agent"); err != nil || !ok {
		t.Fatalf("pending lookup found = %v %v", ok, err)
	}
	e8fAssertAgentStoreErrors(t, errDB, noRows)
	e8fAssertPracticeStoreErrors(t, errDB, noRows, found)
	e8fAssertRoleRowErrors(t, boom)
}

func e8fAssertAgentStoreErrors(t *testing.T, errDB errDBTX, noRows e12eRow) {
	t.Helper()
	ctx := t.Context()
	if _, ok, err := loadAgentForUpdate(ctx, errDB, "agent"); err == nil || ok {
		t.Fatalf("lock agent error = %v ok=%v", err, ok)
	}
	if _, ok, err := loadAgentForUpdate(ctx, &e12eScriptedTx{rows: []e12eRow{noRows}}, "agent"); err != nil || ok {
		t.Fatalf("lock agent missing = %v ok=%v", err, ok)
	}
	if _, err := updateAgentState(ctx, errDB, RepresentativeAgent{}, RepresentativeStateSuspended); err == nil {
		t.Fatal("update agent error = nil")
	}
	if ok, err := updateAgentState(ctx, &e12eScriptedTx{}, RepresentativeAgent{}, RepresentativeStateSuspended); err != nil || ok {
		t.Fatalf("update agent zero rows = %v %v", ok, err)
	}
}

func e8fAssertPracticeStoreErrors(t *testing.T, errDB errDBTX, noRows, found e12eRow) {
	t.Helper()
	ctx := t.Context()
	if err := lockRepresentativePractice(ctx, errDB, "tax_practitioner", "PR-000001"); err == nil {
		t.Fatal("practice lock error = nil")
	}
	if err := lockRepresentativePractice(ctx, errDB, "tax_practitioner", ""); err != nil {
		t.Fatalf("practice lock without number = %v", err)
	}
	if used, err := representativePracticeInUse(ctx, errDB, "tax_practitioner", "PR-000001"); err == nil || used {
		t.Fatalf("practice lookup error = %v used=%v", err, used)
	}
	if used, err := representativePracticeInUse(ctx, &e12eScriptedTx{rows: []e12eRow{noRows}}, "tax_practitioner", "PR-000001"); err != nil || used {
		t.Fatalf("practice lookup missing = %v %v", used, err)
	}
	if used, err := representativePracticeInUse(ctx, &e12eScriptedTx{rows: []e12eRow{found}}, "tax_practitioner", ""); err != nil || used {
		t.Fatalf("practice lookup without number = %v %v", used, err)
	}
	if used, err := representativePracticeInUse(ctx, &e12eScriptedTx{rows: []e12eRow{found}}, "tax_practitioner", "PR-000001"); err != nil || !used {
		t.Fatalf("practice lookup found = %v %v", used, err)
	}
}

func e8fAssertRoleRowErrors(t *testing.T, boom error) {
	t.Helper()
	ctx := t.Context()
	errDB := errDBTX{err: boom}
	if _, err := loadOpenMandatesForAgent(ctx, errDB, "agent"); err == nil {
		t.Fatal("open mandates query error = nil")
	}
	if _, err := loadOpenMandatesForAgent(ctx, rowsDBTX{rows: &failingRows{remaining: 1, scanErr: boom}}, "agent"); err == nil {
		t.Fatal("open mandates scan error = nil")
	}
	if _, err := loadOpenMandatesForTaxpayer(ctx, rowsDBTX{rows: &failingRows{remaining: 0, err: boom}}, "tax"); err == nil {
		t.Fatal("open mandates rows error = nil")
	}
	if _, err := loadActiveAgentsForTaxpayer(ctx, errDB, "tax"); err == nil {
		t.Fatal("active agents query error = nil")
	}
	if _, err := loadActiveAgentsForTaxpayer(ctx, rowsDBTX{rows: &failingRows{remaining: 1, scanErr: boom}}, "tax"); err == nil {
		t.Fatal("active agents scan error = nil")
	}
	if _, err := loadActiveAgentsForTaxpayer(ctx, rowsDBTX{rows: &failingRows{remaining: 0, err: boom}}, "tax"); err == nil {
		t.Fatal("active agents rows error = nil")
	}
}

// TestE8fEndMandateRefusesAClosedMandate covers the guards of the shared
// mandate-ending step.
func TestE8fEndMandateRefusesAClosedMandate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s := newTestServer(t)
	closed := RepresentativeMandate{Reference: "m", State: MandateStateDeclined}
	if err := s.svc.endMandateTx(ctx, &e12eScriptedTx{}, endMandateInput{m: closed, now: fixedInstant}); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("end closed mandate = %v", err)
	}
	open := RepresentativeMandate{Reference: "m", State: MandateStateAccepted}
	if err := s.svc.endMandateTx(ctx, &e12eScriptedTx{}, endMandateInput{m: open, now: fixedInstant}); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("end mandate lost update = %v", err)
	}
	if err := s.svc.endMandateTx(ctx, &e12eScriptedTx{execErr: errors.New("boom")}, endMandateInput{m: open, now: fixedInstant}); err == nil {
		t.Fatal("end mandate update error = nil")
	}
}
