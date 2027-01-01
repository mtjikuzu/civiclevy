package e2e

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	jp15Label            = "paymentsjp15"
	jp15T1Amount         = "250.00"
	jp15T2Amount         = "4.00"
	jp15T3Amount         = "300.00"
	jp15Zero             = "0.00"
	jp15T1Credit         = int64(-25000)
	jp15T2Credit         = int64(-400)
	jp15T3Credit         = int64(-30000)
	jp15VAT              = "vat"
	jp15IntakeAssessment = "assessment"
	jp15NoticeFamily     = "payout_account_required"
	jp15ClaimAlreadyOpen = "claim_already_open"
	jp15JobRunning       = "job_running"
	jp15PointerAccount   = "/account"
	jp15ManualAmount     = "100.00"
	jp15ManualKey        = "jp15-manual-claim"
	jp15JobKind          = paymentsmodule.JobAssessmentRefunds
	jp15EIDDirEnv        = "CIVICLEVY_EID_DIR"
	jp15StepListClaims   = "list refund claims"
	jp15StepReadClaim    = "read refund claim"
	jp15StepReadJob      = "read payment job"
	jp15StepReadBalance  = "account balance"
	jp15StepReadCredits  = "account credits"
	jp15StepReadPayouts  = "list payout accounts"
	jp15StateStopped     = "stopped"
	jp15StateFinished    = "finished"
	jp15StateVerifying   = "verifying"
	jp15IntakeSQL        = `SELECT intake FROM payments.refund_claim WHERE reference=$1`
	jp15ReservedHistory  = `SELECT count(*) FROM core.history_record
		WHERE target=$1 AND action='refund_claim_reserved'`
	jp15NoticeSQL = `SELECT count(*), COALESCE(min(body), '')
		FROM owner_notice WHERE family=$1 AND event_id=$2
		  AND channel='portal' AND state='delivered'`
)

type jp15Party struct {
	*a1sParty
	account string
}

type jp15Fixture struct {
	a  *app
	t1 jp15Party
	t2 jp15Party
	t3 jp15Party
}

// TestJP15AssessedCreditBecomesClaimByItself proves that in assessment mode
// the daily job opens the claim for an assessed credit, carries a small one
// forward, asks an owner without a payout account for one, and can be run
// twice, stopped, resumed or raced without duplicating work.
func TestJP15AssessedCreditBecomesClaimByItself(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a := startRealPayments(t, jp15Label, jp15Adjust, map[string]string{jp15EIDDirEnv: dir})
	f := jp15Setup(t, a, dir)
	f.stepJobRun(t)
	f.stepRefusal(t)
	f.stepReplay(t)
	f.stepResume(t)
	f.stepRace(t)
	f.assertLedger(t)
	finishMoneyJourney(t, a)
}

func jp15Adjust(pack *countrypack.Pack) {
	policy := pack.Payments.Refunds.TaxTypes[jp15VAT]
	policy.IntakeMode = countrypack.RefundIntakeAssessment
	pack.Payments.Refunds.TaxTypes[jp15VAT] = policy
}

