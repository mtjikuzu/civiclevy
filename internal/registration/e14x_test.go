package registration

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func sendTraderChange(t *testing.T, s *testServer, tin string, version int, fields map[string]any, want int) {
	t.Helper()
	fields["trader_id"] = tin
	body := mustJSON(t, map[string]any{"version": version, "party": fields})
	assertStatus(t, s.request(t, tokenService, http.MethodPost, "/api/v1/customs/parties/"+tin+"/changes", body, ""), want)
}

func TestE14xTierTwoReplacesTierOneAndKeepsBothDecisions(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveNewProfile(t, s, "organisation", validOrganisation())
	tin := app.Taxpayer.TIN
	r12cActivateCustoms(t, s, tin)
	for _, step := range []struct {
		version                   int
		tier                      string
		status, decisions, weight int
	}{
		{1, "tier_1", 200, 1, -10}, {2, "unknown", 422, 1, -10}, {2, "tier_2", 200, 2, -20}, {2, "tier_2", 200, 2, -20}, {1, "tier_1", 200, 2, -20},
	} {
		sendTraderChange(t, s, tin, step.version, map[string]any{"aeo_tier": step.tier}, step.status)
		requireEqual(t, "risk history", scalarInt(t, s.store, "SELECT count(*) FROM customs_party_change WHERE trusted_weight IS NOT NULL"), int64(step.decisions))
		requireEqual(t, "first decision", scalarInt(t, s.store, "SELECT trusted_weight FROM customs_party_change WHERE version=1"), -10)
		_, risk, _, err := loadProfileViewDetails(t.Context(), s.store, app.Party, 1)
		if err != nil || risk == nil || risk.TrustedTrader == nil {
			t.Fatalf("missing trusted risk: %+v %v", risk, err)
		}
		requireEqual(t, "weight", risk.TrustedTrader.Weight, step.weight)
		requireEqual(t, "source revision", risk.TrustedTrader.Version, int64(step.decisions))
		requireEqual(t, "outbound tier", receivedParty(t, s, step.decisions+1)["aeo_tier"], any(risk.TrustedTrader.Tier))
	}
}

func TestE14xCustomsRevocationEndsAuthorityAndOmitsBroker(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveNewProfile(t, s, "organisation", validOrganisation())
	tin := app.Taxpayer.TIN
	r12cActivateCustoms(t, s, tin)
	rep := e8efApproveIndividual(t, s, tokenOther, "000000009", "Grace", "Hopper")
	agent := e8efRegisterRole(t, s, tokenOther, rep.Taxpayer.TIN, "customs_broker", "CB-123456")
	grant := CustomsBroker{Agent: agent.Reference, ValidFrom: "2026-05-01", ValidUntil: "2027-02-01"}
	for _, bad := range []CustomsBroker{
		{Agent: "unknown", ValidFrom: grant.ValidFrom, ValidUntil: grant.ValidUntil},
		{Agent: agent.Reference, ValidFrom: grant.ValidFrom, ValidUntil: "2026-12-15"},
		{Revoked: true},
	} {
		sendTraderChange(t, s, tin, 1, map[string]any{fieldTier: "tier_1", fieldBrokers: []CustomsBroker{grant, bad}}, 422)
		requireEqual(t, "rolled back offer", scalarInt(t, s.store, "SELECT count(*) FROM representative_mandate"), 0)
		requireEqual(t, "no risk change", scalarInt(t, s.store, customsChangeCount), 0)
		receivedParty(t, s, 1)
	}
	var ref string
	for _, step := range []struct {
		version, revision, status, receipts int
		state                               string
	}{
		{1, 0, 200, 2, "accepted"}, {2, 1, 409, 2, "accepted"}, {2, 2, 200, 3, "revoked"}, {2, 2, 200, 3, "revoked"},
	} {
		broker := grant
		if step.revision > 0 {
			broker = CustomsBroker{Reference: ref, Revision: step.revision, Revoked: true}
		}
		sendTraderChange(t, s, tin, step.version, map[string]any{fieldBrokers: []CustomsBroker{broker}}, step.status)
		snapshot := receivedParty(t, s, step.receipts)
		if step.state == "accepted" {
			grants := snapshot["broker_mandates"].([]any)
			requireEqual(t, "active brokers", len(grants), 1)
			ref = grants[0].(map[string]any)["reference"].(string)
		} else {
			assertNoKeys(t, snapshot, "broker_mandates")
		}
		m := e8efGetMandate(t, s, tokenOwner, tin, ref)
		requireEqual(t, "mandate history", scalarInt(t, s.store, "SELECT count(*) FROM history_record WHERE target=$1 AND action LIKE 'mandate_%'", ref), int64(step.receipts))
		requireEqual(t, "authority", m.EffectiveState, step.state)
		requireEqual(t, "scope", len(m.TaxTypes), 1)
		requireEqual(t, "type", m.TaxTypes[0], "customs_excise")
		requireEqual(t, "actions", len(m.Actions), 1)
		requireEqual(t, "action", m.Actions[0], delegatedRequest)
		requireEqual(t, "one mandate", scalarInt(t, s.store, "SELECT count(*) FROM representative_mandate"), 1)
	}
}

