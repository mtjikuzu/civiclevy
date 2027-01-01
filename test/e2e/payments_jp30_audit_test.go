package e2e

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

// assertAccessBoundaries is step 5: an agent without the refund action, an
// officer of another office and an anonymous reader each see less than T1.
func (j *jp30Journey) assertAccessBoundaries() {
	t := j.t
	t.Helper()
	agent := jp09RegisterIndividual(t, j.a, jp30AgentIndex, cast.Representative.Token)
	jp09AuthoriseAgent(t, j.a, &jp09Party{owner: j.party.owner, tin: j.party.tin}, agent)
	resp := j.send(jp30Request{
		Step: jp30StepClaim, Method: http.MethodPost, Path: j.claimsPath(), Token: cast.Representative.Token,
		Key: "jp30-agent", Body: map[string]any{"amount": jp30SecondAmount, "payout_account_reference": j.payout},
	})
	j.requireReason("agent without the refund action", resp, http.StatusForbidden, jp30ReasonMandate)
	list := strings.Replace(paymentsmodule.TaxpayerRefundClaimsPath, "{taxpayer_reference}", j.party.taxpayerRef, 1)
	own := journeyCall(t, j.a, jp30StepListClaims, http.MethodGet, list, cast.RefundOfficer.Token, "")
	journeyStatus(t, jp30StepListClaims, own, http.StatusOK)
	other := journeyCall(t, j.a, jp30StepListClaims, http.MethodGet, list, cast.RefundOfficerOther.Token, "")
	journeyProblemResponse(t, jp30StepListClaims, other, http.StatusNotFound)
}

// assertMakerIsNotApprover is step 6: the person who holds both refund roles
// records the outcome of a claim and is then refused the decision on it.
func (j *jp30Journey) assertMakerIsNotApprover() {
	t := j.t
	t.Helper()
	opened := journeyDecodeResponse[paymentsmodule.RefundClaim](t, jp30StepClaim,
		j.openClaim(j.party.owner, jp30SecondAmount, "jp30-claim-2"), http.StatusCreated)
	j.second = opened
	paymentFamilyDrain(t, j.a)
	j.recordOutcome(cast.RefundApprover.Token, opened.Reference)
	j.requireReason("dual role holder decides own outcome", j.decide(cast.RefundApprover.Token, opened.Reference),
		http.StatusForbidden, jp30ReasonMaker)
	if claim := j.readClaim(j.party.owner, opened.Reference); claim.State == "approved" ||
		claim.State == paymentsmodule.RefundClaimStateAwaitingFunding {
		t.Fatalf("second claim = %+v, want it still undecided", claim)
	}
}

// assertRoleSeparation is step 7: no role may manage payments and approve
// ledger requests, and the ledger's problem routes stay apart from Payments.
func (j *jp30Journey) assertRoleSeparation() {
	t := j.t
	t.Helper()
	j.assertSharedRolePackFails()
	reported := jp5ReportProblem(t, j.a, j.paymentRef,
		paymentsmodule.PaymentProblemClassDishonoured, paymentsmodule.PaymentProblemSourceTaxpayer)
	if reported.State != paymentsmodule.PaymentStateReturnReported {
		t.Fatalf("reported payment = %+v, want return_reported", reported)
	}
	paymentFamilyDrain(t, j.a)
	problem := jp5ProblemForReceipt(t, j.a, j.receipt)
	verify := journeyStepRequest(t, j.a, "payments officer verifies in ledger", http.MethodPost,
		jp5ProblemPath+problem.ProblemReference+jp5ProblemVerification, cast.PaymentsOfficer.Token,
		map[string]any{"revision": problem.Revision, "decision": "verify"})
	j.requireReason("payments officer verifies in ledger", verify, http.StatusForbidden, jp30ReasonRole)
	report := journeyStepRequest(t, j.a, "ledger officer reports as Payments", http.MethodPost,
		"/api/v1/payments/"+j.paymentRef+"/problem-reports", cast.LedgerMaker.Token,
		map[string]any{"class": paymentsmodule.PaymentProblemClassDishonoured,
			"source_party": paymentsmodule.PaymentProblemSourceTaxpayer})
	j.requireReason("ledger officer reports as Payments", report, http.StatusForbidden, jp30ReasonRole)
}

// assertSharedRolePackFails loads the reference pack with one role holding
// both the payments permission and a ledger approval permission.
func (j *jp30Journey) assertSharedRolePackFails() {
	t := j.t
	t.Helper()
	files := fstest.MapFS{}
	root := os.DirFS(jp30PackRoot)
	err := fs.WalkDir(root, "packs", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() {
			return walkErr
		}
		data, readErr := fs.ReadFile(root, name)
		files[name] = &fstest.MapFile{Data: data}
		return readErr
	})
	if err != nil {
		t.Fatalf("copy pack files: %v", err)
	}
	var pack map[string]any
	if err := json.Unmarshal(files[jp30PackFile].Data, &pack); err != nil {
		t.Fatalf("decode pack: %v", err)
	}
	grants, _ := pack["permissions"].(map[string]any)
	grants[jp30LedgerPermission] = append(grants[jp30LedgerPermission].([]any), jp30PaymentsRole)
	changed, err := json.Marshal(pack)
	if err != nil {
		t.Fatalf("encode pack: %v", err)
	}
	files[jp30PackFile] = &fstest.MapFile{Data: changed}
	_, err = countrypack.LoadWithFS(files, jp30PackFile, j.a.clock)
	for _, want := range []string{jp30PaymentsRole, jp30PaymentsPermission, jp30LedgerPermission} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("pack with a shared role = %v, want an error naming %s", err, want)
		}
	}
}

