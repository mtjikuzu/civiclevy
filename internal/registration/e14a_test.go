package registration

import (
	"net/http"
	"testing"
)

const addressSignal = "shared_physical_address"

func TestE14aInitialSharedBankNeedsAttachedLetterAfterDistinctReview(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	holder := approveIndividual(t, s)
	s.addCivilRecord("000000009", "Grace Hopper")
	p := withAddress(individualWith("000000009", "Grace", "Hopper"), "2 Shared Road")
	p["bank_reference"] = "BANKREF12345"
	draft := createDraft(t, s, tokenOther, "individual", "full", p)
	ref := draft.Reference
	uploadProof(t, s, tokenOther, ref, 1, e2fBankConfirmToken, samplePDF)
	rec := submitDraft(t, s, tokenOther, ref, 1, "")
	assertStatus(t, rec, http.StatusOK)
	app := decodeApp(t, rec)
	if app.SharedBank == nil || !app.SharedBank.Shared || !app.SharedBank.RequiresBankConfirmation || app.SharedBank.Cleared {
		t.Fatalf("expected pending shared account, got %+v", app.SharedBank)
	}
	r13aAssertNoText(t, rec.Body.String(), holder.Party, holder.Taxpayer.TIN, "review_signals")
	assertLinkedSignal(t, s, ref, riskSignalSharedBankType)
	candidate := scalarString(t, s.store, `SELECT candidate_reference FROM review_candidate WHERE application=$1 AND criterion='bank_reference_equal'`, ref)
	e12cResolve(t, s, ref, candidate, "Separate people confirmed")
	refused := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), approveBody(t, 1), "")
	assertStatus(t, refused, http.StatusConflict)
	assertE2fRefusalProblem(t, refused.Body.Bytes(), http.StatusConflict, bankConfirmationPtr, reasonBankConfirmationRequired)
	approve := func(letter string, status int) Application {
		t.Helper()
		body := mustJSON(t, map[string]any{"revision": 1, "bank_confirmation_reference": letter})
		res := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref), body, "")
		assertStatus(t, res, status)
		if status != http.StatusOK {
			return Application{}
		}
		return decodeApp(t, res)
	}
	approve("MISSING12345", http.StatusUnprocessableEntity)
	cleared := approve(e2fBankConfirmToken, http.StatusOK)
	if cleared.SharedBank == nil || !cleared.SharedBank.Cleared || cleared.TaxpayerRef == "" || scalarInt(t, s.store, `SELECT count(*) FROM risk_signal WHERE application=$1 AND state='cleared' AND taxpayer=$2 AND party=$3`, ref, cleared.TaxpayerRef, cleared.Party) != 1 {
		t.Fatal("expected retained, cleared bank signal linked to the new taxpayer")
	}
}

func assertLinkedSignal(t *testing.T, s *testServer, ref, kind string) {
	t.Helper()
	rec := s.request(t, tokenCheckerA, http.MethodGet, "/api/v1/registrations/"+ref, "", "")
	assertStatus(t, rec, http.StatusOK)
	signals := decodeApp(t, rec).ReviewSignals
	if len(signals) != 1 || signals[0].SignalType != kind || len(signals[0].RelatedParties) != 0 {
		t.Fatalf("expected only protected %s, got %+v", kind, signals)
	}
}

func TestE14aUnrelatedCompaniesSharePhysicalAddressWithDistinctAccounts(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	first := approveNewProfile(t, s, "organisation", controlCompany(t, s, "00001234", "Amber Textiles", false))
	p := withAddress(controlCompany(t, s, "00004321", "Quartz Mining", false), "1 Main St")
	draft := createDraft(t, s, tokenOwner, "organisation", "full", p)
	rec := submitDraft(t, s, tokenOwner, draft.Reference, 1, "")
	assertStatus(t, rec, http.StatusOK)
	r13aAssertNoText(t, rec.Body.String(), first.Party, first.Taxpayer.TIN, "review_signals", "shared_bank")
	assertLinkedSignal(t, s, draft.Reference, addressSignal)
	approved := s.request(t, tokenCheckerA, http.MethodPost, approvePath(draft.Reference), reviewApproveBody(t, 1), "")
	assertStatus(t, approved, http.StatusOK)
	assertLinkedSignal(t, s, draft.Reference, addressSignal)
}

func TestE14aEffectiveParentDoesNotTriggerAddressReuse(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	parent := approveNewProfile(t, s, "organisation", controlCompany(t, s, "00001234", "Amber Textiles", false))
	p := withAddress(controlCompany(t, s, "00004321", "Quartz Mining", false), "1 Main St")
	p["relationships"] = []any{map[string]any{"kind": "parent", "country": "HOME", "tin": parent.Taxpayer.TIN, "effective_start": "2020-01-01"}}
	child := approveNewProfile(t, s, "organisation", p)
	if scalarInt(t, s.store, `SELECT count(*) FROM risk_signal WHERE application=$1`, child.Reference) != 0 {
		t.Fatal("effective parent should be excluded")
	}
}

func TestE14aAddressComparisonIgnoresFormattingAndPostalUse(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	if scalarInt(t, s.store, `SELECT count(*) WHERE physical_address_key('{"addresses":[{"use":"postal","first_line":"Elsewhere","country":"HOME"},{"use":"physical","first_line":" 1 MAIN   st ","country":"HOME"}]}') =
 physical_address_key('{"addresses":[{"use":"physical","first_line":"1 Main St","country":"HOME"}]}')
 AND physical_address_key('{"addresses":[{"use":"postal","first_line":"1 Main St","country":"HOME"}]}') IS NULL`) != 1 {
		t.Fatal("expected canonical physical address only")
	}
}