func jp15Setup(t *testing.T, a *app, eidDir string) *jp15Fixture {
	t.Helper()
	f := &jp15Fixture{a: a}
	f.t1 = jp15RegisterOrganisation(t, a)
	recordClosurePayoutBy(t, a, f.t1.taxpayerRef, "PAYOUT000001",
		paymentsmodule.PayoutAccountStateVerified, f.t1.owner)
	f.t2 = jp15RegisterEID(t, a, eidDir, jp15EIDParty{
		handle: "jp15-t2", owner: cast.Representative.Token,
		claims: eidClaims("000000002", "Grace", "Hopper", "1985-05-05"),
		label:  "jp15-t2",
	})
	recordClosurePayoutBy(t, a, f.t2.taxpayerRef, "PAYOUT000002",
		paymentsmodule.PayoutAccountStateVerified, f.t2.owner)
	claims := eidClaims("000000003", "Alan", "Turing", "1982-06-23")
	claims["principal"] = "principal-applicant-1"
	f.t3 = jp15RegisterEID(t, a, eidDir, jp15EIDParty{
		handle: "jp15-t3", owner: cast.Taxpayer.Token, claims: claims,
		label: "jp15-t3",
	})
	drainPaymentsDelivery(t, a)
	clk := newFilingClock(t, a)
	clk.toDay(epFiledDay)
	fileVATCredit(t, f.t1.a1sParty, "jp15-t1", jp15T1Credit)
	fileVATCredit(t, f.t2.a1sParty, "jp15-t2", jp15T2Credit)
	fileVATCredit(t, f.t3.a1sParty, "jp15-t3", jp15T3Credit)
	clk.atLocal(epDueDay, "09:00:00")
	return f
}

func fileVATCredit(t *testing.T, p *a1sParty, key string, minor int64) {
	t.Helper()
	fields := journeyBody(t, key, map[string]string{
		"box_01_std_sales": "1000.00", "box_02_output_vat": "100.00",
		"box_03_input_vat": epZero, "box_04_import_vat": jp20Money(10000 - minor), "box_05_net_tax_due": "-" + jp20Money(-minor),
	})
	fileVAT(t, p, fields, key)
}

func jp15RegisterOrganisation(t *testing.T, a *app) jp15Party {
	t.Helper()
	fx := registerTaxpayerWithVAT(t, a, registrationSetup{
		Kind: "organisation", Applicant: cast.Taxpayer.Token,
	})
	party := a1sNewParty(t, a, fx, cast.Taxpayer.Token)
	activateSuspensionJourneyType(t, a, fx, "income_tax", false)
	drainPaymentsDelivery(t, a)
	return jp15Party{a1sParty: party, account: party.vat.accountRef()}
}

type jp15EIDParty struct {
	handle string
	owner  string
	claims map[string]any
	label  string
}

