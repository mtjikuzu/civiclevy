package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/bankfile"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/payments/iso20022"
	"github.com/mtjikuzu/civiclevy/internal/payments/risk"
)

const (
	providerCallbackKeysEnv = "CIVICLEVY_PAYMENT_PROVIDER_CALLBACK_KEYS"
	rehearsalRole           = "rehearsal"
	rehearsalOffice         = "A"
	statementMatched        = "matched"
	referencePathBase       = "/api/v1/payment-references/"
	callbackPathBase        = "/api/v1/payment-providers/"
	callbackPathEnd         = "/callbacks"
	measureReference        = "reference_lookup_p99"
	measureCallback         = "callback_ack_p99"
	measureRisk             = "risk_scoring_p99"
	measureStatementName    = "statement_intake"
	measurePayout           = "payout_file_build"
	measureSchema           = "schema_validation"
	payoutMessageID         = "REHEARSAL-PAYOUT"
	statementLimit          = 64 << 20
	detailLimit             = 160
)

type rehearsalRegistry struct{}

func (rehearsalRegistry) Registration(context.Context, string) (payments.RegistrationFacts, error) {
	return payments.RegistrationFacts{}, nil
}

func (rehearsalRegistry) AccountScope(context.Context, string, domain.PrincipalID) (payments.AccountScope, error) {
	return payments.AccountScope{}, nil
}

func (rehearsalRegistry) SellerVATStatus(context.Context, string) (payments.VATStatus, error) {
	return payments.VATStatusInactive, nil
}

func (rehearsalRegistry) PayerDisplayName(context.Context, string) (string, error) {
	return "", nil
}

func (rehearsalRegistry) OpenClosureRefundRequests(context.Context) ([]payments.ClosureRefundRequest, error) {
	return nil, nil
}

func runRehearsal(ctx context.Context, cfg config, deps dependencies) ([]measurement, error) {
	if err := ensureSchemaFile(cfg.SchemaPath); err != nil {
		return nil, err
	}
	c := deps.clock
	if c == nil {
		c = clock.RealClock{}
	}
	validator := deps.validateSchema
	if validator == nil {
		validator = validateWithXMLLint
	}
	pack, err := countrypack.Default(c)
	if err != nil {
		return nil, fmt.Errorf("load country pack: %w", err)
	}
	paymentsStore, err := payments.OpenStore(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("open payments store: %w", err)
	}
	defer paymentsStore.Close()
	if err := paymentsStore.Ready(ctx); err != nil {
		return nil, fmt.Errorf("payments store is not migrated: %w", err)
	}
	accountingStore, err := accounting.OpenStore(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, fmt.Errorf("open accounting store: %w", err)
	}
	defer accountingStore.Close()
	if err := accountingStore.Ready(ctx); err != nil {
		return nil, fmt.Errorf("accounting store is not migrated: %w", err)
	}
	lookup, err := measureReferenceLookup(ctx, pack, c, paymentsStore, cfg.LookupSamples)
	if err != nil {
		return nil, err
	}
	callback, err := measureCallbackAck(ctx, pack, c, paymentsStore, cfg)
	if err != nil {
		return nil, err
	}
	riskMeasure, err := measureRiskScore(pack, c, cfg.RiskSamples)
	if err != nil {
		return nil, err
	}
	statement, err := measureStatement(ctx, pack, c, accountingStore, cfg.StatementLines)
	if err != nil {
		return nil, err
	}
	payout, err := measurePayoutFile(ctx, pack, c, cfg, validator)
	if err != nil {
		return nil, err
	}
	measures := []measurement{lookup, callback, riskMeasure, statement}
	return append(measures, payout...), nil
}

func ensureSchemaFile(path string) error {
	if path == "" {
		return errors.New("an ISO 20022 schema file is required")
	}
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("read schema file: %w", err)
	}
	if info.IsDir() {
		return errors.New("the schema path must name a file")
	}
	return nil
}

