package registration

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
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
