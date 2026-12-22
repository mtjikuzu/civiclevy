package registration

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

type delegationFixture struct {
	*testServer
	clock   *mutableClock
	client  Application
	mandate RepresentativeMandate
	path    string
}

func delegatedClient(t *testing.T, actions ...string) delegationFixture {
	t.Helper()
	s := newTestServerWithPack(t, e8aTestPack(t))
	mc := useMutableClock(t, s)
	client := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	verifiedProof(t, s, client.Reference, turnoverProof)
	rep := e8bApproveAs(t, s, tokenOther, e12eProfile("000000009", "Grace", "Hopper"))
	agent := e8bRegisterAgent(t, s, tokenOther, rep.Taxpayer.TIN, "PR-000001")
	mc.Set(time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC))
	path := e8bMandatePath(client.Taxpayer.TIN)
	rec := s.request(t, tokenOwner, http.MethodPost, path, mustJSON(t, map[string]any{
		"representative": agent.Reference, "actions": actions, "tax_types": []string{"vat", "paye"},
		"valid_from": "2026-05-01", "valid_until": "2026-07-01",
	}), "")
	assertStatus(t, rec, 200)
	path += "/" + decodeMandate(t, rec.Body.Bytes()).Reference
	rec = s.request(t, tokenOther, http.MethodPost, path+"/accept", "{}", "")
	assertStatus(t, rec, 200)
	return delegationFixture{s, mc, client, decodeMandate(t, rec.Body.Bytes()), path}
}

