package registration

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const customsChangeCount = "SELECT count(*) FROM customs_party_change"

func TestE14wOlderContactArrivesLastWithoutEcho(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveNewProfile(t, s, "organisation", validOrganisation())
	tin := app.Taxpayer.TIN
	r12cActivateCustoms(t, s, tin)
	path := "/api/v1/customs/parties/" + tin + "/changes"
	for _, step := range []struct {
		version        int
		phone, outcome string
		rows           int64
	}{
		{2, "+12345679", "pending", 1},
		{1, "+12345677", "stale", 1},
		{3, "+12345679", "unchanged", 2},
	} {
		rec := s.request(t, tokenService, http.MethodPost, path, mustJSON(t, map[string]any{"version": step.version, "party": map[string]any{"trader_id": tin, "communication": map[string]string{"phone": step.phone}}}), "")
		assertStatus(t, rec, http.StatusOK)
		result := decodeEnquiryBody(t, rec.Body.Bytes())
		requireEqual(t, "inbound outcome", result["outcome"], any(step.outcome))
		requireEqual(t, "accepted versions", scalarInt(t, s.store, customsChangeCount), step.rows)
		if step.version == 2 {
			ref := result["application"].(string)
			assertStatus(t, e2hSubmitOTP(t, s, ref, "wrong"), http.StatusUnprocessableEntity)
			receivedParty(t, s, 1)
			assertStatus(t, e2hSubmitOTP(t, s, ref, DefaultOneTimeCode), http.StatusOK)
		}
		got := receivedParty(t, s, 2)
		requireEqual(t, "confirmed phone", got["communication"].(map[string]any)["phone"], any("+12345679"))
	}
}

func TestE14wDuplicateExportClassificationReviewedAndAcknowledgedOnce(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveNewProfile(t, s, "organisation", validOrganisation())
	tin := app.Taxpayer.TIN
	r12cActivateCustoms(t, s, tin)
	e2mForceReview(s)
	path := "/api/v1/customs/parties/" + tin + "/changes"
	body := mustJSON(t, map[string]any{"version": 1, "party": map[string]string{"trader_id": tin, "export_role": "exporter"}})
	var ref string
	for _, step := range []struct {
		outcome  string
		receipts int
	}{{"pending", 1}, {"duplicate", 1}, {"duplicate", 2}} {
		rec := s.request(t, tokenService, http.MethodPost, path, body, "")
		assertStatus(t, rec, http.StatusOK)
		got := decodeEnquiryBody(t, rec.Body.Bytes())
		requireEqual(t, "classification", got["outcome"], any(step.outcome))
		requireEqual(t, "inbound history", scalarInt(t, s.store, customsChangeCount), int64(1))
		receivedParty(t, s, step.receipts)
		if ref == "" {
			ref = got["application"].(string)
			assertStatus(t, submitDraft(t, s, tokenOwner, ref, 1, ""), http.StatusOK)
		} else if step.receipts == 1 {
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), reviewApproveBody(t, 1), ""), http.StatusOK)
		}
	}
	read := s.request(t, tokenService, http.MethodGet, "/api/v1/customs/parties/"+tin, "", "")
	assertStatus(t, read, http.StatusOK)
	for _, got := range []map[string]any{receivedParty(t, s, 2), decodeEnquiryBody(t, read.Body.Bytes())} {
		requireEqual(t, "retained role", got["import_role"], any("importer"))
		requireEqual(t, "approved role", got["export_role"], any("exporter"))
	}
}

