package wiring

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/payments/payref"
	"github.com/mtjikuzu/civiclevy/internal/server"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	chequeDishonourRegistration = "CLREG-CHEQUE"
	chequeDishonourDrawer       = "Example drawer"
	chequeDishonourBank         = "example_bank"
	chequeDishonourReversed     = "reversed"
)

type chequeDishonourStatement struct {
	paymentReference string
}

func (r chequeDishonourStatement) BookedLines(_ context.Context, account string,
	after int64,
) ([]paymentsmodule.StatementLine, error) {
	if account != "collections" || after != 0 {
		return nil, nil
	}
	return []paymentsmodule.StatementLine{{
		ID: 1, Kind: countrypack.BankReportStatement, EntryReference: "DEP-CHEQUE",
		ValueOn: "2026-12-14", AmountMinor: 50000,
		CreditorReference: r.paymentReference,
	}}, nil
}

type chequeDishonourEnv struct {
	services   *Services
	accounting *store.Store
	payments   *store.Store
	pack       *countrypack.Pack
	handler    http.Handler
}

func newChequeDishonourEnv(t *testing.T) chequeDishonourEnv {
	t.Helper()
	ctx := t.Context()
	base, registry, filing, accountingStore := openAccountingModuleStores(t)
	paymentsStore, err := OpenPaymentsStore(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(paymentsStore.Close)
	if err := paymentsStore.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	c, pack := wiringPack(t)
	pack.Payments.CashOffice.Enabled = true
	env := fullEnvironment(t)
	services, err := BuildContext(ctx, registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filing),
		WithAccountingStore(accountingStore), WithPaymentsStore(paymentsStore))
	if err != nil {
		t.Fatal(err)
	}
	handler := server.New(c, registry, nil, auth.NewSyntheticResolver(DemoPrincipals()),
		Routes(pack, services)...)
	return chequeDishonourEnv{services: services, accounting: accountingStore,
		payments: paymentsStore, pack: pack, handler: handler}
}

func seedChequeDishonourOrder(t *testing.T, env chequeDishonourEnv) string {
	t.Helper()
	now := env.services.Clock.Now().UTC()
	if _, err := env.accounting.Exec(t.Context(), `INSERT INTO accounting.registration_view
		VALUES ($1,'vat','tp-cheque','A','active','active',1)`,
		chequeDishonourRegistration); err != nil {
		t.Fatalf("seed registration view: %v", err)
	}
	reference, err := payref.Build(env.pack.Payments.References.Kind,
		env.pack.Payments.References.Prefix, "V", "00017")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.payments.Exec(t.Context(), `INSERT INTO payments.payment_order
		(reference, kind, state, liability_reference, account_reference,
		 registration_reference, tax_type, currency, amount_minor, open_by_component,
		 due_date, account_revision, revision, created_at, updated_at)
		VALUES ($1,'liability','issued','LIA-CHEQUE','ACC-CHEQUE',$2,'vat',$3,
		 50000,'{}','2026-12-20',0,1,$4,$4)`,
		reference, chequeDishonourRegistration, env.pack.Currency, now); err != nil {
		t.Fatalf("seed payment order: %v", err)
	}
	return reference
}

func recordWiringCheque(t *testing.T, env chequeDishonourEnv, reference string) (paymentsmodule.CounterPayment, string) {
	t.Helper()
	ctx := t.Context()
	supervisor := auth.Principal{ID: "principal-wire-supervisor",
		Roles:  []auth.Role{auth.Role(paymentsmodule.RoleTillSupervisor)},
		Office: "A", Offices: []auth.Office{"A"}}
	cashier := auth.Principal{ID: "principal-wire-cashier",
		Roles:  []auth.Role{auth.Role(paymentsmodule.RoleCashier)},
		Office: "A", Offices: []auth.Office{"A"}}
	tills := paymentsmodule.NewTillService(paymentsmodule.TillDeps{
		Store: env.payments, Pack: env.pack, Clock: env.services.Clock,
	})
	till, err := tills.CreateTill(ctx, supervisor, "wire-till")
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := tills.PrepareSession(ctx, supervisor, "wire-till-prepare",
		till.Reference, paymentsmodule.PrepareTillSessionRequest{Float: "100.00"})
	if err != nil {
		t.Fatal(err)
	}
	opened, err := tills.OpenSession(ctx, cashier, "wire-till-open", prepared.Reference)
	if err != nil {
		t.Fatal(err)
	}
	counter := paymentsmodule.NewCounterPaymentService(paymentsmodule.CounterPaymentDeps{
		Store: env.payments, Pack: env.pack, Clock: env.services.Clock,
	})
	payment, err := counter.Record(ctx, cashier, "wire-cheque", paymentsmodule.CounterPaymentRequest{
		Session: opened.Reference, Mode: countrypack.CashOfficeModeCheque,
		Amount: "500.00", Reference: reference,
		Drawer: chequeDishonourDrawer, DrawerBank: chequeDishonourBank,
		ChequeNumber: "000123", Kind: "personal", MaturityDay: "2026-12-20",
	})
	if err != nil {
		t.Fatalf("record counter cheque: %v", err)
	}
	var chequeRef string
	if err := env.payments.QueryRow(ctx, `SELECT reference FROM payments.cheque
		WHERE payment = $1`, payment.Reference).Scan(&chequeRef); err != nil {
		t.Fatal(err)
	}
	return payment, chequeRef
}

