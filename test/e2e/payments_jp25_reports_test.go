package e2e

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	jp25StepSecond     = "second open claim"
	jp25Channel        = "bank_transfer"
	jp25Funding        = "awaiting_funding"
	jp25Turnaround     = paymentsmodule.ReportKindRefundTurnaround
	jp25Arrears        = paymentsmodule.ReportKindArrearsAndPlans
	jp25Electronic     = paymentsmodule.ReportKindElectronicShare
	jp25Ageing         = paymentsmodule.ReportKindRefundAgeing
	jp25Charter        = paymentsmodule.ReportKindServiceCharter
	jp25LedgerArrears  = "/api/v1/accounting-reports/arrears"
	jp25ClaimsWithin   = "2400.00"
	jp25ClaimsAll      = "2900.00"
	jp25TransfersTotal = "1950.00"
)

var jp25Kinds = []string{jp25Turnaround, jp25Arrears, jp25Electronic, jp25Ageing, jp25Charter}

type jp25TurnaroundRow struct {
	Period            string `json:"period"`
	TaxType           string `json:"tax_type"`
	Count             int    `json:"count"`
	Value             string `json:"value"`
	WithinCount       int    `json:"within_count"`
	WithinValue       string `json:"within_value"`
	OutsideCount      int    `json:"outside_count"`
	OutsideValue      string `json:"outside_value"`
	WithinShareCount  string `json:"within_share_count"`
	WithinShareValue  string `json:"within_share_value"`
	OutsideShareCount string `json:"outside_share_count"`
	LimitDays         int    `json:"limit_days"`
}

type jp25ArrearsRow struct {
	Period                string `json:"period"`
	PeriodState           string `json:"period_state"`
	Arrears               string `json:"arrears"`
	Revenue               string `json:"revenue"`
	ArrearsToRevenueRatio string `json:"arrears_to_revenue_ratio"`
	PlansOpened           int    `json:"plans_opened"`
	PlansCompleted        int    `json:"plans_completed"`
	PlansDefaulted        int    `json:"plans_defaulted"`
	PlansTerminated       int    `json:"plans_terminated"`
	CompletionRate        string `json:"completion_rate"`
	DefaultRate           string `json:"default_rate"`
}

type jp25ShareRow struct {
	ChannelKind          string `json:"channel_kind"`
	Electronic           bool   `json:"electronic"`
	Count                int    `json:"count"`
	Value                string `json:"value"`
	ShareCount           string `json:"share_count"`
	ShareValue           string `json:"share_value"`
	ElectronicShareCount string `json:"electronic_share_count"`
	ElectronicShareValue string `json:"electronic_share_value"`
}

type jp25AgeingRow struct {
	Stage   string `json:"stage"`
	AgeBand string `json:"age_band"`
	Count   int    `json:"count"`
	Value   string `json:"value"`
}

type jp25CharterRow struct {
	Quarter        string `json:"quarter"`
	Measure        string `json:"measure"`
	Count          int    `json:"count"`
	Withheld       bool   `json:"withheld"`
	WithheldReason string `json:"withheld_reason"`
}

func (j *jp25Journey) build(day string) {
	j.t.Helper()
	job := paymentsmodule.ReportBuild{
		Store: j.a.services.PaymentsStore, Pack: j.a.pack, Clock: j.a.clock,
		Ledger: wiring.NewLedgerFacts(j.a.accountingStore, j.a.pack),
	}
	if err := job.Build(j.t.Context(), day); err != nil {
		j.t.Fatalf("build reports for %s: %v", day, err)
	}
}

// read fetches one published snapshot with the payments officer's token.
func (j *jp25Journey) read(kind, day string) httpResult {
	j.t.Helper()
	return journeyCall(j.t, j.a, "read "+kind, http.MethodGet,
		jp25ReportsPath+kind+"?day="+day, cast.PaymentsOfficer.Token, "")
}

func (j *jp25Journey) view(kind, day string) paymentsmodule.ReportView {
	j.t.Helper()
	view := journeyDecodeResponse[paymentsmodule.ReportView](j.t, "read "+kind, j.read(kind, day),
		http.StatusOK)
	requireJourneyEqual(j.t, kind+" kind", view.Kind, kind)
	requireJourneyEqual(j.t, kind+" day", view.Day, day)
	return view
}

func jp25Rows[T any](t *testing.T, view paymentsmodule.ReportView) []T {
	t.Helper()
	var rows []T
	if err := json.Unmarshal(view.Rows, &rows); err != nil {
		t.Fatalf("decode %s rows %s: %v", view.Kind, view.Rows, err)
	}
	return rows
}

