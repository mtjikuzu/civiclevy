package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

func newRefundReadEnv(t *testing.T) (*testEnv, string) {
	t.Helper()
	env := newTestEnv(t, map[string]auth.Principal{
		"owner":            {ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}},
		"maker":            {ID: "principal-maker", Roles: []auth.Role{"payments_officer"}},
		"checker":          {ID: "principal-checker", Roles: []auth.Role{"payments_officer"}},
		"refund-officer-a": {ID: "principal-refund-officer-a", Roles: []auth.Role{"refund_officer"}, Office: "A", Offices: []auth.Office{"A"}},
		"refund-officer-b": {ID: "principal-refund-officer-b", Roles: []auth.Role{"refund_officer"}, Office: "B", Offices: []auth.Office{"B"}},
	})
	seedPaymentTaxpayer(t, env)
	if err := accounting.LoadChart(t.Context(), env.ledger, env.pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	payout := createPayoutForHistory(t, env, "PAYOUT000001")
	if state := checkPayoutLetterHistory(t, env, payout); state != "verified" {
		t.Fatalf("payout account state = %q, want verified", state)
	}
	return env, payout
}

func seedRefundRegistrationView(t *testing.T, env *testEnv) string {
	t.Helper()
	var registration string
	if err := env.ledger.QueryRow(t.Context(),
		`SELECT registration_reference FROM taxpayer_account WHERE tax_type='vat'`).Scan(&registration); err != nil {
		t.Fatal(err)
	}
	_, err := env.ledger.Exec(t.Context(), `INSERT INTO registration_view
		(registration_reference,tax_type,taxpayer_reference,office,registration_status,tax_type_status,registry_revision)
		VALUES ($1,'vat','taxpayer-payout','A','active','active',1)`, registration)
	if err != nil {
		t.Fatal(err)
	}
	return registration
}

func approveRefundSetOff(t *testing.T, env *testEnv, refundReference, account, amount string) {
	t.Helper()
	service, err := accounting.NewService(func(kind string) bool {
		return slices.ContainsFunc(env.pack.Accounting.PostingRules,
			func(rule countrypack.PostingRule) bool { return rule.Kind == kind })
	}, accounting.SetOffHandler(), accounting.RefundHandler())
	if err != nil {
		t.Fatal(err)
	}
	reservations := accounting.RefundReservations{
		Store: env.ledger, Pack: env.pack, Clock: env.clock,
		PublishReserved: func(context.Context, pgx.Tx, string, time.Time, accounting.RefundReserved) error { return nil },
		PublishReady:    func(context.Context, pgx.Tx, string, time.Time, accounting.RefundReady) error { return nil },
		PublishRefusal:  func(context.Context, pgx.Tx, string, time.Time, accounting.InstructionRefused) error { return nil },
	}
	if err := reservations.Reserve(t.Context(), "reserve-refund-read", &paymentcontract.RefundReservationRequested{
		RefundAmount: paymentcontract.RefundAmount{
			Refund: paymentcontract.Refund{RefundReference: refundReference}, Amount: amount,
		},
		AccountReference: account,
	}); err != nil {
		t.Fatalf("reserve refund %s: %v", refundReference, err)
	}
	if _, err := reservations.Approve(t.Context(), service, "approve-refund-read", &paymentcontract.RefundAmount{
		Refund: paymentcontract.Refund{RefundReference: refundReference}, Amount: amount,
	}); err != nil {
		t.Fatalf("approve refund %s: %v", refundReference, err)
	}
}

func ledgerVATAccount(t *testing.T, env *testEnv) string {
	t.Helper()
	var account string
	if err := env.ledger.QueryRow(t.Context(),
		`SELECT account_reference FROM taxpayer_account WHERE tax_type='vat'`).Scan(&account); err != nil {
		t.Fatal(err)
	}
	return account
}

func ledgerPayeLiability(t *testing.T, env *testEnv) string {
	t.Helper()
	var reference string
	if err := env.ledger.QueryRow(t.Context(), `SELECT l.liability_reference FROM liability l
		JOIN taxpayer_account a ON a.id=l.account_id WHERE a.tax_type='paye'`).Scan(&reference); err != nil {
		t.Fatal(err)
	}
	return reference
}