func percentile(samples []time.Duration, fraction float64) time.Duration {
	if len(samples) == 0 {
		return 0
	}
	ordered := slices.Clone(samples)
	slices.Sort(ordered)
	rank := int(math.Ceil(fraction * float64(len(ordered))))
	if rank < 1 {
		rank = 1
	}
	if rank > len(ordered) {
		rank = len(ordered)
	}
	return ordered[rank-1]
}

func durationMeasurement(name string, p99, target time.Duration) measurement {
	return measurement{
		Name:     name,
		Measured: "p99=" + p99.Round(time.Microsecond).String(),
		Target:   "<= " + target.String(),
		Passed:   p99 <= target,
	}
}

func measureReferenceLookup(ctx context.Context, pack *countrypack.Pack, c clock.Clock,
	st *payments.Store, samples int,
) (measurement, error) {
	reference, err := issuedOrderReference(ctx, pack, c, st)
	if err != nil {
		return measurement{}, err
	}
	packCopy := *pack
	limit := samples + 1
	packCopy.PublicLookup.PerClientPerMinute = limit
	packCopy.PublicLookup.OverallPerMinute = limit
	handler := payments.NewPaymentReferenceHandler(st, &packCopy, c, rehearsalRegistry{})
	durations := make([]time.Duration, 0, samples)
	for range samples {
		started := c.Now()
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, referencePathBase+reference, nil)
		handler.ServeHTTP(rec, req)
		durations = append(durations, c.Now().Sub(started))
		if rec.Code != http.StatusOK {
			return measurement{}, fmt.Errorf("reference lookup answered %d: %s",
				rec.Code, shortDetail(rec.Body.String()))
		}
	}
	return durationMeasurement(measureReference, percentile(durations, 0.99), targetReferenceLookup), nil
}

func issuedOrderReference(ctx context.Context, pack *countrypack.Pack, c clock.Clock,
	st *payments.Store,
) (string, error) {
	day := countrypack.StatutoryDay(pack, c.Now())
	var reference string
	err := st.QueryRow(ctx, `SELECT reference FROM payments.payment_order
		WHERE state='issued' AND amount_minor > 0
		  AND (valid_until IS NULL OR valid_until > $1::date)
		ORDER BY reference LIMIT 1`, day).Scan(&reference)
	if err != nil {
		return "", fmt.Errorf("find an issued payment order in the seeded database: %w", err)
	}
	return reference, nil
}

func measureCallbackAck(ctx context.Context, pack *countrypack.Pack, c clock.Clock,
	st *payments.Store, cfg config,
) (measurement, error) {
	secrets, err := parseCallbackSecrets(cfg.CallbackSecrets)
	if err != nil {
		return measurement{}, err
	}
	provider, secret, err := chooseProvider(pack, secrets, cfg.Provider)
	if err != nil {
		return measurement{}, err
	}
	handler := payments.NewProviderCallbackHandler(st, pack, c, secrets)
	path := callbackPathBase + provider + callbackPathEnd
	amountMoney, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, 100)
	if err != nil {
		return measurement{}, err
	}
	amount := amountMoney.String()
	durations := make([]time.Duration, 0, cfg.CallbackSamples)
	for i := range cfg.CallbackSamples {
		reference := fmt.Sprintf("RH-%d-%d", c.Now().UnixNano(), i)
		body, err := json.Marshal(struct {
			Reference string `json:"provider_reference"`
			Amount    string `json:"amount"`
		}{Reference: reference, Amount: amount})
		if err != nil {
			return measurement{}, err
		}
		signedAt := strconv.FormatInt(c.Now().Unix(), 10)
		req := callbackRequest(ctx, path, body, signedAt, secret)
		started := c.Now()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		durations = append(durations, c.Now().Sub(started))
		if err := checkCallbackReceipt(rec, provider, reference); err != nil {
			return measurement{}, err
		}
	}
	return durationMeasurement(measureCallback, percentile(durations, 0.99), targetCallbackAck), nil
}

