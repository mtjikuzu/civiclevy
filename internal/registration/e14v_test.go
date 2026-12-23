package registration

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const partyReceiptCount = "SELECT count(*) FROM customs_party_receipt"

func receivedParty(t *testing.T, s *testServer, revision int) map[string]any {
	t.Helper()
	requireEqual(t, "Customs receipts", scalarInt(t, s.store, partyReceiptCount), int64(revision))
	body := scalarString(t, s.store, "SELECT payload::text FROM customs_party_receipt WHERE revision=$1", revision)
	return decodeEnquiryBody(t, []byte(body))
}

func TestE14vRegistrationPublishesMasterTINAndApprovedRoles(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveNewProfile(t, s, "organisation", validOrganisation())
	tin := app.Taxpayer.TIN
	assertStatus(t, s.request(t, tokenService, http.MethodGet, "/api/v1/customs/parties/"+tin, "", ""), http.StatusNotFound)
	for _, step := range []struct {
		code     string
		receipts int
	}{{"income_tax", 0}, {"customs_excise", 1}} {
		regs := activateTypes(t, s, tin, fixedInstant.Format(time.DateOnly), step.code)
		requireEqual(t, "approved membership", regs[step.code].State, TypeRegistrationStateActive)
		requireEqual(t, "Customs receipts", scalarInt(t, s.store, partyReceiptCount), int64(step.receipts))
	}
	requireEqual(t, "single TIN", scalarInt(t, s.store, "SELECT count(*) FROM taxpayer WHERE party=$1", app.Party), 1)
	got := receivedParty(t, s, 1)
	for key, want := range map[string]string{"trader_id": tin, "official_display_name": "Example Holdings Ltd", "import_role": "importer", "export_role": "none", "status": "active"} {
		requireEqual(t, key, got[key], any(want))
	}
	assertNoKeys(t, got, "customs_trader_id", "bank_reference", "ownership")
	requireEqual(t, "phone", got["communication"].(map[string]any)["phone"], any("+12345678"))
}

func TestE14vLinkedCodeAndApprovedAddressReachCustomsAndPartyRead(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e12eSeparatePack(t))
	app := approveNewProfile(t, s, "organisation", validOrganisation())
	tin := app.Taxpayer.TIN
	activateTypes(t, s, tin, fixedInstant.Format(time.DateOnly), "income_tax", "customs_excise")
	path := "/api/v1/customs/parties/" + tin
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, path, "", ""), http.StatusForbidden)
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, e12eLinkPath(tin), `{"customs_code":"CC000001"}`, ""), http.StatusOK)
	e2mForceReview(s)
	draft := createDraft(t, s, tokenOwner, "organisation", "profile_amendment", withAddress(validOrganisation(), "2 New Road"))
	for _, step := range []struct {
		name, line string
		revision   int
		act        func()
	}{
		{"linked", "1 Main St", 2, func() {
			requireEqual(t, "linked identifier count", scalarInt(t, s.store, "SELECT count(*) FROM customs_trader_code"), 1)
		}},
		{"pending", "1 Main St", 2, func() {
			assertStatus(t, submitDraft(t, s, tokenOwner, draft.Reference, 1, ""), http.StatusOK)
		}},
		{"approved", "2 New Road", 3, func() {
			assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), ""), http.StatusOK)
		}},
	} {
		t.Log(step.name)
		step.act()
		got := receivedParty(t, s, step.revision)
		requireEqual(t, "primary", got["trader_id"], any(tin))
		requireEqual(t, "linked", got["customs_trader_id"], any("CC000001"))
		requireEqual(t, "approved address", got["address"].(map[string]any)["first_line"], any(step.line))
		rec := s.request(t, tokenService, http.MethodGet, path, "", "")
		assertStatus(t, rec, http.StatusOK)
		read := decodeEnquiryBody(t, rec.Body.Bytes())
		requireEqual(t, "read matches delivery", mustJSON(t, read), mustJSON(t, got))
	}
}

func TestE14vCustomsGrantAndRoleProjection(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status                   string
		imports, exports               bool
		fields                         []string
		wantImport, wantExport, wantID string
	}{
		{"export only", "active", false, true, []string{"import_role", "export_role"}, "none", "exporter", ""},
		{"both", "active", true, true, []string{"import_role", "export_role", "customs_trader_id"}, "importer", "exporter", "CC000001"},
		{"narrow grant", "active", true, true, []string{"export_role"}, "", "exporter", ""},
		{"inactive", "suspended", true, true, []string{"import_role", "export_role", "customs_trader_id"}, "", "", "CC000001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target := enquiryTarget{traderID: "000000012", customsCode: "CC000001"}
			target.profile.ImportIntent = &tc.imports
			target.profile.ExportIntent = &tc.exports
			got := projectCustomsParty(target, tc.status, countrypack.Grant{Fields: append(tc.fields, "trader_id")})
			requireEqual(t, "import role", got.ImportRole, tc.wantImport)
			requireEqual(t, "export role", got.ExportRole, tc.wantExport)
			requireEqual(t, "secondary", got.CustomsID, tc.wantID)
			requireEqual(t, "log", got.LogValue().String(), "[redacted]")
		})
	}
}

func TestE14vPublicationChecksCurrentGrantAndSuppressesReplay(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	app := approveNewProfile(t, s, "organisation", validOrganisation())
	tin := app.Taxpayer.TIN
	r12cActivateCustoms(t, s, tin)
	for _, step := range []struct {
		enabled bool
		status  int
	}{{true, http.StatusOK}, {false, http.StatusForbidden}, {true, http.StatusOK}} {
		for i, g := range s.pack.Grants {
			if g.Purpose == "trader publication" {
				s.pack.Grants[i].Enabled = step.enabled
			}
		}
		err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error { return s.svc.publishCustomsParty(ctx, tx, app.TaxpayerRef) })
		if err != nil {
			t.Fatal(err)
		}
		assertStatus(t, s.request(t, tokenService, http.MethodGet, "/api/v1/customs/parties/"+tin, "", ""), step.status)
		receivedParty(t, s, 1)
	}
	suspendParent(t, s, tin, "compliance suspension")
	got := receivedParty(t, s, 2)
	requireEqual(t, "parent status", got["status"], any("suspended"))
	assertNoKeys(t, got, "address", "communication", "official_display_name")
}
