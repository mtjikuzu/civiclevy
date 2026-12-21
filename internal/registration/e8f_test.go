package registration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func e8fRolePath(tin, agent string) string {
	return e8aPath(tin) + "/" + agent + "/status-requests"
}

func e8fDecisionPath(tin, agent, request, action string) string {
	return e8fRolePath(tin, agent) + "/" + request + "/" + action
}

func e8fDecodeChange(t *testing.T, rec *httptest.ResponseRecorder) RepresentativeRoleChange {
	t.Helper()
	var change RepresentativeRoleChange
	if err := json.Unmarshal(rec.Body.Bytes(), &change); err != nil {
		t.Fatalf("decode role change %q: %v", rec.Body.String(), err)
	}
	return change
}

func e8fPropose(t *testing.T, s *testServer, tin string, agent RepresentativeAgent, state, reason string) RepresentativeRoleChange {
	t.Helper()
	rec := s.request(t, tokenMakerA, http.MethodPost, e8fRolePath(tin, agent.Reference),
		mustJSON(t, map[string]any{"proposed_state": state, "reason": reason}), "")
	assertStatus(t, rec, http.StatusOK)
	change := e8fDecodeChange(t, rec)
	if change.DecisionState != RoleRequestPending || change.ProposedState != state || change.Reason != reason {
		t.Fatalf("proposal = %+v", change)
	}
	return change
}

func e8fApprove(t *testing.T, s *testServer, tin string, agent RepresentativeAgent, request string) RepresentativeRoleChange {
	t.Helper()
	rec := s.request(t, tokenCheckerA, http.MethodPost, e8fDecisionPath(tin, agent.Reference, request, "approve"), `{}`, "")
	assertStatus(t, rec, http.StatusOK)
	change := e8fDecodeChange(t, rec)
	if change.DecisionState != RoleRequestApproved {
		t.Fatalf("approved change = %+v", change)
	}
	return change
}

func e8fChange(t *testing.T, s *testServer, tin string, agent RepresentativeAgent, state, reason string) RepresentativeRoleChange {
	t.Helper()
	proposed := e8fPropose(t, s, tin, agent, state, reason)
	return e8fApprove(t, s, tin, agent, proposed.Reference)
}

func e8fAgentState(t *testing.T, s *testServer, agent RepresentativeAgent) string {
	t.Helper()
	return scalarString(t, s.store, `SELECT state FROM representative_agent WHERE reference = $1`, agent.Reference)
}

// e8fScene is a practitioner with the given number and two clients that each
// granted and had accepted a mandate.
type e8fScene struct {
	s        *testServer
	mc       *mutableClock
	rep      Application
	agent    RepresentativeAgent
	clients  []Application
	mandates []RepresentativeMandate
	repToken string
}

func e8fNewScene(t *testing.T, accepted int) *e8fScene {
	t.Helper()
	s, mc := e8efNewServer(t)
	rep := e8efApproveIndividual(t, s, tokenOther, "000000009", "Grace", "Hopper")
	agent := e8efRegisterRole(t, s, tokenOther, rep.Taxpayer.TIN, "tax_practitioner", "PR-000123")
	scene := &e8fScene{s: s, mc: mc, rep: rep, agent: agent, repToken: tokenOther}
	numbers := [][3]string{{"000000002", "Ada", "Lovelace"}, {"000000010", "Edsger", "Dijkstra"}, {"000000011", "Barbara", "Liskov"}}
	for i := 0; i < accepted; i++ {
		n := numbers[i]
		client := e8efApproveIndividual(t, s, tokenOwner, n[0], n[1], n[2])
		m := e8efOffer(t, s, tokenOwner, client.Taxpayer.TIN, agent)
		assertStatus(t, e8efMandateAction(t, s, tokenOther, client.Taxpayer.TIN, m.Reference, "accept"), http.StatusOK)
		scene.clients = append(scene.clients, client)
		scene.mandates = append(scene.mandates, m)
	}
	return scene
}