// clearTransfers clears three bank transfers whose value day is the report day.
func (j *jp25Journey) clearTransfers() {
	j.t.Helper()
	j.at(jp25DayOne)
	j.transfers(1, "0.00", j.orders("1200.00", "400.00", "350.00"))
	j.recalculate()
}

// recalculate has the ledger finish the queued charge recalculations, so its
// balances are complete when the reports and the claim reads need them.
func (j *jp25Journey) recalculate() {
	j.t.Helper()
	worker, err := accounting.NewJobWorker(j.t.Context(), j.a.accountingStore, j.a.clock)
	if err != nil {
		j.t.Fatalf("build accounting job worker: %v", err)
	}
	if _, err := worker.ProcessRecalculation(j.t.Context(), j.a.pack); err != nil {
		j.t.Fatalf("process ledger recalculations: %v", err)
	}
}

// closeTheDay builds the ledger's own snapshot late on the report day, then
// builds the Payments reports for that day after midnight.
func (j *jp25Journey) closeTheDay() accounting.ReportView {
	j.t.Helper()
	j.clockAt(jp25DayOne + "T23:59:59Z")
	worker, err := accounting.NewJobWorker(j.t.Context(), j.a.accountingStore, j.a.clock)
	if err != nil {
		j.t.Fatalf("build accounting job worker: %v", err)
	}
	if _, err := worker.SnapshotAccounts(j.t.Context(), j.a.pack, jp25DayOne); err != nil {
		j.t.Fatalf("snapshot ledger accounts for %s: %v", jp25DayOne, err)
	}
	job := accounting.ReportSnapshots{Store: j.a.accountingStore, Pack: j.a.pack, Clock: j.a.clock}
	if err := job.RunDaily(j.t.Context(), "jp25"); err != nil {
		j.t.Fatalf("run ledger report snapshots: %v", err)
	}
	ledger := j.ledgerView()
	j.clockAt("2027-02-01T01:00:00Z")
	j.build(jp25DayOne)
	return ledger
}

func (j *jp25Journey) ledgerView() accounting.ReportView {
	j.t.Helper()
	return journeyDecodeResponse[accounting.ReportView](j.t, "ledger arrears snapshot",
		journeyCall(j.t, j.a, "ledger arrears snapshot", http.MethodGet, jp25LedgerArrears,
			cast.LedgerMaker.Token, ""), http.StatusOK)
}

func jp25Only[T any](t *testing.T, view paymentsmodule.ReportView) T {
	t.Helper()
	rows := jp25Rows[T](t, view)
	if len(rows) != 1 {
		t.Fatalf("%s rows = %s, want one row", view.Kind, view.Rows)
	}
	return rows[0]
}

// Step 2: three of four claims were paid inside the limit.
func (j *jp25Journey) assertTurnaround() {
	j.t.Helper()
	row := jp25Only[jp25TurnaroundRow](j.t, j.view(jp25Turnaround, jp25DayOne))
	want := jp25TurnaroundRow{
		Period: "2026-12", TaxType: jp13VAT, Count: 4, Value: jp25ClaimsAll,
		WithinCount: 3, WithinValue: jp25ClaimsWithin, OutsideCount: 1, OutsideValue: jp25ClaimOpen,
		WithinShareCount: "0.75", WithinShareValue: "0.827586", OutsideShareCount: "0.25", LimitDays: 30,
	}
	if row != want {
		j.t.Fatalf("turnaround row = %+v, want %+v", row, want)
	}
	// The rows sum to the totals the claims themselves give.
	var count int
	var minor int64
	for _, name := range []string{"c1", "c2", "c3", "c4"} {
		claim := jp13ReadClaim(j.t, j.a, j.claims[name])
		count++
		minor += jp25Minor(j.t, j.a, claim.Amount)
	}
	requireJourneyEqual(j.t, "claims counted", row.WithinCount+row.OutsideCount, count)
	requireJourneyEqual(j.t, "claims value", row.Value, bankFileAmount(j.a.pack, minor))
}

