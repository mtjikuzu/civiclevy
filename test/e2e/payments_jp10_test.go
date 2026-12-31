package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accountingcontract"
	"github.com/mtjikuzu/civiclevy/internal/approval"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	simaudit "github.com/mtjikuzu/civiclevy/internal/simulated/audit"
)

const (
	jp10BandFirstUntil    = "50000.00"
	jp10BandRestartUntil  = "10000.00"
	jp10Rationale         = "The reserved credit and supporting facts were checked."
	jp10RefundFamily      = "refund"
	jp10RefundClaimRoot   = "/api/v1/refund-claims/"
	jp10RefundApprover    = "refund_approver"
	jp10DecisionApprove   = "approve"
	jp10StateApproved     = "approved"
	jp10StatePending      = "pending_approval"
	jp10StateReserved     = "reserved"
	jp10StateSettled      = "settled_by_set_off"
	jp10StateAwaiting     = "awaiting_funding"
	jp10Zero              = "0.00"
	jp10SettlementOpen    = "open"
	jp10SettlementPaid    = "settled"
	jp10SettlementPart    = "part_settled"
	jp10RefT1             = "REF-JP10-T1"
	jp10RefT2             = "REF-JP10-T2"
	jp10RefT3             = "REF-JP10-T3"
	jp10RefT4             = "REF-JP10-T4"
	jp10RefT5             = "REF-JP10-T5"
	jp10T1VatAmount       = "20000.00"
	jp10T2Amount          = "5000.00"
	jp10T3Amount          = "60000.00"
	jp10ThousandAmount    = "1000.00"
	jp10T4Amount          = jp10ThousandAmount
	jp10T5Amount          = jp10ThousandAmount
	jp10T1DebtAmount      = "7500.00"
	jp10T1DisputeAmount   = jp10ThousandAmount
	jp10T2DebtAmount      = "6000.00"
	jp10T1Residual        = "12500.00"
	jp10T4Residual        = "700.00"
	jp10T4NewDebt         = "300.00"
	jp10CreditDueDay      = "2027-01-20"
	jp10CreditStart       = "2026-11-01"
	jp10CreditEnd         = "2026-12-01"
	jp10Year2025Start     = "2025-01-01"
	jp10Year2026Start     = "2026-01-01"
	jp10IncomeStart       = jp10Year2025Start
	jp10IncomeEnd         = jp10Year2026Start
	jp10T1DisputeStart    = jp10Year2026Start
	jp10T1DisputeEnd      = "2026-02-01"
	jp10T4OldStart        = "2017-01-01"
	jp10T4OldEnd          = "2018-01-01"
	jp10T4NewStart        = "2024-01-01"
	jp10T4NewEnd          = jp10Year2025Start
	jp10T5PayeStart       = jp10Year2025Start
	jp10T5PayeEnd         = jp10Year2026Start
	jp10T5IncomeStart     = "2025-07-01"
	jp10T5IncomeEnd       = jp10Year2026Start
	jp10DuePast           = "2026-11-30"
	jp10DueT1Dispute      = "2026-10-31"
	jp10DueT4Old          = "2019-12-15"
	jp10DueT4New          = "2025-12-15"
	jp10DueT5Paye         = "2026-06-15"
	jp10DueT5Income       = "2026-09-15"
	jp10DecisionRationale = "The approval level was verified."
)

type jp10Member struct {
	party         *a1sParty
	vat           *a1sRegistration
	income        *a1sRegistration
	paye          *a1sRegistration
	holder        string
	payout        string
	vatAccount    string
	incomeAccount string
	payeAccount   string
	index         int
}

type jp10MemberSpec struct {
	index        int
	organisation bool
	income       bool
	paye         bool
}

type jp10Journey struct {
	t *testing.T
	a *app

	eidDir string

	t1, t2, t3, t4, t5 *jp10Member

	t1DebtRef     string
	t1DisputeRef  string
	t2DebtRef     string
	t4OldDebtRef  string
	t4NewDebtRef  string
	t5PayeDebtRef string
}

type jp10Posting struct {
	registration *a1sRegistration
	label        string
	minor        int64
	dueDay       string
	periodStart  string
	periodEnd    string
}

type jp10Reservation struct {
	reference string
	account   string
	amount    string
}

type jp10Liability struct {
	LiabilityReference string `json:"liability_reference"`
	PeriodStart        string `json:"period_start"`
	PeriodEnd          string `json:"period_end"`
	Settlement         string `json:"settlement"`
	Open               string `json:"open"`
}

type jp10Pinned struct {
	Chain    []approval.Level `json:"chain"`
	Amount   string           `json:"amount"`
	Edition  string           `json:"edition"`
	Checksum string           `json:"checksum"`
}

// TestJP10ApproveByBandAndCompleteSetOff proves refund approval follows the
// amount band pinned when the review opened, refuses the maker and repeat
// votes, and records the ledger's set-offs and residual before funding. A
// later pack change does not move an open review, set-off skips disputed and
// time-barred debts, a zero residual needs no payout, and the oldest due
// ordering takes the debt due first across accounts.
func TestJP10ApproveByBandAndCompleteSetOff(t *testing.T) {
	t.Parallel()
	j := jp10Start(t)
	j.setup()
	j.recommendAndRefuse()
	j.restartWithChangedBand()
	j.approveT1AndCheckSetOff()
	j.approveT2FullySetOff()
	j.approveT3ByCommissioner()
	j.approveT4UnderLimitation()
	j.assertLedger()
	j.variantOldestDueFirst()
}