func (sc *e8fScene) mandate(t *testing.T, i int) RepresentativeMandate {
	t.Helper()
	return e8efGetMandate(t, sc.s, tokenOwner, sc.clients[i].Taxpayer.TIN, sc.mandates[i].Reference)
}

// TestE8fCase1SuspendedRoleMakesAcceptedMandatesIneffectiveUntilReinstated covers
// case 1: both accepted mandates read as ineffective while the role is
// suspended and effective again after reinstatement, without a new acceptance
// and without rewriting the mandates.
func TestE8fCase1SuspendedRoleMakesAcceptedMandatesIneffectiveUntilReinstated(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 2)
	s, tin := sc.s, sc.rep.Taxpayer.TIN
	before := []RepresentativeMandate{sc.mandate(t, 0), sc.mandate(t, 1)}

	change := e8fChange(t, s, tin, sc.agent, RepresentativeStateSuspended, "licence under review")
	if change.AgentState != RepresentativeStateSuspended || change.PreviousState != RepresentativeStateVerified || change.EndedMandates != 0 {
		t.Fatalf("suspension = %+v", change)
	}
	for i := range before {
		got := sc.mandate(t, i)
		if got.State != MandateStateAccepted || got.EffectiveState != MandateEffectiveStateIneffective ||
			got.IneffectiveReason != "representative_role_suspended" || got.RepresentativeRoleState != RepresentativeStateSuspended {
			t.Fatalf("mandate %d while suspended = %+v", i, got)
		}
		if got.Revision != before[i].Revision || got.AcceptedAt == nil || !got.AcceptedAt.Equal(*before[i].AcceptedAt) {
			t.Fatalf("mandate %d was rewritten by the suspension: before %+v after %+v", i, before[i], got)
		}
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM representative_mandate WHERE state <> 'accepted'`); got != 0 {
		t.Fatalf("suspension rewrote %d mandates", got)
	}

	e8fChange(t, s, tin, sc.agent, RepresentativeStateVerified, "review closed")
	for i := range before {
		got := sc.mandate(t, i)
		if got.State != MandateStateAccepted || got.EffectiveState != MandateStateAccepted || got.IneffectiveReason != "" ||
			got.EffectiveStart == "" || got.Revision != before[i].Revision || !got.AcceptedAt.Equal(*before[i].AcceptedAt) {
			t.Fatalf("mandate %d after reinstatement = %+v", i, got)
		}
	}
	history := scalarString(t, s.store, `SELECT string_agg(action, ',' ORDER BY id) FROM history_record WHERE target = $1`, sc.agent.Reference)
	want := "representative_registered,representative_role_change_proposed,representative_role_suspended,representative_role_change_proposed,representative_role_reinstated"
	if history != want {
		t.Fatalf("role history = %q, want %q", history, want)
	}
}

// TestE8fSuspendedRoleCannotReceiveOrAcceptOffers proves the second rule of
// suspension: a suspended role gets no new offers and cannot accept pending ones.
func TestE8fSuspendedRoleCannotReceiveOrAcceptOffers(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 1)
	s := sc.s
	pendingClient := e8efApproveIndividual(t, s, tokenOwner, "000000010", "Edsger", "Dijkstra")
	pending := e8efOffer(t, s, tokenOwner, pendingClient.Taxpayer.TIN, sc.agent)

	e8fChange(t, s, sc.rep.Taxpayer.TIN, sc.agent, RepresentativeStateSuspended, "licence under review")

	otherClient := e8efApproveIndividual(t, s, tokenOwner, "000000011", "Barbara", "Liskov")
	e8efAssertFieldError(t, s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(otherClient.Taxpayer.TIN),
		e8efOfferBody(t, sc.agent, "2026-05-01", "2026-08-01"), ""), "/representative", "agent_unverified")
	assertStatus(t, e8efMandateAction(t, s, tokenOther, pendingClient.Taxpayer.TIN, pending.Reference, "accept"), http.StatusConflict)
	if got := e8efGetMandate(t, s, tokenOwner, pendingClient.Taxpayer.TIN, pending.Reference); got.State != MandateStateOffered {
		t.Fatalf("pending offer after refused acceptance = %+v", got)
	}

	e8fChange(t, s, sc.rep.Taxpayer.TIN, sc.agent, RepresentativeStateVerified, "review closed")
	assertStatus(t, e8efMandateAction(t, s, tokenOther, pendingClient.Taxpayer.TIN, pending.Reference, "accept"), http.StatusOK)
}

// TestE8fWithdrawalEndsEveryOpenMandateInOneTransaction proves a withdrawal ends
// the role's offered and accepted mandates together with the role change, ends
// no mandate that was already closed, and cannot be undone.
func TestE8fWithdrawalEndsEveryOpenMandateInOneTransaction(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 2)
	s, tin := sc.s, sc.rep.Taxpayer.TIN
	offeredClient := e8efApproveIndividual(t, s, tokenOwner, "000000012", "Katherine", "Johnson")
	offered := e8efOffer(t, s, tokenOwner, offeredClient.Taxpayer.TIN, sc.agent)
	revokedClient := e8efApproveIndividual(t, s, tokenOwner, "000000013", "Margaret", "Hamilton")
	revoked := e8efOffer(t, s, tokenOwner, revokedClient.Taxpayer.TIN, sc.agent)
	assertStatus(t, e8efMandateAction(t, s, tokenOther, revokedClient.Taxpayer.TIN, revoked.Reference, "decline"), http.StatusOK)

	proposal := e8fPropose(t, s, tin, sc.agent, RepresentativeStateWithdrawn, "licence cancelled")
	if got := scalarInt(t, s.store, `SELECT count(*) FROM representative_mandate WHERE state IN ('offered', 'accepted')`); got != 3 {
		t.Fatalf("open mandates before approval = %d, want 3", got)
	}
	change := e8fApprove(t, s, tin, sc.agent, proposal.Reference)
	if change.AgentState != RepresentativeStateWithdrawn || change.EndedMandates != 3 {
		t.Fatalf("withdrawal = %+v", change)
	}
	for _, m := range []struct {
		tin, reference string
	}{{sc.clients[0].Taxpayer.TIN, sc.mandates[0].Reference}, {sc.clients[1].Taxpayer.TIN, sc.mandates[1].Reference}, {offeredClient.Taxpayer.TIN, offered.Reference}} {
		got := e8efGetMandate(t, s, tokenOwner, m.tin, m.reference)
		if got.State != MandateStateEnded || got.EndReason != "representative_role_withdrawn" || got.EndedBy != "principal-checker-a" || got.EndedAt == nil {
			t.Fatalf("mandate after withdrawal = %+v", got)
		}
		action := scalarString(t, s.store, `SELECT action FROM history_record WHERE target = $1 ORDER BY id DESC LIMIT 1`, m.reference)
		if action != ActionMandateEnded {
			t.Fatalf("last mandate history = %q", action)
		}
	}
	if got := e8efGetMandate(t, s, tokenOwner, revokedClient.Taxpayer.TIN, revoked.Reference); got.State != MandateStateDeclined {
		t.Fatalf("closed mandate was changed by the withdrawal: %+v", got)
	}

	// A withdrawn role is final: no further change, no new offers.
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, e8fRolePath(tin, sc.agent.Reference),
		mustJSON(t, map[string]any{"proposed_state": RepresentativeStateVerified, "reason": "again"}), ""), http.StatusConflict)
	e8efAssertFieldError(t, s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(offeredClient.Taxpayer.TIN),
		e8efOfferBody(t, sc.agent, "2026-05-01", "2026-08-01"), ""), "/representative", "agent_unverified")
}

// TestE8fWithdrawalRollsBackWhenAMandateCannotBeEnded proves the role change, the
// ended mandates and the request decision commit together or not at all.
func TestE8fWithdrawalRollsBackWhenAMandateCannotBeEnded(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 2)
	s, tin := sc.s, sc.rep.Taxpayer.TIN
	proposal := e8fPropose(t, s, tin, sc.agent, RepresentativeStateWithdrawn, "licence cancelled")
	if _, err := s.store.Exec(t.Context(), `
		CREATE FUNCTION e8f_block_end() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
		  IF NEW.reference = '`+sc.mandates[1].Reference+`' AND NEW.state = 'ended' THEN
		    RAISE EXCEPTION 'blocked for test';
		  END IF;
		  RETURN NEW;
		END $$;
		CREATE TRIGGER e8f_block_end BEFORE UPDATE ON representative_mandate
		FOR EACH ROW EXECUTE FUNCTION e8f_block_end();`); err != nil {
		t.Fatalf("install failing trigger: %v", err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, e8fDecisionPath(tin, sc.agent.Reference, proposal.Reference, "approve"), `{}`, ""),
		http.StatusInternalServerError)
	if got := e8fAgentState(t, s, sc.agent); got != RepresentativeStateVerified {
		t.Fatalf("role state after failed withdrawal = %q", got)
	}
	if got := scalarInt(t, s.store, `SELECT count(*) FROM representative_mandate WHERE state = 'accepted'`); got != 2 {
		t.Fatalf("accepted mandates after failed withdrawal = %d, want 2", got)
	}
	if got := scalarString(t, s.store, `SELECT decision_state FROM representative_role_request WHERE reference = $1`, proposal.Reference); got != RoleRequestPending {
		t.Fatalf("request after failed withdrawal = %q", got)
	}
}

// e8fDeregister deregisters a taxpayer through the maker-checker closure flow.
func e8fDeregister(t *testing.T, s *testServer, tin, today string) {
	t.Helper()
	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeTerminalBody(t, 1, TaxpayerStatusDeregistered, "cessation confirmed", "CESS-"+tin, today), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost,
		taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"), actionBody(t, 1, "cessation verified"), ""), http.StatusOK)
}

// TestE8fCase2ClientDeregistrationEndsItsOpenMandates covers case 2: a client
// deregistered on 18 June has its open mandates ended in the closure
// transaction, and the representative keeps its other clients.
func TestE8fCase2ClientDeregistrationEndsItsOpenMandates(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 2)
	s := sc.s
	offeredClient := sc.clients[0]
	other := e8efApproveIndividual(t, s, tokenOwner, "000000012", "Katherine", "Johnson")
	otherOffer := e8efOffer(t, s, tokenOwner, other.Taxpayer.TIN, sc.agent)
	sc.mc.Set(time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC))

	e8fDeregister(t, s, offeredClient.Taxpayer.TIN, "2026-06-18")

	ended := e8efGetMandate(t, s, tokenOwner, offeredClient.Taxpayer.TIN, sc.mandates[0].Reference)
	if ended.State != MandateStateEnded || ended.EndReason != "terminal_party_status" || ended.EndedAt == nil ||
		ended.EndedAt.Format("2006-01-02") != "2026-06-18" || ended.EndedBy != "principal-checker-a" {
		t.Fatalf("client mandate after deregistration = %+v", ended)
	}
	action := scalarString(t, s.store, `SELECT action FROM history_record WHERE target = $1 ORDER BY id DESC LIMIT 1`, sc.mandates[0].Reference)
	if action != ActionMandateEnded {
		t.Fatalf("last history = %q", action)
	}
	if got := sc.mandate(t, 1); got.State != MandateStateAccepted || got.EffectiveState != MandateStateAccepted {
		t.Fatalf("other client's mandate = %+v", got)
	}
	if got := e8efGetMandate(t, s, tokenOwner, other.Taxpayer.TIN, otherOffer.Reference); got.State != MandateStateOffered {
		t.Fatalf("unrelated offer = %+v", got)
	}
	if got := e8fAgentState(t, s, sc.agent); got != RepresentativeStateVerified {
		t.Fatalf("representative role changed by a client's deregistration: %q", got)
	}
}

// TestE8fRepresentativeDeregistrationEndsMandatesAndFreesTheRole covers the
// representative side of a terminal status: its clients' mandates end, its role
// is withdrawn and the practice number can be registered by someone else.
func TestE8fRepresentativeDeregistrationEndsMandatesAndFreesTheRole(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 2)
	s := sc.s
	sc.mc.Set(time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC))

	e8fDeregister(t, s, sc.rep.Taxpayer.TIN, "2026-06-18")

	for i := range sc.mandates {
		if got := sc.mandate(t, i); got.State != MandateStateEnded || got.EndReason != "terminal_party_status" {
			t.Fatalf("mandate %d after the representative deregistered = %+v", i, got)
		}
	}
	if got := e8fAgentState(t, s, sc.agent); got != RepresentativeStateWithdrawn {
		t.Fatalf("role after the taxpayer deregistered = %q", got)
	}
	last := scalarString(t, s.store, `SELECT action FROM history_record WHERE target = $1 ORDER BY id DESC LIMIT 1`, sc.agent.Reference)
	if last != ActionRoleClosed {
		t.Fatalf("role history = %q", last)
	}
	next := e8efApproveIndividual(t, s, tokenOwner, "000000013", "Margaret", "Hamilton")
	e8efRegisterRole(t, s, tokenOwner, next.Taxpayer.TIN, "tax_practitioner", "PR-000123")
}

// TestE8fDeathEndsMandatesOfAnIndividualClient proves the other terminal status
// takes the same closure path.
func TestE8fDeathEndsMandatesOfAnIndividualClient(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 1)
	s := sc.s
	sc.mc.Set(time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC))
	tin := sc.clients[0].Taxpayer.TIN
	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeTerminalBody(t, 1, TaxpayerStatusDeceased, "death confirmed", "DEATH-1", "2026-06-18"), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "death certificate verified"), ""), http.StatusOK)
	if got := sc.mandate(t, 0); got.State != MandateStateEnded || got.EndReason != "terminal_party_status" {
		t.Fatalf("mandate after death = %+v", got)
	}
}

// TestE8fClosureRollsBackWhenAMandateCannotBeEnded proves the closure and the
// mandate endings are one transaction.
func TestE8fClosureRollsBackWhenAMandateCannotBeEnded(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 1)
	s := sc.s
	tin := sc.clients[0].Taxpayer.TIN
	sc.mc.Set(time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC))
	propose := s.request(t, tokenMakerA, http.MethodPost, taxpayerStatusRequestsPath(tin),
		proposeTerminalBody(t, 1, TaxpayerStatusDeregistered, "cessation confirmed", "CESS-1", "2026-06-18"), "")
	assertStatus(t, propose, http.StatusOK)
	statusReq := decodeTaxpayerStatusRequest(t, propose)
	if _, err := s.store.Exec(t.Context(), `
		CREATE FUNCTION e8f_block_end() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
		  IF NEW.state = 'ended' THEN RAISE EXCEPTION 'blocked for test'; END IF;
		  RETURN NEW;
		END $$;
		CREATE TRIGGER e8f_block_end BEFORE UPDATE ON representative_mandate
		FOR EACH ROW EXECUTE FUNCTION e8f_block_end();`); err != nil {
		t.Fatalf("install failing trigger: %v", err)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, taxpayerStatusDecisionPath(tin, statusReq.Reference, "approve"),
		actionBody(t, 1, "cessation verified"), ""), http.StatusInternalServerError)
	if got := scalarString(t, s.store, `SELECT status FROM taxpayer WHERE tin = $1`, tin); got != TaxpayerStatusActive {
		t.Fatalf("taxpayer status after failed closure = %q", got)
	}
	if got := sc.mandate(t, 0); got.State != MandateStateAccepted {
		t.Fatalf("mandate after failed closure = %+v", got)
	}
}

// TestE8fCase3PracticeNumberIsUniqueAmongActiveRolesOfAKind covers case 3: an
// active practitioner holding PR-000123 blocks a second taxpayer registering the
// same number for the same kind. A suspended role still holds it and a withdrawn
// role releases it.
func TestE8fCase3PracticeNumberIsUniqueAmongActiveRolesOfAKind(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 0)
	s := sc.s
	second := e8efApproveIndividual(t, s, tokenOwner, "000000010", "Edsger", "Dijkstra")
	e8aSeedPractice(t, s, "tax_practitioner", "PR-000123", true)
	register := func() *httptest.ResponseRecorder {
		return s.request(t, tokenOwner, http.MethodPost, e8aPath(second.Taxpayer.TIN),
			mustJSON(t, map[string]any{"kind": "tax_practitioner", "practice_number": "pr-000123"}), "")
	}
	e8efAssertFieldError(t, register(), "/practice_number", "practice_number_in_use")

	suspended := e8fChange(t, s, sc.rep.Taxpayer.TIN, sc.agent, RepresentativeStateSuspended, "licence under review")
	if suspended.AgentState != RepresentativeStateSuspended {
		t.Fatalf("suspension = %+v", suspended)
	}
	e8efAssertFieldError(t, register(), "/practice_number", "practice_number_in_use")

	e8fChange(t, s, sc.rep.Taxpayer.TIN, sc.agent, RepresentativeStateWithdrawn, "licence cancelled")
	assertStatus(t, register(), http.StatusOK)

	// The withdrawn taxpayer may register the kind again with a fresh number.
	again := e8efRegisterRole(t, s, tokenOther, sc.rep.Taxpayer.TIN, "tax_practitioner", "PR-000999")
	if again.Reference == sc.agent.Reference || again.State != RepresentativeStateVerified {
		t.Fatalf("re-registered role = %+v", again)
	}
}

// TestE8fConcurrentRegistrationsOfOnePracticeNumberKeepOneActiveRole races two
// taxpayers for one number: the loser gets a field error, never a server error.
func TestE8fConcurrentRegistrationsOfOnePracticeNumberKeepOneActiveRole(t *testing.T) {
	t.Parallel()
	s, _ := e8efNewServer(t)
	one := e8efApproveIndividual(t, s, tokenOwner, "000000002", "Ada", "Lovelace")
	two := e8efApproveIndividual(t, s, tokenOther, "000000009", "Grace", "Hopper")
	e8aSeedPractice(t, s, "tax_practitioner", "PR-000123", true)
	actors := []auth.Principal{
		{ID: domain.PrincipalID("principal-owner"), Roles: []auth.Role{auth.RoleApplicant}},
		{ID: domain.PrincipalID("principal-other"), Roles: []auth.Role{auth.RoleApplicant}},
	}
	tins := []string{one.Taxpayer.TIN, two.Taxpayer.TIN}
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i := range actors {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = s.svc.RegisterRepresentative(t.Context(), actors[i], "race", tins[i],
				RepresentativeRegistrationRequest{Kind: "tax_practitioner", PracticeNumber: "PR-000123"})
		}()
	}
	wg.Wait()
	if got := scalarInt(t, s.store, `SELECT count(*) FROM representative_agent WHERE practice_number = 'PR-000123'`); got != 1 {
		t.Fatalf("roles holding the number = %d, want 1 (errors %v)", got, errs)
	}
	failures := 0
	for _, err := range errs {
		if err != nil {
			failures++
			if !isValidationFailure(err) {
				t.Fatalf("losing registration returned %v, want a field error", err)
			}
		}
	}
	if failures != 1 {
		t.Fatalf("failed registrations = %d, want 1", failures)
	}
}

// TestE8fRoleChangeRequiresIndependentChecker covers the maker-checker rules.
func TestE8fRoleChangeRequiresIndependentChecker(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 1)
	s, tin := sc.s, sc.rep.Taxpayer.TIN
	path := e8fRolePath(tin, sc.agent.Reference)
	body := mustJSON(t, map[string]any{"proposed_state": RepresentativeStateSuspended, "reason": "licence under review"})

	// Only a maker in the serving office proposes.
	assertStatus(t, s.request(t, tokenOther, http.MethodPost, path, body, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path, body, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenMakerB, http.MethodPost, path, body, ""), http.StatusNotFound)

	proposal := s.request(t, tokenMakerCheckerA, http.MethodPost, path, body, "")
	assertStatus(t, proposal, http.StatusOK)
	change := e8fDecodeChange(t, proposal)

	// A second request while one is pending is refused.
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path, body, ""), http.StatusConflict)

	// The proposer cannot decide, and neither can a checker of another office.
	approve := e8fDecisionPath(tin, sc.agent.Reference, change.Reference, "approve")
	assertStatus(t, s.request(t, tokenMakerCheckerA, http.MethodPost, approve, `{}`, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, approve, `{}`, ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenCheckerB, http.MethodPost, approve, `{}`, ""), http.StatusNotFound)
	if got := e8fAgentState(t, s, sc.agent); got != RepresentativeStateVerified {
		t.Fatalf("role after refused decisions = %q", got)
	}

	// Rejection needs a reason and leaves the role as it was.
	reject := e8fDecisionPath(tin, sc.agent.Reference, change.Reference, "reject")
	e8efAssertFieldError(t, s.request(t, tokenCheckerA, http.MethodPost, reject, `{}`, ""), "/reason", "missing")
	rejected := s.request(t, tokenCheckerA, http.MethodPost, reject, `{"reason":"not supported by the evidence"}`, "")
	assertStatus(t, rejected, http.StatusOK)
	if got := e8fDecodeChange(t, rejected); got.DecisionState != RoleRequestRejected || got.DecisionReason != "not supported by the evidence" || got.AgentState != RepresentativeStateVerified {
		t.Fatalf("rejected change = %+v", got)
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approve, `{}`, ""), http.StatusConflict)
	if got := sc.mandate(t, 0); got.EffectiveState != MandateStateAccepted {
		t.Fatalf("mandate after a rejected suspension = %+v", got)
	}

	// After a rejection a new proposal may be made and approved.
	again := e8fPropose(t, s, tin, sc.agent, RepresentativeStateSuspended, "new evidence")
	approved := s.request(t, tokenCheckerA, http.MethodPost, e8fDecisionPath(tin, sc.agent.Reference, again.Reference, "approve"),
		`{"reason":"evidence confirmed"}`, "")
	assertStatus(t, approved, http.StatusOK)
	if got := e8fDecodeChange(t, approved); got.DecisionReason != "evidence confirmed" || got.DecidedBy != "principal-checker-a" || got.DecidedAt == nil {
		t.Fatalf("approved change = %+v", got)
	}
}

// TestE8fRoleChangeValidationAndLookups covers the field errors, the unchanged
// transitions and the lookups that must not leak other taxpayers' roles.
func TestE8fRoleChangeValidationAndLookups(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 0)
	s, tin := sc.s, sc.rep.Taxpayer.TIN
	path := e8fRolePath(tin, sc.agent.Reference)
	post := func(path, body string) *httptest.ResponseRecorder {
		return s.request(t, tokenMakerA, http.MethodPost, path, body, "")
	}

	e8efAssertFieldError(t, post(path, `{"reason":"x"}`), "/proposed_state", "missing")
	e8efAssertFieldError(t, post(path, `{"proposed_state":"closed","reason":"x"}`), "/proposed_state", "invalid_state")
	e8efAssertFieldError(t, post(path, `{"proposed_state":"suspended"}`), "/reason", "missing")
	e8efAssertFieldError(t, post(path, `{"proposed_state":"suspended","reason":"   "}`), "/reason", "blank")
	assertStatus(t, post(path, `{"proposed_state":"verified","reason":"nothing to undo"}`), http.StatusConflict)
	assertStatus(t, post(path, `{"proposed_state":"suspended","reason":"x","extra":1}`), http.StatusBadRequest)

	other := e8efApproveIndividual(t, s, tokenOwner, "000000010", "Edsger", "Dijkstra")
	assertStatus(t, post(e8fRolePath(other.Taxpayer.TIN, sc.agent.Reference), `{"proposed_state":"suspended","reason":"x"}`), http.StatusNotFound)
	assertStatus(t, post(e8fRolePath(tin, "representative-unknown"), `{"proposed_state":"suspended","reason":"x"}`), http.StatusNotFound)
	assertStatus(t, post(e8fRolePath("000000099", sc.agent.Reference), `{"proposed_state":"suspended","reason":"x"}`), http.StatusNotFound)

	change := e8fPropose(t, s, tin, sc.agent, RepresentativeStateSuspended, "licence under review")
	decide := func(tin, agent, request string) *httptest.ResponseRecorder {
		return s.request(t, tokenCheckerA, http.MethodPost, e8fDecisionPath(tin, agent, request, "approve"), `{}`, "")
	}
	assertStatus(t, decide(tin, sc.agent.Reference, "role-request-unknown"), http.StatusNotFound)
	assertStatus(t, decide(other.Taxpayer.TIN, sc.agent.Reference, change.Reference), http.StatusNotFound)
	assertStatus(t, decide(tin, "representative-unknown", change.Reference), http.StatusNotFound)
	assertStatus(t, decide("000000099", sc.agent.Reference, change.Reference), http.StatusNotFound)
	tooLong := make([]byte, 501)
	for i := range tooLong {
		tooLong[i] = 'x'
	}
	e8efAssertFieldError(t, s.request(t, tokenCheckerA, http.MethodPost, e8fDecisionPath(tin, sc.agent.Reference, change.Reference, "approve"),
		mustJSON(t, map[string]any{"reason": string(tooLong)}), ""), "/reason", "too_long")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, e8fDecisionPath(tin, sc.agent.Reference, change.Reference, "approve"), "", ""), http.StatusMethodNotAllowed)

	if _, err := s.svc.ProposeRepresentativeRoleChange(t.Context(), auth.Principal{}, "req", tin, sc.agent.Reference,
		RepresentativeRoleChangeRequest{}); err == nil {
		t.Fatal("empty actor proposed a role change")
	}
}

// TestE8fApprovalFailsWhenTheRoleChangedAfterTheProposal proves the checker
// decides against the live role: a role withdrawn by the taxpayer's closure
// cannot then be suspended or reinstated by an older request.
func TestE8fApprovalFailsWhenTheRoleChangedAfterTheProposal(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 0)
	s, tin := sc.s, sc.rep.Taxpayer.TIN
	change := e8fPropose(t, s, tin, sc.agent, RepresentativeStateSuspended, "licence under review")
	sc.mc.Set(time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC))
	e8fDeregister(t, s, tin, "2026-06-18")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, e8fDecisionPath(tin, sc.agent.Reference, change.Reference, "approve"), `{}`, ""),
		http.StatusConflict)
	if got := e8fAgentState(t, s, sc.agent); got != RepresentativeStateWithdrawn {
		t.Fatalf("role = %q", got)
	}
}

// TestE8fReinstatementNeedsAnActiveTaxpayer proves a suspended role of a
// suspended taxpayer cannot be reinstated.
func TestE8fReinstatementNeedsAnActiveTaxpayer(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 0)
	s, tin := sc.s, sc.rep.Taxpayer.TIN
	e8fChange(t, s, tin, sc.agent, RepresentativeStateSuspended, "licence under review")
	suspendParent(t, s, tin, "compliance review")
	change := e8fPropose(t, s, tin, sc.agent, RepresentativeStateVerified, "review closed")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, e8fDecisionPath(tin, sc.agent.Reference, change.Reference, "approve"), `{}`, ""),
		http.StatusConflict)
	if got := e8fAgentState(t, s, sc.agent); got != RepresentativeStateSuspended {
		t.Fatalf("role = %q", got)
	}
}

func isValidationFailure(err error) bool {
	return err != nil && refusalReason(err) == refusalReasonValidationFailed
}
