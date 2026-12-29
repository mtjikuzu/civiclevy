package payments

import (
	"context"
	"crypto/rand"
	"errors"
	"math/big"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Refund operator API paths.
const (
	RefundOperatorsPath = "/api/v1/refund-operators"
	RefundOperatorPath  = "/api/v1/refund-operators/{operator}"
)

const (
	refundOperatorTargetKind   = "refund_operator"
	refundOperatorPurpose      = "refund_operator"
	refundOperatorRegistered   = "refund_operator_registered"
	refundOperatorReferenceTag = "operator-"
	refundOperatorMaxNameRunes = 160
	refundOperatorMaxLicRunes  = 120
	refundOperatorCommissionFP = 9
)

const (
	refundOperatorPrincipalPointer          = "/principal"
	refundOperatorLicenceNumberPointer      = "/licence_number"
	refundOperatorLicenceValidUntilPointer  = "/licence_valid_until"
	refundOperatorBondAmountPointer         = "/bond_amount"
	refundOperatorBondExpiresOnPointer      = "/bond_expires_on"
	refundOperatorCommissionPointer         = "/commission"
	reasonRefundOperatorPrincipalRequired   = "principal_required"
	reasonRefundOperatorLicenceRequired     = "licence_number_required"
	reasonRefundOperatorDateInvalid         = "invalid_date"
	reasonRefundOperatorBondAmountInvalid   = "invalid_amount"
	reasonRefundOperatorCommissionInvalid   = "commission_invalid"
	reasonRefundOperatorCommissionAboveCap  = "commission_above_cap"
	refundOperatorLicenceExpiredDetail      = "The operator's licence has expired."
	refundOperatorBondExpiredDetail         = "The operator's bond has expired."
	refundOperatorCommissionAboveCapDetail  = "The disclosed commission exceeds the pack cap."
	refundOperatorCommissionInvalidDetail   = "Commission must be a non-negative share at pack scale."
	refundOperatorLicenceNumberRequiredText = "licence_number is required"
	refundOperatorPrincipalRequiredText     = "principal is required"
	refundOperatorBondAmountInvalidText     = "bond_amount must be a positive amount at the pack scale"
	refundOperatorInvalidDateText           = "must be a calendar date in YYYY-MM-DD form"
)

// CreateRefundOperatorRequest registers a tourist refund operator.
type CreateRefundOperatorRequest struct {
	Principal         string `json:"principal"`
	LicenceNumber     string `json:"licence_number"`
	LicenceValidUntil string `json:"licence_valid_until"`
	BondAmount        string `json:"bond_amount"`
	BondExpiresOn     string `json:"bond_expires_on"`
	Commission        string `json:"commission"`
}

// RefundOperator is a registered refund operator and its observed payout time.
// ExitStampToPayoutDays and WithinPackWindow are null until paid claims exist.
type RefundOperator struct {
	Reference             string    `json:"reference"`
	Principal             string    `json:"principal"`
	LicenceNumber         string    `json:"licence_number"`
	LicenceValidUntil     string    `json:"licence_valid_until"`
	BondAmount            string    `json:"bond_amount"`
	BondExpiresOn         string    `json:"bond_expires_on"`
	Commission            string    `json:"commission"`
	CommissionCap         string    `json:"commission_cap"`
	ExitStampToPayoutDays *int      `json:"exit_stamp_to_payout_days"`
	PackExitWindowDays    int       `json:"pack_exit_window_days"`
	WithinPackWindow      *bool     `json:"within_pack_window"`
	Revision              int       `json:"revision"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

// RefundOperatorTimingSource is the optional Payments port over paid claims.
type RefundOperatorTimingSource interface {
	// ExitStampToPayoutDays returns the operator's aggregate observed days from
	// traveller exit stamp to payout, and whether any observation exists.
	ExitStampToPayoutDays(ctx context.Context, operatorReference string) (int, bool, error)
}

type refundOperatorValue struct {
	Principal         string
	LicenceNumber     string
	LicenceValidUntil time.Time
	BondAmountMinor   int64
	BondExpiresOn     time.Time
	Commission        string
}

func normalizeRefundOperatorText(raw string, maxRunes int) (string, bool) {
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			return "", false
		}
	}
	trimmed := strings.Join(strings.Fields(raw), " ")
	if trimmed == "" || utf8.RuneCountInString(trimmed) > maxRunes {
		return "", false
	}
	return trimmed, true
}

func parseRefundOperatorDay(raw string) (time.Time, bool) {
	trimmed := strings.TrimSpace(raw)
	parsed, err := time.Parse(time.DateOnly, trimmed)
	if err != nil || parsed.Format(time.DateOnly) != trimmed {
		return time.Time{}, false
	}
	return parsed, true
}

func parseRefundOperatorCommission(raw string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if _, err := domain.ParseDecimal(trimmed, refundOperatorCommissionFP); err != nil {
		return "", false
	}
	return trimmed, true
}

func refundOperatorCommissionAboveCap(commission string, capValue domain.Decimal) (bool, error) {
	value, ok := new(big.Rat).SetString(commission)
	if !ok {
		return false, errors.New("invalid commission")
	}
	limit, ok := new(big.Rat).SetString(capValue.String())
	if !ok {
		return false, errors.New("invalid commission cap")
	}
	return value.Cmp(limit) > 0, nil
}

func refundOperatorFields(pack *countrypack.Pack, req CreateRefundOperatorRequest) (refundOperatorValue, []api.FieldError, error) {
	var value refundOperatorValue
	var issues []api.FieldError
	principal, principalOK := normalizeRefundOperatorText(req.Principal, refundOperatorMaxNameRunes)
	if !principalOK {
		issues = append(issues, api.FieldError{
			Pointer: refundOperatorPrincipalPointer,
			Reason:  reasonRefundOperatorPrincipalRequired,
			Detail:  refundOperatorPrincipalRequiredText,
		})
	}
	value.Principal = principal
	licence, licenceOK := normalizeRefundOperatorText(req.LicenceNumber, refundOperatorMaxLicRunes)
	if !licenceOK {
		issues = append(issues, api.FieldError{
			Pointer: refundOperatorLicenceNumberPointer,
			Reason:  reasonRefundOperatorLicenceRequired,
			Detail:  refundOperatorLicenceNumberRequiredText,
		})
	}
	value.LicenceNumber = licence
	licenceUntil, licenceDateOK := parseRefundOperatorDay(req.LicenceValidUntil)
	if !licenceDateOK {
		issues = append(issues, api.FieldError{
			Pointer: refundOperatorLicenceValidUntilPointer,
			Reason:  reasonRefundOperatorDateInvalid,
			Detail:  refundOperatorInvalidDateText,
		})
	}
	value.LicenceValidUntil = licenceUntil
	bondExpires, bondDateOK := parseRefundOperatorDay(req.BondExpiresOn)
	if !bondDateOK {
		issues = append(issues, api.FieldError{
			Pointer: refundOperatorBondExpiresOnPointer,
			Reason:  reasonRefundOperatorDateInvalid,
			Detail:  refundOperatorInvalidDateText,
		})
	}
	value.BondExpiresOn = bondExpires
	if money, err := pack.Money(req.BondAmount); err != nil || money.MinorUnits() <= 0 {
		issues = append(issues, api.FieldError{
			Pointer: refundOperatorBondAmountPointer,
			Reason:  reasonRefundOperatorBondAmountInvalid,
			Detail:  refundOperatorBondAmountInvalidText,
		})
	} else {
		value.BondAmountMinor = money.MinorUnits()
	}
	commission, commissionOK := parseRefundOperatorCommission(req.Commission)
	if !commissionOK {
		issues = append(issues, api.FieldError{
			Pointer: refundOperatorCommissionPointer,
			Reason:  reasonRefundOperatorCommissionInvalid,
			Detail:  refundOperatorCommissionInvalidDetail,
		})
	} else {
		above, err := refundOperatorCommissionAboveCap(commission,
			pack.Payments.TouristRefunds.MaximumOperatorCommission)
		if err != nil {
			return refundOperatorValue{}, nil, err
		}
		if above {
			issues = append(issues, api.FieldError{
				Pointer: refundOperatorCommissionPointer,
				Reason:  reasonRefundOperatorCommissionAboveCap,
				Detail:  refundOperatorCommissionAboveCapDetail,
			})
		}
	}
	value.Commission = commission
	return value, issues, nil
}

func refundOperatorValueFor(pack *countrypack.Pack, now time.Time,
	req CreateRefundOperatorRequest,
) (refundOperatorValue, []api.FieldError, error) {
	value, issues, err := refundOperatorFields(pack, req)
	if err != nil || len(issues) > 0 {
		return value, issues, err
	}
	if err := refuseExpiredRefundOperator(pack, now,
		value.LicenceValidUntil, value.BondExpiresOn); err != nil {
		return value, nil, err
	}
	return value, nil, nil
}

func refuseExpiredRefundOperator(pack *countrypack.Pack,
	now, licenceValidUntil, bondExpiresOn time.Time,
) error {
	day := countrypack.StatutoryDay(pack, now)
	if licenceValidUntil.UTC().Format(time.DateOnly) < day {
		return domain.NewConflict(domain.ReasonOperatorLicenceExpired,
			refundOperatorLicenceValidUntilPointer, refundOperatorLicenceExpiredDetail)
	}
	if bondExpiresOn.UTC().Format(time.DateOnly) < day {
		return domain.NewConflict(domain.ReasonOperatorBondExpired,
			refundOperatorBondExpiresOnPointer, refundOperatorBondExpiredDetail)
	}
	return nil
}

func newRefundOperatorReference() string {
	return refundOperatorReferenceTag + strings.ToLower(rand.Text())
}

func refundOperatorBaseView(pack *countrypack.Pack, row storedRefundOperator) RefundOperator {
	view := RefundOperator{
		Reference:          row.Reference,
		Principal:          row.Principal,
		LicenceNumber:      row.LicenceNumber,
		LicenceValidUntil:  row.LicenceValidUntil.UTC().Format(time.DateOnly),
		BondExpiresOn:      row.BondExpiresOn.UTC().Format(time.DateOnly),
		Commission:         row.Commission,
		PackExitWindowDays: pack.Payments.TouristRefunds.ExitWindowDays,
		Revision:           row.Revision,
		CreatedAt:          row.CreatedAt,
		UpdatedAt:          row.UpdatedAt,
	}
	view.BondAmount = formatBondAmount(pack, row.BondAmountMinor)
	view.CommissionCap = pack.Payments.TouristRefunds.MaximumOperatorCommission.String()
	return view
}

func formatBondAmount(pack *countrypack.Pack, minor int64) string {
	money, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
	if err != nil {
		return ""
	}
	return money.String()
}

func applyRefundOperatorTiming(view RefundOperator, days int) RefundOperator {
	within := days <= view.PackExitWindowDays
	view.ExitStampToPayoutDays = &days
	view.WithinPackWindow = &within
	return view
}

func (s *RefundOperatorService) validateClaimSubmission(row storedRefundOperator) error {
	return refuseExpiredRefundOperator(s.pack, s.clock.Now(), row.LicenceValidUntil, row.BondExpiresOn)
}