func TestE8cViewingVATAndPAYEForbidsIncomeAndBankEdits(t *testing.T) {
	t.Parallel()
	f := delegatedClient(t, "read_profile")
	assertStatus(t, f.request(t, tokenOther, "GET", f.path+"/tax-types/vat", "", ""), 200)
	assertStatus(t, f.request(t, tokenOther, "POST", f.path+"/tax-types", `{"selections":[{"type":"income_tax"}]}`, ""), 403)
	assertStatus(t, f.request(t, tokenOther, "POST", f.path+"/profile-amendments", `{"profile":{"bank_reference":"BANK0001"}}`, ""), 403)
	assertStatus(t, f.request(t, tokenOther, "GET", f.path+"/tax-types/income_tax", "", ""), 403)
	assertStatus(t, f.request(t, tokenOwner, "GET", f.path+"/tax-types/vat", "", ""), 403)
	f.clock.Set(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	assertStatus(t, f.request(t, tokenOther, "GET", f.path+"/tax-types/vat", "", ""), 403)
}

func TestE8cRevocationOneSecondBeforeSameSessionPreservesAttribution(t *testing.T) {
	t.Parallel()
	f := delegatedClient(t, "read_profile", "request_tax_type", "withdraw_pending_request", "read_history")
	const body = `{"selections":[{"type":"vat","requested_start":"2026-05-01","voluntary":true}]}`
	request := func(status int) {
		t.Helper()
		assertStatus(t, f.request(t, tokenOther, "POST", f.path+"/tax-types", body, "delegated-request"), status)
	}
	request(200)
	request(200)
	rec := f.request(t, tokenOther, "GET", f.path+"/tax-types/vat", "", "")
	assertStatus(t, rec, 200)
	var regs []TypeRegistration
	if err := json.Unmarshal(rec.Body.Bytes(), &regs); err != nil || len(regs) != 1 || regs[0].Type != "vat" {
		t.Fatalf("VAT read %s: %v", rec.Body, err)
	}
	assertStatus(t, f.request(t, tokenOther, "GET", f.path+"/tax-types/vat/history", "", ""), 200)
	assertStatus(t, f.request(t, tokenOwner, "POST", f.path+"/revoke", `{"reason":"client revoked"}`, ""), 200)
	f.clock.Set(f.clock.Now().Add(time.Second))
	assertStatus(t, f.request(t, tokenOther, "GET", f.path+"/tax-types/vat", "", ""), 403)
	request(403)
	if scalarInt(t, f.store, `SELECT count(*) FROM history_record WHERE target=$1 AND actor='principal-other' AND metadata->>'mandate'=$2 AND metadata->>'on_behalf_party'=$3`, regs[0].Reference, f.mandate.Reference, f.client.Party) < 1 {
		t.Fatal("lost delegated attribution")
	}
}

func TestE8cProposalKeepsClientOwnershipAndAgentContributor(t *testing.T) {
	t.Parallel()
	f := delegatedClient(t, delegatedAmendment)
	profile := e12eProfile("000000002", "Ada", "Lovelace")
	profile["addresses"].([]any)[0].(map[string]any)["first_line"] = "22 Example Street"
	propose := func(status int) delegatedReceipt {
		t.Helper()
		rec := f.request(t, tokenOther, "POST", f.path+"/profile-amendments", mustJSON(t, map[string]any{"profile": profile, "prior_party_revision": 1}), "")
		assertStatus(t, rec, status)
		var receipt delegatedReceipt
		if status == 200 {
			if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil {
				t.Fatal(err)
			}
		}
		return receipt
	}
	profile["bank_reference"] = "BANK00010"
	propose(403)
	delete(profile, "bank_reference")
	ref := propose(200).References[0]
	if scalarInt(t, f.store, `SELECT count(*) FROM party_application a JOIN party_application_contributor c ON a.reference=c.application JOIN party p ON p.reference=a.party_ref WHERE a.reference=$1 AND a.owner=p.owner AND c.principal='principal-other' AND a.maker=c.principal`, ref) != 1 {
		t.Fatal("expected client ownership and agent contribution")
	}
	if scalarInt(t, f.store, `SELECT count(*) FROM history_record WHERE target=$1 AND actor='principal-other' AND metadata->>'mandate'=$2`, ref, f.mandate.Reference) < 2 {
		t.Fatal("missing attribution on creation or submission")
	}
}

func TestE8cScopeCoversWholeBatchAndOnlyOwnWithdrawal(t *testing.T) {
	t.Parallel()
	f := delegatedClient(t, delegatedRequest, delegatedWithdrawal)
	path := f.path + "/tax-types"
	assertStatus(t, f.request(t, tokenOther, "POST", path, `{"selections":[{"type":"vat"},{"type":"customs_excise"}]}`, ""), 403)
	assertStatus(t, f.request(t, tokenOther, "GET", path+"/vat", "", ""), 403)
	rec := f.request(t, tokenOther, "POST", path, `{"selections":[{"type":"vat","requested_start":"2026-05-01","voluntary":true}]}`, "")
	assertStatus(t, rec, 200)
	var receipt delegatedReceipt
	if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil {
		t.Fatal(err)
	}
	ref := receipt.References[0]
	if scalarInt(t, f.store, `SELECT count(*) FROM type_registration_contributor WHERE registration=$1 AND principal='principal-other'`, ref) != 1 {
		t.Fatal("missing type contributor")
	}
	const reason = `{"reason":"no longer needed","revision":1}`
	assertStatus(t, f.request(t, tokenOther, "POST", path+"/"+ref+"/withdraw", reason, ""), 200)
	owner := f.request(t, tokenOwner, "POST", "/api/v1/taxpayers/"+f.client.Taxpayer.TIN+"/tax-types", `{"selections":[{"type":"paye","requested_start":"2026-05-01"}]}`, "")
	assertStatus(t, owner, 200)
	var batch TypeRegistrationBatch
	if err := json.Unmarshal(owner.Body.Bytes(), &batch); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, f.request(t, tokenOther, "POST", path+"/"+batch.Registrations[0].Reference+"/withdraw", reason, ""), 403)
}

