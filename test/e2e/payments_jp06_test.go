package e2e

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	simulatedpayments "github.com/mtjikuzu/civiclevy/internal/simulated/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	jp06Day                  = "2026-12-15"
	jp06NextDay              = "2026-12-16"
	jp06ReturnReason         = "AC01"
	jp06CreditEntryPrefix    = "JP06-CREDIT-"
	jp06ReturnEntry          = "JP06-RETURN-01"
	jp06EleventhEntry        = "JP06-ELEVEN-01"
	jp06LargeEntry           = "JP06-LARGE-01"
	jp06ParityEqual          = "equal"
	jp06ParityDifferent      = "different"
	jp06StateAnswered        = "answered"
	jp06StateSent            = "sent"
	jp06ReceiptStateApplied  = "applied"
	jp06ReceiptStateReversed = "reversed"
	jp06PaymentCleared       = "payment_cleared"
	jp06Zero                 = "0.00"
	jp06CreateDraftStep      = "create JP06 EID draft"
	jp06SubmitDraftStep      = "submit JP06 EID registration"
	jp06ApproveDraftStep     = "approve JP06 EID registration"
	jp06CreateOrderStep      = "create JP06 account order"
	jp06BankStatementLimit   = int64(2 << 20)
	jp06FirstAmountMinor     = int64(10000)
	jp06CreditStepMinor      = int64(1000)
	jp06EleventhAmountMinor  = int64(9500)
	jp06EleventhSum          = "95.00"
	jp06LargeTextLength      = 170000
	jp06LargeAmountMinor     = int64(20000)
	jp06TaxpayerCount        = 10
	jp06LargeLineCount       = 9
	jp06LedgerNetMainCount   = 9
	jp06LedgerNetMainSum     = "1350.00"
	jp06LedgerNetNextSum     = "295.00"
	jp06MainReceivedSum      = "1450.00"
	jp06MainReversedSum      = "100.00"
)

var (
	jp06GivenNames  = []string{"Alan", "Bella", "Cyrus", "Dora", "Edwin", "Fiona", "Gavin", "Hannah", "Ivan", "Julia"}
	jp06FamilyNames = []string{"Marlow", "Nolan", "Oakes", "Pryor", "Quinn", "Reed", "Shaw", "Tate", "Under", "Vance"}
)

type jp06World struct {
	accounts         []string
	orders           []string
	day              string
	nextDay          string
	statement        accounting.BankStatement
	statementContent []byte
	closingMinor     int64
}

func TestJP06ReplayEveryInputAndParity(t *testing.T) {
	t.Parallel()
	a, eidDir := jp06StartApp(t)
	world := jp06SetupWorld(t, a, eidDir)
	jp06LoadMainStatement(t, a, world)
	jp06AssertMainCounts(t, a, world)
	jp06ReplayEverything(t, a, world)
	jp06AssertMainCounts(t, a, world)
	jp06RunParity(t, a)
	jp06AssertParityMain(t, a, world.day)
	sentRef := jp06TakeEleventhPayment(t, a, world)
	jp06AssertParityDifferent(t, a, world.nextDay, sentRef)
	jp06RunAnswerAlert(t, a)
	jp06AssertOneAlert(t, a, sentRef)
	jp06ReleaseAnswer(t, a, sentRef)
	jp06AssertParityAfterEleventh(t, a, world.nextDay)
	jp06LargeStatement(t, a, world)
	jp06AssertDuplicateRefused(t, a, world)
	jp06AssertOversizeRefused(t, a)
	jp06AssertLedgerMatchesPayments(t, a, world)
}

func jp06StartApp(t *testing.T) (*app, string) {
	t.Helper()
	eidDir := t.TempDir()
	environment := map[string]string{
		simulatedpayments.ModeEnv:          simulatedpayments.ModeSimulated,
		wiring.PayoutChannelDirEnv:         t.TempDir(),
		wiring.BankStatementUploadLimitEnv: strconv.FormatInt(jp06BankStatementLimit, 10),
		"CIVICLEVY_EID_DIR":                eidDir,
	}
	a := startAppWithClock(t, newTestDatabase(t, "paymentsjp06").url, acceptCamtCollections,
		deliveryStepped, environment, newMutableClock(testInstant))
	return a, eidDir
}

