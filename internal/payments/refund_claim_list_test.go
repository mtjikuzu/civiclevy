package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type refundListClaimInput struct {
	Reference string
	Taxpayer  string
	Account   string
	TaxType   string
	Payout    string
	RefundRef string
	Minor     int64
	CreatedAt time.Time
}

type refundListFixture struct {
	handler   http.Handler
	store     *Store
	pack      *countrypack.Pack
	clock     clock.Clock
	payout    PayoutAccount
	registry  *payoutTestRegistry
	ledger    *refundTestLedger
	base      RefundableBalance
	baseStack RefundLedger
	claim     refundListClaimInput
}

func newRefundListFixture(t *testing.T) *refundListFixture {
	t.Helper()
	st, pack, c := payoutTestRuntime(t)
	registry := payoutRegistry()
	svc := NewPayoutAccountService(PayoutAccountDeps{
		Store: st, Pack: pack, Clock: c, Registry: registry, StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
	payout := createPayoutTestAccount(t, svc)
	ledger := refundListLedger(pack.Currency)
	f := &refundListFixture{
		store: st, pack: pack, clock: c, payout: payout, registry: registry, ledger: ledger,
		base: ledger.balance, baseStack: ledger.refundLedger,
		claim: refundListClaimInput{
			Reference: "refund-list-1", Taxpayer: payoutTestTaxpayer, Account: refundTestAccount,
			TaxType: "vat", Payout: payout.Reference, Minor: 20000,
			CreatedAt: time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC),
		},
	}
	f.handler = NewRefundClaimHandler(st, pack, c, registry, ledger)
	insertRefundListClaim(t, st, pack, f.claim)
	return f
}

func refundListLedger(currency string) *refundTestLedger {
	l := refundLedger(currency)
	l.balance.Accounts = []RefundableAccount{
		{AccountReference: refundTestAccount, RegistrationReference: "REG-1", TaxType: "vat", Office: "A"},
		{AccountReference: "other", TaxType: "vat", Office: "A"},
	}
	l.refundLedger = RefundLedger{
		SetOffs: []RefundLedgerSetOff{{LiabilityReference: "LIAB-1", TaxType: "paye", Amount: "75.00"}},
		Payable: &RefundLedgerPayable{Amount: "125.00", Interest: "0.00", State: "raised"},
	}
	return l
}

func insertRefundListClaim(t *testing.T, st *Store, pack *countrypack.Pack, in refundListClaimInput) {
	t.Helper()
	_, err := st.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference,taxpayer,account_reference,tax_type,payout_account_reference,amount_minor,currency,
		 fractional_digits,intake,state,refund_reference,requested_by,created_at,pack_version)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'claim','submitted',NULLIF($9,''),'principal-owner',$10,$11)`,
		in.Reference, in.Taxpayer, in.Account, in.TaxType, in.Payout, in.Minor, pack.Currency,
		pack.FractionalDigits, in.RefundRef, in.CreatedAt, pack.Edition)
	if err != nil {
		t.Fatalf("insert refund claim: %v", err)
	}
}

func refundListPath(taxpayer string) string {
	return strings.Replace(TaxpayerRefundClaimsPath, "{taxpayer_reference}", taxpayer, 1)
}

func TestRefundClaimListShowsSetOffsResidualInterestPayoutAndAge(t *testing.T) {
	t.Parallel()
	f := newRefundListFixture(t)
	rec := payoutHTTP(t, f.handler, payoutOwner(), http.MethodGet, refundListPath(payoutTestTaxpayer), "")
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	var claims []RefundClaimSummary
	if err := json.Unmarshal(rec.Body.Bytes(), &claims); err != nil || len(claims) != 1 {
		t.Fatalf("list = %s, err %v", rec.Body, err)
	}
	claim := claims[0]
	if claim.Reference != "refund-list-1" || claim.TaxpayerReference != payoutTestTaxpayer ||
		claim.AccountReference != refundTestAccount || claim.TaxType != "vat" ||
		claim.PayoutAccountReference != f.payout.Reference || claim.Amount != "200.00" ||
		claim.Residual != "125.00" || claim.Interest != "0.00" || claim.AgeDays != 2 ||
		claim.State != refundSubmitted || claim.Revision != 1 ||
		len(claim.SetOffs) != 1 || claim.SetOffs[0] != (RefundClaimSetOff{
		LiabilityReference: "LIAB-1", TaxType: "paye", Amount: "75.00",
	}) || claim.Payout == nil || *claim.Payout != (RefundClaimPayout{
		AccountReference: f.payout.Reference, Amount: "125.00", State: "raised",
	}) {
		t.Fatalf("claim = %+v", claim)
	}
	assertRefundClaimTotal(t, f.pack, claim)
	assertRefundListAudit(t, f.store, audit.ActionProtectedRead, refundClaimListReadReason, 1)
}

func assertRefundClaimTotal(t *testing.T, pack *countrypack.Pack, claim RefundClaimSummary) {
	t.Helper()
	amount, err := pack.MoneyMinor(claim.Amount)
	if err != nil {
		t.Fatal(err)
	}
	residual, err := pack.MoneyMinor(claim.Residual)
	if err != nil {
		t.Fatal(err)
	}
	total := int64(0)
	for _, setOff := range claim.SetOffs {
		minor, err := pack.MoneyMinor(setOff.Amount)
		if err != nil {
			t.Fatal(err)
		}
		total += minor
	}
	if total+residual != amount {
		t.Fatalf("set-offs %d + residual %d != amount %d", total, residual, amount)
	}
}

func assertRefundListAudit(t *testing.T, st *Store, action, reason string, want int) {
	t.Helper()
	var got int
	err := st.QueryRow(t.Context(), `SELECT count(*) FROM core.audit_record
		WHERE target_kind='refund_claim' AND action=$1 AND reason=$2`, action, reason).Scan(&got)
	if err != nil || got != want {
		t.Fatalf("audit %s/%s = %d, want %d, err %v", action, reason, got, want, err)
	}
}

func TestRefundClaimListAccessRules(t *testing.T) {
	t.Parallel()
	f := newRefundListFixture(t)
	agent := auth.Principal{ID: refundTestAgent, Roles: []auth.Role{auth.RoleApplicant}}
	officerA := auth.Principal{ID: "refund-officer-a", Roles: []auth.Role{RoleRefundOfficer},
		Office: "A", Offices: []auth.Office{"A"}}
	officerB := auth.Principal{ID: "refund-officer-b", Roles: []auth.Role{RoleRefundOfficer},
		Office: "B", Offices: []auth.Office{"B"}}
	for _, tc := range []struct {
		name     string
		actor    auth.Principal
		method   string
		taxpayer string
		setup    func(*refundListFixture)
		status   int
		reason   string
		empty    bool
	}{
		{"owner", payoutOwner(), http.MethodGet, "", func(*refundListFixture) {}, 200, "", false},
		{"owner without ledger facts", payoutOwner(), http.MethodGet, "", func(f *refundListFixture) {
			f.ledger.refundLedgerErr = domain.ErrNotFound
		}, 200, "", false},
		{"owner ledger error", payoutOwner(), http.MethodGet, "", func(f *refundListFixture) {
			f.ledger.refundLedgerErr = errors.New("ledger unavailable")
		}, 503, "", false},
		{"owner with no claims", payoutOwner(), http.MethodGet, "other-taxpayer", nil, 200, "", true},
		{"unknown taxpayer", payoutOwner(), http.MethodGet, "", func(f *refundListFixture) {
			f.registry.owner = ""
		}, 404, "not found", false},
		{"scope lookup error", payoutOwner(), http.MethodGet, "", func(f *refundListFixture) {
			f.registry.scopeErr = errors.New("registry unavailable")
		}, 500, "", false},
		{"agent covered", agent, http.MethodGet, "", func(f *refundListFixture) {
			f.registry.mandates = []AccountMandate{refundTestMandate()}
		}, 200, "", false},
		{"agent no mandate", agent, http.MethodGet, "", nil, 404, "not found", false},
		{"agent wrong action", agent, http.MethodGet, "", func(f *refundListFixture) {
			mandate := refundTestMandate()
			mandate.Actions = []string{"read_account"}
			f.registry.mandates = []AccountMandate{mandate}
		}, 403, "mandate_action_missing", false},
		{"agent other tax type", agent, http.MethodGet, "", func(f *refundListFixture) {
			mandate := refundTestMandate()
			mandate.TaxTypes = []string{"paye"}
			f.registry.mandates = []AccountMandate{mandate}
		}, 200, "", true},
		{"agent other client", agent, http.MethodGet, "", func(f *refundListFixture) {
			mandate := refundTestMandate()
			mandate.Client = "other-taxpayer"
			f.registry.mandates = []AccountMandate{mandate}
		}, 404, "not found", false},
		{"officer same office", officerA, http.MethodGet, "", nil, 200, "", false},
		{"officer other office", officerB, http.MethodGet, "", nil, 404, "not found", false},
		{"officer unassigned office", auth.Principal{ID: "refund-officer-c", Roles: []auth.Role{RoleRefundOfficer},
			Office: "C", Offices: []auth.Office{"A"}}, http.MethodGet, "", nil, 403, "office_scope", false},
		{"officer no office", auth.Principal{ID: "refund-officer-d", Roles: []auth.Role{RoleRefundOfficer}},
			http.MethodGet, "", nil, 403, "office_scope", false},
		{"officer missing account", officerA, http.MethodGet, "", func(f *refundListFixture) {
			f.ledger.balance.Accounts = nil
		}, 404, "not found", false},
		{"officer conflicting accounts", officerA, http.MethodGet, "", func(f *refundListFixture) {
			f.ledger.balance.Accounts = append(f.ledger.balance.Accounts, RefundableAccount{AccountReference: refundTestAccount, RegistrationReference: "other"})
		}, 404, "not found", false},
		{"officer assignment unavailable", officerA, http.MethodGet, "", func(f *refundListFixture) {
			f.registry.scopeErr = domain.ErrUnavailable
		}, 503, "", false},
		{"officer ledger error", officerA, http.MethodGet, "", func(f *refundListFixture) {
			f.ledger.balanceErr = errors.New("ledger unavailable")
		}, 503, "", false},
		{"officer wrong taxpayer balance", officerA, http.MethodGet, "", func(f *refundListFixture) {
			f.ledger.balance.Taxpayer = "other-taxpayer"
		}, 503, "", false},
		{"officer stale balance cutoff", officerA, http.MethodGet, "", func(f *refundListFixture) {
			f.ledger.omitCutoff = true
		}, 503, "", false},
		{"role missing", auth.Principal{ID: "maker", Roles: []auth.Role{auth.RoleMaker}},
			http.MethodGet, "", nil, 403, "role_missing", false},
		{"unauthenticated", auth.Principal{}, http.MethodGet, "", nil, 401, "", false},
		{"method not allowed", payoutOwner(), http.MethodPost, "", nil, 405, "", false},
	} {
		f.registry.mandates = nil
		f.registry.scopeErr = nil
		f.registry.owner = payoutTestOwner
		f.ledger.balance = f.base
		f.ledger.refundLedger = f.baseStack
		f.ledger.balanceErr = nil
		f.ledger.refundLedgerErr = nil
		f.ledger.omitCutoff = false
		if tc.setup != nil {
			tc.setup(f)
		}
		taxpayer := tc.taxpayer
		if taxpayer == "" {
			taxpayer = payoutTestTaxpayer
		}
		rec := payoutHTTP(t, f.handler, tc.actor, tc.method, refundListPath(taxpayer), "")
		if rec.Code != tc.status || !strings.Contains(rec.Body.String(), tc.reason) {
			t.Errorf("%s: response = %d %s, want %d %s", tc.name, rec.Code, rec.Body, tc.status, tc.reason)
			continue
		}
		if tc.status == http.StatusOK {
			var claims []RefundClaimSummary
			if err := json.Unmarshal(rec.Body.Bytes(), &claims); err != nil || (len(claims) == 0) != tc.empty {
				t.Errorf("%s: body = %s, empty %t, err %v", tc.name, rec.Body, tc.empty, err)
			}
		}
	}
	svc := refundClaims{db: f.store, pack: f.pack, clock: f.clock,
		registry: f.registry, ledger: f.ledger, writer: audit.NewWriter(f.clock)}
	if _, err := svc.listByTaxpayer(t.Context(), payoutOwner(), "  "); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank taxpayer = %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := listRefundClaimsByTaxpayer(cancelled, f.store, payoutTestTaxpayer); err == nil {
		t.Fatal("cancelled list read succeeded")
	}
	if _, err := svc.listByTaxpayer(cancelled, payoutOwner(), payoutTestTaxpayer); err == nil {
		t.Fatal("cancelled claim list succeeded")
	}
}

func TestRefundClaimListUnavailableWithoutWiring(t *testing.T) {
	t.Parallel()
	h := NewRefundClaimHandler(nil, nil, nil, nil, nil)
	assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{
		method: http.MethodGet, path: refundListPath(payoutTestTaxpayer), status: http.StatusServiceUnavailable,
	})
}

func (r *payoutTestRegistry) AssignedSubjectsForService(_ context.Context, office string, subjects []domain.OfficeSubject) ([]string, error) {
	var allowed []string
	for _, s := range subjects {
		if office == "A" && s.Taxpayer == payoutTestTaxpayer && s.Registration == "REG-1" && s.TaxType == "vat" {
			allowed = append(allowed, s.Reference)
		}
	}
	return allowed, r.scopeErr
}

func TestDeliveryRejectsConflictingRefundOwner(t *testing.T) {
	t.Parallel()
	f := newRefundListFixture(t)
	ctx := t.Context()
	_, err := f.store.Exec(ctx, `INSERT INTO payments.outbox
		(event_id,specversion,event_type,source,subject,revision,sequence,event_time,data,envelope)
		SELECT id,'1.0','io.civiclevy.payments.refund_cancelled','urn:civiclevy:payments',$1,1,seq,now(),
		       jsonb_build_object('refund_reference',$1::text,'taxpayer_reference',payer),'{}'
		FROM (VALUES ('correct',1,$2::text),('conflict',2,'other')) v(id,seq,payer)`, f.claim.Reference, f.claim.Taxpayer)
	if err != nil {
		t.Fatal(err)
	}
	links, err := DeliverySubjects(ctx, f.store, f.claim.Reference, "")
	if err != nil || len(links) != 1 || links[0].Reference != "correct" || links[0].Taxpayer != f.claim.Taxpayer {
		t.Fatalf("delivery links = %+v, %v", links, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := DeliverySubjects(cancelled, f.store, f.claim.Reference, ""); err == nil {
		t.Fatal("unavailable refund lookup succeeded")
	}
}
