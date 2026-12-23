package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

const amendmentDrafts = "/api/v1/parties/drafts"
const registrationBase = "/api/v1/registrations/"

func (a *app) amendmentRequest(t *testing.T, token, method, path string, data any, status int, result any) {
	t.Helper()
	var body string
	if data != nil {
		var err error
		body, err = encodeBody(data)
		if err != nil {
			t.Fatal(err)
		}
	}
	r, err := a.do(t.Context(), method, path, token, body, "")
	if err != nil || r.Status != status {
		t.Fatalf("%s %s: %v %d %s", method, path, err, r.Status, r.Body)
	}
	if result != nil {
		if err := json.Unmarshal(r.Body, result); err != nil {
			t.Fatal(err)
		}
	}
}

func approvedCompany(t *testing.T, a *app, p map[string]any) string {
	t.Helper()
	var draft draftResponse
	a.amendmentRequest(t, testTokenApplicant1, "POST", amendmentDrafts, map[string]any{"kind": "organisation", "purpose": "full", "profile": p}, 201, &draft)
	path := registrationBase + draft.Reference
	revision := map[string]int{"revision": 1}
	a.amendmentRequest(t, testTokenApplicant1, "POST", path+"/submit", revision, 200, nil)
	var approved applicationResponse
	a.amendmentRequest(t, testTokenCheckerA, "POST", path+"/approve", revision, 200, &approved)
	return approved.Party
}

func TestE14rSupervisorSeesThreeOfSixtyFieldsWithAttachments(t *testing.T) {
	t.Parallel()
	db := newTestDatabase(t, "comparison")
	a := startApp(t, db.url)
	p := validOrganisationProfile()
	names := make([]string, 31)
	for i := range names {
		names[i] = fmt.Sprintf("Shop %d", i)
	}
	p["trading_names"] = names
	party := approvedCompany(t, a, p)
	count := readJSONCount(t, a.store, `SELECT count(*) FROM party_profile_version,
 jsonb_path_query(profile, 'strict $.** ? (@.type() != "object" && @.type() != "array")') WHERE party=$1`, party)
	if count != 60 {
		t.Errorf("stored fields = %d", count)
	}
	p["contact"].(map[string]any)["email"] = "amended@example.test"
	p["addresses"].([]any)[0].(map[string]any)["first_line"] = "2 Main St"
	p["financial_year_end"] = "12-31"
	var draft draftResponse
	a.amendmentRequest(t, testTokenApplicant1, "POST", amendmentDrafts, map[string]any{"kind": "organisation", "purpose": "profile_amendment", "profile": p}, 201, &draft)
	a.amendmentRequest(t, testTokenApplicant1, "POST", amendmentDrafts+"/"+draft.Reference+"/evidence", map[string]any{
		"revision": 1, "reference": "COMPANY12345", "media_type": "application/pdf", "content": []byte("%PDF-1.7\nscan\n%%EOF")}, 201, nil)
	path := registrationBase + draft.Reference
	a.amendmentRequest(t, testTokenApplicant1, "POST", path+"/submit", map[string]any{"revision": 1, "step_up_proof": "step-up-proof-123", "evidence_references": []string{"COMPANY12345"}}, 200, nil)
	var review struct {
		Changes []struct {
			Path          string `json:"field_path"`
			Before, After string
			Attachments   []struct {
				Reference         string
				Revision, Version int
			}
		}
	}
	a.amendmentRequest(t, testTokenCheckerA, http.MethodGet, path+"/changes", nil, 200, &review)
	want := [][3]string{{"/profile/addresses/0/first_line", "1 Main St", "2 Main St"}, {"/profile/contact/email", "o***@example.test", "a***@example.test"}, {"/profile/financial_year_end", "02-28", "12-31"}}
	if len(review.Changes) != len(want) {
		t.Fatalf("changes = %+v", review)
	}
	for i, c := range review.Changes {
		if [3]string{c.Path, c.Before, c.After} != want[i] || len(c.Attachments) != 1 || c.Attachments[0].Reference != "COMPANY12345" || c.Attachments[0].Revision != 1 || c.Attachments[0].Version != 1 {
			t.Errorf("change %d = %+v", i, c)
		}
	}
	// The checker's API read of the comparison is audited once, and the attachment is stored against revision 1.
	if n := readJSONCount(t, a.store, `SELECT count(*) FROM audit_record WHERE target = $1 AND action = 'protected_read' AND reason = 'profile_changes_read' AND actor = 'principal-checker-a'`, draft.Reference); n != 1 {
		t.Errorf("comparison read audits = %d, want 1", n)
	}
	if n := readJSONCount(t, a.store, `SELECT count(*) FROM application_evidence WHERE application = $1 AND revision = 1 AND reference = 'COMPANY12345' AND scan = 'clean'`, draft.Reference); n != 1 {
		t.Errorf("stored attachment rows = %d, want 1", n)
	}
	expected, err := encodeBody(want)
	if err != nil {
		t.Fatal(err)
	}
	runBrowserJourney(t, db, fmt.Sprintf("const url=%q, token=%q, reference=%q, expected=%s;\n", a.baseURL+"/register", testTokenCheckerA, draft.Reference, expected)+enterReference+checkComparison)
}