func jp10Start(t *testing.T) *jp10Journey {
	t.Helper()
	dir := t.TempDir()
	for index := 2; index <= 5; index++ {
		claims := jp10EIDClaims(index)
		writeEIDAssertion(t, dir, fmt.Sprintf("jp10-%d", index), claims)
	}
	adjust := jp10PackAdjust(jp10BandFirstUntil, false)
	a := startPaymentsAppWithEnv(t, "paymentsjp10", adjust, map[string]string{
		simaudit.ModeEnv: simaudit.ModeSimulated, "CIVICLEVY_EID_DIR": dir,
	})
	return &jp10Journey{t: t, a: a, eidDir: dir}
}

func jp10EIDClaims(index int) map[string]any {
	given := []string{"Nora", "Owen", "Pia", "Quinn", "Rosa"}[index-1]
	family := []string{"Alder", "Brook", "Cedar", "Dune", "Elm"}[index-1]
	claims := eidClaims(fmt.Sprintf("%09d", 900000000+index), given, family, "1990-01-01")
	claims["principal"] = "principal-applicant-1"
	return claims
}

func jp10PackAdjust(firstBandUntil string, oldestDueFirst bool) func(*countrypack.Pack) {
	return func(pack *countrypack.Pack) {
		until := firstBandUntil
		pack.Payments.Approvals["refund"] = countrypack.ApprovalSchedule{
			Bands: []countrypack.ApprovalBand{
				{From: "0", Until: &until, Chain: []approval.Level{
					{Role: paymentsmodule.RoleRefundApprover, Minimum: 1},
				}},
				{From: firstBandUntil, Chain: []approval.Level{
					{Role: paymentsmodule.RoleRefundApprover, Minimum: 1},
					{Role: castRoleCommissioner, Minimum: 1},
				}},
			},
		}
		pack.Accounting.SetOff.SkipStatuteBarred = true
		for tier, policy := range pack.Accounting.WriteOffs.Tiers {
			policy.StatuteBarYears = 5
			pack.Accounting.WriteOffs.Tiers[tier] = policy
		}
		if oldestDueFirst {
			pack.Accounting.SetOff.Order = "oldest_due_first"
		}
	}
}

func (j *jp10Journey) setup() {
	j.t1 = j.register(jp10MemberSpec{index: 1, organisation: true, income: true})
	j.t2 = j.register(jp10MemberSpec{index: 2})
	j.t3 = j.register(jp10MemberSpec{index: 3})
	j.t4 = j.register(jp10MemberSpec{index: 4})
	j.t5 = j.register(jp10MemberSpec{index: 5, income: true, paye: true})
	j.drainDelivery()
	for _, member := range []*jp10Member{j.t1, j.t2, j.t3, j.t4, j.t5} {
		member.vatAccount = member.vat.accountRef()
		if member.income != nil {
			member.incomeAccount = member.income.accountRef()
		}
		if member.paye != nil {
			member.payeAccount = member.paye.accountRef()
		}
		j.verifyPayout(member)
	}
	j.postCredits()
	j.reserveAndAdopt()
	j.postDebts()
	j.placeDisputeHold()
	j.locateDebts()
}

func (j *jp10Journey) register(spec jp10MemberSpec) *jp10Member {
	t := j.t
	t.Helper()
	if spec.organisation {
		profile := validOrganisationProfile()
		fx := registerTaxpayerWithVAT(t, j.a, registrationSetup{
			Kind: "organisation", Applicant: testTokenApplicant2, Profile: profile,
		})
		party := a1sNewParty(t, j.a, fx, testTokenApplicant2)
		member := &jp10Member{party: party, vat: party.vat, holder: "Example Holdings Ltd", index: spec.index}
		member.income = a1sActivateType(party, a1sIncomeTax, "income_annual")
		return member
	}
	profile, holder := jp10IndividualProfile(spec.index)
	fx := filingRegisterEIDTaxpayer(t, j.a, testTokenApplicant1,
		fmt.Sprintf("jp10-%d", spec.index), profile)
	fx.VAT = activateVAT(t, j.a, fx, testTokenApplicant1, testTokenCheckerA)
	party := a1sNewParty(t, j.a, fx, testTokenApplicant1)
	member := &jp10Member{party: party, vat: party.vat, holder: holder, index: spec.index}
	if spec.income {
		member.income = a1sActivateType(party, a1sIncomeTax, "income_annual")
	}
	if spec.paye {
		member.paye = a1sActivateType(party, a1sPaye, "paye_annual")
	}
	return member
}

