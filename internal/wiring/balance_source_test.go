package wiring

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const a1rCaseRef = "case-a1r-balances"

func a1rPack(t *testing.T) (clock.Clock, *countrypack.Pack) {
	t.Helper()
	c := clock.NewFixedClock(time.Date(2027, 1, 21, 9, 0, 0, 0, time.UTC))
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	return c, pack
}

func a1rStores(t *testing.T) (*store.Store, *store.Store) {
	t.Helper()
	base := storetest.MigratedURL(t)
	registry, err := store.New(t.Context(), base)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	t.Cleanup(registry.Close)
	ledger, err := OpenAccountingStore(t.Context(), base)
	if err != nil {
		t.Fatalf("open Accounting store: %v", err)
	}
	t.Cleanup(ledger.Close)
	if err := ledger.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatalf("apply Accounting runtime grants: %v", err)
	}
	return registry, ledger
}

func a1rSeedCase(t *testing.T, st *store.Store, pack *countrypack.Pack, at time.Time) {
	t.Helper()
	day, err := pack.LocalDay(at)
	if err != nil {
		t.Fatalf("pack day: %v", err)
	}
	statements := []struct {
		query string
		args  []any
	}{
		{`INSERT INTO party_application
		  (reference, kind, purpose, state, owner, source, maker, office, pack_version,
		   revision, created_at, updated_at, lineage)
		  VALUES ('app-a1r', 'individual', 'full', 'draft', 'principal-owner', 'self_service',
		          'principal-owner', 'A', $1, 1, $2, $2, 'app-a1r')`, []any{pack.Edition, at}},
		{`INSERT INTO party
		  (reference, application, kind, owner, office, pack_version, revision,
		   display_name, created_at, updated_at)
		  VALUES ('party-a1r', 'app-a1r', 'individual', 'principal-owner', 'A', $1, 1,
		          'Wiring Taxpayer', $2, $2)`, []any{pack.Edition, at}},
		{`INSERT INTO party_profile_version (party, revision, profile, recorded_at)
		  VALUES ('party-a1r', 1, '{"contact":{"email":"owner@example.test"}}'::jsonb, $1)`, []any{at}},
		{`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		  VALUES ($1, 'party-a1r', '000000991', $2, 'active', $3)`,
			[]any{wiringTaxpayer, day, at}},
		{`INSERT INTO type_registration
		  (reference, taxpayer, type, state, requested_start, requester, requested_at,
		   pack_version, revision, created_at, updated_at)
		  VALUES ($1, $2, 'vat', 'active', $3, 'principal-owner', $4, $5, 1, $4, $4)`,
			[]any{wiringRegistration, wiringTaxpayer, day, at, pack.Edition}},
		{`INSERT INTO suspension_case
		  (reference, registration, tax_type, state, revision, supervisor, reason, created_at, updated_at)
		  VALUES ($1, $2, 'vat', 'opened', 1, 'principal-supervisor-a', 'unpaid', $3, $3)`,
			[]any{a1rCaseRef, wiringRegistration, at}},
	}
	for i, statement := range statements {
		if _, err := st.Exec(t.Context(), statement.query, statement.args...); err != nil {
			t.Fatalf("seed A1r case statement %d: %v", i+1, err)
		}
	}
}

func a1rSeedSnapshot(t *testing.T, st *store.Store, pack *countrypack.Pack, at time.Time, debitMinor int64) {
	t.Helper()
	_, err := st.Exec(t.Context(), `INSERT INTO registration_balance_snapshot
		(registration, tax_type, currency, cutoff, source_revision, debit_minor, credit_minor,
		 reserved_credit_minor, active_plan, unpaid, payment_notice_date, actor, request_id, received_at)
		VALUES ($1, 'vat', $2, $3, 'rev-pushed', $4, 0, 0, '', false, NULL,
		        'principal-service', 'req-a1r-seed', $3)`,
		wiringRegistration, pack.Currency, at, debitMinor)
	if err != nil {
		t.Fatalf("seed pushed snapshot: %v", err)
	}
}

func a1rPostReturn(t *testing.T, ledger *store.Store, c clock.Clock, pack *countrypack.Pack) {
	t.Helper()
	if err := accounting.LoadChart(t.Context(), ledger, pack.Accounting.Chart); err != nil {
		t.Fatalf("load accounting chart: %v", err)
	}
	service, err := accountingMovements(ledger, c, pack)
	if err != nil {
		t.Fatalf("build accounting service: %v", err)
	}
	payload, err := filing.BuildLiabilityHandoffRequested(accountingHandoffRequest(t))
	if err != nil {
		t.Fatalf("build handoff: %v", err)
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode handoff: %v", err)
	}
	receiver := accounting.HandoffReceiver{
		Store: ledger, Service: service,
		Intake: accounting.HandoffIntake{Pack: pack, Clock: c},
	}
	event := delivery.Event{
		Source: filing.Source,
		Type:   filing.EventType(filing.ActionLiabilityHandoffRequested),
		Data:   raw,
	}
	if err := receiver.SendEvent(t.Context(), "accounting", event); err != nil {
		t.Fatalf("post return handoff: %v", err)
	}
}