type jp30History struct {
	Actor    string
	Channel  string
	Action   string
	Metadata map[string]any
}

// claimHistory reads the history records of one target, oldest first.
func (j *jp30Journey) history(target string) []jp30History {
	t := j.t
	t.Helper()
	rows, err := j.a.store.Query(t.Context(), `SELECT actor, channel, action, metadata
		FROM history_record WHERE target = $1 ORDER BY id`, target)
	if err != nil {
		t.Fatalf("read history of %s: %v", target, err)
	}
	defer rows.Close()
	var out []jp30History
	for rows.Next() {
		var h jp30History
		var raw []byte
		if err := rows.Scan(&h.Actor, &h.Channel, &h.Action, &raw); err != nil {
			t.Fatalf("scan history: %v", err)
		}
		if err := json.Unmarshal(raw, &h.Metadata); err != nil {
			t.Fatalf("decode history metadata: %v", err)
		}
		out = append(out, h)
	}
	return out
}

func requireDigest(t *testing.T, h jp30History, key string) {
	t.Helper()
	value, _ := h.Metadata[key].(string)
	if len(value) != jp30DigestLength {
		t.Fatalf("history %s record has %s = %q, want a digest", h.Action, key, value)
	}
}

// assertHistoryRecords is step 8: each claim record names the actor,
// role, session and client address of the person, and carries a
// digest of the claim before and after. A record a job wrote names its job run
// and no session.
func (j *jp30Journey) assertHistoryRecords() {
	t := j.t
	t.Helper()
	people := 0
	for _, h := range j.history(j.claim.Reference) {
		if !strings.HasPrefix(h.Action, jp30ClaimActionPrefix) {
			continue
		}
		requireDigest(t, h, "before_sha256")
		requireDigest(t, h, "after_sha256")
		if h.Channel == jp30ChannelService {
			continue
		}
		people++
		for _, key := range []string{"role", "client_address", jp30KeySession} {
			if value, _ := h.Metadata[key].(string); h.Actor == "" || value == "" {
				t.Fatalf("history %s = %+v, want an actor and %s", h.Action, h, key)
			}
		}
		if h.Metadata[jp30KeySession] != jp30Session {
			t.Fatalf("history %s session = %v, want %s", h.Action, h.Metadata[jp30KeySession], jp30Session)
		}
	}
	if people != jp30PeopleRecords {
		t.Fatalf("claim history has %d records of people, want %d", people, jp30PeopleRecords)
	}
	j.assertJobRecord()
}

func (j *jp30Journey) assertJobRecord() {
	t := j.t
	t.Helper()
	for _, h := range j.history(j.paymentRef) {
		if h.Action != jp30ClearedAction {
			continue
		}
		run, _ := h.Metadata["job_run"].(string)
		if _, has := h.Metadata[jp30KeySession]; run == "" || has {
			t.Fatalf("job history record = %+v, want a job run and no session", h)
		}
		requireDigest(t, h, "before_sha256")
		requireDigest(t, h, "after_sha256")
		return
	}
	t.Fatalf("payment %s has no %s history record", j.paymentRef, jp30ClearedAction)
}

// assertLedgerCheck ends the journey: the Payments role holds no privilege on
// any table of the ledger's schema, nothing the ledger was told was refused,
// and the ledger agrees with Payments to the cent on the money that moved.
func (j *jp30Journey) assertLedgerCheck() {
	t := j.t
	t.Helper()
	granted := readJSONCount(t, j.a.accountingStore, `SELECT count(*) FROM pg_tables t, unnest(ARRAY[
			'SELECT','INSERT','UPDATE','DELETE','TRUNCATE','REFERENCES','TRIGGER']) p
		WHERE t.schemaname = 'accounting'
		  AND has_table_privilege($1, format('%I.%I', t.schemaname, t.tablename), p)`, jp30PaymentsDBRole)
	if granted != 0 {
		t.Fatalf("payments role holds %d privileges on tables of the ledger schema, want none", granted)
	}
	if refused := readJSONCount(t, j.a.accountingStore,
		`SELECT count(*) FROM accounting.instruction_refusal`); refused != 0 {
		t.Fatalf("ledger refused %d instructions, want none", refused)
	}
	payable := readJSONString(t, j.a.accountingStore, `SELECT amount_minor::text || ' ' || state
		FROM accounting.refund_payable WHERE refund_reference = $1`, j.claim.Reference)
	if payable != "25000 settled" {
		t.Fatalf("ledger payable for %s = %q, want 25000 settled like the %s paid claim", j.claim.Reference, payable, jp30ClaimAmount)
	}
	reservable, err := (accounting.ReservableCreditQuery{Store: j.a.accountingStore, Pack: j.a.pack}).
		ReservableCredit(t.Context(), j.vatAccount)
	if err != nil {
		t.Fatalf("published reservable credit query: %v", err)
	}
	row := j.refundableBalanceRow()
	second := j.readClaim(j.party.owner, j.second.Reference)
	for _, got := range []string{reservable.Reservable, row.RefundableNetCredit, second.ReservableCredit,
		second.RefundableNetCredit} {
		if got != jp30CreditLeft {
			t.Fatalf("credit left = %s, want %s from the ledger query, its balance row and the open claim %+v",
				got, jp30CreditLeft, second)
		}
	}
}
