package accounting

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const refundableSearchURL = "/api/v1/refundable-balances"

func refundableMoney(t *testing.T, f postingFixture, minor int64) domain.Money {
	t.Helper()
	m, err := domain.NewMoney(f.pack.Currency, f.pack.FractionalDigits, minor)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func openTaxpayerAccount(t *testing.T, f postingFixture, registration, taxpayer, taxType string, liability int64) int64 {
	t.Helper()
	var id int64
	err := f.store.QueryRow(t.Context(), `INSERT INTO taxpayer_account
		(registration_reference, taxpayer_reference, tax_type, currency)
		VALUES ($1,$2,$3,$4) RETURNING id`, registration, taxpayer, taxType, f.pack.Currency).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.Exec(t.Context(), acctest.InsertLiability, liability, id); err != nil {
		t.Fatal(err)
	}
	return id
}

func (f postingFixture) postCredit(t *testing.T, ref string, accountID, creditID, minor int64) {
	t.Helper()
	entry := f.payment()
	entry.BusinessReference = ref
	entry.Parts[0].Amount = refundableMoney(t, f, minor)
	entry.Parts[0].Credit = postingTarget{AccountID: accountID, CreditID: creditID}
	f.mustPost(t, entry)
}

func (f postingFixture) postPayeAssessment(t *testing.T, accountID, liabilityID int64, ref string, minor int64) {
	t.Helper()
	entry := f.entry(ref)
	entry.Parts[0].Amount = refundableMoney(t, f, minor)
	entry.Parts[0].TaxType = "paye"
	entry.Parts[0].Debit = postingTarget{AccountID: accountID, LiabilityID: liabilityID}
	f.mustPost(t, entry)
}

func (f postingFixture) mustPost(t *testing.T, entry postingEntry) {
	t.Helper()
	if _, err := f.post(t.Context(), entry); err != nil {
		t.Fatal(err)
	}
}

func (f postingFixture) registerOffice(t *testing.T, registration, taxType, taxpayer, office string) {
	t.Helper()
	_, err := f.store.Exec(t.Context(), `INSERT INTO registration_view
		(registration_reference,tax_type,taxpayer_reference,office,registration_status,tax_type_status,registry_revision)
		VALUES ($1,$2,$3,$4,'active','active',1)`, registration, taxType, taxpayer, office)
	if err != nil {
		t.Fatal(err)
	}
}

func newRefundableFixture(t *testing.T) postingFixture {
	t.Helper()
	f := newPostingFixture(t)
	paye := openTaxpayerAccount(t, f, "reg-1", "tp-1", "paye", 43)
	f.postCredit(t, "advance", f.account.ID, testCreditID, 20_000_00)
	f.postPayeAssessment(t, paye, 43, "paye-return", 7_500_00)
	f.registerOffice(t, "reg-1", "vat", "tp-1", "A")
	f.registerOffice(t, "reg-1", "paye", "tp-1", "A")
	return f
}

func TestConsolidatedBalanceRefundableNetCredit(t *testing.T) {
	t.Parallel()
	f := newRefundableFixture(t)
	h := NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	var b ConsolidatedBalance
	getLedgerResource(t, h, accountOfficer(), balanceURL, http.StatusOK, &b)
	if b.RefundableNetCredit != "12500.00" || b.CollectableArrears != "7500.00" {
		t.Fatalf("consolidated balance = %+v", b)
	}
}

func TestRefundableSearchFindsAccountsByRefundableBalance(t *testing.T) {
	t.Parallel()
	f := newRefundableFixture(t)
	h := NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	path := refundableSearchURL + "?minimum=10000.00"
	var rows []RefundableBalance
	getLedgerResource(t, h, accountOfficer(), path, http.StatusOK, &rows)
	if len(rows) != 2 {
		t.Fatalf("search rows = %+v", rows)
	}
	byType := make(map[string]RefundableBalance, len(rows))
	for _, row := range rows {
		if row.TaxpayerReference != "tp-1" || row.CollectableDebt != "7500.00" ||
			row.RefundableNetCredit != "12500.00" {
			t.Fatalf("search row = %+v", row)
		}
		byType[row.TaxType] = row
	}
	if byType["vat"].Credit != "20000.00" || byType["vat"].AvailableCredit != "20000.00" ||
		byType["paye"].Credit != "0.00" || byType["paye"].AvailableCredit != "0.00" {
		t.Fatalf("per-account credit = %+v", byType)
	}
	checkRefundableAudit(t, f.store, refundableAuditWant{
		requestID: path, actor: "staff", office: "A",
		action: audit.ActionProtectedRead, reason: readAccount, outcome: audit.OutcomeSuccess,
	})

	var boundary []RefundableBalance
	getLedgerResource(t, h, accountOfficer(), refundableSearchURL+"?minimum=12500.00", http.StatusOK, &boundary)
	if len(boundary) != 2 {
		t.Fatalf("at minimum = %+v", boundary)
	}
	var empty []RefundableBalance
	getLedgerResource(t, h, accountOfficer(), refundableSearchURL+"?minimum=12500.01", http.StatusOK, &empty)
	if len(empty) != 0 {
		t.Fatalf("above refundable credit = %+v", empty)
	}
}

func TestRefundableSearchRefusalsAndAudit(t *testing.T) {
	t.Parallel()
	f := newRefundableFixture(t)
	h := NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	for _, query := range []string{"", "?minimum=", "?minimum=-1", "?minimum=10.001", "?minimum=abc"} {
		var p api.Problem
		getLedgerResource(t, h, accountOfficer(), refundableSearchURL+query, http.StatusUnprocessableEntity, &p)
		if len(p.Errors) != 1 || p.Errors[0].Pointer != "/minimum" || p.Errors[0].Reason != reasonRangeInvalid {
			t.Fatalf("minimum %q = %+v", query, p)
		}
	}
	var p api.Problem
	applicant := auth.Principal{ID: "applicant", Roles: []auth.Role{auth.RoleApplicant}}
	getLedgerResource(t, h, applicant, refundableSearchURL+"?minimum=0.00", http.StatusForbidden, &p)
	if len(p.Errors) != 1 || p.Errors[0].Reason != string(domain.ReasonRoleMissing) {
		t.Fatalf("applicant refusal = %+v", p)
	}
	checkRefundableAudit(t, f.store, refundableAuditWant{
		requestID: refundableSearchURL + "?minimum=0.00", actor: "applicant", office: "",
		action: audit.ActionRefusal, reason: string(domain.ReasonRoleMissing), outcome: audit.OutcomeDenied,
	})

	unassigned := auth.Principal{ID: "staff", Roles: []auth.Role{"accounting_officer"}, Office: "A", Offices: []auth.Office{"B"}}
	getLedgerResource(t, h, unassigned, refundableSearchURL+"?minimum=0.00", http.StatusForbidden, &p)
	if len(p.Errors) != 1 || p.Errors[0].Reason != string(domain.ReasonOfficeScope) {
		t.Fatalf("office refusal = %+v", p)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, refundableSearchURL+"?minimum=0.00", nil))
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("POST = %d", w.Code)
	}
}

