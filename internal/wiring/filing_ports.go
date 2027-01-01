package wiring

import (
	"context"
	"fmt"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// FilingMode names the Filing implementation behind the registry's ports.
// Real Filing is the only production wiring; the simulation is a test double
// for registry unit tests.
type FilingMode string

const (
	// FilingModeSimulated names the retired simulated wiring. It is kept only
	// so old configuration fails with a clear refusal.
	FilingModeSimulated FilingMode = "simulated"
	// FilingModeReal answers the registry's ports from Filing's own tables.
	// It is the default.
	FilingModeReal FilingMode = "real"
	// FilingModeEnv names the environment setting that selects the Filing
	// mode when no WithFilingMode option is given.
	FilingModeEnv = "CIVICLEVY_FILING_MODE"
)

// WithFilingMode selects the Filing implementation behind the registry's
// read ports. An unset mode selects real Filing.
func WithFilingMode(mode FilingMode) BuildOption {
	return func(o *buildOptions) { o.filingMode = mode }
}

func resolveFilingMode(mode FilingMode, getenv func(string) string) (FilingMode, error) {
	if mode == "" {
		mode = FilingMode(envOr(getenv, FilingModeEnv, ""))
	}
	return normalizeFilingMode(mode)
}

func normalizeFilingMode(mode FilingMode) (FilingMode, error) {
	switch mode {
	case "", FilingModeReal:
		return FilingModeReal, nil
	case FilingModeSimulated:
		return "", fmt.Errorf("configure Filing mode: unsupported mode %q; simulation is a test double only", mode)
	default:
		return "", fmt.Errorf("configure Filing mode: unsupported mode %q", mode)
	}
}

func withFilingReadPorts(opts []registration.Option,
	st *store.Store, pack *countrypack.Pack, c clock.Clock,
) []registration.Option {
	ports := newFilingPortsAt(st, pack, c)
	return append(opts,
		registration.WithFilingReadsPort(ports),
		registration.WithUnpostedReturnsPort(ports))
}

// filingPorts answers the registry's read-only questions from real Filing
// tables through the Filing runtime store. A query error is returned to the
// caller, never turned into an empty answer.
type filingPorts struct {
	store *store.Store
	pack  *countrypack.Pack
	clock clock.Clock
}

func newFilingPorts(st *store.Store) *filingPorts {
	return newFilingPortsAt(st, nil, clock.RealClock{})
}

func newFilingPortsAt(st *store.Store, pack *countrypack.Pack, c clock.Clock) *filingPorts {
	if c == nil {
		c = clock.RealClock{}
	}
	return &filingPorts{store: st, pack: pack, clock: c}
}

func (p *filingPorts) requireStore(operation string) error {
	if p == nil || p.store == nil {
		return fmt.Errorf("filing %s store unavailable", operation)
	}
	return nil
}

// OutstandingReturns lists obligations due on or before query.Through that
// are not filed, cancelled or waived. The due date is the extended due date
// when one applies, otherwise the effective due date.
func (p *filingPorts) OutstandingReturns(ctx context.Context,
	query registration.FilingQuery,
) ([]registration.OutstandingReturn, error) {
	if err := p.requireStore("outstanding returns"); err != nil {
		return nil, err
	}
	items, err := (&filing.OutstandingReturnsQuery{Store: p.store}).OutstandingReturns(
		ctx, query.Taxpayer, query.TaxType, query.Through)
	if err != nil {
		return nil, err
	}
	return registrationOutstandingReturns(items), nil
}

func registrationOutstandingReturns(items []filing.OutstandingReturn) []registration.OutstandingReturn {
	out := make([]registration.OutstandingReturn, 0, len(items))
	for _, item := range items {
		out = append(out, registration.OutstandingReturn(item))
	}
	return out
}

// UnpostedReturns lists accepted return versions for one taxpayer and tax type
// that have not reached posted, rejected, replaced or withdrawn, plus overdue
// obligations with no accepted return. For an accepted version the unposted
// timestamp is its filing instant; an overdue unfiled period has a zero
// timestamp, matching the File-without-posting state the registry clears.
func (p *filingPorts) UnpostedReturns(ctx context.Context,
	query registration.UnpostedReturnsQuery,
) ([]registration.UnpostedReturn, error) {
	if err := p.requireStore("unposted returns"); err != nil {
		return nil, err
	}
	day, err := p.overdueUnfiledDay()
	if err != nil {
		return nil, err
	}
	items, err := (filing.RegistryReads{Store: p.store}).UnpostedReturns(ctx, query.Taxpayer, query.TaxType, day)
	if err != nil {
		return nil, err
	}
	out := make([]registration.UnpostedReturn, 0, len(items))
	for _, item := range items {
		out = append(out, registration.UnpostedReturn{Obligation: item.Obligation, TaxType: item.TaxType, UnpostedAt: item.UnpostedAt})
	}
	return out, nil
}

func (p *filingPorts) overdueUnfiledDay() (string, error) {
	now := p.clock.Now().UTC()
	if p.pack == nil {
		return now.Format(time.DateOnly), nil
	}
	day, err := p.pack.LocalDay(now)
	if err != nil {
		return "", fmt.Errorf("resolve filing local day for unposted returns: %w", err)
	}
	return day, nil
}

// DraftReturns lists return references that still have an editable draft for
// one taxpayer and tax type.
func (p *filingPorts) DraftReturns(ctx context.Context,
	query registration.FilingQuery,
) ([]string, error) {
	if err := p.requireStore("draft returns"); err != nil {
		return nil, err
	}
	return (filing.RegistryReads{Store: p.store}).DraftReturns(ctx, query.Taxpayer, query.TaxType)
}