func jp15RegisterEID(t *testing.T, a *app, dir string, spec jp15EIDParty) jp15Party {
	t.Helper()
	writeEIDAssertion(t, dir, spec.handle, spec.claims)
	profile := eidIndividualProfile(spec.claims, map[string]any{
		"contact":        map[string]any{"email": spec.label + "@example.test", "phone": "+12345679"},
		"bank_reference": "BANKU000000" + spec.label[len(spec.label)-1:],
		"addresses": []any{map[string]any{
			"use": "physical", "first_line": "2 Other Road", "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		}},
	})
	fx := filingRegisterEIDTaxpayer(t, a, spec.owner, spec.handle, profile)
	fx.VAT = activateVAT(t, a, fx, spec.owner, testTokenCheckerA)
	party := a1sNewParty(t, a, fx, spec.owner)
	drainPaymentsDelivery(t, a)
	return jp15Party{a1sParty: party, account: party.vat.accountRef()}
}

func (f *jp15Fixture) runJob(t *testing.T) {
	t.Helper()
	if err := f.a.services.AssessmentRefunds.RunDaily(t.Context(), "jp15-daily"); err != nil {
		t.Fatalf("run assessment refunds: %v", err)
	}
	drainPaymentsDelivery(t, f.a)
}

func (f *jp15Fixture) stepJobRun(t *testing.T) {
	t.Helper()
	f.runJob(t)
	t1Claims := f.claims(t, f.t1)
	if len(t1Claims) != 1 {
		t.Fatalf("T1 claims = %+v, want one claim", t1Claims)
	}
	claim := t1Claims[0]
	if claim.Amount != jp15T1Amount || claim.AccountReference != f.t1.account ||
		claim.State != jp15StateVerifying || claim.PayoutAccountReference == "" {
		t.Fatalf("T1 claim = %+v, want the %s assessment claim reserved and verifying", claim, jp15T1Amount)
	}
	if intake := readJSONString(t, f.a.services.PaymentsStore, jp15IntakeSQL, claim.Reference); intake != jp15IntakeAssessment {
		t.Fatalf("T1 claim intake = %q, want %s", intake, jp15IntakeAssessment)
	}
	if got := readJSONCount(t, f.a.services.PaymentsStore, jp15ReservedHistory, claim.Reference); got != 1 {
		t.Fatalf("T1 reserved history rows = %d, want 1", got)
	}
	full := f.readClaim(t, f.t1, claim.Reference)
	if full.State != jp15StateVerifying || full.Amount != jp15T1Amount {
		t.Fatalf("T1 claim read = %+v, want %s verifying", full, jp15T1Amount)
	}
	jp15AssertCarriedForward(t, f, f.t2, jp15T2Amount)
	t3Claims := f.claims(t, f.t3)
	if len(t3Claims) != 0 {
		t.Fatalf("T3 claims = %+v, want none", t3Claims)
	}
	jp15AssertNotice(t, f.a, f.t3.account)
	jp15AssertReserved(t, f.a, claim.Reference, f.t1, jp15T1Amount)
}

func jp15AssertCarriedForward(t *testing.T, f *jp15Fixture, p jp15Party, want string) {
	t.Helper()
	claims := f.claims(t, p)
	if len(claims) != 1 || claims[0].State != "carried_forward" ||
		claims[0].Amount != want || claims[0].AccountReference != p.account {
		t.Fatalf("carried forward claims = %+v, want one %s carried_forward", claims, want)
	}
	if intake := readJSONString(t, f.a.services.PaymentsStore, jp15IntakeSQL, claims[0].Reference); intake != jp15IntakeAssessment {
		t.Fatalf("carried forward intake = %q, want %s", intake, jp15IntakeAssessment)
	}
}

func jp15AssertNotice(t *testing.T, a *app, account string) {
	t.Helper()
	var count int64
	var body string
	eventID := jp15NoticeFamily + ":" + account
	if err := a.store.QueryRow(t.Context(), jp15NoticeSQL, jp15NoticeFamily, eventID).Scan(&count, &body); err != nil {
		t.Fatalf("read payout account notice: %v", err)
	}
	if count != 1 || !strings.Contains(body, account) || !strings.Contains(body, "payout account") {
		t.Fatalf("payout account notices = %d body %q, want one naming %s", count, body, account)
	}
}

func jp15AssertReserved(t *testing.T, a *app, claim string, p jp15Party, amount string) {
	t.Helper()
	ledger := refundLedger(t, a, claim)
	if ledger.RefundReference != claim || ledger.TaxpayerReference != p.taxpayerRef ||
		ledger.AccountReference != p.account || ledger.Reservation == nil ||
		ledger.Reservation.State != "active" || ledger.Reservation.Amount != amount ||
		ledger.Payable != nil {
		t.Fatalf("refund ledger = %+v, want active reservation of %s", ledger, amount)
	}
}

func (f *jp15Fixture) stepRefusal(t *testing.T) {
	t.Helper()
	payout := jp15PayoutRef(t, f.a, f.t1)
	path := strings.Replace(paymentsmodule.RefundClaimsPath, "{account}", f.t1.account, 1)
	body := journeyBody(t, "manual refund claim", map[string]any{
		"amount": jp15ManualAmount, "payout_account_reference": payout,
	})
	resp, err := f.a.do(t.Context(), http.MethodPost, path, f.t1.owner, body, jp15ManualKey)
	if err != nil {
		t.Fatalf("manual refund claim: %v", err)
	}
	journeyConflict(t, "manual refund claim", resp, jp15PointerAccount, jp15ClaimAlreadyOpen)
}

func jp15PayoutRef(t *testing.T, a *app, p jp15Party) string {
	t.Helper()
	path := strings.Replace(paymentsmodule.TaxpayerPayoutAccountsPath, "{taxpayer_reference}", p.taxpayerRef, 1)
	accounts := journeyDecodeResponse[[]paymentsmodule.PayoutAccount](t, jp15StepReadPayouts,
		journeyCall(t, a, jp15StepReadPayouts, http.MethodGet, path, p.owner, ""), http.StatusOK)
	for _, account := range accounts {
		if account.State == paymentsmodule.PayoutAccountStateVerified {
			return account.Reference
		}
	}
	t.Fatalf("verified payout accounts = %+v, want one", accounts)
	return ""
}

func (f *jp15Fixture) stepReplay(t *testing.T) {
	t.Helper()
	before := f.claimsSnapshot(t)
	f.runJob(t)
	if after := f.claimsSnapshot(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("second run changed claims: before=%+v after=%+v", before, after)
	}
	jp15AssertNotice(t, f.a, f.t3.account)
	t1Claim := f.claims(t, f.t1)[0]
	jp15AssertReserved(t, f.a, t1Claim.Reference, f.t1, jp15T1Amount)
}

func (f *jp15Fixture) claimsSnapshot(t *testing.T) [3][]paymentsmodule.RefundClaimSummary {
	t.Helper()
	return [3][]paymentsmodule.RefundClaimSummary{
		f.claims(t, f.t1), f.claims(t, f.t2), f.claims(t, f.t3),
	}
}

func (f *jp15Fixture) claims(t *testing.T, p jp15Party) []paymentsmodule.RefundClaimSummary {
	t.Helper()
	path := strings.Replace(paymentsmodule.TaxpayerRefundClaimsPath, "{taxpayer_reference}", p.taxpayerRef, 1)
	resp := journeyCall(t, f.a, jp15StepListClaims, http.MethodGet, path, p.owner, "")
	return journeyDecodeResponse[[]paymentsmodule.RefundClaimSummary](t, jp15StepListClaims, resp, http.StatusOK)
}

func (f *jp15Fixture) readClaim(t *testing.T, p jp15Party, ref string) paymentsmodule.RefundClaim {
	t.Helper()
	path := strings.Replace(paymentsmodule.RefundClaimPath, "{claim}", ref, 1)
	resp := journeyCall(t, f.a, jp15StepReadClaim, http.MethodGet, path, p.owner, "")
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp15StepReadClaim, resp, http.StatusOK)
}

func (f *jp15Fixture) stepResume(t *testing.T) {
	t.Helper()
	first, second := f.reservableAccounts(t)
	before := f.claimsSnapshot(t)
	worker := jp15NewWorker(t, f.a)
	run := jp15StartRun(t, worker, f.a)
	if err := worker.Run(t.Context(), jp15JobKind, run.ID,
		jp15StopAfterFirst(jp15AssessmentItem(t, f.a))); !errors.Is(err, paymentsmodule.ErrStopJob) {
		t.Fatalf("limited run error = %v, want stopped after first checkpoint", err)
	}
	jp15AssertRun(t, f.a, run.ID, jp15RunWant{
		state: jp15StateStopped, checkpoint: first, processed: 1, cutoff: run.Cutoff,
	})
	resumer := jp15NewWorker(t, f.a)
	if err := resumer.Run(t.Context(), jp15JobKind, run.ID,
		jp15AssessmentItem(t, f.a)); err != nil {
		t.Fatalf("resume assessment run: %v", err)
	}
	jp15AssertRun(t, f.a, run.ID, jp15RunWant{
		state: jp15StateFinished, checkpoint: second, processed: 2,
		cutoff: run.Cutoff, finished: true,
	})
	if after := f.claimsSnapshot(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("resumed run changed claims: before=%+v after=%+v", before, after)
	}
	jp15AssertNotice(t, f.a, f.t3.account)
}

func jp15StartRun(t *testing.T, worker *paymentsmodule.JobWorker, a *app) paymentsmodule.JobRun {
	t.Helper()
	run, err := worker.Start(t.Context(), jp15JobKind, a.clock.Now().UTC())
	if err != nil {
		t.Fatalf("start assessment run: %v", err)
	}
	return run
}

func jp15AssessmentItem(t *testing.T, a *app) paymentsmodule.JobItem {
	t.Helper()
	item, err := a.services.AssessmentRefunds.Item()
	if err != nil || item == nil {
		t.Fatalf("assessment item = %v, %v; want one item", item, err)
	}
	return item
}

func (f *jp15Fixture) reservableAccounts(t *testing.T) (string, string) {
	t.Helper()
	query := accounting.ReservableAccountsQuery{Store: f.a.accountingStore, Pack: f.a.pack}
	page, err := query.ReservableAccounts(t.Context(), "", 50)
	if err != nil || len(page.Accounts) != 2 {
		t.Fatalf("reservable accounts = %+v, %v; want T2 and T3", page, err)
	}
	first, second := page.Accounts[0].AccountReference, page.Accounts[1].AccountReference
	if first == second || (first != f.t2.account && first != f.t3.account) ||
		(second != f.t2.account && second != f.t3.account) {
		t.Fatalf("reservable accounts = %s, %s; want T2 %s and T3 %s", first, second, f.t2.account, f.t3.account)
	}
	return first, second
}

func jp15NewWorker(t *testing.T, a *app) *paymentsmodule.JobWorker {
	t.Helper()
	worker, err := paymentsmodule.NewJobWorker(t.Context(), a.services.PaymentsStore, a.clock)
	if err != nil {
		t.Fatalf("new payments job worker: %v", err)
	}
	return worker
}

func jp15StopAfterFirst(item paymentsmodule.JobItem) paymentsmodule.JobItem {
	return func(ctx context.Context, tx pgx.Tx, run paymentsmodule.JobRun) (string, error) {
		if run.Processed >= 1 {
			return "", paymentsmodule.ErrStopJob
		}
		return item(ctx, tx, run)
	}
}

func jp15ReadRun(t *testing.T, a *app, id int64) paymentsmodule.JobRun {
	t.Helper()
	path := paymentsmodule.JobsPath + "/" + strconv.FormatInt(id, 10)
	resp := journeyCall(t, a, jp15StepReadJob, http.MethodGet, path, cast.PaymentsOfficer.Token, "")
	return journeyDecodeResponse[paymentsmodule.JobRun](t, jp15StepReadJob, resp, http.StatusOK)
}

func (f *jp15Fixture) stepRace(t *testing.T) {
	t.Helper()
	_, second := f.reservableAccounts(t)
	before := f.claimsSnapshot(t)
	worker := jp15NewWorker(t, f.a)
	run := jp15StartRun(t, worker, f.a)
	entered, release := make(chan struct{}), make(chan struct{})
	item := jp15AssessmentItem(t, f.a)
	blocked := func(ctx context.Context, tx pgx.Tx, current paymentsmodule.JobRun) (string, error) {
		select {
		case <-release:
		default:
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
		}
		return item(ctx, tx, current)
	}
	errs := make(chan error, 1)
	go func() { errs <- worker.Run(t.Context(), jp15JobKind, run.ID, blocked) }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first runner did not claim the assessment window")
	}
	other := jp15NewWorker(t, f.a)
	jp15RequireJobRunning(t, other.Run(t.Context(), jp15JobKind, run.ID,
		jp15AssessmentItem(t, f.a)))
	_, startErr := other.Start(t.Context(), jp15JobKind, run.Cutoff)
	jp15RequireJobRunning(t, startErr)
	close(release)
	if err := <-errs; err != nil {
		t.Fatalf("first runner finished with %v", err)
	}
	jp15AssertRun(t, f.a, run.ID, jp15RunWant{
		state: jp15StateFinished, checkpoint: second, processed: 2,
		cutoff: run.Cutoff, finished: true,
	})
	if after := f.claimsSnapshot(t); !reflect.DeepEqual(after, before) {
		t.Fatalf("raced run changed claims: before=%+v after=%+v", before, after)
	}
}

