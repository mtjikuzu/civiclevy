package e2e

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	jp30Label              = "paymentsjp30"
	jp30Session            = "jp30-session"
	jp30VATCredit          = int64(-50000)
	jp30IncomeDebt         = int64(20000)
	jp30ReservableWant     = "500.00"
	jp30NetCreditWant      = "300.00"
	jp30ClaimAmount        = "250.00"
	jp30SecondAmount       = "100.00"
	jp30DebtAmount         = "200.00"
	jp30PermissionDeny     = "42501"
	jp30MaskedPayer        = "Example H. L."
	jp30PayoutAccount      = "PAYOUTJP3001"
	jp30EvidenceDigest     = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	jp30Rationale          = "Evidence and destination checked."
	jp30PackFile           = "packs/republic-of-example.json"
	jp30PackRoot           = "../../internal/countrypack"
	jp30PaymentsRole       = "payments_officer"
	jp30PaymentsPermission = "manage_payments"
	jp30LedgerPermission   = "approve_accounting_request"
	jp30StepClaim          = "open refund claim"
	jp30StepReadClaim      = "read refund claim"
	jp30StepListClaims     = "list refund claims"
	jp30StepBalances       = "refundable balances"
	jp30StepDecide         = "decide refund claim"
	jp30StepOutcome        = "record claim outcome"
	jp30StepFund           = "record funding"
	jp30StepBatch          = "prepare payout batch"
	jp30StepSign           = "sign payout batch"
	jp30StepStatus         = "load payout status file"
	jp30StepInstr          = "list payment instructions"
	jp30PayoutMessage      = "refund_disbursed"
	jp30RunJournals        = 3
	jp30DigestLength       = 64
	jp30PeopleRecords      = 4
	jp30ChannelService     = "service"
	jp30ClearedAction      = "payment_cleared"
	jp30PaymentsDBRole     = "civiclevy_payments_runtime"
	jp30ClaimActionPrefix  = "refund_claim_"
	jp30CreditLeft         = "150.00"
	jp30InstructionCount   = 4
	jp30ReasonMaker        = "maker_is_approver"
	jp30ReasonRole         = "role_missing"
	jp30ReasonMandate      = "mandate_action_missing"
	jp30AgentIndex         = 4
	jp30KeySession         = "session_reference"
)

// jp30Journey carries T1 and what the later steps compare.
type jp30Journey struct {
	t             *testing.T
	a             *app
	party         *a1sParty
	income        *a1sRegistration
	vatAccount    string
	incomeAccount string
	payout        string
	claim         paymentsmodule.RefundClaim
	second        paymentsmodule.RefundClaim
	order         paymentsmodule.PaymentOrder
	paymentRef    string
	receipt       string
	journalMark   int64
}

// jp30Request is one API call of the journey made under a session.
type jp30Request struct {
	Step   string
	Method string
	Path   string
	Token  string
	Key    string
	Body   any
}

// TestJP30ProveLedgerBoundarySeparationAndAuditRecord proves that Payments
// cannot read or write the ledger's schema, that it learns ledger facts
// through a port that fails closed, that balances change only by instruction,
// that no stack of roles defeats a two-person rule and that every history
// record says who acted, in which role and from where.
func TestJP30ProveLedgerBoundarySeparationAndAuditRecord(t *testing.T) {
	t.Parallel()
	j := newJP30Journey(t)
	j.assertSchemaBoundaries()
	j.openClaimAndReadLedgerFacts()
	j.runPaymentAndRefund()
	j.assertLedgerFactsFailClosed()
	j.assertAccessBoundaries()
	j.assertMakerIsNotApprover()
	j.assertRoleSeparation()
	j.assertHistoryRecords()
	j.assertLedgerCheck()
}

