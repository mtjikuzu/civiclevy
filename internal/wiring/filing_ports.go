package wiring

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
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

func requireFilingReadQuery(operation string, query registration.FilingQuery) error {
	if strings.TrimSpace(query.Taxpayer) == "" || strings.TrimSpace(query.TaxType) == "" {
		return fmt.Errorf("filing %s query requires a taxpayer and tax type", operation)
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
	if err := requireFilingReadQuery("outstanding returns", query); err != nil {
		return nil, err
	}
	if !registration.ValidDay(query.Through) {
		return nil, fmt.Errorf("filing outstanding returns through date %q is invalid", query.Through)
	}
	rows, err := p.store.Query(ctx,
		`SELECT o.reference, o.period_start, o.period_end,
		        CASE WHEN o.extended_due_date <> '' THEN o.extended_due_date
		             ELSE o.effective_due_date END AS due_date
		 FROM obligation o
		 JOIN registration_view rv
		   ON rv.registration_reference = o.registration_reference
		 WHERE rv.taxpayer_reference = $1
		   AND rv.tax_type = $2
		   AND o.state NOT IN ('filed', 'cancelled', 'waived')
		   AND o.filed_return = ''
		   AND (CASE WHEN o.extended_due_date <> '' THEN o.extended_due_date
		             ELSE o.effective_due_date END) <= $3
		 ORDER BY due_date, o.period_start, o.period_end, o.reference`,
		query.Taxpayer, query.TaxType, query.Through)
	if err != nil {
		return nil, fmt.Errorf("read filing outstanding returns for %s/%s: %w",
			query.Taxpayer, query.TaxType, err)
	}
	defer rows.Close()
	items := make([]registration.OutstandingReturn, 0)
	for rows.Next() {
		var item registration.OutstandingReturn
		if err := rows.Scan(&item.Obligation, &item.PeriodStart, &item.PeriodEnd,
			&item.DueDate); err != nil {
			return nil, fmt.Errorf("scan filing outstanding return: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing outstanding returns: %w", err)
	}
	return items, nil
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
	if strings.TrimSpace(query.Taxpayer) == "" || strings.TrimSpace(query.TaxType) == "" {
		return nil, fmt.Errorf("filing unposted returns query requires a taxpayer and tax type")
	}
	items, err := p.unpostedReturnVersions(ctx, query)
	if err != nil {
		return nil, err
	}
	day, err := p.overdueUnfiledDay()
	if err != nil {
		return nil, err
	}
	unfiled, err := p.overdueUnfiledReturns(ctx, query, day)
	if err != nil {
		return nil, err
	}
	return append(items, unfiled...), nil
}

func (p *filingPorts) unpostedReturnVersions(ctx context.Context,
	query registration.UnpostedReturnsQuery,
) ([]registration.UnpostedReturn, error) {
	rows, err := p.store.Query(ctx,
		`SELECT o.reference, rv.tax_type, v.filed_at
		 FROM return_version v
		 JOIN tax_return tr ON tr.reference = v."return"
		 JOIN obligation o ON o.reference = tr.obligation
		 JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE rv.taxpayer_reference = $1
		   AND rv.tax_type = $2
		   AND v.state IN ('submitted', 'awaiting_prior', 'awaiting_approval',
		                   'assessed', 'handed_over')
		 ORDER BY v.filed_at, tr.reference, v.version_no`,
		query.Taxpayer, query.TaxType)
	if err != nil {
		return nil, fmt.Errorf("read filing unposted returns for %s/%s: %w",
			query.Taxpayer, query.TaxType, err)
	}
	defer rows.Close()
	items := make([]registration.UnpostedReturn, 0)
	for rows.Next() {
		var item registration.UnpostedReturn
		if err := rows.Scan(&item.Obligation, &item.TaxType, &item.UnpostedAt); err != nil {
			return nil, fmt.Errorf("scan filing unposted return: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing unposted returns: %w", err)
	}
	return items, nil
}

func (p *filingPorts) overdueUnfiledDay() (string, error) {
	now := clock.RealClock{}.Now().UTC()
	if p.clock != nil {
		now = p.clock.Now().UTC()
	}
	if p.pack == nil {
		return now.Format(time.DateOnly), nil
	}
	day, err := p.pack.LocalDay(now)
	if err != nil {
		return "", fmt.Errorf("resolve filing local day for unposted returns: %w", err)
	}
	return day, nil
}

func (p *filingPorts) overdueUnfiledReturns(ctx context.Context,
	query registration.UnpostedReturnsQuery, day string,
) ([]registration.UnpostedReturn, error) {
	rows, err := p.store.Query(ctx,
		`SELECT o.reference, rv.tax_type
		 FROM obligation o
		 JOIN registration_view rv
		   ON rv.registration_reference = o.registration_reference
		 WHERE rv.taxpayer_reference = $1
		   AND rv.tax_type = $2
		   AND o.state NOT IN ('filed', 'cancelled', 'waived')
		   AND o.filed_return = ''
		   AND (CASE WHEN o.extended_due_date <> '' THEN o.extended_due_date
		             ELSE o.effective_due_date END) < $3
		 ORDER BY (CASE WHEN o.extended_due_date <> '' THEN o.extended_due_date
		                ELSE o.effective_due_date END),
		          o.period_start, o.period_end, o.reference`,
		query.Taxpayer, query.TaxType, day)
	if err != nil {
		return nil, fmt.Errorf("read filing overdue unfiled returns for %s/%s: %w",
			query.Taxpayer, query.TaxType, err)
	}
	defer rows.Close()
	items := make([]registration.UnpostedReturn, 0)
	for rows.Next() {
		var item registration.UnpostedReturn
		if err := rows.Scan(&item.Obligation, &item.TaxType); err != nil {
			return nil, fmt.Errorf("scan filing overdue unfiled return: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing overdue unfiled returns: %w", err)
	}
	return items, nil
}

// DraftReturns lists return references that still have an editable draft for
// one taxpayer and tax type.
func (p *filingPorts) DraftReturns(ctx context.Context,
	query registration.FilingQuery,
) ([]string, error) {
	if err := p.requireStore("draft returns"); err != nil {
		return nil, err
	}
	if err := requireFilingReadQuery("draft returns", query); err != nil {
		return nil, err
	}
	rows, err := p.store.Query(ctx,
		`SELECT tr.reference
		 FROM return_draft d
		 JOIN tax_return tr ON tr.reference = d."return"
		 JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE rv.taxpayer_reference = $1
		   AND rv.tax_type = $2
		 ORDER BY tr.reference`,
		query.Taxpayer, query.TaxType)
	if err != nil {
		return nil, fmt.Errorf("read filing draft returns for %s/%s: %w",
			query.Taxpayer, query.TaxType, err)
	}
	defer rows.Close()
	refs := make([]string, 0)
	for rows.Next() {
		var ref string
		if err := rows.Scan(&ref); err != nil {
			return nil, fmt.Errorf("scan filing draft return: %w", err)
		}
		refs = append(refs, ref)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate filing draft returns: %w", err)
	}
	return refs, nil
}