// Step 3: the completion and default rates, and the ledger's own figures.
func (j *jp25Journey) assertArrears(ledger accounting.ReportView) {
	j.t.Helper()
	row := jp25Only[jp25ArrearsRow](j.t, j.view(jp25Arrears, jp25DayOne))
	requireJourneyEqual(j.t, "arrears period", row.Period, ledger.FlowMonth)
	requireJourneyEqual(j.t, "plans opened", row.PlansOpened, 2)
	requireJourneyEqual(j.t, "plans completed", row.PlansCompleted, 1)
	requireJourneyEqual(j.t, "plans terminated", row.PlansTerminated, 1)
	requireJourneyEqual(j.t, "plans defaulted", row.PlansDefaulted, 1)
	requireJourneyEqual(j.t, "completion rate", row.CompletionRate, "0.5")
	requireJourneyEqual(j.t, "default rate", row.DefaultRate, "0.5")
	requireJourneyEqual(j.t, "arrears equal the ledger snapshot", row.Arrears, ledger.Total)
	published, err := (accounting.ArrearsReportQuery{Store: j.a.accountingStore, Pack: j.a.pack}).
		ArrearsReport(j.t.Context())
	if err != nil {
		j.t.Fatalf("read the ledger's published arrears query: %v", err)
	}
	requireJourneyEqual(j.t, "period state", row.PeriodState, published.PeriodState)
	requireJourneyEqual(j.t, "period", row.Period, published.Period)
	requireJourneyEqual(j.t, "arrears equal the published query", row.Arrears, published.Total)
	// The period is still open, so the ledger publishes no revenue and the
	// report leaves the revenue and the ratio empty rather than guessing.
	requireJourneyEqual(j.t, "published revenue lines", len(published.RevenueByTreasuryCode), 0)
	requireJourneyEqual(j.t, "revenue", row.Revenue, "")
	requireJourneyEqual(j.t, "ratio", row.ArrearsToRevenueRatio, "")
}

func (j *jp25Journey) snapshotBodies(day string) map[string]string {
	j.t.Helper()
	bodies := make(map[string]string, len(jp25Kinds))
	for _, kind := range jp25Kinds {
		resp := j.read(kind, day)
		journeyStatus(j.t, "read "+kind, resp, http.StatusOK)
		bodies[kind] = string(resp.Body)
	}
	return bodies
}

// addAfterTheDay adds a claim and a payment after the report day.
func (j *jp25Journey) addAfterTheDay() {
	j.t.Helper()
	j.at("2027-02-03")
	j.claim("w2", j.t2, jp25ClaimWaiting)
	j.at(jp25DayTwo)
	j.transfers(2, jp25TransfersTotal, j.orders("500.50"))
	j.recalculate()
}

func (j *jp25Journey) assertUnchanged(before map[string]string, ledger accounting.ReportView) {
	j.t.Helper()
	for kind, body := range j.snapshotBodies(jp25DayOne) {
		requireJourneyEqual(j.t, kind+" snapshot after the new claim and payment", body, before[kind])
	}
	again := j.ledgerView()
	requireJourneyEqual(j.t, "ledger snapshot total", again.Total, ledger.Total)
	requireJourneyEqual(j.t, "ledger snapshot cutoff", again.Cutoff.Equal(ledger.Cutoff), true)
}

// assertReplay runs the job again for the same day and shows that each kind
// still has the one snapshot it had, built by the same run at the same time.
func (j *jp25Journey) assertReplay(before map[string]string) {
	j.t.Helper()
	j.build(jp25DayOne)
	j.build(jp25DayOne)
	for kind, body := range j.snapshotBodies(jp25DayOne) {
		requireJourneyEqual(j.t, kind+" snapshot after the job ran again", body, before[kind])
	}
	// Guard check: one snapshot for each kind and day is enforced by the table.
	for _, kind := range jp25Kinds {
		requireJourneyEqual(j.t, "snapshots of "+kind, readJSONCount(j.t, j.a.services.PaymentsStore,
			`SELECT count(*) FROM payments.report_snapshot WHERE kind = $1 AND day = $2::date`,
			kind, jp25DayOne), int64(1))
	}
}

// assertLaterSnapshots is step 5: the other reports, and the second day's
// snapshot that holds the two claims waiting for funding.
func (j *jp25Journey) assertLaterSnapshots() {
	j.t.Helper()
	j.clockAt("2027-02-06T01:00:00Z")
	j.build(jp25DayTwo)
	share := jp25Only[jp25ShareRow](j.t, j.view(jp25Electronic, jp25DayOne))
	want := jp25ShareRow{
		ChannelKind: jp25Channel, Electronic: true, Count: 3, Value: jp25TransfersTotal,
		ShareCount: "1", ShareValue: "1", ElectronicShareCount: "1", ElectronicShareValue: "1",
	}
	requireJourneyEqual(j.t, "electronic share of the report day", share, want)
	second := jp25Only[jp25ShareRow](j.t, j.view(jp25Electronic, jp25DayTwo))
	requireJourneyEqual(j.t, "electronic share of the later day", second.ElectronicShareValue, "1")
	j.assertAgeing()
	j.assertCharter()
}