func TestRefundableSearchUnavailableAndIncomplete(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	h := NewAccountHandler(nil, f.pack, f.clock, nil, projectedOffice)
	var p api.Problem
	getLedgerResource(t, h, accountOfficer(), refundableSearchURL+"?minimum=0.00", http.StatusServiceUnavailable, &p)
	if len(p.Errors) != 1 || p.Errors[0].Reason != "balance_unavailable" {
		t.Fatalf("unavailable = %+v", p)
	}
	h = NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	f.balanceFixtureSQL(t, `INSERT INTO accounting.import_progress (state) VALUES ('running')`)
	getLedgerResource(t, h, accountOfficer(), refundableSearchURL+"?minimum=0.00", http.StatusServiceUnavailable, &p)
	if len(p.Errors) != 1 || p.Errors[0].Reason != "balance_incomplete" {
		t.Fatalf("incomplete = %+v", p)
	}
}

func TestRefundableNetCreditRespectsCutoffAndReservations(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	ctx := t.Context()
	base := f.clock.Now()
	f.postCredit(t, "advance", f.account.ID, testCreditID, 20_000_00)
	paye := openTaxpayerAccount(t, f, "reg-1", "tp-1", "paye", 43)
	f.registerOffice(t, "reg-1", "vat", "tp-1", "A")
	f.registerOffice(t, "reg-1", "paye", "tp-1", "A")
	at := base.Add(time.Minute)
	f.clock = clock.NewFixedClock(at)
	err := f.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, err := (CreditReservations{Clock: f.clock, Actor: testPayments}).Reserve(ctx, tx, testCreditID, "refund", "claim", 15_000_00)
		if err == nil && result.State != reservationActive {
			err = errors.New("reservation was not active")
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	later := at.Add(time.Minute)
	f.clock = clock.NewFixedClock(later)
	f.postPayeAssessment(t, paye, 43, "paye-return", 3_000_00)

	h := NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	readAt := func(cutoff time.Time) string {
		t.Helper()
		var b ConsolidatedBalance
		getLedgerResource(t, h, accountOfficer(), balanceURL+"?recorded_at="+cutoff.Format(time.RFC3339), http.StatusOK, &b)
		return b.RefundableNetCredit
	}
	if got := readAt(base); got != "20000.00" {
		t.Fatalf("before reservation = %s", got)
	}
	if got := readAt(at); got != "5000.00" {
		t.Fatalf("at reservation = %s", got)
	}
	if got := readAt(later); got != "2000.00" {
		t.Fatalf("after debt = %s", got)
	}
	var rows []RefundableBalance
	getLedgerResource(t, h, accountOfficer(), refundableSearchURL+"?minimum=2000.00", http.StatusOK, &rows)
	if len(rows) != 2 || rows[0].RefundableNetCredit != "2000.00" || rows[0].ReservedCredit != "15000.00" {
		t.Fatalf("reserved search = %+v", rows)
	}
	var empty []RefundableBalance
	getLedgerResource(t, h, accountOfficer(), refundableSearchURL+"?minimum=2000.01", http.StatusOK, &empty)
	if len(empty) != 0 {
		t.Fatalf("reserved ceiling not enforced: %+v", empty)
	}
}

func TestRefundableSearchScopeRequiresEveryAccount(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	f.postCredit(t, "advance", f.account.ID, testCreditID, 20_000_00)
	paye := openTaxpayerAccount(t, f, "reg-1", "tp-1", "paye", 43)
	f.postPayeAssessment(t, paye, 43, "paye-return", 7_500_00)
	f.registerOffice(t, "reg-1", "vat", "tp-1", "A")
	f.registerOffice(t, "reg-1", "paye", "tp-1", "A")

	otherVAT := openTaxpayerAccount(t, f, "reg-2", "tp-2", "vat", 44)
	if _, err := f.store.Exec(t.Context(), acctest.InsertCredit, 8, otherVAT); err != nil {
		t.Fatal(err)
	}
	f.postCredit(t, "tp2-advance", otherVAT, 8, 5_000_00)
	otherPAYE := openTaxpayerAccount(t, f, "reg-2", "tp-2", "paye", 45)
	f.postPayeAssessment(t, otherPAYE, 45, "tp2-return", 1_000_00)
	f.registerOffice(t, "reg-2", "vat", "tp-2", "A")
	f.registerOffice(t, "reg-2", "paye", "tp-2", "B")

	thirdVAT := openTaxpayerAccount(t, f, "reg-3", "tp-3", "vat", 46)
	if _, err := f.store.Exec(t.Context(), acctest.InsertCredit, 9, thirdVAT); err != nil {
		t.Fatal(err)
	}
	f.postCredit(t, "tp3-advance", thirdVAT, 9, 9_000_00)
	f.registerOffice(t, "reg-3", "vat", "tp-3", "B")

	h := NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	var officeA []RefundableBalance
	getLedgerResource(t, h, accountOfficer(), refundableSearchURL+"?minimum=0.00", http.StatusOK, &officeA)
	if len(officeA) != 2 {
		t.Fatalf("office A search = %+v", officeA)
	}
	for _, row := range officeA {
		if row.TaxpayerReference != "tp-1" {
			t.Fatalf("partial taxpayer leaked = %+v", row)
		}
	}
	officeB := auth.Principal{ID: "staff", Roles: []auth.Role{"accounting_officer"}, Office: "B", Offices: []auth.Office{"A", "B"}}
	var rowsB []RefundableBalance
	getLedgerResource(t, h, officeB, refundableSearchURL+"?minimum=0.00", http.StatusOK, &rowsB)
	if len(rowsB) != 1 || rowsB[0].TaxpayerReference != "tp-3" || rowsB[0].RefundableNetCredit != "9000.00" {
		t.Fatalf("office B search = %+v", rowsB)
	}
}

func TestRefundableNetCreditDoesNotSubtractCreditLotTwice(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	paye := openTaxpayerAccount(t, f, "reg-1", "tp-1", "paye", 43)
	f.registerOffice(t, "reg-1", "vat", "tp-1", "A")
	f.registerOffice(t, "reg-1", "paye", "tp-1", "A")
	_, err := f.store.Exec(t.Context(), `INSERT INTO credit
		(id,account_id,origin,origin_reference,effective_on,period_start,period_end)
		OVERRIDING SYSTEM VALUE VALUES (10,$1,'payment','credit-10','2026-02-16','2026-01-01','2026-02-01')`, paye)
	if err != nil {
		t.Fatal(err)
	}
	credit := f.payment()
	credit.BusinessReference = "period-credit"
	credit.Parts[0].Amount = refundableMoney(t, f, 5_000_00)
	credit.Parts[0].TaxType = "paye"
	credit.Parts[0].Credit = postingTarget{AccountID: paye, CreditID: 10}
	f.mustPost(t, credit)
	f.postPayeAssessment(t, paye, 43, "paye-return", 8_000_00)
	h := NewAccountHandler(f.store, f.pack, f.clock, nil, projectedOffice)
	var b ConsolidatedBalance
	getLedgerResource(t, h, accountOfficer(), balanceURL, http.StatusOK, &b)
	if b.CollectableArrears != "3000.00" || b.RefundableNetCredit != "0.00" {
		t.Fatalf("same-period credit = %+v", b)
	}
}

func TestRefundableBalanceQueryPublishesLedgerFacts(t *testing.T) {
	t.Parallel()
	f := newRefundableFixture(t)
	q := RefundableBalanceQuery{Store: f.store, Pack: f.pack}
	b, err := q.RefundableBalance(t.Context(), "tp-1", f.clock.Now())
	if err != nil {
		t.Fatal(err)
	}
	if b.Taxpayer != "tp-1" || b.Currency != f.pack.Currency || len(b.Accounts) != 2 ||
		b.CollectableArrears != "7500.00" || b.RefundableNetCredit != "12500.00" {
		t.Fatalf("ledger facts = %+v", b)
	}
	for _, account := range b.Accounts {
		switch account.TaxType {
		case "vat":
			if account.Credit != "20000.00" || account.ReservedCredit != "0.00" || account.AvailableCredit != "20000.00" {
				t.Fatalf("vat account = %+v", account)
			}
		case "paye":
			if account.Credit != "0.00" || account.AvailableCredit != "0.00" {
				t.Fatalf("paye account = %+v", account)
			}
		default:
			t.Fatalf("unexpected account = %+v", account)
		}
	}
}

func TestRefundableBalanceQueryRejectsInvalidInputAndIncompleteEvidence(t *testing.T) {
	t.Parallel()
	f := newRefundableFixture(t)
	q := RefundableBalanceQuery{Store: f.store, Pack: f.pack}
	cutoff := f.clock.Now()
	if _, err := q.RefundableBalance(t.Context(), "missing", cutoff); !errors.Is(err, ErrBalanceUnavailable) || !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown taxpayer = %v", err)
	}
	if _, err := (RefundableBalanceQuery{Pack: f.pack}).RefundableBalance(t.Context(), "tp-1", cutoff); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("nil store = %v", err)
	}
	if _, err := (RefundableBalanceQuery{Store: f.store}).RefundableBalance(t.Context(), "tp-1", cutoff); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("nil pack = %v", err)
	}
	if _, err := q.RefundableBalance(t.Context(), "", cutoff); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("empty taxpayer = %v", err)
	}
	if _, err := q.RefundableBalance(t.Context(), "tp-1", time.Time{}); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("zero cutoff = %v", err)
	}
	f.balanceFixtureSQL(t, `INSERT INTO accounting.import_progress (state) VALUES ('running')`)
	if _, err := q.RefundableBalance(t.Context(), "tp-1", cutoff); !errors.Is(err, ErrBalanceIncomplete) {
		t.Fatalf("incomplete evidence = %v", err)
	}
}