func TestE8cRechecksCurrentAgentAndClientOnEveryRead(t *testing.T) {
	t.Parallel()
	f := delegatedClient(t, delegatedView)
	path := f.path + "/tax-types/vat"
	assertStatus(t, f.request(t, tokenOther, "POST", path, "{}", ""), 405)
	assertStatus(t, f.request(t, tokenMakerA, "GET", path, "", ""), 403)
	wrong := e8bMandatePath(f.mandate.RepresentativeTIN) + "/" + f.mandate.Reference + "/tax-types/vat"
	assertStatus(t, f.request(t, tokenOther, "GET", wrong, "", ""), 403)
	agent := RepresentativeAgent{Reference: f.mandate.RepresentativeAgent}
	e8fChange(t, f.testServer, f.mandate.RepresentativeTIN, agent, RepresentativeStateSuspended, "practice suspended")
	assertStatus(t, f.request(t, tokenOther, "GET", path, "", ""), 403)
	e8fChange(t, f.testServer, f.mandate.RepresentativeTIN, agent, RepresentativeStateVerified, "practice restored")
	assertStatus(t, f.request(t, tokenOther, "GET", path, "", ""), 200)
	if scalarInt(t, f.store, `SELECT count(*) FROM history_record WHERE target=$1 AND actor='principal-other' AND action='read_profile' AND metadata->>'client'=$2 AND metadata->>'mandate'=$1`, f.mandate.Reference, f.client.TaxpayerRef) != 1 {
		t.Fatal("expected one attributed protected read")
	}
}

func TestE8cRefusedCommandsLeaveNoWorkAndSuspendedClientLosesAccess(t *testing.T) {
	t.Parallel()
	f := delegatedClient(t, delegatedRequest, delegatedView, delegatedAmendment)
	path := f.path + "/tax-types"
	assertStatus(t, f.request(t, tokenOther, "POST", path, "{", ""), 400)
	assertStatus(t, f.request(t, tokenOther, "POST", path, "{}", ""), 422)
	assertStatus(t, f.request(t, tokenOther, "POST", path, `{"compulsory":{}}`, ""), 403)
	assertStatus(t, f.request(t, tokenOther, "POST", f.path+"/profile-amendments", `{"prior_party_revision":1}`, ""), 422)
	profile := e12eProfile("000000002", "Ada", "Lovelace")
	delete(profile, "bank_reference")
	stale := mustJSON(t, map[string]any{"profile": profile, "prior_party_revision": 2})
	assertStatus(t, f.request(t, tokenOther, "POST", f.path+"/profile-amendments", stale, ""), 409)
	if scalarInt(t, f.store, `SELECT count(*) FROM party_application WHERE party_ref=$1 AND purpose='profile_amendment'`, f.client.Party) != 0 {
		t.Fatal("refused proposal left a draft")
	}
	suspendParent(t, f.testServer, f.client.Taxpayer.TIN, "client suspended")
	assertStatus(t, f.request(t, tokenOther, "GET", path+"/vat", "", ""), 403)
	assertStatus(t, f.request(t, tokenOther, "POST", path, `{"selections":[{"type":"vat"}]}`, ""), 403)
}

func TestE8cAcceptanceInstantStartDateAndUnrestrictedTypes(t *testing.T) {
	t.Parallel()
	s := Service{pack: e8aTestPack(t)}
	at := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	m := RepresentativeMandate{Kind: "tax_practitioner", Actions: []string{delegatedView}, State: MandateStateAccepted, RepresentativeRoleState: RepresentativeStateVerified, AcceptedAt: &at, ValidFrom: "2026-05-01", ValidUntil: "2026-07-01"}
	in := delegation{Action: delegatedView, Types: []string{"paye", "vat"}}
	if s.permitsDelegation(m, in, at.Add(-time.Second)) || !s.permitsDelegation(m, in, at) {
		t.Fatal("acceptance instant must be inclusive")
	}
	m.ValidFrom = "2026-05-02"
	if s.permitsDelegation(m, in, at) {
		t.Fatal("future mandate granted access")
	}
	in.Types = []string{"unknown"}
	if s.permitsDelegation(m, in, at.AddDate(0, 0, 1)) {
		t.Fatal("unrestricted scope granted a disabled tax type")
	}
}