func TestE14wCustomsStatusRequiresClearanceAndActiveLink(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e12eSeparatePack(t))
	app := approveNewProfile(t, s, "organisation", validOrganisation())
	tin := app.Taxpayer.TIN
	reg := r12cActivateCustoms(t, s, tin)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, e12eLinkPath(tin), `{"customs_code":"CC000001"}`, ""), http.StatusOK)
	path := "/api/v1/customs/parties/" + tin + "/changes"
	for _, step := range []struct {
		token, code, status string
		version             int64
		want                int
		rows                int64
	}{
		{tokenOwner, "CC000001", "suspended", 1, 403, 0},
		{tokenService, "CC000002", "suspended", 1, 404, 0},
		{tokenService, "CC000001", "suspended", 0, 422, 0},
		{tokenService, "CC000001", "bad", 1, 422, 0},
		{tokenService, "CC000001", "suspended", 1, 200, 1},
		{tokenService, "CC000001", "active", 1, 409, 1},
	} {
		body := customsChange{Version: step.version, Party: CustomsParty{TraderID: tin, CustomsID: step.code, Status: step.status}}
		rec := s.request(t, step.token, http.MethodPost, path, mustJSON(t, body), "")
		assertStatus(t, rec, step.want)
		requireEqual(t, "source history", scalarInt(t, s.store, customsChangeCount), step.rows)
		if step.want == 200 {
			requireEqual(t, "awaits clearance", receivedParty(t, s, 2)["status"], any("active"))
			request := decodeEnquiryBody(t, rec.Body.Bytes())["status_request"].(string)
			r7dApproveSuspension(t, s, tin, reg, TypeStatusRequest{Reference: request})
		}
	}
	got := receivedParty(t, s, 3)
	requireEqual(t, "cleared status", got["status"], any("suspended"))
	assertNoKeys(t, got, "communication", "address")
}

func TestE14wNewerVersionSupersedesPendingAddress(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveNewProfile(t, s, "organisation", validOrganisation())
	tin := app.Taxpayer.TIN
	r12cActivateCustoms(t, s, tin)
	var old string
	for _, step := range []struct {
		version int64
		line    string
	}{{1, "2 Old Road"}, {2, "3 New Road"}} {
		body := customsChange{Version: step.version, Party: CustomsParty{TraderID: tin, Address: map[string]string{"first_line": step.line}}}
		rec := s.request(t, tokenService, http.MethodPost, "/api/v1/customs/parties/"+tin+"/changes", mustJSON(t, body), "")
		assertStatus(t, rec, 200)
		ref := decodeEnquiryBody(t, rec.Body.Bytes())["application"].(string)
		requireEqual(t, "inbound history", scalarInt(t, s.store, customsChangeCount), step.version)
		receivedParty(t, s, 1)
		if old == "" {
			old = ref
			continue
		}
		assertStatus(t, submitDraft(t, s, tokenOwner, old, 1, ""), 409)
		e2mForceReview(s)
		assertStatus(t, submitDraft(t, s, tokenOwner, ref, 1, ""), 200)
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), reviewApproveBody(t, 1), ""), 200)
	}
	requireEqual(t, "latest address", receivedParty(t, s, 2)["address"].(map[string]any)["first_line"], any("3 New Road"))
}

func TestE14wPartyPatchRules(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		patch CustomsParty
		valid bool
	}{
		{"organisation", CustomsParty{Name: "New Ltd", ImportRole: "none"}, true},
		{"unknown import", CustomsParty{ImportRole: "broker"}, false},
		{"unknown export", CustomsParty{ExportRole: "broker"}, false},
		{"empty name", CustomsParty{Name: " "}, false},
		{"unknown address", CustomsParty{Address: map[string]string{"coordinates": "1"}}, false},
		{"unknown contact", CustomsParty{Communication: map[string]string{"preference": "phone"}}, false},
		{"email", CustomsParty{Communication: map[string]string{"email": "test@example.test"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := party.Profile{RegisteredName: new("Old Ltd"), Addresses: []party.Address{{Use: new(addressPhysicalUse)}}, ImportIntent: new(true)}
			current := CustomsParty{Name: "Old Ltd", ImportRole: "importer"}
			changed, err := tc.patch.changesProfile(current)
			if err == nil {
				requireTrue(t, "expected change", changed)
				var next party.Profile
				next, err = tc.patch.amend(base, current)
				if tc.valid && tc.patch.Name != "" {
					requireEqual(t, "name", *next.RegisteredName, tc.patch.Name)
					requireEqual(t, "removed role", *next.ImportIntent, false)
				}
			}
			requireEqual(t, "accepted", err == nil, tc.valid)
			requireTrue(t, "field grant required", tc.patch.authorizeFields(countrypack.Grant{}) != nil)
		})
	}
}

func TestE14wStatusMapping(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ incoming, want string }{
		{"active", TypeStatusProposalReactivate}, {"suspended", TypeStatusProposalSuspended}, {"closed", TypeStatusProposalClose}, {"deregistered", TypeStatusProposalClose}, {"bad", ""},
	} {
		got, err := customsProposal(tc.incoming)
		requireEqual(t, tc.incoming, got, tc.want)
		requireEqual(t, "allowed", err == nil, tc.want != "")
	}
}
