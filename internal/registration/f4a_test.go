package registration

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

const f4aRepresentativePrincipal = "principal-other"

func f4aReadEvent(t *testing.T, s *testServer, action, subject string) outbox.TransitionData {
	t.Helper()
	raw := scalarString(t, s.store,
		`SELECT data::text FROM domain_events_outbox
		 WHERE event_type = $1 AND subject = $2 ORDER BY id DESC LIMIT 1`,
		outbox.EventType(action), subject)
	var data outbox.TransitionData
	if err := json.Unmarshal([]byte(raw), &data); err != nil {
		t.Fatalf("decode %s event for %s: %v (raw %q)", action, subject, err, raw)
	}
	return data
}

func f4aCheckMandateEvent(t *testing.T, s *testServer, m RepresentativeMandate, action, state string) {
	t.Helper()
	data := f4aReadEvent(t, s, action, m.Reference)
	if data.Action != action || data.MandateReference != m.Reference ||
		data.ClientReference != m.Client || data.RepresentativeReference != m.Representative ||
		data.RepresentativePrincipal != f4aRepresentativePrincipal || data.State != state ||
		data.ValidFrom != m.ValidFrom || data.ValidUntil != m.ValidUntil ||
		!slices.Equal(data.Actions, m.Actions) || !slices.Equal(data.TaxTypes, m.TaxTypes) {
		t.Fatalf("%s event = %+v, want scope of %+v in state %s", action, data, m, state)
	}
}

func f4aCheckRoleEvent(t *testing.T, s *testServer, agent RepresentativeAgent, action, state string) {
	t.Helper()
	data := f4aReadEvent(t, s, action, agent.Reference)
	if data.Action != action || data.RepresentativeReference != agent.Taxpayer ||
		data.RepresentativePrincipal != f4aRepresentativePrincipal || data.State != state {
		t.Fatalf("%s event = %+v, want representative %s principal %s state %s",
			action, data, agent.Taxpayer, f4aRepresentativePrincipal, state)
	}
}

func TestF4aMandateEventsCarryScope(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	mc := useMutableClock(t, s)
	client := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	rep := e8bApproveAs(t, s, tokenOther, e12eProfile("000000009", "Grace", "Hopper"))
	agent := e8bRegisterAgent(t, s, tokenOther, rep.Taxpayer.TIN, "PR-000001")
	tin := client.Taxpayer.TIN
	mc.Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	offerRec := s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(tin),
		mustJSON(t, map[string]any{
			"representative": agent.Reference,
			"actions":        []string{"file_vat_return"},
			"tax_types":      []string{"vat"},
			"valid_from":     "2026-05-01",
			"valid_until":    "2027-05-01",
		}), "")
	assertStatus(t, offerRec, http.StatusOK)
	accepted := decodeMandate(t, offerRec.Body.Bytes())
	mc.Set(time.Date(2026, 5, 3, 10, 0, 0, 0, time.UTC))
	assertStatus(t, s.request(t, tokenOther, http.MethodPost,
		e8bMandatePath(tin)+"/"+accepted.Reference+"/accept", `{}`, ""), http.StatusOK)
	f4aCheckMandateEvent(t, s, accepted, ActionMandateAccepted, MandateStateAccepted)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost,
		e8bMandatePath(tin)+"/"+accepted.Reference+"/revoke", `{"reason":"client revoked"}`, ""), http.StatusOK)
	f4aCheckMandateEvent(t, s, accepted, ActionMandateRevoked, MandateStateRevoked)

	renounced := e8efOffer(t, s, tokenOwner, tin, agent)
	assertStatus(t, e8efMandateAction(t, s, tokenOther, tin, renounced.Reference, "accept"), http.StatusOK)
	assertStatus(t, s.request(t, tokenOther, http.MethodPost,
		e8bMandatePath(tin)+"/"+renounced.Reference+"/renounce", `{"reason":"no longer acting"}`, ""), http.StatusOK)
	f4aCheckMandateEvent(t, s, renounced, ActionMandateRenounced, MandateStateRenounced)

	withdrawn := e8efOffer(t, s, tokenOwner, tin, agent)
	assertStatus(t, e8efMandateAction(t, s, tokenOwner, tin, withdrawn.Reference, "withdraw"), http.StatusOK)
	f4aCheckMandateEvent(t, s, withdrawn, ActionMandateWithdrawn, MandateStateWithdrawn)

	expiringRec := s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(tin),
		mustJSON(t, map[string]any{
			"representative": agent.Reference,
			"actions":        []string{"read_profile"},
			"tax_types":      []string{"vat"},
			"valid_from":     "2026-05-03",
			"valid_until":    "2026-05-04",
		}), "")
	assertStatus(t, expiringRec, http.StatusOK)
	expiring := decodeMandate(t, expiringRec.Body.Bytes())
	assertStatus(t, e8efMandateAction(t, s, tokenOther, tin, expiring.Reference, "accept"), http.StatusOK)
	mc.Set(time.Date(2026, 5, 4, 8, 0, 0, 0, time.UTC))
	r9bRunDailyHTTP(t, s)
	f4aCheckMandateEvent(t, s, expiring, ActionMandateExpired, MandateStateExpired)
}

func TestF4aRoleEventsNameRepresentative(t *testing.T) {
	t.Parallel()
	sc := e8fNewScene(t, 1)
	s, tin := sc.s, sc.rep.Taxpayer.TIN
	e8fChange(t, s, tin, sc.agent, RepresentativeStateSuspended, "licence under review")
	f4aCheckRoleEvent(t, s, sc.agent, ActionRoleSuspended, RepresentativeStateSuspended)
	e8fChange(t, s, tin, sc.agent, RepresentativeStateVerified, "review closed")
	f4aCheckRoleEvent(t, s, sc.agent, ActionRoleReinstated, RepresentativeStateVerified)
	sc.mc.Set(time.Date(2026, 6, 18, 9, 0, 0, 0, time.UTC))
	e8fDeregister(t, s, tin, "2026-06-18")
	f4aCheckRoleEvent(t, s, sc.agent, ActionRoleClosed, RepresentativeStateWithdrawn)
	f4aCheckMandateEvent(t, s, sc.mandates[0], ActionMandateEnded, MandateStateEnded)
}