func newJP30Journey(t *testing.T) *jp30Journey {
	t.Helper()
	dir := t.TempDir()
	writeEIDAssertion(t, dir, jp09EIDHandle(jp30AgentIndex), jp09EIDClaims(jp30AgentIndex))
	a := startPaymentsAppWithEnv(t, jp30Label, acceptCamtCollections,
		map[string]string{"CIVICLEVY_EID_DIR": dir})
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{
		Kind: "organisation", Applicant: cast.Taxpayer.Token, Checker: testTokenCheckerA,
	})
	party := a1sNewParty(t, a, fx, cast.Taxpayer.Token)
	party.vat = a1sActivateType(party, a1sVAT, "vat_monthly")
	income := a1sActivateType(party, a1sIncomeTax, "income_annual")
	paymentFamilyDrain(t, a)
	j := &jp30Journey{
		t: t, a: a, party: party, income: income,
		vatAccount: party.vat.accountRef(), incomeAccount: income.accountRef(),
	}
	a1sApplyHandoff(t, a, party.vat.firstPosting("jp30-vat-credit", jp30VATCredit, ""))
	a1sApplyHandoff(t, a, income.firstPosting("jp30-income-debt", jp30IncomeDebt, ""))
	paymentFamilyDrain(t, a)
	j.payout = recordClosurePayoutBy(t, a, party.taxpayerRef, jp30PayoutAccount,
		paymentsmodule.PayoutAccountStateVerified, party.owner)
	return j
}

func (j *jp30Journey) send(r jp30Request) httpResult {
	j.t.Helper()
	raw := ""
	if r.Body != nil {
		raw = journeyBody(j.t, r.Step, r.Body)
	}
	resp, err := j.a.doWithHeaders(j.t.Context(), r.Method, r.Path, r.Token, raw, r.Key,
		map[string]string{api.SessionReferenceHeader: jp30Session})
	if err != nil {
		j.t.Fatalf("%s: %v", r.Step, err)
	}
	return resp
}

func (j *jp30Journey) requireReason(step string, resp httpResult, status int, reason string) {
	j.t.Helper()
	problem := journeyProblemResponse(j.t, step, resp, status)
	for _, issue := range problem.Errors {
		if issue.Reason == reason {
			return
		}
	}
	j.t.Fatalf("%s: errors = %+v, want reason %s", step, problem.Errors, reason)
}

// assertSchemaBoundaries is the guard check of step 1: each module's runtime
// role reads its own schema and is refused on the others.
func (j *jp30Journey) assertSchemaBoundaries() {
	t := j.t
	t.Helper()
	paymentsStore, ledgerStore := j.a.services.PaymentsStore, j.a.accountingStore
	jp30RequireReadable(t, paymentsStore, "payments.outbox")
	jp30RequireReadable(t, ledgerStore, "accounting.ledger_journal")
	for _, table := range []string{"accounting.ledger_journal", "filing.marker", "registry.taxpayer"} {
		jp30RequireRefused(t, paymentsStore, table)
	}
	jp30RequireRefused(t, ledgerStore, "payments.outbox")
	jp30RequireRefused(t, ledgerStore, "payments.refund_claim")
}

func jp30RequireReadable(t *testing.T, st *store.Store, table string) {
	t.Helper()
	var count int64
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM `+table).Scan(&count); err != nil {
		t.Fatalf("read %s as its own runtime role: %v", table, err)
	}
}

func jp30RequireRefused(t *testing.T, st *store.Store, table string) {
	t.Helper()
	var count int64
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM `+table).Scan(&count)
	var denied *pgconn.PgError
	if !errors.As(err, &denied) || denied.Code != jp30PermissionDeny {
		t.Fatalf("select on %s = %v, want permission denied (%s)", table, err, jp30PermissionDeny)
	}
}

func (j *jp30Journey) claimsPath() string {
	return strings.Replace(paymentsmodule.RefundClaimsPath, "{account}", j.vatAccount, 1)
}

func (j *jp30Journey) openClaim(token, amount, key string) httpResult {
	j.t.Helper()
	return j.send(jp30Request{
		Step: jp30StepClaim, Method: http.MethodPost, Path: j.claimsPath(), Token: token, Key: key,
		Body: map[string]any{"amount": amount, "payout_account_reference": j.payout},
	})
}

// openClaimAndReadLedgerFacts is step 2: the claim read shows the reservable
// credit of the ledger's published query and the refundable net credit of the
// ledger's own search, taken before the ledger has answered the reservation.
func (j *jp30Journey) openClaimAndReadLedgerFacts() {
	t := j.t
	t.Helper()
	resp := j.openClaim(j.party.owner, jp30ClaimAmount, "jp30-claim")
	j.claim = journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp30StepClaim, resp, http.StatusCreated)
	read := j.readClaim(j.party.owner, j.claim.Reference)
	reservable, err := (accounting.ReservableCreditQuery{Store: j.a.accountingStore, Pack: j.a.pack}).
		ReservableCredit(t.Context(), j.vatAccount)
	if err != nil {
		t.Fatalf("published reservable credit query: %v", err)
	}
	row := j.refundableBalanceRow()
	if read.ReservableCredit != jp30ReservableWant || read.ReservableCredit != reservable.Reservable ||
		read.RefundableNetCredit != jp30NetCreditWant || read.RefundableNetCredit != row.RefundableNetCredit {
		t.Fatalf("claim read = reservable %s net %s, ledger query %s and search row %+v, want %s and %s",
			read.ReservableCredit, read.RefundableNetCredit, reservable.Reservable, row,
			jp30ReservableWant, jp30NetCreditWant)
	}
}

