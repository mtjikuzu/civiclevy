package registration

import (
	"crypto/rand"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func browserJourney(t *testing.T, s *testServer, path, script string) {
	t.Helper()
	if _, err := exec.LookPath("chrome-devtools-axi"); err != nil {
		if os.Getenv("CI") == "true" {
			t.Fatal(err)
		}
		t.Skip("install chrome-devtools-axi to run portal journeys")
	}
	site := httptest.NewServer(s.handler)
	defer site.Close()
	// A named session's default bridge port is a hash into a shared 1000-port
	// range, so parallel tests in this package and other packages can collide.
	// Give each journey a port the kernel has just confirmed free instead.
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find free browser driver port: %v", err)
	}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	if err := listener.Close(); err != nil {
		t.Fatalf("release browser driver port: %v", err)
	}
	env := []string{
		"CHROME_DEVTOOLS_AXI_SESSION=portal" + strings.ToLower(rand.Text()),
		"CHROME_DEVTOOLS_AXI_PORT=" + port,
		"CHROME_DEVTOOLS_AXI_IDLE_TIMEOUT_MS=60000",
	}
	run := func(script string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "chrome-devtools-axi", args...)
		cmd.Env = append(os.Environ(), env...)
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.CombinedOutput()
		if err != nil || (script != "" && !strings.Contains(string(out), "journey passed")) {
			t.Fatalf("portal %v: %v %s", args, err, out)
		}
	}
	// Register cleanup before starting the bridge so a failed startup cannot
	// leave a driver process behind, then wait for deep readiness within the
	// driver's own timeout before using the page commands.
	defer run("", "stop")
	run("", "start")
	run("", "pages")
	run("", "selectpage", "1")
	run("", "resize", "320", "720")
	run(fmt.Sprintf("await page.open(%q)\n", site.URL+path)+script+"\nconsole.log('journey passed')", "run")
}

func portalJourney(t *testing.T, s *testServer, script string) {
	t.Helper()
	browserJourney(t, s, "/register", fmt.Sprintf("await page.press('Tab')\nawait page.type(%q)\n", tokenOwner)+`
function check(ok, message) { if (!ok) throw new Error(message) }
async function ready(selector) {
 await page.wait(selector + ", #errors:not(:empty)")
 const error = await page.eval(() => document.getElementById("errors").innerText)
 check(!error,error)
 check(await page.eval(() => document.documentElement.scrollWidth <= innerWidth),"horizontal overflow")
}
`+script)
}

func TestE14zMarketplaceForeignSettlementWithoutLocalAddress(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	portalJourney(t, s, `
check(await page.eval(()=>!!document.querySelector('#kind option[value="digital_vat"]')), "missing digital VAT track")
await page.eval(()=>{
 document.getElementById("kind").value="digital_vat"
 document.getElementById("create").click()
})
await ready("#editor:not([hidden])")
check(await page.eval(()=>{
 const text=document.getElementById("editor").innerText
 return text.includes("48 hours") && text.includes("applicant evidence") && text.includes("legal advice")
 && !document.getElementById("addresses/0/first_line") && !document.getElementById("bank_reference")
}), "deadline, pauses or domestic waivers")
await page.eval(()=>{
 const get=id=>document.getElementById(id)
 get("legal_form").value="company"
 get("ownership").click()
 get("ownership").click()
 const values={
 registered_name:"Example Holdings Ltd",company_number:"00001234",incorporation_country:"AWAY",incorporation_date:"2020-01-01",
 "ownership/0/role":"senior_managing_official","ownership/0/full_name":"Example Manager","ownership/0/identifier":"M01",
 "ownership/1/role":"public_officer","ownership/1/full_name":"Example Officer","ownership/1/identifier":"P01",
 residence_country:"AWAY","evidence/reference":"COMPANY12345","contact/email":"office@example.test","contact/phone":"+12345678",
 economic_activity:"true",primary_sector:"4690",annual_turnover:"100000.00",employee_count:"0",import_intent:"true",export_intent:"false",expected_refund:"0.00",
 lei:"TEST00SYNTHETICAAA22","digital_vat/role":"deemed_marketplace","digital_vat/service":"remote",
 "digital_vat/settlement_country":"AWAY","digital_vat/settlement_bank_reference":"FOREIGN12345"}
 for(const [id,value] of Object.entries(values)) get(id).value=value
 get("save").click()
})
await ready("#submit:not([hidden])")
await page.press("Tab")
await page.press("Enter")
await ready("#ack:focus")
check(await page.eval(()=>document.getElementById("confirmation").innerText.includes("submitted")),"submission")
`)
}

