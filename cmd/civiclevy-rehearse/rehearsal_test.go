package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/payments/payref"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const rehearsalTestSecrets = `{"example_bank":"rehearsal-secret"}`

type rehearsalFixture struct {
	config    config
	payments  *payments.Store
	ledger    *accounting.Store
	getenv    func(string) string
	deps      dependencies
	validated *bool
}

func newRehearsalFixture(t *testing.T) rehearsalFixture {
	t.Helper()
	url := storetest.MigratedURL(t)
	ctx := t.Context()
	c := fixedTestClock()
	paymentsStore, err := payments.OpenStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(paymentsStore.Close)
	applyGrants(t, paymentsStore.ApplyRuntimeGrants(ctx))
	ledgerStore, err := accounting.OpenStore(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ledgerStore.Close)
	applyGrants(t, ledgerStore.ApplyRuntimeGrants(ctx))
	seedRehearsalOrder(t, paymentsStore, c)
	schema := filepath.Join(t.TempDir(), "pain.001.xsd")
	if err := os.WriteFile(schema, []byte("<schema/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := config{
		DatabaseURL: url, SchemaPath: schema, CallbackSecrets: rehearsalTestSecrets,
		LookupSamples: 3, CallbackSamples: 3, RiskSamples: 5, StatementLines: 4, PayoutInstructions: 5,
	}
	getenv := func(key string) string {
		if key == providerCallbackKeysEnv {
			return rehearsalTestSecrets
		}
		return ""
	}
	validator, validated := captureDocument(cfg.SchemaPath)
	return rehearsalFixture{config: cfg, payments: paymentsStore, ledger: ledgerStore,
		getenv: getenv, deps: dependencies{clock: c, validateSchema: validator},
		validated: validated}
}

func applyGrants(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func seedRehearsalOrder(t *testing.T, st *payments.Store, c clock.Clock) {
	t.Helper()
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	refs := pack.Payments.References
	reference, err := payref.Build(refs.Kind, refs.Prefix, refs.TaxTypeHints["vat"], "00001")
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Exec(t.Context(), `INSERT INTO payments.payment_order
		(reference, kind, state, currency, amount_minor, due_date, account_revision,
		 revenue_code, payer_text, created_at, updated_at)
		VALUES ($1,'non_tax','issued',$2,1200,'2026-12-15',0,'fees','Rehearsal payer',$3,$3)`,
		reference, pack.Currency, c.Now())
	if err != nil {
		t.Fatal(err)
	}
}

func captureDocument(wantSchema string) (schemaValidator, *bool) {
	seen := false
	validator := func(_ context.Context, schema, document string) error {
		seen = true
		if schema != wantSchema {
			return errors.New("unexpected schema path")
		}
		data, err := os.ReadFile(document)
		if err != nil {
			return err
		}
		if !bytes.Contains(data, []byte("<NbOfTxs>5</NbOfTxs>")) {
			return errors.New("unexpected payout document")
		}
		return nil
	}
	return validator, &seen
}

func fixtureArgs(cfg config) []string {
	return []string{
		"-schema", cfg.SchemaPath,
		"-database-url", cfg.DatabaseURL,
		"-lookup-samples", "3",
		"-callback-samples", "3",
		"-risk-samples", "5",
		"-statement-lines", "4",
		"-payout-instructions", "5",
	}
}

func TestRehearsalCommandPrintsEveryMeasureBesideTarget(t *testing.T) {
	t.Parallel()
	f := newRehearsalFixture(t)
	var stdout, stderr bytes.Buffer
	code := start(t.Context(), fixtureArgs(f.config), &stdout, &stderr, f.getenv, f.deps)
	if code != 0 {
		t.Fatalf("rehearsal exit=%d stdout=%s stderr=%s", code, stdout.String(), stderr.String())
	}
	if !*f.validated {
		t.Fatal("schema validator was not called")
	}
	for _, name := range []string{measureReference, measureCallback, measureRisk,
		measureStatementName, measurePayout, measureSchema} {
		line := outputLine(t, stdout.String(), name)
		if !strings.Contains(line, "target") || !strings.Contains(line, "PASS") {
			t.Fatalf("measure %q line lacks target or pass: %q", name, line)
		}
	}
	assertRehearsalRows(t, f)
}

func TestRehearsalCommandFailsWhenSchemaRejectsDocument(t *testing.T) {
	t.Parallel()
	f := newRehearsalFixture(t)
	f.deps.validateSchema = func(context.Context, string, string) error {
		return errors.New("schema rejected")
	}
	var stdout, stderr bytes.Buffer
	code := start(t.Context(), fixtureArgs(f.config), &stdout, &stderr, f.getenv, f.deps)
	if code != 1 || !strings.Contains(stderr.String(), "targets were missed") {
		t.Fatalf("failed validation exit=%d stderr=%q", code, stderr.String())
	}
	line := outputLine(t, stdout.String(), measureSchema)
	if !strings.Contains(line, "FAIL") || !strings.Contains(line, "schema rejected") {
		t.Fatalf("schema failure line = %q", line)
	}
}

func TestRehearsalCommandNeedsCallbackSecretsAndIssuedOrder(t *testing.T) {
	t.Parallel()
	f := newRehearsalFixture(t)
	f.config.CallbackSecrets = ""
	if _, err := runRehearsal(t.Context(), f.config, f.deps); err == nil {
		t.Fatal("rehearsal without callback secrets succeeded")
	}
	f.config.CallbackSecrets = rehearsalTestSecrets
	if _, err := f.payments.Exec(t.Context(), `UPDATE payments.payment_order SET state='paid'`); err != nil {
		t.Fatal(err)
	}
	f.deps.validateSchema = func(context.Context, string, string) error { return nil }
	if _, err := runRehearsal(t.Context(), f.config, f.deps); err == nil {
		t.Fatal("rehearsal without an issued order succeeded")
	}
}

func outputLine(t *testing.T, output, name string) string {
	t.Helper()
	for _, line := range strings.Split(output, "\n") {
		if strings.HasPrefix(line, name+" ") {
			return line
		}
	}
	t.Fatalf("output has no line for %s:\n%s", name, output)
	return ""
}

func assertRehearsalRows(t *testing.T, f rehearsalFixture) {
	t.Helper()
	var statements, events int
	if err := f.ledger.QueryRow(t.Context(),
		`SELECT count(*) FROM accounting.bank_statement_line`).Scan(&statements); err != nil {
		t.Fatal(err)
	}
	if err := f.payments.QueryRow(t.Context(),
		`SELECT count(*) FROM payments.provider_event`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if statements != 4 || events != 3 {
		t.Fatalf("statement lines=%d provider events=%d, want 4 and 3", statements, events)
	}
}
