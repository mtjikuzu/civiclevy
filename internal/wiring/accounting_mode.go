package wiring

import (
	"context"
	"fmt"
	"strconv"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
)

// AccountingMode names who answers Filing's handoffs at the dispatcher's
// accounting destination.
type AccountingMode string

const (
	// AccountingModeSimulated is the simulated receiver. It is the default
	// until the cutover makes real the default.
	AccountingModeSimulated AccountingMode = "simulated"
	// AccountingModeReal answers Filing's handoffs from the real journal.
	AccountingModeReal AccountingMode = "real"
	// AccountingModeEnv names the environment setting that selects the mode.
	AccountingModeEnv = "CIVICLEVY_ACCOUNTING_MODE"
)

// WithAccountingMode selects the receiver behind the accounting destination.
// An unset mode selects simulated.
func WithAccountingMode(mode AccountingMode) BuildOption {
	return func(o *buildOptions) { o.accountingMode = mode }
}

func resolveAccountingMode(mode AccountingMode, getenv func(string) string) (AccountingMode, error) {
	if mode == "" {
		mode = AccountingMode(envOr(getenv, AccountingModeEnv, ""))
	}
	return normalizeAccountingMode(mode)
}

// resolveBuildModes resolves the balance source and Accounting mode at startup,
// recording the resolved Accounting mode on config.
func resolveBuildModes(config *buildOptions, getenv func(string) string) (BalanceSource, AccountingMode, error) {
	balanceSource, err := resolveBuildBalanceSource(*config, getenv)
	if err != nil {
		return "", "", err
	}
	mode, err := resolveAccountingMode(config.accountingMode, getenv)
	if err != nil {
		return "", "", err
	}
	config.accountingMode = mode
	return balanceSource, mode, nil
}

func normalizeAccountingMode(mode AccountingMode) (AccountingMode, error) {
	switch mode {
	case "", AccountingModeSimulated:
		return AccountingModeSimulated, nil
	case AccountingModeReal:
		return AccountingModeReal, nil
	default:
		return "", fmt.Errorf("configure Accounting mode: unsupported mode %q; allowed values are %q and %q",
			mode, AccountingModeSimulated, AccountingModeReal)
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