func jp10IndividualProfile(index int) (map[string]any, string) {
	claims := jp10EIDClaims(index)
	profile := eidIndividualProfile(claims, map[string]any{
		"contact":        map[string]any{"email": fmt.Sprintf("jp10.%d@example.test", index)},
		"bank_reference": fmt.Sprintf("BANKU%07d", index),
		"addresses": []any{map[string]any{
			"use": "physical", "first_line": "3 North Road", "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		}},
	})
	return profile, claims["given_names"].(string) + " " + claims["family_name"].(string)
}

func (j *jp10Journey) verifyPayout(member *jp10Member) {
	t := j.t
	t.Helper()
	create := paymentsmodule.CreatePayoutAccountRequest{
		TaxpayerReference: member.party.taxpayerRef,
		AccountIdentifier: fmt.Sprintf("PAYOUTJP10%02d", member.index),
		HolderName:        member.holder,
		StepUpProof:       registration.DefaultOneTimeCode,
	}
	created := journeyStepRequest(t, j.a, "create payout account", http.MethodPost,
		paymentsmodule.PayoutAccountsPath, member.party.owner, create)
	account := journeyDecodeResponse[paymentsmodule.PayoutAccount](t, "create payout account", created, http.StatusCreated)
	path := paymentsmodule.PayoutAccountsPath + "/" + account.Reference + "/verification"
	letter := paymentsmodule.PayoutAccountVerificationRequest{
		Method: "bank_letter", EvidenceSHA256: strings.Repeat("a", 64),
	}
	recorded := journeyStepRequest(t, j.a, "record payout letter", http.MethodPost, path,
		cast.PaymentsOfficer.Token, letter)
	journeyStatus(t, "record payout letter", recorded, http.StatusOK)
	confirmed := letter
	confirmed.Decision = paymentsmodule.PayoutAccountStateVerified
	same := journeyStepRequest(t, j.a, "confirm own payout letter", http.MethodPost, path,
		cast.PaymentsOfficer.Token, confirmed)
	jp10RequireProblem(t, "confirm own payout letter", same, http.StatusForbidden,
		string(domain.ReasonMakerIsApprover), "")
	verified := journeyStepRequest(t, j.a, "confirm payout letter", http.MethodPost, path,
		cast.PaymentsOfficer2.Token, confirmed)
	account = journeyDecodeResponse[paymentsmodule.PayoutAccount](t, "confirm payout letter", verified, http.StatusOK)
	if account.State != paymentsmodule.PayoutAccountStateVerified {
		t.Fatalf("payout account state = %q, want verified", account.State)
	}
	member.payout = account.Reference
}

func (j *jp10Journey) postCredits() {
	j.post(jp10Posting{j.t1.vat, "t1-credit", -20000_00, jp10CreditDueDay, jp10CreditStart, jp10CreditEnd})
	j.post(jp10Posting{j.t2.vat, "t2-credit", -5000_00, jp10CreditDueDay, jp10CreditStart, jp10CreditEnd})
	j.post(jp10Posting{j.t3.vat, "t3-credit", -60000_00, jp10CreditDueDay, jp10CreditStart, jp10CreditEnd})
	j.post(jp10Posting{j.t4.vat, "t4-credit", -1000_00, jp10CreditDueDay, jp10CreditStart, jp10CreditEnd})
	j.post(jp10Posting{j.t5.vat, "t5-credit", -1000_00, jp10CreditDueDay, jp10CreditStart, jp10CreditEnd})
}

func (j *jp10Journey) post(posting jp10Posting) {
	j.t.Helper()
	payload := posting.registration.firstPosting(posting.label, posting.minor, posting.dueDay)
	payload["period_start"] = posting.periodStart
	payload["period_end"] = posting.periodEnd
	a1sApplyHandoff(j.t, j.a, payload)
}

func (j *jp10Journey) reserveAndAdopt() {
	t := j.t
	t.Helper()
	reservations := []jp10Reservation{
		{jp10RefT1, j.t1.vatAccount, jp10T1VatAmount},
		{jp10RefT2, j.t2.vatAccount, jp10T2Amount},
		{jp10RefT3, j.t3.vatAccount, jp10T3Amount},
		{jp10RefT4, j.t4.vatAccount, jp10T4Amount},
		{jp10RefT5, j.t5.vatAccount, jp10T5Amount},
	}
	for _, reservation := range reservations {
		sendPaymentsMessage(t, j.a, "jp10-reserve-"+reservation.reference,
			paymentMessage("refund_reservation_requested", map[string]any{
				"refund_reference":  reservation.reference,
				"account_reference": reservation.account,
				"amount":            reservation.amount,
			}))
	}
	j.drainDelivery()
	for _, reservation := range reservations {
		ledger := refundLedger(t, j.a, reservation.reference)
		if ledger.Reservation == nil || ledger.Reservation.State != "active" ||
			ledger.Reservation.Amount != reservation.amount {
			t.Fatalf("ledger reservation %s = %+v, want active %s", reservation.reference, ledger, reservation.amount)
		}
	}
	takeover := journeyCall(t, j.a, "refund family takeover", http.MethodPost,
		paymentsmodule.SenderFamiliesPath+"/"+jp10RefundFamily+"/takeover",
		cast.PaymentsOfficer.Token, "")
	family := journeyDecodeResponse[paymentsmodule.SenderFamily](t, "refund family takeover", takeover, http.StatusOK)
	if family.Family != jp10RefundFamily || family.State != paymentsmodule.SenderFamilyStateReal {
		t.Fatalf("refund family = %+v, want real", family)
	}
	for _, reservation := range reservations {
		adoptPath := paymentsmodule.SenderFamiliesPath + "/" + jp10RefundFamily + "/adoptions"
		adopted := journeyStepRequest(t, j.a, "adopt reserved refund", http.MethodPost,
			adoptPath, cast.PaymentsOfficer.Token,
			paymentsmodule.SenderFamilyAdoptionRequest{Reference: reservation.reference})
		adoption := journeyDecodeResponse[paymentsmodule.SenderFamilyAdoption](t, "adopt reserved refund", adopted, http.StatusCreated)
		if adoption.Reference != reservation.reference || adoption.Family != jp10RefundFamily {
			t.Fatalf("refund adoption = %+v, want %s", adoption, reservation.reference)
		}
		claim := j.readClaim(reservation.reference)
		if claim.State != jp10StateReserved || claim.Amount != reservation.amount {
			t.Fatalf("adopted claim = %+v, want reserved %s", claim, reservation.amount)
		}
	}
}

func (j *jp10Journey) postDebts() {
	j.post(jp10Posting{j.t1.income, "t1-income", 7500_00, jp10DuePast, jp10IncomeStart, jp10IncomeEnd})
	j.post(jp10Posting{j.t1.income, "t1-dispute", 1000_00, jp10DueT1Dispute, jp10T1DisputeStart, jp10T1DisputeEnd})
	j.post(jp10Posting{j.t2.vat, "t2-debt", 6000_00, jp10DuePast, jp10IncomeStart, jp10IncomeEnd})
	j.post(jp10Posting{j.t4.vat, "t4-old", 400_00, jp10DueT4Old, jp10T4OldStart, jp10T4OldEnd})
	j.post(jp10Posting{j.t4.vat, "t4-new", 300_00, jp10DueT4New, jp10T4NewStart, jp10T4NewEnd})
	j.post(jp10Posting{j.t5.paye, "t5-paye", 1500_00, jp10DueT5Paye, jp10T5PayeStart, jp10T5PayeEnd})
	j.post(jp10Posting{j.t5.income, "t5-income", 1500_00, jp10DueT5Income, jp10T5IncomeStart, jp10T5IncomeEnd})
}

func (j *jp10Journey) placeDisputeHold() {
	t := j.t
	t.Helper()
	liability := j.findLiability(j.t1.incomeAccount, jp10T1DisputeStart, jp10T1DisputeEnd)
	j.t1DisputeRef = liability.LiabilityReference
	placed := journeyStepRequest(t, j.a, "place dispute hold", http.MethodPost, simaudit.Path,
		cast.Service.Token, map[string]any{
			"message":             "dispute_hold_placed",
			"hold_reference":      "JP10-DISPUTE-1",
			"liability_reference": liability.LiabilityReference,
			"amount":              jp10T1DisputeAmount,
			"effective_at":        testInstant.Format(time.RFC3339),
		})
	journeyStatus(t, "place dispute hold", placed, http.StatusCreated)
	j.drainDelivery()
}

func (j *jp10Journey) locateDebts() {
	j.t1DebtRef = j.findLiability(j.t1.incomeAccount, jp10IncomeStart, jp10IncomeEnd).LiabilityReference
	j.t2DebtRef = j.findLiability(j.t2.vatAccount, jp10IncomeStart, jp10IncomeEnd).LiabilityReference
	j.t4OldDebtRef = j.findLiability(j.t4.vatAccount, jp10T4OldStart, jp10T4OldEnd).LiabilityReference
	j.t4NewDebtRef = j.findLiability(j.t4.vatAccount, jp10T4NewStart, jp10T4NewEnd).LiabilityReference
	j.t5PayeDebtRef = j.findLiability(j.t5.payeAccount, jp10T5PayeStart, jp10T5PayeEnd).LiabilityReference
}

func (j *jp10Journey) findLiability(account, periodStart, periodEnd string) jp10Liability {
	t := j.t
	t.Helper()
	path := strings.Replace("/api/v1/taxpayer-accounts/{account}/liabilities", "{account}", account, 1)
	resp := journeyCall(t, j.a, "read account liabilities", http.MethodGet, path,
		cast.LedgerMaker.Token, "")
	items := journeyDecodeResponse[[]jp10Liability](t, "read account liabilities", resp, http.StatusOK)
	for _, item := range items {
		if item.PeriodStart == periodStart && item.PeriodEnd == periodEnd {
			return item
		}
	}
	t.Fatalf("no liability %s..%s on %s: %+v", periodStart, periodEnd, account, items)
	return jp10Liability{}
}

func (j *jp10Journey) recommendAndRefuse() {
	t := j.t
	t.Helper()
	recommended := j.recommend(jp10RefT1)
	if recommended.State != jp10StatePending || recommended.NextRole != jp10RefundApprover ||
		recommended.Remaining != 1 {
		t.Fatalf("recommended T1 claim = %+v, want pending approval by %s", recommended, jp10RefundApprover)
	}
	pin := j.pinnedApproval(jp10RefT1)
	if len(pin.Chain) != 1 || pin.Chain[0].Role != jp10RefundApprover || pin.Chain[0].Minimum != 1 ||
		pin.Amount != jp10T1VatAmount || pin.Edition != j.a.pack.Edition ||
		pin.Checksum != j.a.pack.Checksum() {
		t.Fatalf("pinned approval = %+v, want first band with pack edition", pin)
	}

	maker := j.decisionResponse("maker approves", jp10RefT1, cast.RefundOfficer.Token,
		map[string]any{"decision": jp10DecisionApprove, "rationale": jp10DecisionRationale}, "")
	jp10RequireProblem(t, "maker approves", maker, http.StatusForbidden,
		string(domain.ReasonMakerIsApprover), "")

	missing := j.decisionResponse("decision without rationale", jp10RefT1, cast.RefundApprover.Token,
		map[string]any{"decision": jp10DecisionApprove}, "")
	jp10RequireProblem(t, "decision without rationale", missing, http.StatusUnprocessableEntity,
		"rationale_required", "/rationale")

	unknown := j.decisionResponse("unknown decision", jp10RefT1, cast.RefundApprover.Token,
		map[string]any{"decision": "defer", "rationale": jp10DecisionRationale}, "")
	jp10RequireProblem(t, "unknown decision", unknown, http.StatusUnprocessableEntity,
		"decision_unknown", "/decision")

	wrongRole := j.decisionResponse("payments officer votes", jp10RefT1, cast.PaymentsOfficer.Token,
		map[string]any{"decision": jp10DecisionApprove, "rationale": jp10DecisionRationale}, "")
	jp10RequireProblem(t, "payments officer votes", wrongRole, http.StatusForbidden,
		string(domain.ReasonRoleNotInBand), "")

	j.guardMakerVote(jp10RefT1)
}

func (j *jp10Journey) guardMakerVote(reference string) {
	t := j.t
	t.Helper()
	var approvalID int64
	var maker string
	err := j.a.services.PaymentsStore.QueryRow(t.Context(),
		`SELECT id, maker FROM payments.approval WHERE target_kind='refund' AND target_reference=$1`,
		reference).Scan(&approvalID, &maker)
	if err != nil {
		t.Fatalf("read approval for guard check: %v", err)
	}
	_, err = j.a.services.PaymentsStore.Exec(t.Context(),
		`INSERT INTO payments.refund_claim_decision
			(claim_reference, approval_id, actor, role, decision, rationale, decided_at)
		 VALUES ($1, $2, $3, $4, $5, 'direct maker vote', $6)`,
		reference, approvalID, maker, jp10RefundApprover, jp10DecisionApprove, j.a.clock.Now())
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" || !strings.Contains(pgErr.Message, "maker") {
		t.Fatalf("direct maker vote error = %v, want check_violation naming the maker", err)
	}
}

// pinnedApproval reads the stored review pin, which has no HTTP read route.
func (j *jp10Journey) pinnedApproval(reference string) jp10Pinned {
	t := j.t
	t.Helper()
	var raw []byte
	err := j.a.services.PaymentsStore.QueryRow(t.Context(),
		`SELECT pinned_schedule FROM payments.approval
		 WHERE target_kind='refund' AND target_reference=$1`, reference).Scan(&raw)
	if err != nil {
		t.Fatalf("read pinned approval: %v", err)
	}
	var pin jp10Pinned
	if err := json.Unmarshal(raw, &pin); err != nil {
		t.Fatalf("decode pinned approval: %v", err)
	}
	return pin
}

func (j *jp10Journey) restartWithChangedBand() {
	t := j.t
	t.Helper()
	oldEdition, oldChecksum := j.a.pack.Edition, j.a.pack.Checksum()
	j.a = restartApp(t, j.a, withRestartPack(jp10PackAdjust(jp10BandRestartUntil, false)))
	if j.a.pack.Checksum() == oldChecksum {
		t.Fatal("restarted pack did not change the approval bands")
	}
	pin := j.pinnedApproval(jp10RefT1)
	if pin.Edition != oldEdition || pin.Checksum != oldChecksum {
		t.Fatalf("restart changed pinned approval %+v, want %s/%s", pin, oldEdition, oldChecksum)
	}
}

func (j *jp10Journey) approveT1AndCheckSetOff() {
	t := j.t
	t.Helper()
	body := map[string]any{"decision": jp10DecisionApprove, "rationale": jp10DecisionRationale}
	first := j.decisionResponse("approve T1", jp10RefT1, cast.RefundApprover.Token, body, "jp10-t1-approve")
	claim := journeyDecodeResponse[paymentsmodule.RefundClaim](t, "approve T1", first, http.StatusOK)
	if claim.State != jp10StateApproved || claim.Amount != jp10T1VatAmount {
		t.Fatalf("approved T1 claim = %+v, want approved %s", claim, jp10T1VatAmount)
	}
	replay := j.decisionResponse("replay T1 vote", jp10RefT1, cast.RefundApprover.Token, body, "jp10-t1-approve")
	if replay.Status != http.StatusOK || string(replay.Body) != string(first.Body) {
		t.Fatalf("replayed vote = %d %s, want one vote response %s", replay.Status, replay.Body, first.Body)
	}
	j.assertRefundApprovedSent(jp10RefT1)

	j.drainDelivery()
	settled := j.readClaim(jp10RefT1)
	if settled.State != jp10StateAwaiting || settled.NetResidual != jp10T1Residual ||
		settled.VoucherNumber == "" || len(settled.SetOffs) != 1 ||
		settled.SetOffs[0].LiabilityReference != j.t1DebtRef ||
		settled.SetOffs[0].Amount != jp10T1DebtAmount {
		t.Fatalf("T1 claim after refund_ready = %+v", settled)
	}
	j.assertSetOffsSum(settled, jp10T1VatAmount)
	notice := j.setOffNotice(jp10RefT1)
	if notice.ClaimReference != jp10RefT1 || len(notice.SetOffs) != 1 ||
		notice.SetOffs[0] != settled.SetOffs[0] || notice.NetResidual != settled.NetResidual ||
		notice.VoucherNumber != settled.VoucherNumber || notice.Interest != jp10Zero {
		t.Fatalf("refund_set_off_notified = %+v, want one line matching the claim", notice)
	}

	j.redeliverRefundReady(jp10RefT1)
	j.drainDelivery()
	again := j.readClaim(jp10RefT1)
	if again.Revision != settled.Revision || again.State != settled.State ||
		again.NetResidual != settled.NetResidual || len(again.SetOffs) != 1 ||
		again.SetOffs[0] != settled.SetOffs[0] {
		t.Fatalf("T1 claim after refund_ready redelivery = %+v, want unchanged %+v", again, settled)
	}
}

func (j *jp10Journey) approveT2FullySetOff() {
	t := j.t
	t.Helper()
	recommended := j.recommend(jp10RefT2)
	if recommended.State != jp10StatePending || recommended.NextRole != jp10RefundApprover {
		t.Fatalf("recommended T2 claim = %+v", recommended)
	}
	approved := j.decision(jp10RefT2, cast.RefundApprover.Token,
		map[string]any{"decision": jp10DecisionApprove, "rationale": jp10DecisionRationale})
	if approved.State != jp10StateApproved {
		t.Fatalf("approved T2 claim = %+v", approved)
	}
	j.drainDelivery()
	settled := j.readClaim(jp10RefT2)
	if settled.State != jp10StateSettled || settled.NetResidual != jp10Zero ||
		settled.VoucherNumber == "" || len(settled.SetOffs) != 1 ||
		settled.SetOffs[0].LiabilityReference != j.t2DebtRef ||
		settled.SetOffs[0].Amount != jp10T2Amount {
		t.Fatalf("T2 claim after full set-off = %+v", settled)
	}
	j.assertSetOffsSum(settled, jp10T2Amount)
	ledger := refundLedger(t, j.a, jp10RefT2)
	if ledger.Payable != nil || len(ledger.SetOffs) != 1 ||
		ledger.SetOffs[0].Amount != jp10T2Amount {
		t.Fatalf("T2 ledger after full set-off = %+v", ledger)
	}
	batch := journeyStepRequest(t, j.a, "prepare payout batch for T2", http.MethodPost,
		paymentsmodule.PayoutBatchesPath, cast.TreasuryOfficer.Token,
		paymentsmodule.PayoutBatchRequest{Claims: []string{jp10RefT2}})
	jp10RequireProblem(t, "prepare payout batch for T2", batch, http.StatusUnprocessableEntity,
		string(domain.ReasonClaimNotQueued), "/claims/0")
}

func (j *jp10Journey) approveT3ByCommissioner() {
	t := j.t
	t.Helper()
	recommended := j.recommend(jp10RefT3)
	if recommended.State != jp10StatePending || recommended.NextRole != jp10RefundApprover ||
		recommended.Remaining != 1 {
		t.Fatalf("recommended T3 claim = %+v, want first level", recommended)
	}
	first := j.decision(jp10RefT3, cast.RefundApprover.Token,
		map[string]any{"decision": jp10DecisionApprove, "rationale": jp10DecisionRationale})
	if first.State != jp10StatePending || first.NextRole != castRoleCommissioner || first.Remaining != 1 {
		t.Fatalf("T3 after first vote = %+v, want commissioner second level", first)
	}
	repeat := j.decisionResponse("repeat T3 vote", jp10RefT3, cast.RefundApprover.Token,
		map[string]any{"decision": jp10DecisionApprove, "rationale": jp10DecisionRationale},
		"jp10-t3-repeat")
	jp10RequireProblem(t, "repeat T3 vote", repeat, http.StatusConflict,
		string(domain.ReasonAlreadyVoted), "")
	final := j.decision(jp10RefT3, cast.Commissioner.Token,
		map[string]any{"decision": jp10DecisionApprove, "rationale": jp10DecisionRationale})
	if final.State != jp10StateApproved {
		t.Fatalf("T3 after commissioner approval = %+v, want approved", final)
	}
	j.drainDelivery()
	settled := j.readClaim(jp10RefT3)
	if settled.State != jp10StateAwaiting || settled.NetResidual != jp10T3Amount ||
		len(settled.SetOffs) != 0 || settled.VoucherNumber == "" {
		t.Fatalf("T3 claim after set-off = %+v, want whole residual", settled)
	}
}

func (j *jp10Journey) approveT4UnderLimitation() {
	t := j.t
	t.Helper()
	recommended := j.recommend(jp10RefT4)
	if recommended.State != jp10StatePending || recommended.NextRole != jp10RefundApprover {
		t.Fatalf("recommended T4 claim = %+v", recommended)
	}
	approved := j.decision(jp10RefT4, cast.RefundApprover.Token,
		map[string]any{"decision": jp10DecisionApprove, "rationale": jp10DecisionRationale})
	if approved.State != jp10StateApproved {
		t.Fatalf("approved T4 claim = %+v", approved)
	}
	j.drainDelivery()
	settled := j.readClaim(jp10RefT4)
	if settled.State != jp10StateAwaiting || settled.NetResidual != jp10T4Residual ||
		len(settled.SetOffs) != 1 ||
		settled.SetOffs[0].LiabilityReference != j.t4NewDebtRef ||
		settled.SetOffs[0].Amount != jp10T4NewDebt {
		t.Fatalf("T4 claim after limitation set-off = %+v", settled)
	}
	j.assertSetOffsSum(settled, jp10T4Amount)
	ledger := refundLedger(t, j.a, jp10RefT4)
	if ledger.Payable == nil || ledger.Payable.Amount != jp10T4Residual ||
		len(ledger.SetOffs) != 1 || ledger.SetOffs[0].LiabilityReference != j.t4NewDebtRef {
		t.Fatalf("T4 ledger after limitation set-off = %+v", ledger)
	}
	old := j.readLiability(j.t4OldDebtRef)
	if old.Settlement != jp10SettlementOpen || old.Open != "400.00" {
		t.Fatalf("statute-barred T4 debt = %+v, want still open", old)
	}
	newer := j.readLiability(j.t4NewDebtRef)
	if newer.Settlement != jp10SettlementPaid || newer.Open != jp10Zero {
		t.Fatalf("newer T4 debt = %+v, want settled", newer)
	}
}

func (j *jp10Journey) assertLedger() {
	t := j.t
	t.Helper()
	claim := j.readClaim(jp10RefT1)
	ledger := refundLedger(t, j.a, jp10RefT1)
	if ledger.Reservation == nil || ledger.Reservation.State != "consumed" ||
		ledger.Reservation.Amount != jp10T1VatAmount {
		t.Fatalf("T1 ledger reservation = %+v", ledger.Reservation)
	}
	if ledger.Payable == nil || ledger.Payable.Amount != jp10T1Residual ||
		ledger.Payable.Interest != jp10Zero || ledger.Payable.State != "raised" {
		t.Fatalf("T1 ledger payable = %+v, want %s raised", ledger.Payable, jp10T1Residual)
	}
	if len(ledger.SetOffs) != 1 || ledger.SetOffs[0].LiabilityReference != j.t1DebtRef ||
		ledger.SetOffs[0].TaxType != a1sIncomeTax || ledger.SetOffs[0].Amount != jp10T1DebtAmount {
		t.Fatalf("T1 ledger set-offs = %+v, want one income tax line", ledger.SetOffs)
	}
	if ledger.VoucherNumber != claim.VoucherNumber {
		t.Fatalf("T1 ledger voucher = %q, claim voucher = %q", ledger.VoucherNumber, claim.VoucherNumber)
	}
	j.assertSetOffsSum(claim, jp10T1VatAmount)

	income := j.readLiability(j.t1DebtRef)
	if income.Settlement != jp10SettlementPaid || income.Open != jp10Zero {
		t.Fatalf("T1 income tax liability = %+v, want settled", income)
	}
	disputed := j.readLiability(j.t1DisputeRef)
	if disputed.Settlement != jp10SettlementOpen || disputed.Open != jp10T1DisputeAmount {
		t.Fatalf("T1 disputed income tax liability = %+v, want open", disputed)
	}
	balance := j.balance(j.t1.party.taxpayerRef)
	account := jp10BalanceAccount(t, balance, a1sVAT)
	if account.Kind != a1sKindNone || account.Amount != jp10Zero ||
		account.AvailableCredit != jp10Zero || account.ReservedCredit != jp10Zero {
		t.Fatalf("T1 VAT credit account = %+v, want zero credit", account)
	}
}

func (j *jp10Journey) variantOldestDueFirst() {
	t := j.t
	t.Helper()
	j.a = restartApp(t, j.a, withRestartPack(jp10PackAdjust(jp10BandRestartUntil, true)))
	recommended := j.recommend(jp10RefT5)
	if recommended.State != jp10StatePending || recommended.NextRole != jp10RefundApprover {
		t.Fatalf("recommended T5 claim = %+v", recommended)
	}
	approved := j.decision(jp10RefT5, cast.RefundApprover.Token,
		map[string]any{"decision": jp10DecisionApprove, "rationale": jp10DecisionRationale})
	if approved.State != jp10StateApproved {
		t.Fatalf("approved T5 claim = %+v", approved)
	}
	j.drainDelivery()
	settled := j.readClaim(jp10RefT5)
	if settled.State != jp10StateSettled || settled.NetResidual != jp10Zero ||
		len(settled.SetOffs) != 1 || settled.SetOffs[0].LiabilityReference != j.t5PayeDebtRef ||
		settled.SetOffs[0].Amount != jp10T5Amount {
		t.Fatalf("T5 claim under oldest_due_first = %+v", settled)
	}
	ledger := refundLedger(t, j.a, jp10RefT5)
	if len(ledger.SetOffs) != 1 || ledger.SetOffs[0].TaxType != a1sPaye ||
		ledger.SetOffs[0].LiabilityReference != j.t5PayeDebtRef {
		t.Fatalf("T5 ledger set-offs = %+v, want older paye debt", ledger.SetOffs)
	}
	older := j.readLiability(j.t5PayeDebtRef)
	if older.Settlement != jp10SettlementPart || older.Open != "500.00" {
		t.Fatalf("older T5 paye debt = %+v, want part settled", older)
	}
	newer := j.findLiability(j.t5.incomeAccount, jp10T5IncomeStart, jp10T5IncomeEnd)
	if newer.Settlement != jp10SettlementOpen || newer.Open != "1500.00" {
		t.Fatalf("newer T5 income debt = %+v, want untouched open", newer)
	}
}

func (j *jp10Journey) recommend(reference string) paymentsmodule.RefundClaim {
	t := j.t
	t.Helper()
	path := jp10RefundClaimRoot + reference + "/recommendation"
	resp := journeyStepRequest(t, j.a, "recommend "+reference, http.MethodPost, path,
		cast.RefundOfficer.Token, map[string]any{"rationale": jp10Rationale})
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "recommend "+reference, resp, http.StatusOK)
}

