package wiring

import (
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	acct "github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestAccountingModeNormalizesAndDefaults(t *testing.T) {
	t.Parallel()
	for input, want := range map[AccountingMode]AccountingMode{
		"":                      AccountingModeSimulated,
		AccountingModeSimulated: AccountingModeSimulated,
		AccountingModeReal:      AccountingModeReal,
	} {
		got, err := normalizeAccountingMode(input)
		if err != nil || got != want {
			t.Fatalf("normalizeAccountingMode(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	if _, err := normalizeAccountingMode("bogus"); err == nil {
		t.Fatal("normalizeAccountingMode(bogus) returned nil error")
	}
}

type accountingModeRefusalCase struct {
	name string
	mode AccountingMode
	env  string
}

func TestAccountingModeRefusesUnknownValue(t *testing.T) {
	t.Parallel()
	_, registry, filingStore, ledgerStore := openAccountingModuleStores(t)
	base := fullEnvironment(t)
	for _, tc := range []accountingModeRefusalCase{
		{name: "option", mode: "other"},
		{name: "environment", env: "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertAccountingModeRefused(t, registry, filingStore, ledgerStore, base, tc)
		})
	}
}

func assertAccountingModeRefused(t *testing.T, registry, filingStore, ledgerStore *store.Store,
	base map[string]string, tc accountingModeRefusalCase,
) {
	t.Helper()
	c, pack := wiringPack(t)
	env := maps.Clone(base)
	if tc.env != "" {
		env[AccountingModeEnv] = tc.env
	}
	opts := []BuildOption{WithFilingStore(filingStore), WithAccountingStore(ledgerStore)}
	if tc.mode != "" {
		opts = append(opts, WithAccountingMode(tc.mode))
	}
	services, err := Build(registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), opts...)
	if err == nil || services != nil {
		t.Fatalf("Build = %v, %v; want refusal", services, err)
	}
	for _, allowed := range []string{`"simulated"`, `"real"`} {
		if !strings.Contains(err.Error(), allowed) {
			t.Fatalf("Build error = %q, want it to name %s", err, allowed)
		}
	}
}

func TestRealAccountingModeDeliversHandoffToRealJournalOnly(t *testing.T) {
	t.Parallel()
	_, registry, filingStore, ledgerStore := openAccountingModuleStores(t)
	instant := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	env := fullEnvironment(t)
	env[AccountingModeEnv] = string(AccountingModeReal)
	services, err := BuildContext(t.Context(), registry, pack, c,
		func(key string) string { return env[key] }, slog.New(slog.DiscardHandler),
		WithFilingStore(filingStore), WithAccountingStore(ledgerStore))
	if err != nil {
		t.Fatalf("BuildContext: %v", err)
	}
	if services.AccountingMode != AccountingModeReal {
		t.Fatalf("AccountingMode = %q, want real", services.AccountingMode)
	}
	seedAccountingWiringHandoff(t, registry, filingStore, instant)
	appendAccountingHandoffEvent(t, filingStore, "first", 1, instant)
	assertAccountingDispatch(t, services.Dispatcher, 1, 0)
	if got := countRows(t, ledgerStore, `SELECT count(*) FROM ledger_journal`); got != 1 {
		t.Fatalf("real journal rows = %d, want 1", got)
	}
	if got := countRows(t, ledgerStore,
		`SELECT count(*) FROM ledger_entry WHERE source = $1`, "urn:civiclevy:filing"); got != 1 {
		t.Fatalf("real filing entries = %d, want 1", got)
	}
	if got := accountingJournalCount(t, ledgerStore); got != 0 {
		t.Fatalf("simulated journal rows = %d, want 0", got)
	}
	if got := countRows(t, ledgerStore,
		`SELECT count(*) FROM accounting.handoff_acknowledgement`); got != 0 {
		t.Fatalf("simulated acknowledgements = %d, want 0", got)
	}
}