func jp06SetupWorld(t *testing.T, a *app, eidDir string) *jp06World {
	t.Helper()
	world := &jp06World{day: jp06Day, nextDay: jp06NextDay}
	parties := make([]*a1sParty, 0, jp06TaxpayerCount)
	for index := 1; index <= jp06TaxpayerCount; index++ {
		handle := fmt.Sprintf("jp06-client-%02d", index)
		claims := jp06EIDClaims(index)
		writeEIDAssertion(t, eidDir, handle, claims)
		profile := eidIndividualProfile(claims, map[string]any{
			"contact": map[string]any{
				"email": fmt.Sprintf("jp06.%02d@example.test", index),
			},
			"bank_reference": fmt.Sprintf("BANKU%07d", index),
			"addresses": []any{map[string]any{
				"use": "physical", "first_line": "3 North Road", "locality": "Town",
				"region": "NORTH", "postal_code": "12345", "country": "HOME",
			}},
		})
		owner := jp06ApplicantFor(index)
		fx := jp06RegisterTaxpayer(t, a, owner, handle, profile)
		fx.VAT = jp06ActivateType(t, a, fx, owner, "income_tax")
		parties = append(parties, a1sNewParty(t, a, fx, owner))
	}
	jp06Drain(t, a)
	for _, party := range parties {
		account := party.vat.accountRef()
		world.accounts = append(world.accounts, account)
		world.orders = append(world.orders, jp06CreateAccountOrder(t, a, account))
	}
	return world
}

func jp06ApplicantFor(index int) string {
	if index <= 5 {
		return testTokenApplicant1
	}
	return testTokenApplicant2
}

func jp06EIDClaims(index int) map[string]any {
	claims := eidClaims(fmt.Sprintf("%09d", 810000000+index),
		jp06GivenNames[index-1], jp06FamilyNames[index-1],
		fmt.Sprintf("19%02d-%02d-01", 70+index, index))
	if index <= 5 {
		claims["principal"] = "principal-applicant-1"
	} else {
		claims["principal"] = "principal-applicant-2"
	}
	return claims
}

func jp06RegisterTaxpayer(t *testing.T, a *app, owner, handle string,
	profile map[string]any,
) approvedTaxpayer {
	t.Helper()
	created := journeyCall(t, a, jp06CreateDraftStep, http.MethodPost,
		"/api/v1/parties/drafts", owner, journeyBody(t, jp06CreateDraftStep, map[string]any{
			"kind": "individual", "purpose": "full", "eid_assertion": handle, "profile": profile,
		}))
	draft := journeyDecodeResponse[draftResponse](t, jp06CreateDraftStep,
		created, http.StatusCreated)
	submitted := journeyCall(t, a, jp06SubmitDraftStep, http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/submit", owner,
		journeyBody(t, jp06SubmitDraftStep, map[string]any{"revision": draft.Revision}))
	pending := journeyDecodeResponse[applicationResponse](t, jp06SubmitDraftStep,
		submitted, http.StatusOK)
	if pending.State != "submitted" {
		t.Fatalf("JP06 submitted EID registration = %+v", pending)
	}
	approved := journeyCall(t, a, jp06ApproveDraftStep, http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/approve", testTokenCheckerA,
		mustApprove(pending.Revision))
	completed := journeyDecodeResponse[applicationResponse](t, jp06ApproveDraftStep,
		approved, http.StatusOK)
	if completed.Party == "" || completed.Taxpayer == nil ||
		completed.Taxpayer.TIN == "" || completed.Taxpayer.Status != "active" {
		t.Fatalf("JP06 approved EID registration = %+v", completed)
	}
	return approvedTaxpayer{
		Application: completed, Reference: draft.Reference,
		Party: completed.Party, TIN: completed.Taxpayer.TIN,
	}
}