func (j *jp30Journey) readClaim(token, reference string) paymentsmodule.RefundClaim {
	j.t.Helper()
	path := strings.Replace(paymentsmodule.RefundClaimPath, "{claim}", reference, 1)
	resp := journeyCall(j.t, j.a, jp30StepReadClaim, http.MethodGet, path, token, "")
	return journeyDecodeResponse[paymentsmodule.RefundClaim](j.t, jp30StepReadClaim, resp, http.StatusOK)
}

// refundableBalanceRow is T1's VAT row of the ledger's refundable balance
// search, read as ledger officer AO1.
func (j *jp30Journey) refundableBalanceRow() accounting.RefundableBalance {
	t := j.t
	t.Helper()
	resp := journeyCall(t, j.a, jp30StepBalances, http.MethodGet,
		accounting.RefundableBalancesPath+"?minimum=0.00", cast.LedgerMaker.Token, "")
	rows := journeyDecodeResponse[[]accounting.RefundableBalance](t, jp30StepBalances, resp, http.StatusOK)
	for _, row := range rows {
		if row.AccountReference == j.vatAccount {
			return row
		}
	}
	t.Fatalf("refundable balances = %+v, want a row for %s", rows, j.vatAccount)
	return accounting.RefundableBalance{}
}

// runPaymentAndRefund is step 3: one payment and one refund run to the end,
// every ledger journal on the way names its source, Payments lists one
// answered instruction per message and the ledger's answers change nothing
// when delivered twice.
func (j *jp30Journey) runPaymentAndRefund() {
	t := j.t
	t.Helper()
	j.journalMark = readJSONCount(t, j.a.accountingStore,
		`SELECT COALESCE(max(id), 0) FROM accounting.ledger_journal`)
	paymentFamilyDrain(t, j.a)
	j.payIncomeDebt()
	j.payOutClaim()
	j.assertInstructionsAnswered()
	j.assertJournalsNameSource()
	j.replayLedgerAnswers()
}

func (j *jp30Journey) payIncomeDebt() {
	t, a := j.t, j.a
	t.Helper()
	path := strings.Replace(paymentsmodule.AccountPaymentOrdersPath, "{account}", j.incomeAccount, 1)
	orders := journeyDecodeResponse[[]paymentsmodule.PaymentOrder](t, "income payment orders",
		journeyCall(t, a, "income payment orders", http.MethodGet, path, cast.PaymentsOfficer.Token, ""),
		http.StatusOK)
	if len(orders) != 1 || orders[0].State != paymentsmodule.PaymentOrderStateIssued ||
		orders[0].Amount != jp30DebtAmount {
		t.Fatalf("income payment orders = %+v, want one issued order of %s", orders, jp30DebtAmount)
	}
	j.order = orders[0]
	j.assertMaskedPayer(j.order.Reference)
	day := a.clock.Now().UTC().Format(time.DateOnly)
	loadBankFile(t, a, cast.TreasuryOfficer.Token, bankFileAccount, camt053Statement(a.pack, camt053Spec{
		SequenceNo: 1, StatementOn: day, Lines: []paymentFileLine{{
			Reference: "JP30-CREDIT-1", ValueOn: day, AmountMinor: jp30IncomeDebt,
			Text: "Example receipt", CreditorReference: j.order.Reference,
		}},
	}))
	paymentFamilyDrain(t, a)
	receipts := journeyDecodeResponse[[]accounting.ReceiptSummary](t, "income receipts",
		journeyCall(t, a, "income receipts", http.MethodGet,
			strings.Replace(accounting.AccountReceiptsPath, "{account}", j.incomeAccount, 1),
			cast.LedgerMaker.Token, ""), http.StatusOK)
	if len(receipts) != 1 || receipts[0].Amount != jp30DebtAmount {
		t.Fatalf("income receipts = %+v, want one of %s", receipts, jp30DebtAmount)
	}
	j.receipt = receipts[0].ReceiptReference
	j.paymentRef = strings.TrimSuffix(receipts[0].PaymentReference, "-1")
	payment := j.readPayment()
	if payment.State != paymentsmodule.PaymentStateCleared || payment.Amount != receipts[0].Amount {
		t.Fatalf("payment = %+v, want cleared %s like the ledger receipt %+v", payment, jp30DebtAmount, receipts[0])
	}
}