type refundClaimListResponse struct {
	Reference              string `json:"reference"`
	TaxpayerReference      string `json:"taxpayer_reference"`
	AccountReference       string `json:"account_reference"`
	TaxType                string `json:"tax_type"`
	PayoutAccountReference string `json:"payout_account_reference"`
	Amount                 string `json:"amount"`
	Currency               string `json:"currency"`
	State                  string `json:"state"`
	SetOffs                []struct {
		LiabilityReference string `json:"liability_reference"`
		TaxType            string `json:"tax_type"`
		Amount             string `json:"amount"`
	} `json:"set_offs"`
	Residual string `json:"residual"`
	Interest string `json:"interest"`
	Payout   *struct {
		AccountReference string `json:"account_reference"`
		Amount           string `json:"amount"`
		State            string `json:"state"`
	} `json:"payout"`
	AgeDays   int       `json:"age_days"`
	CreatedAt time.Time `json:"created_at"`
	Revision  int       `json:"revision"`
}

func TestRefundClaimListShowsSetOffResidualAndScopesOfficers(t *testing.T) {
	t.Parallel()
	env, payout := newRefundReadEnv(t)
	postRefundAssessment(t, env, "CREDIT", -27500, "2026-02-10", false)
	postRefundAssessment(t, env, "DEBT", 7500, "2026-02-11", false)
	account := ledgerVATAccount(t, env)
	registration := seedRefundRegistrationView(t, env)
	body := payoutHistoryRequest(t, env, "owner", "/api/v1/taxpayer-accounts/"+account+"/refund-claims",
		`{"amount":"200.00","payout_account_reference":"`+payout+`"}`, http.StatusCreated)
	var claim struct {
		Reference string `json:"reference"`
	}
	if err := json.Unmarshal([]byte(body), &claim); err != nil || claim.Reference == "" {
		t.Fatalf("claim = %s, %v", body, err)
	}
	approveRefundSetOff(t, env, claim.Reference, account, "200.00")
	path := "/api/v1/taxpayers/taxpayer-payout/refund-claims"
	listBody := payoutHistoryRequest(t, env, "owner", path, "", http.StatusOK)
	var claims []refundClaimListResponse
	if err := json.Unmarshal([]byte(listBody), &claims); err != nil || len(claims) != 1 {
		t.Fatalf("list = %s, %v", listBody, err)
	}
	item := claims[0]
	liability := ledgerPayeLiability(t, env)
	if item.Reference != claim.Reference || item.TaxpayerReference != "taxpayer-payout" ||
		item.AccountReference != account || item.TaxType != "vat" || item.Amount != "200.00" ||
		item.Currency != env.pack.Currency || item.State != "submitted" ||
		item.PayoutAccountReference != payout || item.Residual != "125.00" ||
		item.Interest != "0.00" || item.AgeDays != 0 || item.Revision != 1 ||
		len(item.SetOffs) != 1 || item.SetOffs[0].LiabilityReference != liability ||
		item.SetOffs[0].TaxType != "paye" || item.SetOffs[0].Amount != "75.00" ||
		item.Payout == nil || item.Payout.AccountReference != payout ||
		item.Payout.Amount != "125.00" || item.Payout.State != "raised" {
		t.Fatalf("claim item = %+v", item)
	}
	amount, _ := env.pack.MoneyMinor(item.Amount)
	residual, _ := env.pack.MoneyMinor(item.Residual)
	setOff, _ := env.pack.MoneyMinor(item.SetOffs[0].Amount)
	if setOff+residual != amount {
		t.Fatalf("set-off %d + residual %d != amount %d", setOff, residual, amount)
	}
	payoutHistoryRequest(t, env, "refund-officer-a", path, "", http.StatusNotFound)
	if _, err := env.db.Exec(t.Context(), `INSERT INTO type_registration
		(reference,taxpayer,type,state,requested_start,effective_start,requester,requested_at,pack_version,revision,created_at,updated_at)
		VALUES ($1,'taxpayer-payout','vat','active','2026-01-01','2026-01-01','principal-owner',$2,$3,1,$2,$2)`,
		registration, env.clock.Now(), env.pack.Edition); err != nil {
		t.Fatal(err)
	}
	payoutHistoryRequest(t, env, "refund-officer-a", path, "", http.StatusOK)
	payoutHistoryRequest(t, env, "refund-officer-b", path, "", http.StatusNotFound)
}