func parseCallbackSecrets(raw string) (map[string]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New(providerCallbackKeysEnv + " is required for callback acknowledgements")
	}
	var secrets map[string]string
	if err := json.Unmarshal([]byte(raw), &secrets); err != nil {
		return nil, fmt.Errorf(providerCallbackKeysEnv+" must be a JSON object: %w", err)
	}
	if len(secrets) == 0 {
		return nil, errors.New(providerCallbackKeysEnv + " has no provider secrets")
	}
	return secrets, nil
}

func chooseProvider(pack *countrypack.Pack, secrets map[string]string, requested string) (string, string, error) {
	if requested != "" {
		secret := secrets[requested]
		if secret == "" || !pack.HasPaymentProvider(requested) {
			return "", "", fmt.Errorf("provider %q is not configured in the pack and callback secrets", requested)
		}
		return requested, secret, nil
	}
	for _, channel := range pack.Payments.Channels {
		if secret := secrets[channel.Provider]; secret != "" && pack.HasPaymentProvider(channel.Provider) {
			return channel.Provider, secret, nil
		}
	}
	return "", "", errors.New("no configured pack provider has a callback secret")
}

func callbackRequest(ctx context.Context, path string, body []byte, timestamp, secret string) *http.Request {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(body)
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(payments.CallbackTimestampHeader, timestamp)
	req.Header.Set(payments.CallbackSignatureHeader, hex.EncodeToString(mac.Sum(nil)))
	return req
}

func checkCallbackReceipt(rec *httptest.ResponseRecorder, provider, reference string) error {
	if rec.Code != http.StatusOK {
		return fmt.Errorf("callback answered %d: %s", rec.Code, shortDetail(rec.Body.String()))
	}
	var receipt payments.ProviderCallbackReceipt
	if err := json.Unmarshal(rec.Body.Bytes(), &receipt); err != nil {
		return fmt.Errorf("decode callback receipt: %w", err)
	}
	if receipt.State != payments.ProviderEventRecorded || receipt.Provider != provider ||
		receipt.ProviderReference != reference {
		return fmt.Errorf("unexpected callback receipt %+v", receipt)
	}
	return nil
}

func measureRiskScore(pack *countrypack.Pack, c clock.Clock, samples int) (measurement, error) {
	cfg, err := risk.FromPack(pack)
	if err != nil {
		return measurement{}, fmt.Errorf("prepare risk scoring: %w", err)
	}
	day := countrypack.StatutoryDay(pack, c.Now())
	facts := risk.Facts{
		AssessedOn: day, FirstClaim: true, RegisteredOn: "2025-01-01",
		RefundMinor: 1000, Return: &risk.ReturnFacts{},
		Claims:                 []risk.Claim{{On: day, AmountMinor: 1000}},
		PayoutAccountChangedOn: day, SharedPayoutAccount: true,
	}
	durations := make([]time.Duration, 0, samples)
	scoreSum := 0
	for range samples {
		started := c.Now()
		result := risk.Score(cfg, facts)
		durations = append(durations, c.Now().Sub(started))
		scoreSum += result.Score
	}
	if scoreSum < 0 {
		return measurement{}, errors.New("risk scoring returned a negative total")
	}
	return durationMeasurement(measureRisk, percentile(durations, 0.99), targetRiskScore), nil
}

