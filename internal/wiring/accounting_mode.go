package wiring

import (
	"context"
	"fmt"
	"strconv"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
)

// AccountingMode names who answers Filing's handoffs at the dispatcher's
// accounting destination.
type AccountingMode string

const (
	// AccountingModeSimulated is retained to diagnose retired configurations.
	AccountingModeSimulated AccountingMode = "simulated"
	// AccountingModeReal answers Filing's handoffs from the real journal.
	AccountingModeReal AccountingMode = "real"
	// AccountingModeEnv names the environment setting that selects the mode.
	AccountingModeEnv = "CIVICLEVY_ACCOUNTING_MODE"
)

// WithAccountingMode selects the receiver behind the accounting destination.
// An unset mode selects the real ledger.
func WithAccountingMode(mode AccountingMode) BuildOption {
	return func(o *buildOptions) { o.accountingMode = mode }
}

// WithHandoffDoubleForTest lets Filing journeys script replies without
// making the simulated receiver a dependency of the service.
func WithHandoffDoubleForTest(sender delivery.EventSender) BuildOption {
	if !testing.Testing() {
		panic("handoff doubles require a test binary")
	}
	return func(o *buildOptions) { o.handoffDouble = sender }
}

// ValidateAccountingMode rejects retired configurations even when no
// database is configured and the service would only serve health routes.
func ValidateAccountingMode(getenv func(string) string) error {
	_, err := resolveAccountingMode("", getenv)
	return err
}

func resolveAccountingMode(mode AccountingMode, getenv func(string) string) (AccountingMode, error) {
	if mode == "" {
		mode = AccountingMode(envOr(getenv, AccountingModeEnv, ""))
	}
	return normalizeAccountingMode(mode)
}

func resolveBuildModes(config buildOptions, getenv func(string) string) (AccountingMode, error) {
	if _, err := resolveFilingMode(config.filingMode, getenv); err != nil {
		return "", err
	}
	return resolveAccountingMode(config.accountingMode, getenv)
}

func resolveBuildSettings(config buildOptions, getenv func(string) string) (AccountingMode, int64, map[string]string, error) {
	mode, err := resolveBuildModes(config, getenv)
	if err != nil {
		return "", 0, nil, err
	}
	limit, err := bankStatementUploadLimit(getenv)
	if err != nil {
		return "", 0, nil, fmt.Errorf("configure accounting bank statements: %w", err)
	}
	secrets, err := paymentProviderSecrets(getenv)
	if err != nil {
		return "", 0, nil, err
	}
	return mode, limit, secrets, nil
}

func normalizeAccountingMode(mode AccountingMode) (AccountingMode, error) {
	switch mode {
	case "", AccountingModeReal:
		return AccountingModeReal, nil
	case AccountingModeSimulated:
		return "", fmt.Errorf("configure Accounting mode: unsupported mode %q; simulation is a test double only: %w",
			mode, accounting.ErrAccountingModeRegression)
	default:
		return "", fmt.Errorf("configure Accounting mode: unsupported mode %q; expected %q", mode, AccountingModeReal)
	}
}

// SetAccountingMode records the selected Accounting mode for readiness.
func (s *Stores) SetAccountingMode(mode AccountingMode) {
	if s != nil {
		s.accountingMode = mode
	}
}

// ReadinessDetails reports the selected mode and committed import progress.
func (s *Stores) ReadinessDetails(ctx context.Context) (map[string]string, error) {
	if s == nil || s.accountingMode == "" {
		return nil, nil
	}
	details := map[string]string{"accounting_mode": string(s.accountingMode)}
	if s.Accounting != nil {
		state, count, err := accounting.ImportReadiness(ctx, s.Accounting)
		if err != nil {
			return nil, err
		}
		details["accounting_import_state"] = state
		details["accounting_handoffs_imported"] = strconv.FormatInt(count, 10)
	}
	return details, nil
}