func clearWiringCheque(t *testing.T, env chequeDishonourEnv, reference string) {
	t.Helper()
	if err := env.services.PaymentsJobs.ConfigureBankLines(env.pack,
		chequeDishonourStatement{paymentReference: reference}); err != nil {
		t.Fatal(err)
	}
	if err := env.services.PaymentsJobs.BankLines.RunDaily(t.Context(), "wire-cheque"); err != nil {
		t.Fatalf("clear cheque: %v", err)
	}
	dispatchWiringOutcomes(t, env.services)
	dispatchWiringOutcomes(t, env.services)
}

func assertWiringClearedReceipt(t *testing.T, env chequeDishonourEnv, payment string) string {
	t.Helper()
	var receiptRef string
	if err := env.accounting.QueryRow(t.Context(), `SELECT receipt_reference
		FROM accounting.receipt WHERE payment_reference = $1`, payment+"-1").
		Scan(&receiptRef); err != nil {
		t.Fatalf("cleared receipt for %s: %v", payment, err)
	}
	return receiptRef
}

func dishonourWiringCheque(t *testing.T, env chequeDishonourEnv, chequeRef string) {
	t.Helper()
	officer := auth.Principal{ID: "principal-wire-officer",
		Roles: []auth.Role{auth.Role(paymentsmodule.RolePaymentsOfficer)}}
	svc := paymentsmodule.NewChequeService(paymentsmodule.ChequeDeps{
		Store: env.payments, Pack: env.pack, Clock: env.services.Clock,
	})
	view, err := svc.Dishonour(t.Context(), officer, "wire-dishonour", chequeRef,
		paymentsmodule.ChequeDishonourRequest{Reason: "insufficient_funds"})
	if err != nil || view.State != string(paymentsmodule.ChequeStateDishonoured) {
		t.Fatalf("dishonour cheque = %+v, %v", view, err)
	}
	dispatchWiringOutcomes(t, env.services)
	dispatchWiringOutcomes(t, env.services)
}

func assertWiringLedgerProblem(t *testing.T, env chequeDishonourEnv, receiptRef string) string {
	t.Helper()
	var problemRef string
	err := env.accounting.QueryRow(t.Context(), `SELECT p.problem_reference
		FROM accounting.problem_payment p
		JOIN accounting.receipt r ON r.id = p.receipt_id
		WHERE r.receipt_reference = $1 AND p.class = 'dishonoured'
		  AND p.source_party = 'taxpayer'`, receiptRef).Scan(&problemRef)
	if err != nil || problemRef == "" {
		t.Fatalf("ledger problem payment = %q, %v", problemRef, err)
	}
	return problemRef
}

func verifyWiringProblem(t *testing.T, env chequeDishonourEnv, problemRef string) {
	t.Helper()
	path := accounting.ProblemPaymentsPath + problemRef + "/verification"
	rec := serve(t, env.handler, http.MethodPost, path, "accounting-supervisor-a",
		`{"decision":"verify","revision":1}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"state":"`+chequeDishonourReversed+`"`) {
		t.Fatalf("verify problem = %d %s", rec.Code, rec.Body)
	}
	dispatchWiringOutcomes(t, env.services)
	dispatchWiringOutcomes(t, env.services)
}

func TestClearedChequeDishonourReversesReceiptOnce(t *testing.T) {
	t.Parallel()
	env := newChequeDishonourEnv(t)
	reference := seedChequeDishonourOrder(t, env)
	payment, chequeRef := recordWiringCheque(t, env, reference)
	clearWiringCheque(t, env, reference)
	receiptRef := assertWiringClearedReceipt(t, env, payment.Reference)
	dishonourWiringCheque(t, env, chequeRef)
	problemRef := assertWiringLedgerProblem(t, env, receiptRef)
	verifyWiringProblem(t, env, problemRef)
	assertWiringReceiptReversedOnce(t, env, receiptRef, payment.Reference)
}

func assertWiringReceiptReversedOnce(t *testing.T, env chequeDishonourEnv, receiptRef, payment string) {
	t.Helper()
	var state string
	var revision int
	err := env.accounting.QueryRow(t.Context(), `SELECT state, revision
		FROM accounting.receipt WHERE receipt_reference = $1`, receiptRef).Scan(&state, &revision)
	if err != nil || state != chequeDishonourReversed || revision != 2 {
		t.Fatalf("receipt = %s revision %d, %v; want reversed at revision 2", state, revision, err)
	}
	var reversals, penalties int
	err = env.accounting.QueryRow(t.Context(), `SELECT
		count(*) FILTER (WHERE kind = 'payment_reversal'),
		count(*) FILTER (WHERE kind = 'dishonour_penalty')
		FROM accounting.ledger_entry`).Scan(&reversals, &penalties)
	if err != nil || reversals != 1 || penalties != 1 {
		t.Fatalf("reversals = %d penalties = %d, %v; want one each", reversals, penalties, err)
	}
	var paymentState string
	if err := env.payments.QueryRow(t.Context(), `SELECT state FROM payments.payment
		WHERE reference = $1`, payment).Scan(&paymentState); err != nil || paymentState != chequeDishonourReversed {
		t.Fatalf("payment state = %q, %v; want reversed", paymentState, err)
	}
	if got := countRows(t, env.payments, `SELECT count(*) FROM payments.outbox
		WHERE event_type = $1 AND subject = $2`,
		paymentsmodule.PaymentReturnNotifiedType, payment); got != 1 {
		t.Fatalf("return notices = %d, want 1", got)
	}
}
