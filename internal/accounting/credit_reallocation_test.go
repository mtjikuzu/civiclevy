package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	reallocationRoute        = "/api/v1/taxpayer-accounts/"
	reallocationSuffix       = "/credit-reallocations"
	firstReallocationVoucher = "26CJ000001"
	reallocationAmount       = "500.00"
	februaryStart            = "2026-02-01"
	marchStart               = "2026-03-01"
	aprilStart               = "2026-04-01"
	targetDue                = "2026-02-25"
)

func creditReallocationSetup(t *testing.T) (requestFixture, assessmentFixture) {
	t.Helper()
	return creditReallocationSetupWith(t, func(*countrypack.Pack) {})
}

func creditReallocationSetupWith(t *testing.T, configure func(*countrypack.Pack)) (requestFixture, assessmentFixture) {
	t.Helper()
	p := assessmentFixture{Fixtures: acctest.New(t)}
	configure(p.Pack)
	p.setupAssessment(t, p.Clock)
	if _, err := p.store.Exec(t.Context(),
		`INSERT INTO registration_view VALUES ($1,'vat',$2,'A','active','active',1)`, p.Registration, p.Taxpayer); err != nil {
		t.Fatal(err)
	}
	s := NewRequests(p.store, p.Pack, p.Clock)
	h, err := s.OfficerHandler()
	if err != nil {
		t.Fatal(err)
	}
	return requestFixture{service: s, handler: h, maker: checker("maker", officer)}, p
}

func accountByRegistration(t *testing.T, p assessmentFixture, registration string) (string, int64) {
	t.Helper()
	var reference string
	var id int64
	err := p.store.QueryRow(t.Context(), `SELECT account_reference,id FROM taxpayer_account
		WHERE registration_reference=$1 AND tax_type='vat' AND currency=$2`, registration, p.Pack.Currency).Scan(&reference, &id)
	if err != nil {
		t.Fatal(err)
	}
	return reference, id
}

func reallocationRouteFor(account string) string {
	return reallocationRoute + account + reallocationSuffix
}

func saveReallocation(t *testing.T, f requestFixture, route string, body any) Request {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	var draft Request
	raw := f.call(t, f.maker, route, string(data), 200, "")
	if err := json.Unmarshal([]byte(raw), &draft); err != nil || draft.State != draftState || draft.Kind != creditReallocationKind || draft.Taxpayer != "TP-000001" || draft.VoucherNumber != "" {
		t.Fatal(raw)
	}
	return draft
}

func completeReallocation(t *testing.T, f requestFixture, path, voucher string) {
	t.Helper()
	f.submitVoucher(t, path, revOne, voucher)
	f.call(t, f.maker, path+decisionPath, approveTwo, 403, "maker_is_approver")
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveTwo, 200, "")
}

func (f assessmentFixture) targetDebt(t *testing.T, registration, ref, start, end string, minor int64) {
	t.Helper()
	payload := f.Handoff(ref, minor)
	payload["registration_reference"] = registration
	payload["period_start"], payload["period_end"] = start, end
	payload["due_date"], payload["statutory_due_date"] = targetDue, targetDue
	f.post(t, payload)
}