func (j *jp25Journey) ageing(day string) map[string]jp25AgeingRow {
	j.t.Helper()
	cells := map[string]jp25AgeingRow{}
	var total int
	for _, row := range jp25Rows[jp25AgeingRow](j.t, j.view(jp25Ageing, day)) {
		cells[row.Stage+"/"+row.AgeBand] = row
		total += row.Count
	}
	cells["total"] = jp25AgeingRow{Count: total}
	return cells
}

// openClaims counts the claims the claim API shows as not yet paid.
func (j *jp25Journey) openClaims() int {
	j.t.Helper()
	open := 0
	for _, reference := range j.claims {
		if jp13ReadClaim(j.t, j.a, reference).State != paymentsmodule.RefundClaimStatePaid {
			open++
		}
	}
	return open
}

func (j *jp25Journey) assertAgeing() {
	j.t.Helper()
	first := j.ageing(jp25DayOne)
	requireJourneyEqual(j.t, "the open claim of the report day",
		first["awaiting_funding/over-30"], jp25AgeingRow{
			Stage: jp25Funding, AgeBand: "over-30", Count: 1, Value: jp25ClaimOpen,
		})
	requireJourneyEqual(j.t, "open claims on the report day", first["total"].Count, 1)
	second := j.ageing(jp25DayTwo)
	requireJourneyEqual(j.t, "claim aged two days", second["awaiting_funding/0-5"], jp25AgeingRow{
		Stage: jp25Funding, AgeBand: "0-5", Count: 1, Value: jp25ClaimWaiting,
	})
	requireJourneyEqual(j.t, "claim aged forty days", second["awaiting_funding/over-30"], jp25AgeingRow{
		Stage: jp25Funding, AgeBand: "over-30", Count: 1, Value: jp25ClaimOpen,
	})
	requireJourneyEqual(j.t, "open claims on the later day", second["total"].Count, j.openClaims())
}

func (j *jp25Journey) assertCharter() {
	j.t.Helper()
	view := j.view(jp25Charter, jp25DayOne)
	rows := jp25Rows[jp25CharterRow](j.t, view)
	if len(rows) == 0 {
		j.t.Fatalf("service charter has no rows: %s", view.Rows)
	}
	for _, row := range rows {
		if !row.Withheld || row.WithheldReason != "small_cell" || row.Count != 0 {
			j.t.Fatalf("service charter row = %+v, want withheld for a small cell", row)
		}
	}
	for _, name := range []string{"c1", "c2", "c3", "c4", "w2"} {
		j.requireAbsent(view, j.claims[name])
	}
	for _, who := range []jp25Taxpayer{j.t1, j.t2, j.t3} {
		j.requireAbsent(view, who.taxpayer)
		j.requireAbsent(view, who.party.tin)
		j.requireAbsent(view, readJSONString(j.t, j.a.store,
			`SELECT p.display_name FROM party p JOIN taxpayer t ON t.party=p.reference WHERE t.reference=$1`,
			who.taxpayer))
	}
}

func (j *jp25Journey) requireAbsent(view paymentsmodule.ReportView, secret string) {
	j.t.Helper()
	if secret == "" || strings.Contains(string(view.Rows), secret) {
		j.t.Fatalf("service charter rows %s hold %q", view.Rows, secret)
	}
}

// assertRefusals: an unknown kind and a day with no snapshot are not found, a
// bad format names its field, and a taxpayer may not read staff reports.
func (j *jp25Journey) assertRefusals() {
	j.t.Helper()
	journeyProblem(j.t, "unknown report kind", j.read("no_such_report", jp25DayOne), http.StatusNotFound)
	journeyProblem(j.t, "day without a snapshot", j.read(jp25Turnaround, "2027-01-30"), http.StatusNotFound)
	bad := journeyCall(j.t, j.a, "unknown format", http.MethodGet,
		jp25ReportsPath+jp25Turnaround+"?day="+jp25DayOne+"&format=xml", cast.PaymentsOfficer.Token, "")
	problem := journeyProblemResponse(j.t, "unknown format", bad, http.StatusUnprocessableEntity)
	requireJourneyEqual(j.t, "format pointer", problem.Errors[0].Pointer, "/format")
	requireJourneyEqual(j.t, "format reason", problem.Errors[0].Reason, "invalid_format")
	taxpayer := journeyCall(j.t, j.a, "taxpayer reads a report", http.MethodGet,
		jp25ReportsPath+jp25Turnaround+"?day="+jp25DayOne, cast.Taxpayer.Token, "")
	journeyProblem(j.t, "taxpayer reads a report", taxpayer, http.StatusForbidden)
}