type jp15RunWant struct {
	state      string
	checkpoint string
	processed  int64
	cutoff     time.Time
	finished   bool
}

func jp15AssertRun(t *testing.T, a *app, id int64, want jp15RunWant) {
	t.Helper()
	run := jp15ReadRun(t, a, id)
	if run.Kind != jp15JobKind || run.State != want.state || run.Processed != want.processed ||
		run.Failed != 0 || run.Checkpoint != want.checkpoint ||
		!run.Cutoff.Equal(want.cutoff) || (run.FinishedAt != nil) != want.finished {
		t.Fatalf("job run = %+v, want %+v", run, want)
	}
}

func jp15RequireJobRunning(t *testing.T, err error) {
	t.Helper()
	fields, ok := api.ConflictFields(err)
	if !ok || api.Status(err) != http.StatusConflict || len(fields) == 0 ||
		fields[0].Reason != jp15JobRunning {
		t.Fatalf("runner claim error = %v (%+v), want 409 %s", err, fields, jp15JobRunning)
	}
}

func (f *jp15Fixture) assertLedger(t *testing.T) {
	t.Helper()
	t1Claims := f.claims(t, f.t1)
	jp15AssertReserved(t, f.a, t1Claims[0].Reference, f.t1, jp15T1Amount)
	t2Claims := f.claims(t, f.t2)
	_, err := (accounting.RefundLedgerQuery{Store: f.a.accountingStore, Pack: f.a.pack}).
		RefundLedger(t.Context(), t2Claims[0].Reference)
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("carried forward ledger lookup = %v, want not found", err)
	}
	jp15AssertBalance(t, f.a, f.t1, jp15T1Amount, jp15Zero)
	jp15AssertBalance(t, f.a, f.t2, jp15Zero, jp15T2Amount)
	jp15AssertBalance(t, f.a, f.t3, jp15Zero, jp15T3Amount)
	jp15AssertCreditUnchanged(t, f.a, f.t2, jp15T2Amount)
	jp15AssertCreditUnchanged(t, f.a, f.t3, jp15T3Amount)
	jp15AssertNotice(t, f.a, f.t3.account)
}