func TestCreditReallocationMovesCreditToTargetPeriod(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	ctx := t.Context()
	p.post(t, p.Handoff("SOURCE-CREDIT", -80000))
	p.targetDebt(t, p.Registration, "TARGET-DEBT", februaryStart, marchStart, 50000)
	account, _ := accountByRegistration(t, p, p.Registration)
	route := reallocationRouteFor(account)
	body := acctest.Payload{"amount": reallocationAmount, "target_period_start": februaryStart, "target_period_end": marchStart}
	f.key = "reallocate-draft"
	draft := saveReallocation(t, f, route, body)
	if replay := saveReallocation(t, f, route, body); replay.Reference != draft.Reference || draft.Amount != reallocationAmount {
		t.Fatal(replay)
	}
	f.key = ""
	path := RequestsPath + draft.Reference
	completeReallocation(t, f, path, firstReallocationVoucher)
	f.assertRequest(t, f.maker, path, completedState, 4, reallocationAmount)

	var sourceCredit, targetCredit, sourceAccount, targetAccount int64
	var sourceSpent, targetGranted, targetSpent int64
	var targetSwept bool
	var targetStart, targetEnd string
	err := p.store.QueryRow(ctx, `SELECT source.id,target.id,source.account_id,target.account_id,
		source_balance.spent_minor,target_balance.granted_minor,target_balance.spent_minor,
		target.swept,to_char(target.period_start,'YYYY-MM-DD'),to_char(target.period_end,'YYYY-MM-DD')
		FROM credit source JOIN credit_balance source_balance ON source_balance.credit_id=source.id
		JOIN credit target ON target.origin='reallocation' AND target.origin_reference=$2
		JOIN credit_balance target_balance ON target_balance.credit_id=target.id
		WHERE source.account_id=$1 AND source.origin='assessment'`, mustAccountID(t, p, p.Registration), draft.Reference).
		Scan(&sourceCredit, &targetCredit, &sourceAccount, &targetAccount, &sourceSpent, &targetGranted, &targetSpent,
			&targetSwept, &targetStart, &targetEnd)
	if err != nil || sourceSpent != 50000 || targetGranted != 50000 || targetSpent != 50000 ||
		!targetSwept || targetStart != februaryStart || targetEnd != marchStart {
		t.Fatalf("credit movement = %v %v %v %v %v %v %v %v %v %v %v", sourceCredit, sourceSpent, targetCredit,
			targetGranted, targetSpent, targetSwept, targetStart, targetEnd, sourceAccount, targetAccount, err)
	}
	var ok bool
	err = p.store.QueryRow(ctx, `SELECT l.settlement='settled' AND b.debit_minor=50000 AND b.credit_minor=50000
		AND EXISTS (SELECT FROM ledger_entry e JOIN ledger_line d ON d.entry_id=e.id
			WHERE e.kind='reallocation' AND e.business_reference=$3 AND e.source=$4
			AND d.side='debit' AND d.ledger_account='2100' AND d.amount_minor=50000 AND d.credit_id=$1)
		AND EXISTS (SELECT FROM ledger_entry e JOIN ledger_line c ON c.entry_id=e.id
			WHERE e.kind='reallocation' AND e.business_reference=$3
			AND c.side='credit' AND c.ledger_account='2100' AND c.amount_minor=50000 AND c.credit_id=$2)
		AND (SELECT voucher_number FROM ledger_journal WHERE id=(SELECT journal_id FROM ledger_entry WHERE business_reference=$3))= $5
		FROM liability l JOIN liability_balance b ON b.liability_id=l.id
		WHERE l.account_id=$6 AND l.period_start='2026-02-01' AND l.period_end='2026-03-01' AND b.component='TAXLB'`,
		sourceCredit, targetCredit, draft.Reference, accountingSource, firstReallocationVoucher, sourceAccount).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("reallocation lines, settlement and target debt = %t, %v", ok, err)
	}
	var sourceRemaining, targetAvailable int64
	err = p.store.QueryRow(ctx, `SELECT source.available_minor,target.available_minor
		FROM credit_balance source JOIN credit_balance target ON target.credit_id=$2 WHERE source.credit_id=$1`,
		sourceCredit, targetCredit).Scan(&sourceRemaining, &targetAvailable)
	if err != nil || sourceRemaining != 30000 || targetAvailable != 0 {
		t.Fatalf("remaining credit = %d, target %d, %v", sourceRemaining, targetAvailable, err)
	}
}