func jp06ActivateType(t *testing.T, a *app, fx approvedTaxpayer, owner, taxType string) typeRegistration {
	t.Helper()
	today := a.clock.Now().UTC().Format(time.DateOnly)
	requestStep, approveStep := "request "+taxType, "approve "+taxType
	body := journeyBody(t, requestStep, map[string]any{
		"selections": []any{map[string]any{"type": taxType, "requested_start": today}},
	})
	requested := journeyCall(t, a, requestStep, http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types", owner, body)
	batch := journeyDecodeResponse[typeRegistrationBatch](t, requestStep,
		requested, http.StatusOK)
	if len(batch.Registrations) != 1 {
		t.Fatalf("JP06 pending %s registrations = %+v", taxType, batch.Registrations)
	}
	pending := batch.Registrations[0]
	approved := journeyCall(t, a, approveStep, http.MethodPost,
		"/api/v1/taxpayers/"+fx.TIN+"/tax-types/"+pending.Reference+"/approve",
		testTokenCheckerA, mustApprove(1))
	registration := journeyDecodeResponse[typeRegistration](t, approveStep,
		approved, http.StatusOK)
	if registration.Type != taxType || registration.State != "active" ||
		registration.EffectiveStart != today {
		t.Fatalf("JP06 approved %s = %+v", taxType, registration)
	}
	return registration
}

func jp06CreateAccountOrder(t *testing.T, a *app, account string) string {
	t.Helper()
	body := journeyBody(t, jp06CreateOrderStep, map[string]any{
		"kind": paymentsmodule.PaymentOrderKindAccount, "account_reference": account,
	})
	resp := journeyCall(t, a, jp06CreateOrderStep, http.MethodPost,
		paymentsmodule.PaymentOrdersPath, cast.PaymentsOfficer.Token, body)
	order := journeyDecodeResponse[paymentsmodule.PaymentOrder](t, jp06CreateOrderStep,
		resp, http.StatusCreated)
	if order.Reference == "" || order.Kind != paymentsmodule.PaymentOrderKindAccount ||
		order.AccountReference != account {
		t.Fatalf("JP06 account order = %+v", order)
	}
	return order.Reference
}

func jp06Drain(t *testing.T, a *app) {
	t.Helper()
	a.drainDelivery(t, 30)
}

func jp06CreditEntry(index int) string {
	return fmt.Sprintf("%s%02d", jp06CreditEntryPrefix, index)
}

func jp06MainLines(world *jp06World) []paymentFileLine {
	lines := make([]paymentFileLine, 0, jp06TaxpayerCount+1)
	for i := range jp06TaxpayerCount {
		lines = append(lines, paymentFileLine{
			Reference: jp06CreditEntry(i + 1), ValueOn: world.day,
			AmountMinor:       jp06FirstAmountMinor + int64(i)*jp06CreditStepMinor,
			Text:              fmt.Sprintf("JP06 credit %02d", i+1),
			CreditorReference: world.orders[i],
		})
	}
	lines = append(lines, paymentFileLine{
		Reference: jp06ReturnEntry, ValueOn: world.day,
		AmountMinor: -jp06FirstAmountMinor, Text: "Returned first JP06 credit",
		ReturnReasonCode: jp06ReturnReason, OriginalReference: jp06CreditEntry(1),
	})
	return lines
}

func jp06LoadMainStatement(t *testing.T, a *app, world *jp06World) {
	t.Helper()
	lines := jp06MainLines(world)
	content := camt053Statement(a.pack, camt053Spec{
		SequenceNo: 1, StatementOn: world.day, OpeningMinor: 0, Lines: lines,
	})
	world.statementContent = content
	world.statement = loadBankFile(t, a, cast.TreasuryOfficer.Token, bankFileAccount, content)
	world.closingMinor = jp06LineTotal(lines)
	if len(world.statement.Lines) != len(lines) {
		t.Fatalf("JP06 main statement lines = %d, want %d", len(world.statement.Lines), len(lines))
	}
	jp06DeliverReturnedCredit(t, a)
}

// The same statement contains a credit and its return. The two instructions
// have different subjects, so Accounting can see the return before the credit.
func jp06DeliverReturnedCredit(t *testing.T, a *app) {
	t.Helper()
	a.dispatchPass(t)
	result := a.runDispatchPass(t)
	if result.Failed != 0 || result.DeadLettered != 0 {
		failed, deadline := a.expectAccountingFailure(t, result, domain.ErrNotFound)
		ref := readJSONString(t, a.services.PaymentsStore,
			`SELECT reference FROM payments.instruction WHERE message=$1 AND state='sent'`, paymentcontract.ActionPaymentProblemReported)
		if failed.EventID != "instruction:"+paymentcontract.ActionPaymentProblemReported+":"+ref ||
			!jp06Acknowledged(result, "instruction:"+jp06PaymentCleared+":"+ref) {
			t.Fatalf("expected only the return ahead of its matching credit: %+v", result)
		}
		a.clock.Set(deadline)
		if retried := a.dispatchPass(t); !jp06Acknowledged(retried, failed.EventID) {
			t.Fatalf("missing acknowledgement for %s: %+v", failed.EventID, retried)
		}
	}
	jp06Drain(t, a)
}

func jp06Acknowledged(result delivery.Result, eventID string) bool {
	return slices.ContainsFunc(result.Deliveries, func(out delivery.Outcome) bool {
		return out.Destination == "accounting" && out.EventID == eventID && out.Outcome == delivery.OutcomeAcknowledged
	})
}

func jp06LineTotal(lines []paymentFileLine) int64 {
	total := int64(0)
	for _, line := range lines {
		total += line.AmountMinor
	}
	return total
}

func jp06Instructions(t *testing.T, a *app, state string) []paymentsmodule.Instruction {
	t.Helper()
	path := paymentsmodule.InstructionsPath
	if state != "" {
		path += "?state=" + state
	}
	resp := journeyCall(t, a, "read JP06 instructions", http.MethodGet, path, cast.PaymentsOfficer.Token, "")
	return journeyDecodeResponse[[]paymentsmodule.Instruction](
		t, "read JP06 instructions", resp, http.StatusOK)
}

func jp06Payments(t *testing.T, a *app, instructions []paymentsmodule.Instruction,
	valueDay string,
) []paymentsmodule.Payment {
	t.Helper()
	out := make([]paymentsmodule.Payment, 0)
	for _, instruction := range instructions {
		if instruction.Message != jp06PaymentCleared {
			continue
		}
		paymentRef := strings.TrimSuffix(instruction.Reference, "-1")
		if paymentRef == instruction.Reference {
			t.Fatalf("JP06 payment part reference %q has no part suffix", instruction.Reference)
		}
		path := strings.Replace(paymentsmodule.PaymentPath, "{payment}", paymentRef, 1)
		resp := journeyCall(t, a, "read JP06 payment", http.MethodGet, path,
			cast.PaymentsOfficer.Token, "")
		payment := journeyDecodeResponse[paymentsmodule.Payment](t, "read JP06 payment",
			resp, http.StatusOK)
		if valueDay != "" && payment.ValueOn != valueDay {
			continue
		}
		if len(payment.Parts) != 1 || payment.Parts[0].Reference != instruction.Reference {
			t.Fatalf("JP06 payment %s parts = %+v, want part %s",
				payment.Reference, payment.Parts, instruction.Reference)
		}
		out = append(out, payment)
	}
	return out
}

func jp06AssertMainCounts(t *testing.T, a *app, world *jp06World) {
	t.Helper()
	all := jp06Instructions(t, a, "")
	answered := 0
	evidence := 0
	problems := 0
	for _, instruction := range all {
		if instruction.State != jp06StateAnswered {
			t.Fatalf("JP06 instruction %s state = %q, want answered", instruction.Reference, instruction.State)
		}
		answered++
		switch instruction.Message {
		case jp06PaymentCleared:
			evidence++
		case paymentcontract.ActionPaymentProblemReported:
			problems++
		}
	}
	if answered != jp06TaxpayerCount+1 || evidence != jp06TaxpayerCount || problems != 1 {
		t.Fatalf("JP06 instructions answered=%d evidence=%d problems=%d", answered, evidence, problems)
	}
	if sent := jp06Instructions(t, a, jp06StateSent); len(sent) != 0 {
		t.Fatalf("JP06 sent instructions = %d, want none", len(sent))
	}
	payments := jp06Payments(t, a, all, world.day)
	if len(payments) != jp06TaxpayerCount {
		t.Fatalf("JP06 payments = %d, want %d", len(payments), jp06TaxpayerCount)
	}
	reversed := 0
	for _, payment := range payments {
		switch payment.State {
		case paymentsmodule.PaymentStateReversed:
			reversed++
		case paymentsmodule.PaymentStateCleared:
		default:
			t.Fatalf("JP06 payment %s state = %q", payment.Reference, payment.State)
		}
	}
	if reversed != 1 {
		t.Fatalf("JP06 reversed payments = %d, want 1", reversed)
	}
}

func jp06ReplayEverything(t *testing.T, a *app, world *jp06World) {
	t.Helper()
	jp06AssertDuplicateRefused(t, a, world)
	jp06RunMatchingJob(t, a)
	jp06RedeliverStatementLoaded(t, a, world.statement.Reference)
	jp06RedeliverLedgerAnswers(t, a)
	jp06Drain(t, a)
}

func jp06AssertDuplicateRefused(t *testing.T, a *app, world *jp06World) {
	t.Helper()
	result := jp06UploadBankFile(t, a, world.statementContent)
	journeyConflict(t, "JP06 duplicate statement load", result, "/file", "statement_already_loaded")
}

func jp06UploadBankFile(t *testing.T, a *app, content []byte) httpResult {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField(bankAccountPart, bankFileAccount); err != nil {
		t.Fatalf("JP06 write bank account field: %v", err)
	}
	part, err := writer.CreateFormFile(bankFilePart, bankUploadName)
	if err != nil {
		t.Fatalf("JP06 create bank file part: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("JP06 write bank file part: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("JP06 close bank file upload: %v", err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		a.baseURL+accounting.BankStatementsPath, &body)
	if err != nil {
		t.Fatalf("JP06 build bank upload request: %v", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set(auth.SyntheticPrincipalHeader, cast.TreasuryOfficer.Token)
	resp, err := a.client.Do(req)
	if err != nil {
		t.Fatalf("JP06 upload bank file: %v", err)
	}
	data, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		t.Fatalf("JP06 read bank upload response: %v/%v", readErr, closeErr)
	}
	return httpResult{Status: resp.StatusCode, Header: resp.Header.Clone(), Body: data}
}

func jp06RunMatchingJob(t *testing.T, a *app) {
	t.Helper()
	if err := a.services.PaymentsJobs.RunEvent(t.Context(),
		paymentsmodule.BankStatementLoadedEventType, a.clock.Now().UTC()); err != nil {
		t.Fatalf("JP06 run bank line matching: %v", err)
	}
}

func jp06RedeliverStatementLoaded(t *testing.T, a *app, statement string) {
	t.Helper()
	now := a.clock.Now().UTC()
	tag, err := a.accountingStore.Exec(t.Context(), `UPDATE accounting.event_delivery
		SET state = 'pending', next_attempt_at = $2, acknowledged_at = NULL,
		    lease_owner = '', lease_token = '', lease_expires_at = NULL,
		    last_error = '', updated_at = $2
		WHERE event_id = $1 AND state = 'acknowledged'`,
		"bank-statement-loaded:"+statement, now)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("JP06 reset bank_statement_loaded delivery: rows=%d err=%v",
			tag.RowsAffected(), err)
	}
}

func jp06RedeliverLedgerAnswers(t *testing.T, a *app) {
	t.Helper()
	now := a.clock.Now().UTC()
	types := []string{
		accountingcontract.EventType(paymentsmodule.PaymentAllocatedAction),
		accountingcontract.EventType(paymentsmodule.PaymentReversedAction),
		accountingcontract.EventType(accountingcontract.ActionInstructionApplied),
	}
	tag, err := a.accountingStore.Exec(t.Context(), `UPDATE accounting.event_delivery
		SET state = 'pending', next_attempt_at = $1, acknowledged_at = NULL,
		    lease_owner = '', lease_token = '', lease_expires_at = NULL,
		    last_error = '', updated_at = $1
		WHERE state = 'acknowledged' AND event_id IN (
			SELECT event_id FROM accounting.outbox WHERE event_type = ANY($2::text[])
		)`, now, types)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("JP06 reset ledger answers: rows=%d err=%v", tag.RowsAffected(), err)
	}
}

func jp06RunParity(t *testing.T, a *app) {
	t.Helper()
	job := paymentsmodule.LedgerParity{
		Store: a.services.PaymentsStore, Pack: a.pack, Clock: a.clock,
		Ledger: wiring.NewLedgerFacts(a.accountingStore, a.pack),
	}
	if err := job.RunDaily(t.Context(), "jp06-parity"); err != nil {
		t.Fatalf("JP06 run ledger parity: %v", err)
	}
}

func jp06ParityCheck(t *testing.T, a *app, day string) paymentsmodule.ParityCheck {
	t.Helper()
	path := strings.Replace(paymentsmodule.ParityChecksPath, "{day}", day, 1)
	resp := journeyCall(t, a, "read JP06 parity check", http.MethodGet, path,
		cast.PaymentsOfficer.Token, "")
	checks := journeyDecodeResponse[[]paymentsmodule.ParityCheck](t,
		"read JP06 parity check", resp, http.StatusOK)
	for _, check := range checks {
		if check.BankAccount == bankFileAccount {
			return check
		}
	}
	t.Fatalf("JP06 parity checks for %s = %+v, want %s", day, checks, bankFileAccount)
	return paymentsmodule.ParityCheck{}
}

func jp06AssertParityMain(t *testing.T, a *app, day string) {
	t.Helper()
	check := jp06ParityCheck(t, a, day)
	if check.State != jp06ParityEqual || check.Difference != jp06Zero ||
		check.Payments.Count != jp06LedgerNetMainCount ||
		check.Ledger.Count != jp06LedgerNetMainCount ||
		check.Payments.Sum != jp06LedgerNetMainSum ||
		check.Ledger.Sum != jp06LedgerNetMainSum {
		t.Fatalf("JP06 main parity check = %+v", check)
	}
}

func jp06TakeEleventhPayment(t *testing.T, a *app, world *jp06World) string {
	t.Helper()
	a.clock.Set(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	lines := []paymentFileLine{{
		Reference: jp06EleventhEntry, ValueOn: world.nextDay,
		AmountMinor: jp06EleventhAmountMinor, Text: "JP06 eleventh credit",
		CreditorReference: world.orders[0],
	}}
	content := camt053Statement(a.pack, camt053Spec{
		SequenceNo: 2, StatementOn: world.nextDay, OpeningMinor: world.closingMinor, Lines: lines,
	})
	loaded := loadBankFile(t, a, cast.TreasuryOfficer.Token, bankFileAccount, content)
	world.closingMinor += jp06LineTotal(lines)
	if len(loaded.Lines) != 1 {
		t.Fatalf("JP06 eleventh statement lines = %d, want 1", len(loaded.Lines))
	}
	jp06RunMatchingJob(t, a)
	sent := jp06Instructions(t, a, jp06StateSent)
	if len(sent) != 1 || sent[0].Message != jp06PaymentCleared {
		t.Fatalf("JP06 held instructions = %+v, want one sent evidence", sent)
	}
	jp06AssertHealthUnanswered(t, a, 1)
	jp06RunParity(t, a)
	return sent[0].Reference
}

func jp06AssertHealthUnanswered(t *testing.T, a *app, want int64) {
	t.Helper()
	resp := journeyCall(t, a, "read JP06 health", http.MethodGet,
		paymentsmodule.PaymentHealthPath, cast.PaymentsOfficer.Token, "")
	health := journeyDecodeResponse[paymentsmodule.PaymentHealth](t,
		"read JP06 health", resp, http.StatusOK)
	if health.UnansweredInstructions != want {
		t.Fatalf("JP06 unanswered instructions = %d, want %d",
			health.UnansweredInstructions, want)
	}
}

func jp06AssertParityDifferent(t *testing.T, a *app, day, reference string) {
	t.Helper()
	check := jp06ParityCheck(t, a, day)
	if check.State != jp06ParityDifferent ||
		check.Payments.Count != 1 || check.Payments.Sum != jp06EleventhSum ||
		check.Ledger.Count != 0 || check.Ledger.Sum != jp06Zero ||
		check.Difference != jp06EleventhSum ||
		len(check.PaymentsOnly) != 1 || check.PaymentsOnly[0].Reference != reference ||
		check.PaymentsOnly[0].Kind != paymentsmodule.ReceiptEvidenceKindReceipt ||
		len(check.LedgerOnly) != 0 {
		t.Fatalf("JP06 different parity check = %+v, want reference %s", check, reference)
	}
}

func jp06RunAnswerAlert(t *testing.T, a *app) {
	t.Helper()
	a.clock.Set(a.clock.Now().UTC().Add(a.pack.InstructionAnswerTimeout() + time.Minute))
	job := paymentsmodule.InstructionAnswerAlert{
		Store: a.services.PaymentsStore, Pack: a.pack, Clock: a.clock,
	}
	if err := job.RunDaily(t.Context(), "jp06-unanswered-instructions"); err != nil {
		t.Fatalf("JP06 run instruction answer alert: %v", err)
	}
}

func jp06AssertOneAlert(t *testing.T, a *app, reference string) {
	t.Helper()
	all := jp06Instructions(t, a, "")
	alerted := 0
	for _, instruction := range all {
		if instruction.AlertedAt == nil {
			continue
		}
		alerted++
		if instruction.Reference != reference || instruction.State != jp06StateSent {
			t.Fatalf("JP06 alerted instruction = %+v, want sent %s", instruction, reference)
		}
	}
	if alerted != 1 {
		t.Fatalf("JP06 alerted instructions = %d, want 1", alerted)
	}
}

func jp06ReleaseAnswer(t *testing.T, a *app, reference string) {
	t.Helper()
	jp06Drain(t, a)
	sent := jp06Instructions(t, a, jp06StateSent)
	if len(sent) != 0 {
		t.Fatalf("JP06 sent instructions after release = %d, want none", len(sent))
	}
	answered := jp06Instructions(t, a, jp06StateAnswered)
	found := false
	for _, instruction := range answered {
		if instruction.Reference == reference {
			found = true
		}
	}
	if !found {
		t.Fatalf("JP06 released instruction %s is not answered", reference)
	}
	jp06AssertHealthUnanswered(t, a, 0)
	jp06RunParity(t, a)
}

func jp06AssertParityAfterEleventh(t *testing.T, a *app, day string) {
	t.Helper()
	check := jp06ParityCheck(t, a, day)
	if check.State != jp06ParityEqual || check.Difference != jp06Zero ||
		check.Payments.Count != 1 || check.Ledger.Count != 1 ||
		check.Payments.Sum != jp06EleventhSum || check.Ledger.Sum != jp06EleventhSum ||
		len(check.PaymentsOnly) != 0 || len(check.LedgerOnly) != 0 {
		t.Fatalf("JP06 parity after releasing the answer = %+v", check)
	}
}

func jp06LargeLines(world *jp06World) []paymentFileLine {
	lines := make([]paymentFileLine, 0, jp06LargeLineCount)
	padding := strings.Repeat("x", jp06LargeTextLength)
	lines = append(lines, paymentFileLine{
		Reference: jp06LargeEntry, ValueOn: world.nextDay,
		AmountMinor: jp06LargeAmountMinor, Text: padding,
		CreditorReference: world.orders[0],
	})
	for offset := range jp06LargeLineCount - 1 {
		index := offset + 2
		lines = append(lines, paymentFileLine{
			Reference: jp06CreditEntry(index), ValueOn: world.nextDay,
			AmountMinor: jp06FirstAmountMinor + int64(index-1)*jp06CreditStepMinor,
			Text:        padding, CreditorReference: world.orders[index-1],
		})
	}
	return lines
}

func jp06LargeStatement(t *testing.T, a *app, world *jp06World) {
	t.Helper()
	lines := jp06LargeLines(world)
	content := camt053Statement(a.pack, camt053Spec{
		SequenceNo: 3, StatementOn: world.nextDay, OpeningMinor: world.closingMinor, Lines: lines,
	})
	if len(content) <= 1<<20 || len(content) >= int(jp06BankStatementLimit) ||
		len(content) <= api.MaxRequestBytes {
		t.Fatalf("JP06 large statement size = %d, want above %d and below %d",
			len(content), api.MaxRequestBytes, jp06BankStatementLimit)
	}
	loaded := loadBankFile(t, a, cast.TreasuryOfficer.Token, bankFileAccount, content)
	world.closingMinor += jp06LineTotal(lines)
	jp06AssertStoredLargeStatement(t, loaded, content, lines)
	jp06Drain(t, a)
	jp06AssertLargeLinesMatched(t, a, lines)
	jp06RunParity(t, a)
	jp06AssertParityAfterLarge(t, a, world.day, world.nextDay)
}

func jp06AssertStoredLargeStatement(t *testing.T, loaded accounting.BankStatement,
	content []byte, lines []paymentFileLine,
) {
	t.Helper()
	if len(loaded.Lines) != len(lines) {
		t.Fatalf("JP06 stored large lines = %d, want %d", len(loaded.Lines), len(lines))
	}
	if loaded.FileSHA256 != fmt.Sprintf("%x", sha256.Sum256(content)) {
		t.Fatalf("JP06 large statement digest = %s", loaded.FileSHA256)
	}
	for i, line := range loaded.Lines {
		if line.ReferenceText != lines[i].Text || len(line.ReferenceText) != jp06LargeTextLength {
			t.Fatalf("JP06 large line %d stored text length = %d, want %d",
				i, len(line.ReferenceText), jp06LargeTextLength)
		}
	}
}

func jp06AssertLargeLinesMatched(t *testing.T, a *app, lines []paymentFileLine) {
	t.Helper()
	resp := journeyCall(t, a, "read JP06 unmatched bank lines", http.MethodGet,
		paymentsmodule.UnmatchedBankLinesPath, cast.LedgerMaker.Token, "")
	unmatched := journeyDecodeResponse[[]paymentsmodule.UnmatchedBankLine](t,
		"read JP06 unmatched bank lines", resp, http.StatusOK)
	largeEntries := make(map[string]bool, len(lines))
	for _, line := range lines {
		largeEntries[line.Reference] = true
	}
	for _, item := range unmatched {
		if largeEntries[item.EntryReference] {
			t.Fatalf("JP06 large line %s is unmatched: %+v", item.EntryReference, item)
		}
	}
	all := jp06Instructions(t, a, jp06StateAnswered)
	evidence := 0
	for _, instruction := range all {
		if instruction.Message == jp06PaymentCleared {
			evidence++
		}
	}
	if evidence != jp06TaxpayerCount+2 {
		t.Fatalf("JP06 answered evidence instructions = %d, want %d",
			evidence, jp06TaxpayerCount+2)
	}
}

func jp06AssertParityAfterLarge(t *testing.T, a *app, day, nextDay string) {
	t.Helper()
	main := jp06ParityCheck(t, a, day)
	if main.State != jp06ParityEqual || main.Difference != jp06Zero {
		t.Fatalf("JP06 parity after large statement for %s = %+v", day, main)
	}
	next := jp06ParityCheck(t, a, nextDay)
	if next.State != jp06ParityEqual || next.Difference != jp06Zero ||
		next.Payments.Count != 2 || next.Ledger.Count != 2 ||
		next.Payments.Sum != jp06LedgerNetNextSum || next.Ledger.Sum != jp06LedgerNetNextSum ||
		len(next.PaymentsOnly) != 0 || len(next.LedgerOnly) != 0 {
		t.Fatalf("JP06 parity after large statement for %s = %+v", nextDay, next)
	}
}

func jp06AssertOversizeRefused(t *testing.T, a *app) {
	t.Helper()
	statements := readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.bank_statement`)
	lines := readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.bank_statement_line`)
	oversized := bytes.Repeat([]byte("a"), int(jp06BankStatementLimit)+1)
	result := jp06UploadBankFile(t, a, oversized)
	journeyProblem(t, "JP06 oversize statement load", result, http.StatusRequestEntityTooLarge)
	// Guard check: the refused upload leaves no statement or line row behind.
	if got := readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.bank_statement`); got != statements {
		t.Fatalf("JP06 statements after oversize load = %d, want %d", got, statements)
	}
	if got := readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM accounting.bank_statement_line`); got != lines {
		t.Fatalf("JP06 statement lines after oversize load = %d, want %d", got, lines)
	}
}

func jp06AssertLedgerMatchesPayments(t *testing.T, a *app, world *jp06World) {
	t.Helper()
	totals, err := (accounting.ReceiptTotalsQuery{Store: a.accountingStore, Pack: a.pack}).
		ReceiptTotals(t.Context(), accounting.ReceiptRange{
			Source: paymentsmodule.Source, BankAccount: bankFileAccount,
			FromOn: world.day, ToOn: world.day,
		})
	if err != nil {
		t.Fatalf("JP06 ledger receipt totals: %v", err)
	}
	if totals.Received.Count != jp06TaxpayerCount || totals.Reversed.Count != 1 ||
		totals.Received.Sum != jp06MainReceivedSum || totals.Reversed.Sum != jp06MainReversedSum {
		t.Fatalf("JP06 ledger receipt totals = %+v", totals)
	}
	receipts, reversedReceipts := jp06AccountReceipts(t, a, world)
	if receipts != jp06TaxpayerCount || reversedReceipts != 1 {
		t.Fatalf("JP06 ledger account receipts = %d reversed %d", receipts, reversedReceipts)
	}
	payments := jp06Payments(t, a, jp06Instructions(t, a, ""), world.day)
	if len(payments) != totals.Received.Count {
		t.Fatalf("JP06 Payments = %d, ledger received = %d", len(payments), totals.Received.Count)
	}
	clearedMinor, reversedMinor, reversedCount := jp06PaymentTotals(t, a, payments)
	receivedMinor, reversedLedgerMinor := jp06LedgerMinor(t, a, totals)
	if reversedCount != totals.Reversed.Count ||
		clearedMinor+reversedMinor != receivedMinor ||
		reversedMinor != reversedLedgerMinor {
		t.Fatalf("JP06 ledger totals %s/%s (%d/%d) differ from Payments %d/%d",
			totals.Received.Sum, totals.Reversed.Sum, receivedMinor, reversedLedgerMinor,
			clearedMinor+reversedMinor, reversedMinor)
	}
}

func jp06AccountReceipts(t *testing.T, a *app, world *jp06World) (int, int) {
	t.Helper()
	total, reversed := 0, 0
	for _, account := range world.accounts {
		path := strings.Replace(accounting.AccountReceiptsPath, "{account}", account, 1)
		resp := journeyCall(t, a, "read JP06 ledger receipts", http.MethodGet, path,
			cast.LedgerMaker.Token, "")
		list := journeyDecodeResponse[[]accounting.ReceiptSummary](t,
			"read JP06 ledger receipts", resp, http.StatusOK)
		for _, receipt := range list {
			if receipt.ValueOn != world.day {
				continue
			}
			total++
			switch receipt.State {
			case jp06ReceiptStateReversed:
				reversed++
			case jp06ReceiptStateApplied:
			default:
				t.Fatalf("JP06 receipt %s state = %q", receipt.ReceiptReference, receipt.State)
			}
		}
	}
	return total, reversed
}

func jp06PaymentTotals(t *testing.T, a *app,
	payments []paymentsmodule.Payment,
) (int64, int64, int) {
	t.Helper()
	cleared, reversed := int64(0), int64(0)
	reversedCount := 0
	for _, payment := range payments {
		money, err := a.pack.Money(payment.Amount)
		if err != nil {
			t.Fatalf("JP06 parse payment amount %q: %v", payment.Amount, err)
		}
		if payment.State == paymentsmodule.PaymentStateReversed {
			reversed += money.MinorUnits()
			reversedCount++
		} else {
			cleared += money.MinorUnits()
		}
	}
	return cleared, reversed, reversedCount
}

func jp06LedgerMinor(t *testing.T, a *app,
	totals accounting.ReceiptTotals,
) (int64, int64) {
	t.Helper()
	received, err := a.pack.Money(totals.Received.Sum)
	if err != nil {
		t.Fatalf("JP06 parse ledger received total: %v", err)
	}
	reversed, err := a.pack.Money(totals.Reversed.Sum)
	if err != nil {
		t.Fatalf("JP06 parse ledger reversed total: %v", err)
	}
	return received.MinorUnits(), reversed.MinorUnits()
}