func jp15AssertBalance(t *testing.T, a *app, p jp15Party, reserved, available string) {
	t.Helper()
	path := strings.Replace(accounting.AccountBalancePath, "{taxpayer_reference}", p.taxpayerRef, 1)
	balance := journeyDecodeResponse[accounting.ConsolidatedBalance](t, jp15StepReadBalance,
		journeyCall(t, a, jp15StepReadBalance, http.MethodGet, path, cast.LedgerMaker.Token, ""),
		http.StatusOK)
	for _, account := range balance.Accounts {
		if account.Reference != p.account {
			continue
		}
		if account.ReservedCredit != reserved || account.AvailableCredit != available {
			t.Fatalf("account %s balance reserved=%s available=%s, want %s and %s",
				p.account, account.ReservedCredit, account.AvailableCredit, reserved, available)
		}
		return
	}
	t.Fatalf("balance answer names no account %s: %+v", p.account, balance.Accounts)
}

func jp15AssertCreditUnchanged(t *testing.T, a *app, p jp15Party, amount string) {
	t.Helper()
	path := strings.Replace(accounting.AccountCreditsPath, "{account}", p.account, 1)
	credits := journeyDecodeResponse[[]accounting.CreditSummary](t, jp15StepReadCredits,
		journeyCall(t, a, jp15StepReadCredits, http.MethodGet, path, cast.LedgerMaker.Token, ""),
		http.StatusOK)
	if len(credits) != 1 || credits[0].Granted != amount ||
		credits[0].Spent != jp15Zero || credits[0].Unspent != amount {
		t.Fatalf("account %s credits = %+v, want one unchanged %s credit", p.account, credits, amount)
	}
}
