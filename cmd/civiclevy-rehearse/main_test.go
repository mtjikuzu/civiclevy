package main

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/bankfile"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	testSchemaArg    = "-schema"
	testDatabaseArg  = "-database-url"
	testSchemaPath   = "schema.xsd"
	testDocumentPath = "document.xml"
	testProviderName = "example_bank"
	testDatabaseURL  = "postgres://example"
	testTestDay      = "2026-12-15"
	testZeroValue    = "0"
	testSecretValue  = "secret"
	testCallbackRef  = "ref"
)

func fixedTestClock() clock.Clock {
	return clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
}

func mustTestPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(fixedTestClock())
	if err != nil {
		t.Fatal(err)
	}
	return pack
}

func TestParseConfigDefaultsAndValidation(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string {
		switch key {
		case "DATABASE_URL":
			return testDatabaseURL
		case providerCallbackKeysEnv:
			return `{"example_bank":"secret"}`
		}
		return ""
	}
	cfg, err := parseConfig([]string{testSchemaArg, testSchemaPath}, getenv)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DatabaseURL != testDatabaseURL || cfg.SchemaPath != testSchemaPath ||
		cfg.LookupSamples != defaultLookupSamples || cfg.CallbackSamples != defaultCallbackCount ||
		cfg.RiskSamples != defaultRiskSamples || cfg.StatementLines != defaultStatements ||
		cfg.PayoutInstructions != defaultPayoutCount || cfg.CallbackSecrets == "" {
		t.Fatalf("default config = %+v", cfg)
	}
	cases := []struct {
		name string
		args []string
		env  func(string) string
	}{
		{"missing database", []string{testSchemaArg, testSchemaPath}, nil},
		{"missing schema", []string{testDatabaseArg, testDatabaseURL}, nil},
		{"unknown flag", []string{"-unknown"}, getenv},
		{"positional argument", []string{testSchemaArg, testSchemaPath, "extra"}, getenv},
		{"zero lookup samples", []string{testSchemaArg, testSchemaPath, "-lookup-samples", testZeroValue}, getenv},
		{"zero callback samples", []string{testSchemaArg, testSchemaPath, "-callback-samples", testZeroValue}, getenv},
		{"zero risk samples", []string{testSchemaArg, testSchemaPath, "-risk-samples", testZeroValue}, getenv},
		{"zero statement lines", []string{testSchemaArg, testSchemaPath, "-statement-lines", testZeroValue}, getenv},
		{"zero payout instructions", []string{testSchemaArg, testSchemaPath, "-payout-instructions", testZeroValue}, getenv},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := parseConfig(tc.args, tc.env); err == nil {
				t.Fatalf("parseConfig(%v) succeeded", tc.args)
			}
		})
	}
}

func TestPercentilePicksRankedSample(t *testing.T) {
	t.Parallel()
	samples := []time.Duration{
		5 * time.Millisecond, 1 * time.Millisecond, 4 * time.Millisecond,
		2 * time.Millisecond, 3 * time.Millisecond,
	}
	cases := []struct {
		fraction float64
		want     time.Duration
	}{
		{0.5, 3 * time.Millisecond},
		{0.99, 5 * time.Millisecond},
		{0, 1 * time.Millisecond},
		{2, 5 * time.Millisecond},
	}
	for _, tc := range cases {
		if got := percentile(samples, tc.fraction); got != tc.want {
			t.Fatalf("percentile(%v) = %s, want %s", tc.fraction, got, tc.want)
		}
	}
	if percentile(nil, 0.99) != 0 {
		t.Fatal("empty percentile is nonzero")
	}
	if samples[0] != 5*time.Millisecond {
		t.Fatal("percentile changed its input")
	}
}

func TestRenderMeasuresAndAllPassed(t *testing.T) {
	t.Parallel()
	measures := []measurement{
		{Name: measureReference, Measured: "p99=1ms", Target: "<= 200ms", Passed: true},
		{Name: measureSchema, Measured: "failed: bad", Target: "must pass", Passed: false},
	}
	var out bytes.Buffer
	renderMeasures(&out, measures)
	for _, want := range []string{measureReference, "p99=1ms", "target <= 200ms", "PASS",
		measureSchema, "failed: bad", "target must pass", "FAIL"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("rendered output missing %q:\n%s", want, out.String())
		}
	}
	if allPassed(measures) {
		t.Fatal("allPassed accepted a failed measure")
	}
	if !allPassed(measures[:1]) || allPassed(nil) {
		t.Fatal("allPassed handled boundary cases wrongly")
	}
}