func mustAccountID(t *testing.T, p assessmentFixture, registration string) int64 {
	t.Helper()
	var id int64
	if err := p.store.QueryRow(t.Context(), `SELECT id FROM taxpayer_account
		WHERE registration_reference=$1 AND tax_type='vat' AND currency=$2`, registration, p.Pack.Currency).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestCreditReallocationSubmissionRefusals(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	ctx := t.Context()
	p.post(t, p.Handoff("SOURCE-CREDIT", -80000))
	account, accountID := accountByRegistration(t, p, p.Registration)
	route := reallocationRouteFor(account)
	otherRegistration := "CLREG-OTHER-TAXPAYER"
	otherPayload := p.Handoff("OTHER-DEBT", 100)
	otherPayload["registration_reference"] = otherRegistration
	otherPayload["taxpayer_reference"] = "TP-OTHER"
	p.post(t, otherPayload)
	other, _ := accountByRegistration(t, p, otherRegistration)
	cases := []struct {
		name, body, reason, pointer string
	}{
		{"amount exceeds unspent credit", `{"amount":"800.01"}`, insufficientReason, amountPointer},
		{"invalid amount", `{"amount":"0"}`, string(domain.CodeInvalid), amountPointer},
		{"scale invalid", `{"amount":"1.001"}`, string(domain.CodeInvalid), amountPointer},
		{"unknown target account", `{"amount":"1.00","target_account":"ACC-999"}`, string(domain.CodeInvalid), targetAccountPointer},
		{"target belongs to another taxpayer", `{"amount":"1.00","target_account":"` + other + `"}`, targetOtherTaxpayerReason, targetAccountPointer},
		{"half target period", `{"amount":"1.00","target_period_start":"` + februaryStart + `"}`, string(domain.CodeInvalid), targetPeriodEndPointer},
		{"bad target period day", `{"amount":"1.00","target_period_start":"2026-02-30","target_period_end":"` + marchStart + `"}`, string(domain.CodeInvalid), targetPeriodStartPointer},
		{"bad target period end", `{"amount":"1.00","target_period_start":"` + februaryStart + `","target_period_end":"2026-02-30"}`, string(domain.CodeInvalid), targetPeriodEndPointer},
		{"target period out of order", `{"amount":"1.00","target_period_start":"` + marchStart + `","target_period_end":"` + marchStart + `"}`, string(domain.CodeInvalid), targetPeriodEndPointer},
	}
	for _, tc := range cases {
		draft := saveReallocation(t, f, route, json.RawMessage(tc.body))
		path := RequestsPath + draft.Reference
		got := f.call(t, f.maker, path+submitPath, revOne, 422, tc.reason)
		if !strings.Contains(got, `"pointer":"`+tc.pointer+`"`) {
			t.Fatalf("%s: %s", tc.name, got)
		}
	}
	reserved := saveReallocation(t, f, route, json.RawMessage(`{"amount":"`+reallocationAmount+`"}`))
	var creditID int64
	if err := p.store.QueryRow(ctx, `SELECT id FROM credit WHERE account_id=$1 AND origin='assessment'`, accountID).Scan(&creditID); err != nil {
		t.Fatal(err)
	}
	err := p.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := CreditReservations{Clock: p.Clock, Actor: testPayments}.Reserve(ctx, tx, creditID, "refund", "REF-1", 40000)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	f.call(t, f.maker, RequestsPath+reserved.Reference+submitPath, revOne, 409, "credit_reserved")
	f.call(t, auth.Principal{}, route, `{}`, 401, "")
	if err := f.service.applyReallocation(t.Context(), MovementInstruction{}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("reallocation without payload = %v", err)
	}
}

func TestCreditReallocationStaysOnTargetAccountAndSweepSkipsIt(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	ctx := t.Context()
	p.post(t, p.Handoff("SOURCE-CREDIT", -80000))
	p.post(t, p.Handoff("SOURCE-DEBT", 10000))
	const targetRegistration = "CLREG-TARGET"
	p.targetDebt(t, targetRegistration, "FEB-DEBT", februaryStart, marchStart, 20000)
	p.targetDebt(t, targetRegistration, "MAR-DEBT", marchStart, aprilStart, 10000)
	account, sourceAccountID := accountByRegistration(t, p, p.Registration)
	target, targetAccountID := accountByRegistration(t, p, targetRegistration)
	draft := saveReallocation(t, f, reallocationRouteFor(account), acctest.Payload{
		"amount": reallocationAmount, "target_account": target,
		"target_period_start": februaryStart, "target_period_end": marchStart,
	})
	completeReallocation(t, f, RequestsPath+draft.Reference, firstReallocationVoucher)

	var targetCredit, targetGranted, targetSpent, targetAvailable int64
	err := p.store.QueryRow(ctx, `SELECT c.id,b.granted_minor,b.spent_minor,b.available_minor
		FROM credit c JOIN credit_balance b ON b.credit_id=c.id
		WHERE c.account_id=$1 AND c.origin='reallocation' AND c.origin_reference=$2`,
		targetAccountID, draft.Reference).Scan(&targetCredit, &targetGranted, &targetSpent, &targetAvailable)
	if err != nil || targetGranted != 50000 || targetSpent != 20000 || targetAvailable != 30000 {
		t.Fatalf("target credit = %d %d %d %d, %v", targetCredit, targetGranted, targetSpent, targetAvailable, err)
	}
	var ok bool
	err = p.store.QueryRow(ctx, `SELECT
		(SELECT settlement FROM liability WHERE account_id=$1 AND period_start='2026-02-01')='settled'
		AND (SELECT debit_minor-credit_minor FROM liability_balance b JOIN liability l ON l.id=b.liability_id
			WHERE l.account_id=$1 AND l.period_start='2026-02-01' AND b.component='TAXLB')=0
		AND (SELECT debit_minor-credit_minor FROM liability_balance b JOIN liability l ON l.id=b.liability_id
			WHERE l.account_id=$1 AND l.period_start='2026-03-01' AND b.component='TAXLB')=10000
		AND (SELECT debit_minor-credit_minor FROM liability_balance b JOIN liability l ON l.id=b.liability_id
			WHERE l.account_id=$2 AND l.period_start='2026-01-01')=10000`,
		targetAccountID, sourceAccountID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("target-only allocation and untouched source debt = %t, %v", ok, err)
	}
	var sourceEligible, targetEligible int64
	err = p.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		source, err := SpendableCredits(ctx, tx, sourceAccountID, p.Pack)
		if err != nil {
			return err
		}
		sourceEligible = int64(len(source))
		targetCredits, err := SpendableCredits(ctx, tx, targetAccountID, p.Pack)
		if err != nil {
			return err
		}
		targetEligible = int64(len(targetCredits))
		return nil
	})
	if err != nil || sourceEligible != 1 || targetEligible != 0 {
		t.Fatalf("sweep inputs source=%d target=%d, %v", sourceEligible, targetEligible, err)
	}
	var stillAvailable int64
	err = p.store.QueryRow(ctx, `SELECT available_minor FROM credit_balance WHERE credit_id=$1`, targetCredit).Scan(&stillAvailable)
	if err != nil || stillAvailable != 30000 {
		t.Fatalf("generated credit after sweep = %d, %v", stillAvailable, err)
	}
}