func a1rEnv(source string) func(string) string {
	return func(key string) string {
		if key == BalanceSourceEnv {
			return source
		}
		return ""
	}
}

func a1rService(t *testing.T, pack *countrypack.Pack, c clock.Clock,
	registry, ledger *store.Store, getenv func(string) string,
) *registration.Service {
	t.Helper()
	source, err := resolveBalanceSource(getenv)
	if err != nil {
		t.Fatalf("resolve balance source: %v", err)
	}
	opts := withBalancePort(nil, source, ledger, pack)
	return registration.NewService(registry, pack, nil, nil, nil, c, opts...)
}

func a1rGate(t *testing.T, svc *registration.Service) registration.SuspensionCheck {
	t.Helper()
	passed := registration.SuspensionCheckPassed
	out, err := svc.RecordSuspensionGate(t.Context(),
		auth.Principal{ID: "principal-service", Roles: []auth.Role{auth.RoleService}},
		"req-a1r-gate", a1rCaseRef, registration.SuspensionCheckBalances,
		registration.SuspensionGateDecisionRequest{Outcome: &passed})
	if err != nil {
		t.Fatalf("record balances gate: %v", err)
	}
	for _, check := range out.Checks {
		if check.Kind == registration.SuspensionCheckBalances {
			return check
		}
	}
	t.Fatalf("balances gate missing from %+v", out.Checks)
	return registration.SuspensionCheck{}
}

func a1rGateView(t *testing.T, svc *registration.Service) registration.SuspensionCaseCheck {
	t.Helper()
	view, err := svc.GetSuspensionCaseCheck(t.Context(),
		auth.Principal{ID: "principal-service", Roles: []auth.Role{auth.RoleService}}, "", a1rCaseRef)
	if err != nil {
		t.Fatalf("get suspension case check: %v", err)
	}
	return view
}

func TestA1rAccountingBalanceSourceSeesPostedReturnDebit(t *testing.T) {
	t.Parallel()
	_, registry, filingStore, ledger := openAccountingModuleStores(t)
	c, pack := a1rPack(t)
	at := c.Now()
	a1rSeedCase(t, registry, pack, at)
	env := fullEnvironment(t)
	env[BalanceSourceEnv] = string(BalanceSourceAccounting)
	services, err := Build(registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filingStore), WithAccountingStore(ledger))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	a1rPostReturn(t, ledger, c, pack)

	check := a1rGate(t, services.Registration)
	if check.Outcome != registration.SuspensionCheckPassed {
		t.Fatalf("balances gate = %+v, want passed", check)
	}
	for field, want := range map[string]string{
		"kind":             registration.BalanceKindDebit,
		"amount":           wiringAmount,
		"debit":            wiringAmount,
		"available_credit": "0.00",
	} {
		if got := check.Detail[field]; got != want {
			t.Fatalf("gate detail %s = %v, want %s", field, got, want)
		}
	}
}

func TestA8rRegistryBalanceAdapterReadsNoReportSnapshot(t *testing.T) {
	t.Parallel()
	_, ledger := a1rStores(t)
	c, pack := a1rPack(t)
	a1rPostReturn(t, ledger, c, pack)
	err := ledger.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "REVOKE SELECT ON accounting.report_snapshot FROM civiclevy_accounting_runtime"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "SET ROLE civiclevy_accounting_runtime")
		return err
	})
	if err != nil {
		t.Fatalf("revoke report snapshot: %v", err)
	}
	balance, err := newAccountingBalanceAdapter(ledger, pack).Balance(t.Context(), registration.BalanceQuery{
		Registration: wiringRegistration, TaxType: "vat", Currency: pack.Currency,
		Cutoff: c.Now(), FractionalDigits: pack.FractionalDigits,
	})
	if err != nil {
		t.Fatalf("registry balance = %+v, %v", balance, err)
	}
	if balance.Kind != registration.BalanceKindDebit || balance.Amount != wiringAmount {
		t.Fatalf("balance = %+v, want debit %s", balance, wiringAmount)
	}
}

func TestA1rIncompleteLedgerFailsBalanceGate(t *testing.T) {
	t.Parallel()
	registry, ledger := a1rStores(t)
	c, pack := a1rPack(t)
	at := c.Now()
	a1rSeedCase(t, registry, pack, at)
	if err := storetest.EnableAccountingSimulation(t.Context(), ledger); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Exec(t.Context(), `INSERT INTO accounting.handoff_acknowledgement
		(handoff_reference, source, request_digest, business_references, journal_reference, acknowledged_at)
		VALUES ('HO-A1R', 'urn:civiclevy:filing', repeat('a', 64), '["x"]'::jsonb, 'JRN-A1R', $1)`, at); err != nil {
		t.Fatalf("mark ledger import unfinished: %v", err)
	}
	svc := a1rService(t, pack, c, registry, ledger, a1rEnv(string(BalanceSourceAccounting)))

	check := a1rGate(t, svc)
	if check.Outcome != registration.SuspensionCheckFailed {
		t.Fatalf("balances gate = %+v, want failed", check)
	}
	if check.Detail["reason"] != "balance_incomplete" {
		t.Fatalf("gate reason = %v, want balance_incomplete", check.Detail["reason"])
	}
	if view := a1rGateView(t, svc); view.SuspensionPermitted {
		t.Fatalf("suspension permitted after incomplete balance: %+v", view)
	}
}