func (j *jp10Journey) decision(reference, token string, body map[string]any) paymentsmodule.RefundClaim {
	t := j.t
	t.Helper()
	resp := j.decisionResponse("decide "+reference, reference, token, body, "")
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "decide "+reference, resp, http.StatusOK)
}

func (j *jp10Journey) decisionResponse(step, reference, token string, body map[string]any,
	key string,
) httpResult {
	t := j.t
	t.Helper()
	path := jp10RefundClaimRoot + reference + "/decision"
	raw := journeyBody(t, step, body)
	resp, err := j.a.do(t.Context(), http.MethodPost, path, token, raw, key)
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	return resp
}

func (j *jp10Journey) readClaim(reference string) paymentsmodule.RefundClaim {
	t := j.t
	t.Helper()
	resp := journeyCall(t, j.a, "read claim "+reference, http.MethodGet,
		jp10RefundClaimRoot+reference, cast.RefundOfficer.Token, "")
	return journeyDecodeResponse[paymentsmodule.RefundClaim](t, "read claim "+reference, resp, http.StatusOK)
}

func (j *jp10Journey) readLiability(reference string) jp10Liability {
	t := j.t
	t.Helper()
	path := strings.Replace(accounting.LiabilityPath, "{liability}", reference, 1)
	resp := journeyCall(t, j.a, "read liability "+reference, http.MethodGet, path,
		cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[jp10Liability](t, "read liability "+reference, resp, http.StatusOK)
}

func (j *jp10Journey) balance(taxpayer string) accounting.ConsolidatedBalance {
	t := j.t
	t.Helper()
	path := strings.Replace(accounting.AccountBalancePath, "{taxpayer_reference}", taxpayer, 1)
	resp := journeyCall(t, j.a, "read taxpayer balance", http.MethodGet, path,
		cast.LedgerMaker.Token, "")
	return journeyDecodeResponse[accounting.ConsolidatedBalance](t, "read taxpayer balance", resp, http.StatusOK)
}

func jp10BalanceAccount(t *testing.T, balance accounting.ConsolidatedBalance,
	taxType string,
) accounting.BalanceSnapshot {
	t.Helper()
	for _, account := range balance.Accounts {
		if account.TaxType == taxType {
			return account
		}
	}
	t.Fatalf("balance has no %s account: %+v", taxType, balance.Accounts)
	return accounting.BalanceSnapshot{}
}

func (j *jp10Journey) assertRefundApprovedSent(reference string) {
	t := j.t
	t.Helper()
	path := paymentsmodule.InstructionsPath + "?state=sent"
	resp := journeyCall(t, j.a, "read sent payment instructions", http.MethodGet, path,
		cast.PaymentsOfficer.Token, "")
	items := journeyDecodeResponse[[]paymentsmodule.Instruction](t, "read sent payment instructions", resp, http.StatusOK)
	for _, item := range items {
		if item.Message == "refund_approved" && item.Reference == reference {
			return
		}
	}
	t.Fatalf("no sent refund_approved instruction for %s: %+v", reference, items)
}

// setOffNotice decodes the committed notice event; no HTTP route exposes its
// payload directly.
func (j *jp10Journey) setOffNotice(reference string) paymentsmodule.RefundSetOffNotified {
	t := j.t
	t.Helper()
	var raw []byte
	err := j.a.services.PaymentsStore.QueryRow(t.Context(),
		`SELECT data FROM payments.outbox WHERE event_type=$1 AND subject=$2`,
		paymentsmodule.RefundSetOffNotifiedType, reference).Scan(&raw)
	if err != nil {
		t.Fatalf("read refund_set_off_notified for %s: %v", reference, err)
	}
	var notice paymentsmodule.RefundSetOffNotified
	if err := json.Unmarshal(raw, &notice); err != nil {
		t.Fatalf("decode refund_set_off_notified: %v", err)
	}
	return notice
}

// drainDelivery steps production delivery until quiet. Transient retries from
// unrelated registration projections may be scheduled for a later minute.
func (j *jp10Journey) drainDelivery() {
	t := j.t
	t.Helper()
	for range 20 {
		result, err := j.a.services.DispatchPass(t.Context())
		if err != nil {
			t.Fatalf("payments delivery pass: %v", err)
		}
		if result.DeadLettered != 0 {
			t.Fatalf("payments delivery dead-lettered %d events", result.DeadLettered)
		}
		if result.Acknowledged == 0 {
			return
		}
	}
	t.Fatal("payments delivery did not become quiet")
}

func (j *jp10Journey) redeliverRefundReady(reference string) {
	t := j.t
	t.Helper()
	eventID := readJSONString(t, j.a.accountingStore,
		`SELECT event_id FROM accounting.outbox WHERE event_type=$1 AND subject=$2`,
		accountingcontract.EventType(paymentsmodule.RefundReadyAction), reference)
	redeliverOutboxEvent(t, j.a, j.a.accountingStore, "accounting.event_delivery", eventID)
}

func (j *jp10Journey) assertSetOffsSum(claim paymentsmodule.RefundClaim, amount string) {
	t := j.t
	t.Helper()
	total, err := j.a.pack.Money(claim.NetResidual)
	if err != nil {
		t.Fatalf("parse residual %q: %v", claim.NetResidual, err)
	}
	minor := total.MinorUnits()
	for _, line := range claim.SetOffs {
		value, err := j.a.pack.Money(line.Amount)
		if err != nil {
			t.Fatalf("parse set-off %q: %v", line.Amount, err)
		}
		minor += value.MinorUnits()
	}
	want, err := j.a.pack.Money(amount)
	if err != nil || minor != want.MinorUnits() {
		t.Fatalf("set-offs plus residual = %d minor, claim amount %s (%d)", minor, amount, want.MinorUnits())
	}
}

func jp10RequireProblem(t *testing.T, step string, resp httpResult, wantStatus int,
	reason, pointer string,
) {
	t.Helper()
	problem := journeyProblemResponse(t, step, resp, wantStatus)
	for _, issue := range problem.Errors {
		if issue.Reason == reason && (pointer == "" || issue.Pointer == pointer) {
			return
		}
	}
	t.Fatalf("%s: errors = %+v, want reason %q pointer %q", step, problem.Errors, reason, pointer)
}