// ledgerAgrees compares what Payments shows with the ledger's own cash
// journal and refund ledger, to the cent.
func (j *jp25Journey) ledgerAgrees() {
	j.t.Helper()
	path := strings.Replace(accounting.CashJournalPath, "{bank_account}", bankFileAccount, 1)
	journal := journeyDecodeResponse[jp02CashJournal](j.t, "collections cash journal",
		journeyCall(j.t, j.a, "collections cash journal", http.MethodGet, path,
			cast.TreasuryOfficer.Token, ""), http.StatusOK)
	var booked int64
	lines := 0
	for _, line := range journal.Lines {
		if strings.HasPrefix(line.BankReference, "JP25E1") {
			booked += jp25Minor(j.t, j.a, line.Amount)
			lines++
		}
	}
	requireJourneyEqual(j.t, "ledger lines for the three transfers", lines, 3)
	shown := jp25Only[jp25ShareRow](j.t, j.view(jp25Electronic, jp25DayOne))
	requireJourneyEqual(j.t, "ledger total of the transfers", bankFileAmount(j.a.pack, booked), shown.Value)
	for name, amount := range map[string]string{"c1": jp25ClaimOne, "c2": jp25ClaimTwo, "c3": jp25ClaimThree} {
		jp12AssertSettledPayable(j.t, j.a, j.claims[name], amount, "")
	}
	for name, amount := range map[string]string{"c4": jp25ClaimOpen, "w2": jp25ClaimWaiting} {
		ledger := refundLedger(j.t, j.a, j.claims[name])
		if ledger.Payable == nil || ledger.Payable.Amount != amount || ledger.Payable.State == "settled" ||
			!ledger.JournalLock.Held {
			j.t.Fatalf("ledger for open claim %s = %+v, want an unsettled payable of %s under the journal lock",
				name, ledger, amount)
		}
	}
}

// refuseSecondClaim asks for a second refund while the taxpayer's first claim
// is still open. The claim is refused with a reason that names the account.
func (j *jp25Journey) refuseSecondClaim() {
	j.t.Helper()
	j.credit(j.t1, "second", "100.00")
	path := strings.Replace(paymentsmodule.RefundClaimsPath, "{account}", j.t1.party.vat.accountRef(), 1)
	body := journeyBody(j.t, jp25StepSecond, map[string]any{
		"amount": "100.00", "payout_account_reference": j.t1.payout,
	})
	problem := journeyProblemResponse(j.t, jp25StepSecond,
		journeyCall(j.t, j.a, jp25StepSecond, http.MethodPost, path, j.t1.token, body),
		http.StatusConflict)
	requireJourneyEqual(j.t, "refusal pointer", problem.Errors[0].Pointer, "/account")
	requireJourneyEqual(j.t, "refusal reason", problem.Errors[0].Reason, "claim_already_open")
}

func (j *jp25Journey) instructions(state string) []paymentsmodule.Instruction {
	j.t.Helper()
	return journeyDecodeResponse[[]paymentsmodule.Instruction](j.t, "list payment instructions",
		journeyCall(j.t, j.a, "list payment instructions", http.MethodGet,
			"/api/v1/payment-instructions?state="+state, cast.PaymentsOfficer.Token, ""), http.StatusOK)
}

// assertHealth reads the rejection share and compares it with the instruction
// list: the refused ones over all that were sent in the last thirty days.
func (j *jp25Journey) assertHealth() {
	j.t.Helper()
	health := journeyDecodeResponse[paymentsmodule.PaymentHealth](j.t, "payment health",
		journeyCall(j.t, j.a, "payment health", http.MethodGet, paymentsmodule.PaymentHealthPath,
			cast.PaymentsOfficer.Token, ""), http.StatusOK)
	sent := len(j.instructions(""))
	refused := len(j.instructions("refused"))
	if sent == 0 {
		j.t.Fatalf("no instructions were sent in the last thirty days")
	}
	share := strconv.FormatFloat(float64(refused)/float64(sent), 'f', 6, 64)
	share = strings.TrimRight(strings.TrimRight(share, "0"), ".")
	requireJourneyEqual(j.t, "rejection share", health.PayoutInstructionRejectionShare, share)
}