func TestStartReportsConfigAndRunErrors(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := start(t.Context(), []string{"-unknown"}, &stdout, &stderr, nil, dependencies{}); code != 1 {
		t.Fatalf("bad flag exit = %d, want 1", code)
	}
	if stdout.Len() != 0 || !strings.Contains(stderr.String(), commandName) {
		t.Fatalf("bad flag output stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	stderr.Reset()
	schema := filepath.Join(t.TempDir(), testSchemaPath)
	if err := os.WriteFile(schema, []byte("<schema/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	code := start(t.Context(), []string{testSchemaArg, schema, testDatabaseArg, "://bad"},
		&stdout, &stderr, nil, dependencies{})
	if code != 1 || !strings.Contains(stderr.String(), "open payments store") {
		t.Fatalf("bad database exit=%d stderr=%q", code, stderr.String())
	}
}

func TestEnsureSchemaFileRejectsMissingAndDirectory(t *testing.T) {
	t.Parallel()
	if err := ensureSchemaFile(""); err == nil {
		t.Fatal("empty schema path succeeded")
	}
	if err := ensureSchemaFile(filepath.Join(t.TempDir(), "absent.xsd")); err == nil {
		t.Fatal("missing schema file succeeded")
	}
	if err := ensureSchemaFile(t.TempDir()); err == nil {
		t.Fatal("directory schema path succeeded")
	}
}

func TestStatementFileAndParsing(t *testing.T) {
	t.Parallel()
	pack := mustTestPack(t)
	content, err := statementFile(pack, 2, testTestDay, 500, 3)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := bankfile.ParseCSV(content, pack.FractionalDigits)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.SequenceNo != 2 || parsed.OpeningBalance != 500 || parsed.ClosingBalance != 503 ||
		len(parsed.Lines) != 3 {
		t.Fatalf("parsed statement = %+v", parsed)
	}
	if parsed.Lines[0].EntryReference != "RH000000001" || parsed.Lines[2].Amount != 1 {
		t.Fatalf("parsed lines = %+v", parsed.Lines)
	}
	if _, err := statementFile(pack, 1, testTestDay, 0, 0); err == nil {
		t.Fatal("zero statement lines succeeded")
	}
	if _, err := statementFile(pack, 1, testTestDay, 1<<63-1, 1); err == nil {
		t.Fatal("overflowing statement succeeded")
	}
}

func TestCallbackSecretsAndProviderSelection(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "not json", "{}"} {
		if _, err := parseCallbackSecrets(raw); err == nil {
			t.Fatalf("parseCallbackSecrets(%q) succeeded", raw)
		}
	}
	secrets, err := parseCallbackSecrets(`{"example_bank":"secret","other":"other-secret"}`)
	if err != nil || len(secrets) != 2 {
		t.Fatalf("secrets = %+v, %v", secrets, err)
	}
	pack := mustTestPack(t)
	provider, secret, err := chooseProvider(pack, secrets, testProviderName)
	if err != nil || provider != testProviderName || secret != testSecretValue {
		t.Fatalf("requested provider = %q %q %v", provider, secret, err)
	}
	provider, secret, err = chooseProvider(pack, secrets, "")
	if err != nil || provider != testProviderName || secret != testSecretValue {
		t.Fatalf("default provider = %q %q %v", provider, secret, err)
	}
	if _, _, err := chooseProvider(pack, secrets, "missing"); err == nil {
		t.Fatal("unknown requested provider succeeded")
	}
	if _, _, err := chooseProvider(pack, map[string]string{"unknown": "s"}, ""); err == nil {
		t.Fatal("provider without pack channel succeeded")
	}
	if _, _, err := chooseProvider(pack, nil, ""); err == nil {
		t.Fatal("empty secrets succeeded")
	}
}

func TestShortDetailFlattensAndTruncates(t *testing.T) {
	t.Parallel()
	if got := shortDetail(" one\n two\tthree "); got != "one two three" {
		t.Fatalf("shortDetail = %q", got)
	}
	long := strings.Repeat("x", detailLimit+20)
	got := shortDetail(long)
	if len(got) != detailLimit+3 || !strings.HasSuffix(got, "...") {
		t.Fatalf("long shortDetail length = %d", len(got))
	}
}

func TestMeasureRiskScoreAndInvalidPack(t *testing.T) {
	t.Parallel()
	pack := mustTestPack(t)
	item, err := measureRiskScore(pack, fixedTestClock(), 4)
	if err != nil || !item.Passed || item.Name != measureRisk || !strings.HasPrefix(item.Measured, "p99=") {
		t.Fatalf("risk measure = %+v, %v", item, err)
	}
	bad := &countrypack.Pack{FractionalDigits: 2, Payments: countrypack.PaymentsPolicy{
		Risk: countrypack.PaymentsRiskPolicy{StructuringBand: "not money"},
	}}
	if _, err := measureRiskScore(bad, fixedTestClock(), 1); err == nil {
		t.Fatal("invalid risk pack succeeded")
	}
}

func TestMeasurePayoutFileReportsBuildAndValidation(t *testing.T) {
	t.Parallel()
	pack := mustTestPack(t)
	cfg := config{SchemaPath: testSchemaPath, PayoutInstructions: 3}
	var seen []byte
	validator := func(_ context.Context, schema, document string) error {
		if schema != testSchemaPath {
			t.Fatalf("schema path = %q", schema)
		}
		data, err := os.ReadFile(document)
		if err != nil {
			return err
		}
		seen = append([]byte(nil), data...)
		return nil
	}
	measures, err := measurePayoutFile(t.Context(), pack, fixedTestClock(), cfg, validator)
	if err != nil || len(measures) != 2 {
		t.Fatalf("measures = %+v, %v", measures, err)
	}
	if !measures[0].Passed || measures[0].Name != measurePayout ||
		!measures[1].Passed || measures[1].Name != measureSchema {
		t.Fatalf("payout measures = %+v", measures)
	}
	if !bytes.Contains(seen, []byte("<NbOfTxs>3</NbOfTxs>")) || !bytes.Contains(seen, []byte("</Document>")) {
		t.Fatalf("validated document = %s", seen)
	}
	failing := func(context.Context, string, string) error {
		return errors.New("schema\nrejected")
	}
	measures, err = measurePayoutFile(t.Context(), pack, fixedTestClock(), cfg, failing)
	if err != nil || len(measures) != 2 || measures[1].Passed ||
		!strings.Contains(measures[1].Measured, "failed: schema rejected") {
		t.Fatalf("failed validation measures = %+v, %v", measures, err)
	}
}

func TestValidateWithXMLLintUsesCommandStatus(t *testing.T) {
	dir := t.TempDir()
	capture := filepath.Join(dir, "args.txt")
	writeScript(t, dir, xmllintCommand, "#!/bin/sh\nprintf '%s\\n' \"$@\" > \""+capture+"\"\nexit 0\n")
	t.Setenv("PATH", dir)
	if err := validateWithXMLLint(t.Context(), testSchemaPath, testDocumentPath); err != nil {
		t.Fatalf("valid xmllint run = %v", err)
	}
	captured, err := os.ReadFile(capture)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Fields(string(captured))
	want := []string{"--noout", "--schema", testSchemaPath, testDocumentPath}
	if strings.Join(args, " ") != strings.Join(want, " ") {
		t.Fatalf("xmllint args = %v, want %v", args, want)
	}
	writeScript(t, dir, xmllintCommand, "#!/bin/sh\necho 'schema failure'\nexit 3\n")
	err = validateWithXMLLint(t.Context(), testSchemaPath, testDocumentPath)
	if err == nil || !strings.Contains(err.Error(), "schema failure") {
		t.Fatalf("failing xmllint = %v", err)
	}
	writeScript(t, dir, xmllintCommand, "#!/bin/sh\nexit 2\n")
	if err := validateWithXMLLint(t.Context(), testSchemaPath, testDocumentPath); err == nil ||
		!strings.Contains(err.Error(), xmllintCommand) {
		t.Fatalf("silent failing xmllint = %v", err)
	}
	t.Setenv("PATH", t.TempDir())
	if err := validateWithXMLLint(t.Context(), testSchemaPath, testDocumentPath); err == nil {
		t.Fatal("missing xmllint succeeded")
	}
}

func writeScript(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestCIWorkflowDoesNotRunRehearsal(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(string(data)), "rehearse") {
		t.Fatal("CI workflow runs or mentions the rehearsal command")
	}
}

func TestRehearsalRegistryReturnsEmptyFacts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	var registry rehearsalRegistry
	if facts, err := registry.Registration(ctx, "REG-1"); err != nil || facts != (payments.RegistrationFacts{}) {
		t.Fatalf("registration = %+v, %v", facts, err)
	}
	if scope, err := registry.AccountScope(ctx, "TP-1", "actor"); err != nil || scope.Owner != "" {
		t.Fatalf("account scope = %+v, %v", scope, err)
	}
	if status, err := registry.SellerVATStatus(ctx, "VAT-1"); err != nil || status != payments.VATStatusInactive {
		t.Fatalf("seller status = %q, %v", status, err)
	}
	if name, err := registry.PayerDisplayName(ctx, "TP-1"); err != nil || name != "" {
		t.Fatalf("payer name = %q, %v", name, err)
	}
	if requests, err := registry.OpenClosureRefundRequests(ctx); err != nil || len(requests) != 0 {
		t.Fatalf("closure requests = %+v, %v", requests, err)
	}
}

func TestCheckCallbackReceiptRejectsBadReplies(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"refused", 403, `{"detail":"denied"}`, "answered 403"},
		{"malformed", 200, "not json", "decode callback receipt"},
		{"mismatch", 200, `{"provider":"other","provider_reference":"ref","state":"recorded"}`, "unexpected"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			rec.Code = tc.status
			_, _ = rec.Body.WriteString(tc.body)
			err := checkCallbackReceipt(rec, testProviderName, testCallbackRef)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("receipt error = %v, want %q", err, tc.want)
			}
		})
	}
	rec := httptest.NewRecorder()
	rec.Code = 200
	_, _ = rec.Body.WriteString(`{"provider":"example_bank","provider_reference":"ref","state":"recorded"}`)
	if err := checkCallbackReceipt(rec, testProviderName, testCallbackRef); err != nil {
		t.Fatalf("valid receipt = %v", err)
	}
}

