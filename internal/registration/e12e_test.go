package registration

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func e12eProfile(number, given, family string) map[string]any {
	profile := individualWith(number, given, family)
	profile["import_intent"] = true
	profile["export_intent"] = true
	profile["annual_turnover"] = "500000.00"
	profile["expected_refund"] = "0.00"
	return profile
}

func e12eApprove(t *testing.T, s *testServer, token string, profile map[string]any) Application {
	t.Helper()
	draft := createDraft(t, s, token, "individual", "full", profile)
	assertStatus(t, submitDraft(t, s, token, draft.Reference, 1, ""), http.StatusOK)
	rec := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.Taxpayer == nil {
		t.Fatalf("approved application has no taxpayer: %+v", app)
	}
	return app
}

func e12eSeparatePack(t *testing.T) *countrypack.Pack {
	t.Helper()
	data, err := os.ReadFile("../countrypack/packs/republic-of-example.json")
	if err != nil {
		t.Fatalf("read reference pack: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("decode reference pack: %v", err)
	}
	raw["customsTraderCodes"] = map[string]any{
		"enabled": true,
		"format": map[string]any{"segments": []any{
			map[string]any{"kind": "letters", "length": 2},
			map[string]any{"kind": "digits", "length": 6},
		}},
	}
	mutated, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("encode mutated pack: %v", err)
	}
	pack, err := countrypack.Load(mutated, clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load separate customs pack: %v", err)
	}
	return pack
}

func e12eLinkPath(tin string) string {
	return "/api/v1/taxpayers/" + tin + "/customs-codes"
}

func e12eDecodeLink(t *testing.T, body []byte) CustomsCodeLink {
	t.Helper()
	var link CustomsCodeLink
	if err := json.Unmarshal(body, &link); err != nil {
		t.Fatalf("decode customs code link %q: %v", string(body), err)
	}
	return link
}

func TestE12eCase1DefaultTraderIDIsSameTIN(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	today := fixedInstant.Format("2006-01-02")
	app := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace"))
	tin := app.Taxpayer.TIN
	activated := activateTypes(t, s, tin, today, "income_tax", "customs_excise")
	if activated["income_tax"].State != TypeRegistrationStateActive ||
		activated["customs_excise"].State != TypeRegistrationStateActive {
		t.Fatalf("activated types = %+v, want income_tax and customs_excise active", activated)
	}
	if got := scalarString(t, s.store,
		`SELECT type FROM type_registration WHERE taxpayer = $1 AND type = 'income_tax' AND state = 'active'`,
		app.TaxpayerRef); got != "income_tax" {
		t.Fatalf("persisted income tax membership = %q, want income_tax", got)
	}
	rec := s.request(t, tokenService, http.MethodGet, enquiryPath(EnquiryRecipientCustoms, tin), "", "")
	assertStatus(t, rec, http.StatusOK)
	body := decodeEnquiryBody(t, rec.Body.Bytes())
	assertEnquiryFields(t, body, map[string]string{
		"trader_id": tin, "identifier_kind": tinIdentifierKind,
		"eligibility": "eligible", "outcome": "eligible",
	})
	assertNoKeys(t, body, "customs_trader_id")
	if got := scalarString(t, s.store,
		`SELECT p.tin FROM taxpayer p WHERE p.reference = $1`, app.TaxpayerRef); got != tin {
		t.Fatalf("persisted taxpayer TIN = %q, want %q", got, tin)
	}
}

const tinIdentifierKind = "tin"