// assertMaskedPayer reads the public lookup of an unpaid order: anyone holding
// the reference sees the payer's name only in masked form.
func (j *jp30Journey) assertMaskedPayer(reference string) {
	t := j.t
	t.Helper()
	lookup := journeyCall(t, j.a, "public reference lookup", http.MethodGet,
		jp01ReferencePath+reference, "", "")
	var shown map[string]any
	journeyDecode(t, "public reference lookup", lookup, &shown)
	if shown["payer_name"] != jp30MaskedPayer {
		t.Fatalf("public reference lookup = %+v, want payer %q", shown, jp30MaskedPayer)
	}
}

func (j *jp30Journey) readPayment() paymentsmodule.Payment {
	j.t.Helper()
	path := strings.Replace(paymentsmodule.PaymentPath, "{payment}", j.paymentRef, 1)
	return journeyDecodeResponse[paymentsmodule.Payment](j.t, "read payment",
		journeyCall(j.t, j.a, "read payment", http.MethodGet, path, cast.PaymentsOfficer.Token, ""),
		http.StatusOK)
}

// recordOutcome records the officer's recommendation on a reserved or
// verifying claim through the route its state opens.
func (j *jp30Journey) recordOutcome(token, reference string) {
	t := j.t
	t.Helper()
	path, body := strings.Replace(paymentsmodule.RefundClaimRecommendationPath, "{claim}", reference, 1),
		map[string]any{"rationale": jp30Rationale}
	if j.readClaim(j.party.owner, reference).State == "verifying" {
		path = strings.Replace(paymentsmodule.RefundClaimVerificationOutcomePath, "{claim}", reference, 1)
		body = map[string]any{"recommendation": "approve", "evidence_sha256": jp30EvidenceDigest}
	}
	resp := j.send(jp30Request{Step: jp30StepOutcome, Method: http.MethodPost, Path: path, Token: token, Body: body})
	journeyStatus(t, jp30StepOutcome, resp, http.StatusOK)
}

func (j *jp30Journey) decide(token, reference string) httpResult {
	j.t.Helper()
	return j.send(jp30Request{
		Step: jp30StepDecide, Method: http.MethodPost,
		Path:  strings.Replace(paymentsmodule.RefundClaimDecisionPath, "{claim}", reference, 1),
		Token: token, Body: map[string]any{"decision": "approve", "rationale": jp30Rationale},
	})
}

// payOutClaim takes the step 2 claim from reserved credit to paid, with every
// two-person step tried first by the person who made the previous one.
func (j *jp30Journey) payOutClaim() {
	t := j.t
	t.Helper()
	ref := j.claim.Reference
	j.recordOutcome(cast.RefundOfficer.Token, ref)
	j.requireReason("maker approves own outcome", j.decide(cast.RefundOfficer.Token, ref),
		http.StatusForbidden, jp30ReasonMaker)
	approved := journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp30StepDecide,
		j.decide(cast.RefundApprover.Token, ref), http.StatusOK)
	if approved.State != "approved" {
		t.Fatalf("claim after approval = %+v, want approved", approved)
	}
	paymentFamilyDrain(t, j.a)
	if claim := j.readClaim(j.party.owner, ref); claim.State != paymentsmodule.RefundClaimStateAwaitingFunding ||
		claim.NetResidual != jp30ClaimAmount {
		t.Fatalf("claim after the ledger answer = %+v, want awaiting_funding with residual %s", claim, jp30ClaimAmount)
	}
	j.fundAndSettle(ref)
}