const checkComparison = `
await page.press("Tab")
check(await active()==="compare","review button")
await page.press("Enter")
await page.wait("#comparison:not([hidden])")
const rows = await page.eval(()=>[...document.querySelectorAll("tbody tr")].map(row=>[
 row.querySelector("th[scope=row]").textContent,...[...row.querySelectorAll("mark")].map(m=>m.textContent)
]))
check(JSON.stringify(rows)===JSON.stringify(expected),"protected rows "+JSON.stringify(rows))
check(await page.eval(()=>document.querySelector("caption") && document.querySelectorAll("thead th[scope=col]").length===4 &&
 [...document.querySelectorAll("tbody tr")].every(row=>row.querySelector("button")?.textContent.includes("COMPANY12345")) &&
 document.documentElement.scrollWidth<=innerWidth),"accessible attachments")
await page.wait("#scrollControls:not([hidden])")
await page.press("Tab")
check(await active()==="scrollLeft","scroll left control")
await page.press("Tab")
check(await active()==="scrollRight","scroll right control")
await page.press("Enter")
check(await page.eval(()=>document.getElementById("reviewTable").scrollLeft>0),"keyboard table scrolling")
await page.press("Tab")
await page.press("Enter")
await page.wait("#downloaded:not(:empty)")
console.log("journey passed")
`

func TestE14rWalkInBankReadOnlyAndForgedEditRefused(t *testing.T) {
	t.Parallel()
	db := newTestDatabase(t, "walkin")
	a := startApp(t, db.url)
	p := validOrganisationProfile()
	party := approvedCompany(t, a, p)
	p["contact"].(map[string]any)["email"] = "amended@example.test"
	var draft draftResponse
	a.amendmentRequest(t, testTokenMakerA, "POST", amendmentDrafts, map[string]any{"kind": "organisation", "purpose": "profile_amendment", "subject_party": party, "profile": p}, 201, &draft)
	p["bank_reference"] = "BANK00000004"
	a.amendmentRequest(t, testTokenMakerA, "PUT", amendmentDrafts+"/"+draft.Reference, map[string]any{"revision": 1, "profile": p}, 403, nil)
	a.amendmentRequest(t, testTokenMakerA, "PUT", amendmentDrafts+"/"+draft.Reference, map[string]any{"revision": 1, "assisted_edit": map[string]string{"bank_reference": "BANK00000004"}}, 403, nil)
	// Both forged bank edits are audited refusals and neither reached the stored draft.
	if n := readJSONCount(t, a.store, `SELECT count(*) FROM audit_record WHERE target = $1 AND action = 'refusal' AND outcome <> 'success' AND reason = 'forbidden'`, draft.Reference); n != 2 {
		t.Errorf("forbidden refusal audits = %d, want 2", n)
	}
	if n := readJSONCount(t, a.store, `SELECT count(*) FROM party_application_version WHERE application = $1 AND profile->>'bank_reference' = 'BANK00000004'`, draft.Reference); n != 0 {
		t.Errorf("forged bank reference stored in %d revisions", n)
	}
	runBrowserJourney(t, db, fmt.Sprintf("const url=%q, token=%q, reference=%q;\n", a.baseURL+"/register", testTokenMakerA, draft.Reference)+resumeDraft+`
check(await page.eval(()=>document.getElementById("bank_reference").readOnly && !document.getElementById("contact/email").readOnly),"bank permission")
await page.eval(()=>{document.getElementById("contact/email").value="updated@example.test"; document.getElementById("save").click()})
await page.wait("#saved:not(:empty)")
check(await page.eval(()=>document.getElementById("bank_reference").readOnly && document.getElementById("contact/email").value==="u***@example.test"),"saved assisted edit")
console.log("journey passed")
`)
}