func TestCreditReallocationEditScopeAndMultipleCredits(t *testing.T) {
	t.Parallel()
	f, p := creditReallocationSetup(t)
	ctx := t.Context()
	p.post(t, p.Handoff("CREDIT-A", -30000))
	second := p.Handoff("CREDIT-B", -50000)
	second["period_start"], second["period_end"] = februaryStart, marchStart
	p.post(t, second)
	p.targetDebt(t, p.Registration, "TARGET-DEBT", marchStart, aprilStart, 60000)
	account, _ := accountByRegistration(t, p, p.Registration)
	route := reallocationRouteFor(account)
	f.call(t, f.maker, route, `{"unknown":true}`, 400, "")
	f.call(t, f.maker, route, revOne, 422, string(domain.CodeInvalid))
	f.call(t, checker("reader", supervisorRole), route, "{}", 403, "role_missing")
	draft := saveReallocation(t, f, route, acctest.Payload{})
	path := RequestsPath + draft.Reference
	payload := acctest.Payload{"request_reference": draft.Reference, "revision": 1,
		"amount": "600.00", "target_period_start": marchStart, "target_period_end": aprilStart}
	edit, _ := json.Marshal(payload)
	f.call(t, checker("another", officer), route, string(edit), 404, "")
	f.call(t, f.maker, route, string(edit), 200, "")
	f.call(t, f.maker, route, string(edit), 409, "revision_conflict")
	f.submitVoucher(t, path, revTwo, firstReallocationVoucher)
	f.call(t, checker(firstSigner, supervisorRole), path+decisionPath, approveThree, 200, "")
	f.assertRequest(t, f.maker, path, completedState, 5, "600.00")
	var sourceUnspent, targetSpent int64
	err := p.store.QueryRow(ctx, `SELECT
		(SELECT sum(b.available_minor) FROM credit c JOIN credit_balance b ON b.credit_id=c.id
			WHERE c.account_id=$1 AND c.origin='assessment'),
		(SELECT b.spent_minor FROM credit c JOIN credit_balance b ON b.credit_id=c.id
			WHERE c.account_id=$1 AND c.origin='reallocation')`, mustAccountID(t, p, p.Registration)).
		Scan(&sourceUnspent, &targetSpent)
	if err != nil || sourceUnspent != 20000 || targetSpent != 60000 {
		t.Fatalf("multi-credit reallocation source=%d target=%d, %v", sourceUnspent, targetSpent, err)
	}
	if _, err := p.store.Exec(ctx, `UPDATE registration_view SET office='B'`); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.maker, route, `{"amount":"1.00"}`, 404, "")
	f.call(t, f.maker, path, "", 404, "")
}
