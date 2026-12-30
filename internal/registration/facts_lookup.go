package registration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Seller VAT statuses returned by SellerVATStatusForService.
const (
	VATStatusActive       = "active"
	VATStatusSuspended    = "suspended"
	VATStatusDeregistered = "deregistered"
	VATStatusInactive     = "inactive"
)

// SellerVATStatusForService returns the VAT status of one seller VAT
// registration number (the registration's VAT FIN) on the current statutory
// day. Unknown, non-VAT and not-yet-effective numbers are inactive.
func (s *Service) SellerVATStatusForService(ctx context.Context, number string) (string, error) {
	if s == nil || s.store == nil {
		return "", errors.New("seller VAT status: registry store unavailable")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(number) == "" {
		return "", errors.New("seller VAT status: registration number is required")
	}
	var parent, state, start, end string
	err := s.store.QueryRow(ctx,
		`SELECT t.status, r.state,
		        COALESCE(to_char(r.effective_start, 'YYYY-MM-DD'), ''),
		        COALESCE(to_char(r.effective_end, 'YYYY-MM-DD'), '')
		 FROM type_registration r
		 JOIN taxpayer t ON t.reference = r.taxpayer
		 WHERE r.fin = $1 AND r.type = $2`,
		number, countrypack.TaxTypeVAT).Scan(&parent, &state, &start, &end)
	if errors.Is(err, pgx.ErrNoRows) {
		return VATStatusInactive, nil
	}
	if err != nil {
		return "", fmt.Errorf("read seller VAT status for %s: %w", number, err)
	}
	return sellerVATStatus(parent, state, start, end, localDay(s.pack, s.clock.Now())), nil
}

func sellerVATStatus(parent, state, start, end, day string) string {
	if state == TypeRegistrationStateClosed || (end != "" && end <= day) {
		return VATStatusDeregistered
	}
	if (state != TypeRegistrationStateActive && state != TypeRegistrationStateSuspended) ||
		start == "" || start > day {
		return VATStatusInactive
	}
	switch parent {
	case TaxpayerStatusActive:
		return state
	case TaxpayerStatusSuspended:
		return VATStatusSuspended
	case TaxpayerStatusDeregistered:
		return VATStatusDeregistered
	default:
		return VATStatusInactive
	}
}

// AccountHolderNamesForService returns the taxpayer's official and trading
// names for comparing a payout account holder. The names stay inside the
// service boundary and are never returned on an HTTP surface.
func (s *Service) AccountHolderNamesForService(ctx context.Context, taxpayer string) ([]string, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("account holder names: registry store unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(taxpayer) == "" {
		return nil, errors.New("account holder names: taxpayer reference is required")
	}
	var display, registered, trading, given, family string
	err := s.store.QueryRow(ctx, `SELECT p.display_name,
		        COALESCE(v.profile->>'registered_name', ''),
		        COALESCE(v.profile->>'trading_name', ''),
		        COALESCE(v.profile->>'given_names', ''),
		        COALESCE(v.profile->>'family_name', '')
		 FROM taxpayer t JOIN party p ON p.reference = t.party
		 JOIN party_profile_version v ON v.party = p.reference AND v.revision = p.revision
		 WHERE t.reference = $1`, taxpayer).Scan(&display, &registered, &trading, &given, &family)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, domain.ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("read account holder names for %s: %w", taxpayer, err)
	}
	return holderNames(display, registered, trading, strings.TrimSpace(given+" "+family)), nil
}

func holderNames(values ...string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, len(values))
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

// TrustedTraderTierForService returns the taxpayer's latest trusted-trader
// tier from a recorded customs decision. A taxpayer with no recorded decision
// has no tier.
func (s *Service) TrustedTraderTierForService(ctx context.Context, taxpayer string) (string, error) {
	if s == nil || s.store == nil {
		return "", errors.New("trusted trader tier: registry store unavailable")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(taxpayer) == "" {
		return "", errors.New("trusted trader tier: taxpayer reference is required")
	}
	return trustedTraderTier(ctx, s.store, taxpayer)
}

func trustedTraderTier(ctx context.Context, db store.DBTX, taxpayer string) (string, error) {
	var tier string
	err := db.QueryRow(ctx,
		`SELECT COALESCE(payload->>'aeo_tier', '')
		 FROM customs_party_change
		 WHERE taxpayer = $1 AND trusted_weight IS NOT NULL
		 ORDER BY version DESC LIMIT 1`, taxpayer).Scan(&tier)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read trusted trader tier for %s: %w", taxpayer, err)
	}
	return tier, nil
}