func (j *jp30Journey) fundAndSettle(ref string) {
	t := j.t
	t.Helper()
	fund := func(token string) httpResult {
		return j.send(jp30Request{
			Step: jp30StepFund, Method: http.MethodPost, Path: paymentsmodule.RefundFundingsPath,
			Token: token, Body: map[string]any{"claims": []string{ref}},
		})
	}
	j.requireReason("approver funds own approval", fund(cast.RefundApprover.Token),
		http.StatusForbidden, "approver_is_funder")
	journeyStatus(t, jp30StepFund, fund(cast.TreasuryOfficer.Token), http.StatusCreated)
	prepared := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, jp30StepBatch,
		j.send(jp30Request{
			Step: jp30StepBatch, Method: http.MethodPost, Path: paymentsmodule.PayoutBatchesPath,
			Token: cast.TreasuryOfficer.Token, Body: map[string]any{"claims": []string{ref}},
		}), http.StatusCreated)
	sign := func(token string) httpResult {
		return j.send(jp30Request{
			Step: jp30StepSign, Method: http.MethodPost,
			Path:  paymentsmodule.PayoutBatchesPath + "/" + prepared.Reference + "/signature",
			Token: token,
		})
	}
	j.requireReason("preparer signs own batch", sign(cast.TreasuryOfficer.Token),
		http.StatusForbidden, "preparer_is_releaser")
	released := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, jp30StepSign,
		sign(cast.TreasuryOfficer2.Token), http.StatusOK)
	if released.State != paymentsmodule.PayoutBatchStateReleased {
		t.Fatalf("released batch = %+v", released)
	}
	day := j.a.clock.Now().UTC().Format(time.DateOnly)
	status := pain002Status(j.a.pack, pain002Spec{
		MessageID: "JP30-STATUS-1", CreatedOn: j.a.clock.Now().Add(time.Minute).UTC().Format(time.RFC3339),
		OriginalMessageID: prepared.Reference,
		Lines: []paymentFileLine{{
			Reference: ref, AmountMinor: 25000, ValueOn: day, Status: "ACSC",
		}},
	})
	file := journeyDecodeResponse[paymentsmodule.PayoutStatusFile](t, jp30StepStatus,
		j.a.doStatusFile(t, status), http.StatusCreated)
	if !file.Applied {
		t.Fatalf("payout status file = %+v, want applied", file)
	}
	paymentFamilyDrain(t, j.a)
	if claim := j.readClaim(j.party.owner, ref); claim.State != paymentsmodule.RefundClaimStatePaid {
		t.Fatalf("claim after the status file = %+v, want paid", claim)
	}
}

func (j *jp30Journey) instructions(state string) []paymentsmodule.Instruction {
	j.t.Helper()
	resp := journeyCall(j.t, j.a, jp30StepInstr, http.MethodGet,
		paymentsmodule.InstructionsPath+"?state="+state, cast.PaymentsOfficer.Token, "")
	return journeyDecodeResponse[[]paymentsmodule.Instruction](j.t, jp30StepInstr, resp, http.StatusOK)
}

// assertInstructionsAnswered checks that Payments sent one instruction for each
// ledger message it published and that the ledger answered each one. The
// payout instruction is the exception by design: its ledger answer is the
// settlement notice that marks the claim paid, and it stays listed as sent.
func (j *jp30Journey) assertInstructionsAnswered() {
	t := j.t
	t.Helper()
	answered := j.instructions("answered")
	open := j.instructions("sent")
	if len(j.instructions("refused")) != 0 || len(open) != 1 ||
		open[0].Message != jp30PayoutMessage || open[0].Reference != j.claim.Reference {
		t.Fatalf("open or refused instructions = %+v, want only %s for %s", open, jp30PayoutMessage, j.claim.Reference)
	}
	seen := map[string]bool{}
	for _, item := range append(answered, open...) {
		key := item.Message + "/" + item.Reference
		if seen[key] || item.Source != paymentcontract.Source {
			t.Fatalf("instruction %+v repeats a message or names another source", item)
		}
		seen[key] = true
	}
	if len(seen) != jp30InstructionCount {
		t.Fatalf("instructions = %v, want %d messages", seen, jp30InstructionCount)
	}
}