func TestE14zClientRevocationStopsExistingVATAndPAYESessionWithinFiveSeconds(t *testing.T) {
	t.Parallel()
	s := newTestServerWithPack(t, e8aTestPack(t))
	mc := useMutableClock(t, s)
	client := e8aApprove(t, s, e12eProfile("000000002", "Ada", "Lovelace"))
	rep := e8bApproveAs(t, s, tokenOther, e12eProfile("000000009", "Grace", "Hopper"))
	agent := e8bRegisterAgent(t, s, tokenOther, rep.Taxpayer.TIN, "PR-000001")
	// Keep the service clock fixed so both delegated reads must fail at the
	// instant of revocation, well inside the five-second limit.
	mc.Set(time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC))
	portalJourney(t, s, fmt.Sprintf(`
const tin=%q
check(await page.eval(()=>!!document.getElementById("manage")), "missing mandate controls")
await page.eval(()=>document.getElementById("manage").click())
await page.type(tin)
await page.press("Enter")
await ready("#offer:not([hidden])")
await page.eval(()=>{
 const get=id=>document.getElementById(id)
 get("representative").value=%q
 get("valid_from").value="2027-01-01"
 get("valid_until").value="2028-01-01"
 for (const code of ["vat","paye","read_profile"]) document.querySelector('#offer input[value="'+code+'"]').click()
 get("grant").click()
})
await ready('[data-state="offered"]')
await page.eval(()=>{
 const base="/api/v1/taxpayers/"+document.getElementById("tin").value+"/mandates/"
 let path=base+document.querySelector("[data-state]").dataset.reference
 window.selectReplacement=()=>{path=base+document.querySelector('[data-state="offered"]').dataset.reference}
 window.agentRequest=async (suffix,method="GET")=>{
  const result=await fetch(path+suffix,{method,headers:{"X-Synthetic-Principal":%q,"Content-Type":"application/json"},body:method==="POST"?"{}":undefined})
  return result.status
 }
})
const access=(suffix,method="GET")=>page.eval("window.agentRequest("+JSON.stringify(suffix)+","+JSON.stringify(method)+")")
check(await access("/accept","POST")===200,"acceptance")
for(const type of ["vat","paye"]) check(await access("/tax-types/"+type)===200,"delegated read")
await page.eval(()=>document.getElementById("refresh").click())
await ready('[data-state="accepted"]')
check(await page.eval(()=>document.getElementById("mandates").innerText.includes("2028-01-01")),"inspect dates")
await page.click('[data-state="accepted"] button:last-child')
await page.type("Client request")
await page.press("Enter")
await ready('[data-state="revoked"]')
for(const type of ["vat","paye"]) check(await access("/tax-types/"+type)===403,"revoked access")
check(await page.eval(()=>["vat","paye","read_profile"].every(code=>document.querySelector('#offer input[value="'+code+'"]').checked)), "replacement scope")
await page.click('#offer input[value="paye"]')
await page.click("#grant")
await ready('[data-state="offered"]')
await page.eval(()=>window.selectReplacement())
check(await access("/tax-types/vat")===403,"replacement requires acceptance")
check(await access("/accept","POST")===200,"accept replacement")
check(await access("/tax-types/vat")===200 && await access("/tax-types/paye")===403,"reduced scope")
await page.click("#refresh")
await ready('[data-state="accepted"]')
await page.click('[data-state="accepted"] button:first-of-type')
await page.type("End access")
await page.press("Enter")
await ready('#mandates > [data-state="revoked"] + [data-state="revoked"]')
check(await access("/tax-types/vat")===403,"direct revocation")
`, client.Taxpayer.TIN, agent.Reference, tokenOther))
}