// TaxpayerKindForService returns a taxpayer's party kind for shared payout
// account limits.
func (s *Service) TaxpayerKindForService(ctx context.Context, taxpayer string) (string, error) {
	if s == nil || s.store == nil {
		return "", errors.New("taxpayer kind: registry store unavailable")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(taxpayer) == "" {
		return "", errors.New("taxpayer kind: taxpayer reference is required")
	}
	var kind string
	err := s.store.QueryRow(ctx,
		`SELECT p.kind FROM taxpayer t JOIN party p ON p.reference = t.party
		 WHERE t.reference = $1`, taxpayer).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read taxpayer kind for %s: %w", taxpayer, err)
	}
	return kind, nil
}

// RegistrationDayForService returns the taxpayer's registration day in
// YYYY-MM-DD form for risk scoring.
func (s *Service) RegistrationDayForService(ctx context.Context, taxpayer string) (string, error) {
	if s == nil || s.store == nil {
		return "", errors.New("registration day: registry store unavailable")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(taxpayer) == "" {
		return "", errors.New("registration day: taxpayer reference is required")
	}
	var day string
	err := s.store.QueryRow(ctx,
		`SELECT COALESCE(to_char(registered_on, 'YYYY-MM-DD'), '') FROM taxpayer WHERE reference = $1`,
		taxpayer).Scan(&day)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read registration day for %s: %w", taxpayer, err)
	}
	return day, nil
}

// PayerDisplayNameForService returns one taxpayer's display name masked with
// protected.Name.
func (s *Service) PayerDisplayNameForService(ctx context.Context, taxpayer string) (string, error) {
	if s == nil || s.store == nil {
		return "", errors.New("payer display name: registry store unavailable")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.TrimSpace(taxpayer) == "" {
		return "", errors.New("payer display name: taxpayer reference is required")
	}
	var name string
	err := s.store.QueryRow(ctx,
		`SELECT p.display_name
		 FROM taxpayer t JOIN party p ON p.reference = t.party
		 WHERE t.reference = $1`, taxpayer).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", domain.ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read payer display name for %s: %w", taxpayer, err)
	}
	return protected.Name(name), nil
}

// TaxpayerNumberMatch is one taxpayer whose number appears in remittance text.
type TaxpayerNumberMatch struct {
	TaxpayerReference string
	TIN               string
	Office            string
}

// TaxpayersByNumberForService finds taxpayers whose TIN or taxpayer reference
// appears in the supplied bank remittance text. Comparisons ignore spacing and
// punctuation and are case-insensitive.
func (s *Service) TaxpayersByNumberForService(ctx context.Context,
	text string,
) ([]TaxpayerNumberMatch, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("taxpayer number lookup: registry store unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	normalized := normalizeTaxpayerNumberText(text)
	if normalized == "" {
		return []TaxpayerNumberMatch{}, nil
	}
	rows, err := s.store.Query(ctx,
		`SELECT t.reference, t.tin, coalesce(a.office, '')
		 FROM taxpayer t
		 JOIN party p ON p.reference = t.party
		 LEFT JOIN party_application a ON a.reference = p.application
		 WHERE $1 <> ''
		   AND (position(upper(regexp_replace(t.tin, '[^A-Za-z0-9]', '', 'g')) IN $1) > 0
		     OR position(upper(regexp_replace(t.reference, '[^A-Za-z0-9]', '', 'g')) IN $1) > 0)
		 ORDER BY t.reference
		 LIMIT 20`, normalized)
	if err != nil {
		return nil, fmt.Errorf("read taxpayer numbers: %w", err)
	}
	defer rows.Close()
	out := make([]TaxpayerNumberMatch, 0)
	for rows.Next() {
		var item TaxpayerNumberMatch
		if err := rows.Scan(&item.TaxpayerReference, &item.TIN, &item.Office); err != nil {
			return nil, fmt.Errorf("scan taxpayer number match: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate taxpayer number matches: %w", err)
	}
	return out, nil
}

func normalizeTaxpayerNumberText(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range strings.ToUpper(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// OpenClosureRefundRequestsForService returns the closure refund requests the
// registry has raised and not yet confirmed, ordered by case, tax type and
// reference.
func (s *Service) OpenClosureRefundRequestsForService(ctx context.Context) ([]DeregistrationRefundRequest, error) {
	if s == nil || s.store == nil {
		return nil, errors.New("open closure refund requests: registry store unavailable")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rows, err := s.store.Query(ctx,
		deregistrationRefundSelect+` WHERE state = $1 ORDER BY case_ref, tax_type, reference`,
		DeregistrationRefundStateRequested)
	if err != nil {
		return nil, fmt.Errorf("read open closure refund requests: %w", err)
	}
	defer rows.Close()
	out := make([]DeregistrationRefundRequest, 0)
	for rows.Next() {
		request, scanErr := scanDeregistrationRefund(rows)
		if scanErr != nil {
			return nil, fmt.Errorf("scan open closure refund request: %w", scanErr)
		}
		out = append(out, request)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate open closure refund requests: %w", err)
	}
	return out, nil
}