func TestStatementUploadRequiresReconcileRole(t *testing.T) {
	t.Parallel()
	pack := mustTestPack(t)
	pack.Permissions = map[string][]string{}
	if _, err := statementUploadRequest(t.Context(), pack, "collections", []byte("data")); err == nil {
		t.Fatal("upload request without reconcile role succeeded")
	}
	empty := &countrypack.Pack{}
	if _, ok := csvBankAccount(empty); ok {
		t.Fatal("empty pack reported a CSV bank account")
	}
	if _, err := statementFile(&countrypack.Pack{FractionalDigits: -1}, 1, testTestDay, 0, 1); err == nil {
		t.Fatal("invalid money scale built a statement")
	}
	if _, err := measurePayoutFile(t.Context(), &countrypack.Pack{}, fixedTestClock(),
		config{PayoutInstructions: 1}, func(context.Context, string, string) error { return nil }); err == nil {
		t.Fatal("invalid pack built a payout file")
	}
}

func TestBuildPayoutFileRejectsInvalidPayingAccount(t *testing.T) {
	t.Parallel()
	pack := mustTestPack(t)
	pack.Payments.Payouts.PayingAccount = "bad-account"
	if _, _, err := buildPayoutFile(pack, fixedTestClock(), 1); err == nil {
		t.Fatal("invalid paying account built a payout file")
	}
	pack = mustTestPack(t)
	pack.Currency = "XXX"
	pack.Payments.Payouts.FileCurrency = ""
	if data, _, err := buildPayoutFile(pack, fixedTestClock(), 1); err != nil || len(data) == 0 {
		t.Fatalf("fallback currency payout = %d bytes, %v", len(data), err)
	}
	if _, err := measureStatement(t.Context(), &countrypack.Pack{}, fixedTestClock(), nil, 1); err == nil {
		t.Fatal("statement measure without a CSV bank account succeeded")
	}
}