func TestA1rUnavailableLedgerDoesNotReadPushedSnapshot(t *testing.T) {
	t.Parallel()
	registry, _ := a1rStores(t)
	c, pack := a1rPack(t)
	at := c.Now()
	a1rSeedCase(t, registry, pack, at)
	a1rSeedSnapshot(t, registry, pack, at, 4250000)
	svc := a1rService(t, pack, c, registry, nil, a1rEnv(string(BalanceSourceAccounting)))

	check := a1rGate(t, svc)
	if check.Outcome != registration.SuspensionCheckFailed {
		t.Fatalf("balances gate = %+v, want failed", check)
	}
	if check.Detail["reason"] != "balance_unavailable" {
		t.Fatalf("gate reason = %v, want balance_unavailable", check.Detail["reason"])
	}
	if view := a1rGateView(t, svc); view.SuspensionPermitted {
		t.Fatalf("suspension permitted without ledger: %+v", view)
	}
	var snapshots int
	if err := registry.QueryRow(t.Context(),
		`SELECT count(*) FROM registration_balance_snapshot WHERE registration = $1`, wiringRegistration).Scan(&snapshots); err != nil {
		t.Fatalf("count pushed snapshots: %v", err)
	}
	if snapshots != 1 {
		t.Fatalf("pushed snapshots = %d, want the seeded one still present", snapshots)
	}
}

func TestA1rDefaultBalanceSourceKeepsLocalSnapshotAdapter(t *testing.T) {
	t.Parallel()
	registry, _ := a1rStores(t)
	c, pack := a1rPack(t)
	at := c.Now()
	a1rSeedCase(t, registry, pack, at)
	a1rSeedSnapshot(t, registry, pack, at, 4250000)
	svc := a1rService(t, pack, c, registry, nil, a1rEnv(""))

	check := a1rGate(t, svc)
	if check.Outcome != registration.SuspensionCheckPassed {
		t.Fatalf("balances gate = %+v, want passed from pushed snapshot", check)
	}
	if check.Detail["kind"] != registration.BalanceKindDebit || check.Detail["amount"] != wiringAmount {
		t.Fatalf("gate detail = %v, want debit %s", check.Detail, wiringAmount)
	}
}

func TestA1rBalanceSourceSelectionAndAdapterErrors(t *testing.T) {
	t.Parallel()
	c, pack := a1rPack(t)
	assertBalanceSourceSelection(t)
	assertBalanceSourceBuildRefusal(t, pack, c)
	assertAccountingBalanceAdapterErrors(t, pack, c)
}

func assertBalanceSourceSelection(t *testing.T) {
	t.Helper()
	for input, want := range map[string]BalanceSource{
		"":                              BalanceSourceLocal,
		string(BalanceSourceAccounting): BalanceSourceAccounting,
	} {
		got, err := resolveBalanceSource(func(key string) string {
			if key == BalanceSourceEnv {
				return input
			}
			return ""
		})
		if err != nil || got != want {
			t.Fatalf("resolveBalanceSource(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	if source, err := resolveBalanceSource(nil); err != nil || source != BalanceSourceLocal {
		t.Fatalf("resolveBalanceSource(nil) = %q, %v; want local", source, err)
	}
	if _, err := resolveBalanceSource(a1rEnv("snapshot")); err == nil || !strings.Contains(err.Error(), "unsupported source") {
		t.Fatalf("resolveBalanceSource(snapshot) = %v, want unsupported source", err)
	}
}

func assertBalanceSourceBuildRefusal(t *testing.T, pack *countrypack.Pack, c clock.Clock) {
	t.Helper()
	if _, err := Build(nil, pack, c, a1rEnv("snapshot"),
		slog.New(slog.DiscardHandler)); err == nil || !strings.Contains(err.Error(), "configure balance source") {
		t.Fatalf("Build with unknown balance source = %v, want configuration refusal", err)
	}
}

func assertAccountingBalanceAdapterErrors(t *testing.T, pack *countrypack.Pack, c clock.Clock) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := newAccountingBalanceAdapter(nil, pack).Balance(ctx, registration.BalanceQuery{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled balance query = %v, want context canceled", err)
	}
	q := registration.BalanceQuery{Registration: wiringRegistration, TaxType: "vat",
		Currency: pack.Currency, Cutoff: c.Now(), FractionalDigits: 2}
	if _, err := newAccountingBalanceAdapter(nil, pack).Balance(t.Context(), q); !errors.Is(err, registration.ErrBalanceUnavailable) {
		t.Fatalf("nil ledger balance = %v, want balance unavailable", err)
	}
	if got := withBalancePort(nil, BalanceSourceLocal, nil, pack); len(got) != 0 {
		t.Fatalf("local balance source attached %d ports", len(got))
	}
}