type refundableAuditWant struct {
	requestID, actor, office string
	action, reason, outcome  string
}

func checkRefundableAudit(t *testing.T, st *Store, want refundableAuditWant) {
	t.Helper()
	var count int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM core.audit_record
		WHERE request_id=$1 AND actor=$2 AND office=$3 AND action=$4 AND reason=$5
		AND outcome=$6 AND target_kind='refundable_balance' AND channel='staff'`,
		want.requestID, want.actor, want.office, want.action, want.reason, want.outcome).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("%s audit count = %d, %v", want.requestID, count, err)
	}
}

func TestBalanceReadsFailClosedWithoutRegistryOffice(t *testing.T) {
	t.Parallel()
	f := newRefundableFixture(t)
	for name, lookup := range map[string]OfficeLookup{
		"missing": nil,
		"unknown": func(context.Context, string, auth.Office) (auth.Office, error) { return "", nil },
		"failed":  func(context.Context, string, auth.Office) (auth.Office, error) { return "A", domain.ErrUnavailable },
	} {
		h := NewAccountHandler(f.store, f.pack, f.clock, nil, lookup)
		path := balanceURL + "?case=" + name
		var problem api.Problem
		getLedgerResource(t, h, accountOfficer(), path, http.StatusForbidden, &problem)
		if len(problem.Errors) != 1 || problem.Errors[0].Reason != "office_scope_unknown" {
			t.Fatalf("%s office lookup: %+v", name, problem)
		}
		checkReadAudit(t, f.store, path, audit.ActionRefusal, "account", audit.OutcomeDenied)
		getLedgerResource(t, h, accountOfficer(), refundableSearchURL+"?minimum=0.00", http.StatusServiceUnavailable, nil)
	}
}