func TestE14xLocalBrokerChangesReachCustoms(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveNewProfile(t, s, "organisation", validOrganisation())
	tin := app.Taxpayer.TIN
	r12cActivateCustoms(t, s, tin)
	rep := e8efApproveIndividual(t, s, tokenOther, "000000009", "Grace", "Hopper")
	agent := e8efRegisterRole(t, s, tokenOther, rep.Taxpayer.TIN, "customs_broker", "CB-123456")
	offer := OfferMandateRequest{Representative: agent.Reference, Actions: []string{delegatedRequest}, TaxTypes: []string{"customs_excise"}, ValidFrom: "2026-05-01", ValidUntil: "2027-02-01"}
	rec := s.request(t, tokenOwner, http.MethodPost, e8bMandatePath(tin), mustJSON(t, offer), "")
	assertStatus(t, rec, 200)
	m := decodeMandate(t, rec.Body.Bytes())
	assertNoKeys(t, receivedParty(t, s, 1), fieldBrokers)
	for _, step := range []struct {
		token, action string
		revision      int
		active        bool
	}{
		{tokenOther, "accept", 2, true}, {"", RepresentativeStateSuspended, 3, false}, {"", RepresentativeStateVerified, 4, true}, {tokenOwner, "revoke", 5, false},
	} {
		if step.token == "" {
			e8fChange(t, s, rep.Taxpayer.TIN, agent, step.action, "licence review")
		} else {
			assertStatus(t, s.request(t, step.token, http.MethodPost, e8bMandatePath(tin)+"/"+m.Reference+"/"+step.action, `{"reason":"broker agreement"}`, ""), 200)
		}
		_, present := receivedParty(t, s, step.revision)[fieldBrokers]
		requireEqual(t, "published authority", present, step.active)
		if step.action == "accept" {
			execR7bSQL(t, s, "UPDATE taxpayer SET status='suspended' WHERE reference=$1", rep.TaxpayerRef)
			snapshot := s.request(t, tokenService, http.MethodGet, "/api/v1/customs/parties/"+tin, "", "")
			assertStatus(t, snapshot, 200)
			assertNoKeys(t, decodeEnquiryBody(t, snapshot.Body.Bytes()), fieldBrokers)
			execR7bSQL(t, s, "UPDATE taxpayer SET status='active' WHERE reference=$1", rep.TaxpayerRef)
		}
	}
}

func TestE14xExchangeScope(t *testing.T) {
	t.Parallel()
	s := Service{pack: e8aReferencePack(t)}
	for _, tc := range []struct {
		kind, action, tax string
		ok                bool
	}{
		{"customs_broker", delegatedRequest, "customs_excise", true},
		{"tax_practitioner", delegatedRequest, "customs_excise", false},
		{"customs_broker", "file_vat_return", "customs_excise", false},
		{"customs_broker", delegatedRequest, "vat", false},
	} {
		m := RepresentativeMandate{Kind: tc.kind, Actions: []string{tc.action}, TaxTypes: []string{tc.tax}}
		requireEqual(t, "customs scope", s.brokerScope(m), tc.ok)
	}
	for _, tc := range []struct {
		party CustomsParty
		field string
	}{
		{CustomsParty{AEOTier: "tier_1"}, fieldTier},
		{CustomsParty{Brokers: []CustomsBroker{{Revoked: true}}}, fieldBrokers},
	} {
		requireTrue(t, "field denied", tc.party.authorizeFields(countrypack.Grant{}) != nil)
		requireTrue(t, "field granted", tc.party.authorizeFields(countrypack.Grant{Fields: []string{tc.field}}) == nil)
	}
}