func TestSimulatedAccountingModeRefusesAfterRealJournalMovedOn(t *testing.T) {
	t.Parallel()
	_, registry, filingStore, ledgerStore := openAccountingModuleStores(t)
	instant := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	c := clock.NewFixedClock(instant)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	if err := acct.LoadChart(t.Context(), ledgerStore, pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	finishHandoffImport(t, &Stores{Filing: filingStore, Accounting: ledgerStore}, pack, c)
	dispatcher, err := buildEventDeliveryWithModules(registry,
		deliveryModuleStores{filing: filingStore, accounting: ledgerStore, accountingMode: AccountingModeReal},
		c, func(string) string { return "" }, slog.New(slog.DiscardHandler), nil)
	if err != nil {
		t.Fatal(err)
	}
	seedAccountingWiringHandoff(t, registry, filingStore, instant)
	appendAccountingHandoffEvent(t, filingStore, "first", 1, instant)
	assertAccountingDispatch(t, dispatcher, 1, 0)
	env := fullEnvironment(t)
	env[AccountingModeEnv] = string(AccountingModeSimulated)
	services, err := Build(registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filingStore), WithAccountingStore(ledgerStore))
	if err == nil || services != nil || !errors.Is(err, acct.ErrAccountingModeRegression) {
		t.Fatalf("simulated start = %v, %v; want %v", services, err, acct.ErrAccountingModeRegression)
	}
	if !strings.Contains(err.Error(), "accounting_mode_regression") {
		t.Fatalf("simulated start error = %q, want accounting_mode_regression", err)
	}
}

func TestAccountingModeKeepsTaskRoutingOnLocalRouter(t *testing.T) {
	t.Parallel()
	for _, mode := range []AccountingMode{AccountingModeSimulated, AccountingModeReal} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			_, registry, filingStore, ledgerStore := openAccountingModuleStores(t)
			instant := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
			c := clock.NewFixedClock(instant)
			dispatcher, err := buildEventDeliveryWithModules(registry,
				deliveryModuleStores{filing: filingStore, accounting: ledgerStore, accountingMode: mode},
				c, func(string) string { return "" }, slog.New(slog.DiscardHandler), nil)
			if err != nil {
				t.Fatal(err)
			}
			event := appendAccountingTaskEvent(t, registry, instant)
			assertAccountingDispatch(t, dispatcher, 1, 0)
			applied := countRows(t, registry,
				`SELECT count(*) FROM receiver_applied_change WHERE receiver = $1 AND event_id = $2`,
				outbox.TaskDestinationAccounting, event.ID)
			if applied != 1 {
				t.Fatalf("task applied rows = %d, want 1", applied)
			}
			if got := accountingJournalCount(t, ledgerStore); got != 0 {
				t.Fatalf("simulated journal rows = %d, want 0", got)
			}
			if got := countRows(t, ledgerStore, `SELECT count(*) FROM ledger_journal`); got != 0 {
				t.Fatalf("real journal rows = %d, want 0", got)
			}
		})
	}
}

type accountingModeReadinessCase struct {
	name string
	env  string
	want AccountingMode
}

func TestAccountingModeReadinessReportsSelectedMode(t *testing.T) {
	t.Parallel()
	for _, tc := range []accountingModeReadinessCase{
		{name: "default", want: AccountingModeSimulated},
		{name: "real", env: string(AccountingModeReal), want: AccountingModeReal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertAccountingModeReadiness(t, tc)
		})
	}
}

func assertAccountingModeReadiness(t *testing.T, tc accountingModeReadinessCase) {
	t.Helper()
	_, registry, filingStore, ledgerStore := openAccountingModuleStores(t)
	c, pack := wiringPack(t)
	env := fullEnvironment(t)
	if tc.env != "" {
		env[AccountingModeEnv] = tc.env
	}
	logger := slog.New(slog.DiscardHandler)
	services, err := Build(registry, pack, c, func(key string) string { return env[key] }, logger,
		WithFilingStore(filingStore), WithAccountingStore(ledgerStore))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	if services.AccountingMode != tc.want {
		t.Fatalf("AccountingMode = %q, want %q", services.AccountingMode, tc.want)
	}
	stores := &Stores{Registry: registry, Filing: filingStore, Accounting: ledgerStore}
	if details, err := stores.ReadinessDetails(t.Context()); details != nil || err != nil {
		t.Fatalf("readiness details before selection = %v, %v, want nil", details, err)
	}
	stores.SetAccountingMode(services.AccountingMode)
	h := NewHTTPServer(c, stores, logger,
		auth.NewSyntheticResolver(DemoPrincipals()), Routes(pack, services)).Handler
	state := "pending"
	if tc.want == AccountingModeReal {
		state = "finished"
	}
	assertCutoverReadiness(t, h, tc.want, state, "0")
}

func assertCutoverReadiness(t *testing.T, h http.Handler, mode AccountingMode, state, imported string) {
	t.Helper()
	rec := serve(t, h, http.MethodGet, "/readyz", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("/readyz = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode readyz: %v", err)
	}
	if body["status"] != "ready" || body["accounting_mode"] != string(mode) ||
		body["accounting_import_state"] != state || body["accounting_handoffs_imported"] != imported {
		t.Fatalf("readyz body = %v, want ready in %s with import %s and %s handoffs", body, mode, state, imported)
	}
}