func TestE12eCase2OneToOneActiveLinkBothDirections(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e12eSeparatePack(t))
	if !s.pack.CustomsTraderCodesEnabled() {
		t.Fatal("separate customs pack did not enable customs trader codes")
	}
	today := fixedInstant.Format("2006-01-02")
	a := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace"))
	b := e12eApprove(t, s, tokenOther, e12eProfile("000000009", "Grace", "Hopper"))
	aTin := a.Taxpayer.TIN
	bTin := b.Taxpayer.TIN
	if aTin == bTin {
		t.Fatalf("distinct taxpayers share TIN %q", aTin)
	}
	activateTypes(t, s, aTin, today, "income_tax", "customs_excise")

	const firstCode = "CC000001"
	const secondCode = "CC000002"
	linkBody := func(code string) string {
		return mustJSON(t, map[string]any{"customs_code": code})
	}
	first := s.request(t, tokenOwner, http.MethodPost, e12eLinkPath(aTin), linkBody(firstCode), "")
	assertStatus(t, first, http.StatusOK)
	link := e12eDecodeLink(t, first.Body.Bytes())
	if link.CustomsCode != firstCode || link.TIN != aTin || link.Taxpayer != a.TaxpayerRef ||
		link.State != CustomsCodeStateActive || link.PackVersion != s.pack.Edition || link.Revision != 1 ||
		link.Reference == "" || !link.CreatedAt.Equal(fixedInstant) {
		t.Fatalf("linked customs code = %+v", link)
	}
	if got := scalarString(t, s.store,
		`SELECT c.customs_code || ':' || c.state || ':' || t.tin
		 FROM customs_trader_code c JOIN taxpayer t ON t.reference = c.taxpayer
		 WHERE c.reference = $1`, link.Reference); got != firstCode+":active:"+aTin {
		t.Fatalf("persisted link = %q, want %q", got, firstCode+":active:"+aTin)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'customs_code_linked'`,
		link.Reference); got != 1 {
		t.Fatalf("customs code link history rows = %d, want 1", got)
	}

	bClaimsTaken := s.request(t, tokenOther, http.MethodPost, e12eLinkPath(bTin), linkBody(firstCode), "")
	assertStatus(t, bClaimsTaken, http.StatusConflict)
	aClaimsSecond := s.request(t, tokenOwner, http.MethodPost, e12eLinkPath(aTin), linkBody(secondCode), "")
	assertStatus(t, aClaimsSecond, http.StatusConflict)
	if got := scalarInt(t, s.store, `SELECT count(*) FROM customs_trader_code WHERE state = 'active'`); got != 1 {
		t.Fatalf("active customs code links after refusals = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM customs_trader_code WHERE taxpayer = $1`, b.TaxpayerRef); got != 0 {
		t.Fatalf("B customs code links = %d, want 0", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM customs_trader_code WHERE taxpayer = $1`, a.TaxpayerRef); got != 1 {
		t.Fatalf("A customs code links = %d, want 1", got)
	}

	reply := s.request(t, tokenService, http.MethodGet, enquiryPath(EnquiryRecipientCustoms, aTin), "", "")
	assertStatus(t, reply, http.StatusOK)
	body := decodeEnquiryBody(t, reply.Body.Bytes())
	assertEnquiryFields(t, body, map[string]string{
		"trader_id": aTin, "customs_trader_id": firstCode, "identifier_kind": "tin",
		"eligibility": "eligible", "outcome": "eligible",
	})
	if got := scalarString(t, s.store,
		`SELECT c.customs_code FROM customs_trader_code c
		 WHERE c.taxpayer = $1 AND c.state = 'active'`, a.TaxpayerRef); got != firstCode {
		t.Fatalf("fresh active link for A = %q, want %q", got, firstCode)
	}
}

func TestE12eValidationAndDisabledPack(t *testing.T) {
	t.Parallel()
	t.Run("disabled_pack", func(t *testing.T) {
		t.Parallel()
		s := newTestServer(t)
		app := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace"))
		rec := s.request(t, tokenOwner, http.MethodPost, e12eLinkPath(app.Taxpayer.TIN),
			mustJSON(t, map[string]any{"customs_code": "CC000001"}), "")
		assertStatus(t, rec, http.StatusUnprocessableEntity)
		if issue, ok := findIssue(decodeProblem(t, rec).Errors, customsCodePointer); !ok ||
			issue.Reason != reasonCustomsCodesOff {
			t.Fatalf("disabled pack issue = %+v", decodeProblem(t, rec).Errors)
		}
		if got := scalarInt(t, s.store, `SELECT count(*) FROM customs_trader_code`); got != 0 {
			t.Fatalf("links after disabled refusal = %d, want 0", got)
		}
	})
	t.Run("validation_and_conflict_edges", func(t *testing.T) {
		t.Parallel()
		s := newTestServerWithPack(t, e12eSeparatePack(t))
		app := e12eApprove(t, s, tokenOwner, e12eProfile("000000002", "Ada", "Lovelace"))
		strings := []struct {
			name   string
			body   string
			reason string
		}{
			{"missing", mustJSON(t, map[string]any{}), reasonMissing},
			{"blank", mustJSON(t, map[string]any{"customs_code": "  "}), reasonMissing},
			{"invalid_format", mustJSON(t, map[string]any{"customs_code": "BAD"}), reasonInvalidFormat},
		}
		for _, tc := range strings {
			rec := s.request(t, tokenOwner, http.MethodPost, e12eLinkPath(app.Taxpayer.TIN), tc.body, "")
			assertStatus(t, rec, http.StatusUnprocessableEntity)
			if issue, ok := findIssue(decodeProblem(t, rec).Errors, customsCodePointer); !ok || issue.Reason != tc.reason {
				t.Fatalf("%s issue = %+v", tc.name, decodeProblem(t, rec).Errors)
			}
		}
		missing := s.request(t, tokenOwner, http.MethodPost, e12eLinkPath("000000024"),
			mustJSON(t, map[string]any{"customs_code": "CC000001"}), "")
		assertStatus(t, missing, http.StatusNotFound)
		if _, err := s.store.Exec(t.Context(), `UPDATE taxpayer SET status = 'dormant' WHERE reference = $1`, app.TaxpayerRef); err != nil {
			t.Fatalf("set dormant: %v", err)
		}
		dormant := s.request(t, tokenOwner, http.MethodPost, e12eLinkPath(app.Taxpayer.TIN),
			mustJSON(t, map[string]any{"customs_code": "CC000001"}), "")
		assertStatus(t, dormant, http.StatusConflict)
		if got := scalarInt(t, s.store, `SELECT count(*) FROM customs_trader_code`); got != 0 {
			t.Fatalf("links after edge refusals = %d, want 0", got)
		}
	})
}