func measureStatement(ctx context.Context, pack *countrypack.Pack, c clock.Clock,
	st *accounting.Store, lines int,
) (measurement, error) {
	account, ok := csvBankAccount(pack)
	if !ok {
		return measurement{}, errors.New("the pack has no CSV bank account for a statement rehearsal")
	}
	sequence, opening, err := nextStatementPosition(ctx, st, account.Code)
	if err != nil {
		return measurement{}, err
	}
	day := countrypack.StatutoryDay(pack, c.Now())
	content, err := statementFile(pack, sequence, day, opening, lines)
	if err != nil {
		return measurement{}, err
	}
	req, err := statementUploadRequest(ctx, pack, account.Code, content)
	if err != nil {
		return measurement{}, err
	}
	started := c.Now()
	rec := httptest.NewRecorder()
	accounting.NewBankStatementHandler(st, pack, c).ServeHTTP(rec, req)
	elapsed := c.Now().Sub(started)
	if rec.Code != http.StatusOK {
		return measurement{}, fmt.Errorf("statement intake answered %d: %s",
			rec.Code, shortDetail(rec.Body.String()))
	}
	var parsed struct {
		Lines []struct {
			State string `json:"state"`
		} `json:"lines"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &parsed); err != nil {
		return measurement{}, fmt.Errorf("decode statement reply: %w", err)
	}
	if len(parsed.Lines) != lines {
		return measurement{}, fmt.Errorf("statement stored %d lines, want %d", len(parsed.Lines), lines)
	}
	matched := 0
	for _, line := range parsed.Lines {
		if line.State == statementMatched {
			matched++
		}
	}
	return measurement{
		Name:     measureStatementName,
		Measured: fmt.Sprintf("%d lines, %d matched in %s", len(parsed.Lines), matched, elapsed.Round(time.Microsecond)),
		Target:   fmt.Sprintf("%d lines <= %s", lines, targetStatement),
		Passed:   elapsed <= targetStatement,
	}, nil
}

func csvBankAccount(pack *countrypack.Pack) (countrypack.BankAccount, bool) {
	for _, account := range pack.Accounting.BankAccounts {
		if account.StatementFormat == bankfile.FormatCSV {
			return account, true
		}
	}
	return countrypack.BankAccount{}, false
}

func nextStatementPosition(ctx context.Context, st *accounting.Store,
	account string,
) (int, int64, error) {
	var sequence int
	var closing int64
	err := st.QueryRow(ctx, `SELECT
		COALESCE((SELECT sequence_no FROM accounting.bank_statement
			WHERE bank_account=$1 AND kind='statement'
			ORDER BY sequence_no DESC LIMIT 1), 0),
		COALESCE((SELECT closing_balance_minor FROM accounting.bank_statement
			WHERE bank_account=$1 AND kind='statement'
			ORDER BY sequence_no DESC LIMIT 1), 0)`, account).Scan(&sequence, &closing)
	if err != nil {
		return 0, 0, fmt.Errorf("read statement position: %w", err)
	}
	return sequence + 1, closing, nil
}

func statementFile(pack *countrypack.Pack, sequence int, day string, opening int64,
	lines int,
) ([]byte, error) {
	if lines < 1 || opening > math.MaxInt64-int64(lines) {
		return nil, errors.New("statement line count is out of range")
	}
	closing := opening + int64(lines)
	openingText, err := formatMoney(pack, opening)
	if err != nil {
		return nil, err
	}
	closingText, err := formatMoney(pack, closing)
	if err != nil {
		return nil, err
	}
	lineText, err := formatMoney(pack, 1)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.Grow(64 + lines*48)
	fmt.Fprintf(&out, "sequence_no,statement_on,opening_balance,closing_balance\n%d,%s,%s,%s\n",
		sequence, day, openingText, closingText)
	out.WriteString("entry_reference,value_on,amount,reference_text\n")
	for i := range lines {
		fmt.Fprintf(&out, "RH%09d,%s,%s,Rehearsal line %d\n", i+1, day, lineText, i+1)
	}
	return out.Bytes(), nil
}

func formatMoney(pack *countrypack.Pack, minor int64) (string, error) {
	money, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
	if err != nil {
		return "", err
	}
	return money.String(), nil
}

func statementUploadRequest(ctx context.Context, pack *countrypack.Pack,
	account string, content []byte,
) (*http.Request, error) {
	if len(content) > statementLimit {
		return nil, errors.New("generated statement exceeds the intake limit")
	}
	roles := pack.Permissions["reconcile_bank"]
	if len(roles) == 0 {
		return nil, errors.New("the pack has no reconcile_bank role")
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("bank_account", account); err != nil {
		return nil, err
	}
	part, err := form.CreateFormFile("file", "rehearsal.csv")
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(content); err != nil {
		return nil, err
	}
	if err := form.Close(); err != nil {
		return nil, err
	}
	actor := auth.Principal{
		ID: rehearsalRole, Roles: []auth.Role{auth.Role(roles[0])},
		Office: rehearsalOffice, Offices: []auth.Office{rehearsalOffice},
	}
	req := httptest.NewRequestWithContext(auth.WithPrincipal(ctx, actor),
		http.MethodPost, accounting.BankStatementsPath, &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	return req, nil
}

func measurePayoutFile(ctx context.Context, pack *countrypack.Pack, c clock.Clock,
	cfg config, validator schemaValidator,
) ([]measurement, error) {
	data, elapsed, err := buildPayoutFile(pack, c, cfg.PayoutInstructions)
	if err != nil {
		return nil, err
	}
	build := measurement{
		Name:     measurePayout,
		Measured: fmt.Sprintf("%d instructions in %s", cfg.PayoutInstructions, elapsed.Round(time.Microsecond)),
		Target:   fmt.Sprintf("<= %s", targetPayoutBuild),
		Passed:   elapsed <= targetPayoutBuild,
	}
	validated, err := validatePayoutDocument(ctx, data, cfg.SchemaPath, validator)
	if err != nil {
		return nil, err
	}
	return []measurement{build, validated}, nil
}

func buildPayoutFile(pack *countrypack.Pack, c clock.Clock, count int) ([]byte, time.Duration, error) {
	currency := pack.Payments.Payouts.FileCurrency
	if currency == "" {
		currency = pack.Currency
	}
	batch := iso20022.Batch{
		MessageID:     payoutMessageID,
		CreatedAt:     c.Now().UTC(),
		PayingAccount: pack.Payments.Payouts.PayingAccount,
		Instructions:  make([]iso20022.Instruction, count),
	}
	started := c.Now()
	for i := range count {
		batch.Instructions[i] = iso20022.Instruction{
			EndToEndID: fmt.Sprintf("RH%09d", i+1),
			Amount: iso20022.Amount{
				Currency: currency, Minor: 100, Scale: pack.FractionalDigits,
			},
			CreditorName:    "Rehearsal Payee",
			CreditorAccount: fmt.Sprintf("PAYOUT%010d", i+1),
			RemittanceText:  fmt.Sprintf("Rehearsal payout %d", i+1),
		}
	}
	data, err := iso20022.Write(batch)
	elapsed := c.Now().Sub(started)
	if err != nil {
		return nil, 0, fmt.Errorf("build payout file: %w", err)
	}
	return data, elapsed, nil
}

func validatePayoutDocument(ctx context.Context, data []byte, schemaPath string,
	validator schemaValidator,
) (measurement, error) {
	file, err := os.CreateTemp("", "civiclevy-rehearse-*.xml")
	if err != nil {
		return measurement{}, err
	}
	path := file.Name()
	defer func() { _ = os.Remove(path) }()
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return measurement{}, err
	}
	if err := file.Close(); err != nil {
		return measurement{}, err
	}
	validationErr := validator(ctx, schemaPath, path)
	item := measurement{Name: measureSchema, Measured: "passed", Target: "must pass", Passed: true}
	if validationErr != nil {
		item.Measured = "failed: " + shortDetail(validationErr.Error())
		item.Passed = false
	}
	return item, nil
}

func shortDetail(text string) string {
	cleaned := strings.Join(strings.Fields(text), " ")
	if len(cleaned) <= detailLimit {
		return cleaned
	}
	return cleaned[:detailLimit] + "..."
}