// assertJournalsNameSource checks each journal the run made: one that Payments
// caused names the Payments source on an entry and carries the reference of
// one of its instructions, and any other was made by a ledger officer.
func (j *jp30Journey) assertJournalsNameSource() {
	t := j.t
	t.Helper()
	known := map[string]bool{}
	for _, item := range append(j.instructions("answered"), j.instructions("sent")...) {
		known[item.Reference] = true
	}
	rows, err := j.a.accountingStore.Query(t.Context(), `
		SELECT j.journal_reference, j.actor, e.source, e.business_reference
		  FROM accounting.ledger_journal j JOIN accounting.ledger_entry e ON e.journal_id = j.id
		 WHERE j.id > $1 ORDER BY j.id, e.id`, j.journalMark)
	if err != nil {
		t.Fatalf("list journal entries of the run: %v", err)
	}
	defer rows.Close()
	journals := map[string]bool{}
	for rows.Next() {
		var journal, actor, source, business string
		if err := rows.Scan(&journal, &actor, &source, &business); err != nil {
			t.Fatalf("scan journal entry: %v", err)
		}
		if _, seen := journals[journal]; !seen {
			journals[journal] = false
		}
		if source == paymentcontract.Source && actor == paymentcontract.Source &&
			known[business[strings.LastIndex(business, ":")+1:]] {
			journals[journal] = true
		}
	}
	if len(journals) != jp30RunJournals {
		t.Fatalf("journals of the run = %v, want %d", journals, jp30RunJournals)
	}
	for journal, named := range journals {
		if !named {
			t.Fatalf("journal %s names no Payments instruction reference", journal)
		}
	}
}

// paymentsSnapshot hashes every table of the Payments schema, except the
// log of job runs that a delivery pass itself appends, and the shared
// history table without its refusal records, which a refused attempt appends, so a replay or a refused attempt can be shown to change
// nothing.
func (j *jp30Journey) paymentsSnapshot() map[string]string {
	t := j.t
	t.Helper()
	st := j.a.services.PaymentsStore
	rows, err := st.Query(t.Context(), `SELECT tablename FROM pg_tables WHERE schemaname = 'payments' AND tablename <> 'job_run' ORDER BY 1`)
	if err != nil {
		t.Fatalf("list payments tables: %v", err)
	}
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		tables = append(tables, name)
	}
	rows.Close()
	snapshot := map[string]string{}
	for _, name := range tables {
		snapshot[name] = readJSONString(t, st, `SELECT count(*)::text || ':' ||
			COALESCE(md5(string_agg(x::text, '|' ORDER BY x::text)), '') FROM payments.`+name+` x`)
	}
	snapshot["history"] = readJSONString(t, j.a.store, `SELECT count(*)::text FROM history_record WHERE outcome <> 'failed'`)
	snapshot["journals"] = readJSONString(t, j.a.accountingStore, `SELECT count(*)::text FROM accounting.ledger_journal`)
	return snapshot
}

func (j *jp30Journey) requireUnchanged(step string, before map[string]string) {
	j.t.Helper()
	after := j.paymentsSnapshot()
	for name, want := range before {
		if after[name] != want {
			j.t.Fatalf("%s changed %s: before %s, after %s", step, name, want, after[name])
		}
	}
}

// replayLedgerAnswers delivers every answer the ledger sent Payments a
// second time and shows that nothing in Payments or the ledger moves.
func (j *jp30Journey) replayLedgerAnswers() {
	t := j.t
	t.Helper()
	before := j.paymentsSnapshot()
	tag, err := j.a.accountingStore.Exec(t.Context(), `UPDATE accounting.event_delivery
		SET state='pending', next_attempt_at=$1, acknowledged_at=NULL, dead_lettered_at=NULL,
		    lease_owner='', lease_token='', lease_expires_at=NULL, last_error='', updated_at=$1
		WHERE state='acknowledged' AND destination LIKE 'payments%'`, j.a.clock.Now().UTC())
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("reset ledger answer deliveries: rows %d, error %v", tag.RowsAffected(), err)
	}
	paymentFamilyDrain(t, j.a)
	j.requireUnchanged("redelivered ledger answers", before)
}

// assertLedgerFactsFailClosed is step 4: a claim made while the ledger facts
// port fails, or answers nothing, is refused as unavailable and stores nothing.
func (j *jp30Journey) assertLedgerFactsFailClosed() {
	t := j.t
	t.Helper()
	defer j.a.ledgerFacts.SetMode(ledgerFactsOpen)
	before := j.paymentsSnapshot()
	for _, mode := range []ledgerFactsMode{ledgerFactsFailing, ledgerFactsEmpty} {
		j.a.ledgerFacts.SetMode(mode)
		resp := j.openClaim(j.party.owner, jp30SecondAmount, "jp30-unavailable")
		journeyProblemResponse(t, jp30StepClaim, resp, http.StatusServiceUnavailable)
		j.requireUnchanged("claim while the ledger is unavailable", before)
	}
}
