package e2e

import (
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

func TestRegistrationKeyboardResumeIncompleteBusinessInErrorOrder(t *testing.T) {
	t.Parallel()
	registrationJourney(t, "organisation", testTokenApplicant1, map[string]any{"registered_name": "Example Holdings Ltd", "company_number": "00001234"}, checkErrors)
}

func TestRegistrationKeyboardSubmitAndDownloadOneReceipt(t *testing.T) {
	t.Parallel()
	registrationJourney(t, "individual", testTokenApplicant2, validIndividualProfile(), checkReceipt)
}

func registrationJourney(t *testing.T, kind, token string, profile map[string]any, checks string) {
	t.Helper()
	db := newTestDatabase(t, "keyboard")
	a := startApp(t, db.url)
	page, err := a.do(t.Context(), http.MethodGet, "/register", "", "", "")
	if err != nil || page.Status != http.StatusOK || !strings.Contains(string(page.Body), "Taxpayer registration") {
		t.Fatalf("registration page: %d %v", page.Status, err)
	}
	body, err := draftBody(kind, "full", profile)
	if err != nil {
		t.Fatal(err)
	}
	created, err := a.do(t.Context(), http.MethodPost, "/api/v1/parties/drafts", token, body, "")
	if err != nil || created.Status != http.StatusCreated {
		t.Fatalf("create: %s %v", created.Body, err)
	}
	var draft draftResponse
	if err := decodeBody("create", created, &draft); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("const url=%q, token=%q, reference=%q;\n", a.baseURL+"/register", token, draft.Reference) + resumeDraft + checks
	runBrowserJourney(t, db, script)
}

func runBrowserJourney(t *testing.T, db *testDatabase, script string) {
	t.Helper()
	if _, err := exec.LookPath("chrome-devtools-axi"); err != nil {
		if os.Getenv("CI") == "true" {
			t.Fatal(err)
		}
		t.Log("Install chrome-devtools-axi to run the browser journeys locally")
		return
	}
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
		"CHROME_DEVTOOLS_AXI_SESSION=" + db.name,
		"CHROME_DEVTOOLS_AXI_PORT=" + port,
		"CHROME_DEVTOOLS_AXI_IDLE_TIMEOUT_MS=60000",
	}
	browser := func(t *testing.T, script string, args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "chrome-devtools-axi", args...)
		cmd.Env = append(os.Environ(), env...)
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("browser %v: %v %s", args, err, out)
		}
		return string(out)
	}
	// Register cleanup before starting the bridge so a failed startup cannot
	// leave a driver process behind, then wait for deep readiness within the
	// driver's own timeout before using the page commands.
	defer browser(t, "", "stop")
	browser(t, "", "start")
	browser(t, "", "pages")
	browser(t, "", "selectpage", "1")
	browser(t, "", "resize", "320", "720")
	if out := browser(t, script, "run"); !strings.Contains(out, "journey passed") {
		t.Fatal(out)
	}
}

const enterReference = `
function check(ok, message) { if (!ok) throw new Error(message) }
const active = () => page.eval(() => document.activeElement.id)
await page.open(url)
await page.press("Tab")
await page.type(token)
await page.press("Tab")
await page.type(reference)
await page.press("Tab")
`

const resumeDraft = enterReference + `
await page.press("Enter")
await page.wait("#editor:not([hidden])")
check(await page.eval(() => innerWidth === 320 && document.documentElement.scrollWidth <= innerWidth), "horizontal overflow")
check(await page.eval(() => [...document.querySelectorAll("input, select")].every(el => el.labels.length)), "missing label")
check(await page.eval(() => {
 const luminance = color => color.match(/\d+/g).map(x => Number(x)/255)
   .map(x => x <= 0.04045 ? x/12.92 : ((x+0.055)/1.055)**2.4)
   .reduce((sum,x,i) => sum + x*[0.2126,0.7152,0.0722][i],0)
 const style = getComputedStyle(document.querySelector("#submit"))
 return (luminance(style.color)+0.05)/(luminance(style.backgroundColor)+0.05) >= 4.5
}), "submit contrast")
`

const checkErrors = `
await page.wait("#errors a")
check(await active() === "errors" && await page.eval(() => document.querySelector("#errors").role === "alert"), "error announcement")
check(await page.eval(() => document.getElementById("registered_name").value === "Example Holdings Ltd" &&
 document.getElementById("company_number").value === "00001234"), "saved fields")
const ids = await page.eval(() => [...document.querySelectorAll("#errors a")].map(a=>a.hash.slice(1)))
check(ids.length > 2 && ids[0] === "legal_form", "missing named errors")
for (const id of ids) {
 await page.press("Tab")
 check(await page.eval(() => document.activeElement.hash) === "#"+id, "summary order "+id)
}
for (const [index,id] of ids.entries()) {
 await page.eval("document.querySelectorAll('#errors a')["+index+"].focus()")
 await page.press("Enter")
 check(await active() === id, "error target "+id)
 check(await page.eval(() => {
   const el = document.activeElement
   return el.getAttribute("aria-invalid") === "true" && getComputedStyle(el).outlineStyle === "solid" &&
     document.getElementById(el.getAttribute("aria-describedby"))?.textContent.length > 0
 }), "invalid "+id)
}
console.log("journey passed")
`

const checkReceipt = `
await page.wait("#ready:focus")
await page.press("Tab")
check(await active() === "submit", "keyboard submit")
await page.press("Enter")
await page.wait("#ack:focus")
await page.press("Tab")
check(await active() === "receipt", "keyboard receipt")
const receipt = await page.eval(async () => {
 const [link] = document.querySelectorAll("a[download]")
 if (!link.download || document.querySelectorAll("a[download]").length !== 1) return null
 return (await fetch(link.href)).json()
})
check(receipt?.reference === reference && receipt.signature, "signed receipt")
await page.press("Enter")
console.log("journey passed")
`
