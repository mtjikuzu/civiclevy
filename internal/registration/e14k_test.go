package registration

import (
	"fmt"
	"testing"
	"time"
)

func TestE14kDeregisteredBusinessAndIndividualDisclosure(t *testing.T) {
	t.Parallel()
	s, c := validityServer(t)
	profile := validOrganisation()
	company := approveBranchCompany(t, s, profile).Taxpayer
	individual := approveIndividual(t, s).Taxpayer.TIN
	c.Set(time.Date(2027, 6, 18, 12, 0, 0, 0, time.UTC))
	req := e4eProposeLiquidationBlocked(t, s, company.TIN, "2027-06-18")
	e4eAttachLiquidatorCertificate(t, s, company.TIN, req.Reference, "2027-06-18")
	e4eAssertLiquidationApprovedAndDistinct(t, s, company.TIN, req.Reference)
	script := fmt.Sprintf("const business=%q, individual=%q, name=%q;\n", company.TIN, individual, profile["registered_name"])
	browserJourney(t, s, "/lookup", script+lookupJourney)
}

const lookupJourney = `
function check(ok, message) { if (!ok) throw new Error(message) }
await page.eval(() => {
 const request = window.fetch
 window.fetch = async (...args) => {
  const response = await request(...args)
  window.reply = await response.clone().json()
  return response
 }
})
await page.press("Tab")
check(await page.eval(() => document.activeElement.labels[0].textContent.includes("TIN")), "number label")
await page.type(business)
await page.press("Enter")
await page.wait("#result code")
const proof = await page.eval(() => window.reply.consultation_reference)
const result = await page.eval(() => document.querySelector("#result").innerText)
check(result.includes(name) && result.includes("Deregistered") && result.includes("18 June 2027"), "business details")
check(await page.eval(() => document.querySelector("code").textContent === window.reply.consultation_reference &&
 document.querySelector("#result").innerText.includes(window.reply.answer_time) &&
 window.reply.effective_date && document.documentElement.scrollWidth <= innerWidth), "signed result")
await page.eval(() => document.querySelector("input").select())
await page.type(individual)
await page.press("Enter")
await page.wait("#result dd")
check(await page.eval(() => Object.keys(window.reply).sort().join() === "status,valid" &&
 window.reply.valid && window.reply.status === "active"), "individual response")
check(await page.eval(() => [...document.querySelectorAll("dt,dd")].map(el=>el.textContent).join() ===
 "Validity,Valid,Status,Active"), "individual page")
check(!(await page.eval(() => document.body.textContent)).includes(proof), "stale reference")
`

func TestE14kLookupAnnouncesInvalidNumberAndSharedLimit(t *testing.T) {
	t.Parallel()
	s, _ := validityServer(t)
	s.pack.PublicLookup.PerClientPerMinute = 1
	browserJourney(t, s, "/lookup", `
await page.press("Tab")
await page.type("invalid")
await page.press("Enter")
await page.wait("input[aria-invalid=true]")
if (!await page.eval(() => document.activeElement.id === "number" &&
 document.querySelector("[role=alert]").textContent.includes("TIN"))) throw new Error("invalid number")
await page.press("Enter")
await page.wait("#error:not(:empty)")
if (!await page.eval(() => document.querySelector("#error").textContent.includes("60 seconds") &&
 !document.querySelector("#result").textContent)) throw new Error("retry delay")
`)
}
