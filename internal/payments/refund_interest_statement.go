package payments

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/httproute"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// RefundInterestStatementsPath serves a taxpayer's yearly statement of
// refund interest credited to the payable.
const RefundInterestStatementsPath = "/api/v1/refund-interest-statements"

const (
	refundInterestStatementYearPointer     = "/year"
	refundInterestStatementTaxpayerPointer = "/taxpayer_reference"
	refundInterestStatementYearInvalid     = "year_invalid"
	refundInterestStatementTaxpayerMissing = "taxpayer_reference_required"
)

var refundInterestStatementAccess = httproute.Access{
	Roles:     []string{string(auth.RoleApplicant), RoleRefundOfficer},
	Ownership: "owner_or_staff_scoped", Office: "staff_scope", RequiresPrincipal: true,
	Description: "The taxpayer owner, an agent with request_refund for the claim's tax type today, or a refund officer in the account's office may read the yearly refund interest statement.",
}

// RefundInterestStatement is the refund interest paid to one taxpayer in a
// calendar year, with one line per refund.
type RefundInterestStatement struct {
	TaxpayerReference string                        `json:"taxpayer_reference"`
	Year              int                           `json:"year"`
	Currency          string                        `json:"currency"`
	TotalInterest     string                        `json:"total_interest"`
	Refunds           []RefundInterestStatementLine `json:"refunds"`
}

// RefundInterestStatementLine is one refund's interest credited in the year.
type RefundInterestStatementLine struct {
	RefundReference string `json:"refund_reference"`
	Interest        string `json:"interest"`
}

func (s refundClaims) interestStatement(ctx context.Context, actor auth.Principal,
	values url.Values,
) (RefundInterestStatement, error) {
	taxpayer, year, err := parseRefundInterestStatementQuery(values)
	if err != nil {
		return RefundInterestStatement{}, err
	}
	now := s.clock.Now().UTC().Truncate(time.Microsecond)
	rows, err := listRefundClaimsByTaxpayer(ctx, s.db, taxpayer)
	if err != nil {
		return RefundInterestStatement{}, err
	}
	visible, err := s.visibleRefundClaims(ctx, actor, taxpayer, rows, now)
	if err != nil {
		return RefundInterestStatement{}, err
	}
	references := make([]string, 0, len(visible))
	for _, row := range visible {
		references = append(references, row.Reference)
	}
	lines, totalMinor, err := listRefundInterestStatementLines(ctx, s.db,
		references, year, s.pack)
	if err != nil {
		return RefundInterestStatement{}, err
	}
	total, err := domain.NewMoney(s.pack.Currency, s.pack.FractionalDigits, totalMinor)
	if err != nil {
		return RefundInterestStatement{}, domain.ErrUnavailable
	}
	return RefundInterestStatement{
		TaxpayerReference: taxpayer, Year: year, Currency: s.pack.Currency,
		TotalInterest: total.String(), Refunds: lines,
	}, nil
}

func parseRefundInterestStatementQuery(values url.Values) (string, int, error) {
	first := func(key string) string {
		if entries := values[key]; len(entries) > 0 {
			return entries[0]
		}
		return ""
	}
	taxpayer := strings.TrimSpace(first("taxpayer_reference"))
	var issues []api.FieldError
	if taxpayer == "" {
		issues = append(issues, api.FieldError{
			Pointer: refundInterestStatementTaxpayerPointer,
			Reason:  refundInterestStatementTaxpayerMissing,
			Detail:  "Supply a taxpayer reference.",
		})
	}
	year := 0
	rawYear := strings.TrimSpace(first("year"))
	if parsed, err := strconv.Atoi(rawYear); err != nil || parsed < 1 || parsed > 9999 {
		issues = append(issues, api.FieldError{
			Pointer: refundInterestStatementYearPointer,
			Reason:  refundInterestStatementYearInvalid,
			Detail:  "Supply a calendar year from 1 to 9999.",
		})
	} else {
		year = parsed
	}
	if len(issues) > 0 {
		return "", 0, newPayoutValidationError(issues...)
	}
	return taxpayer, year, nil
}

func listRefundInterestStatementLines(ctx context.Context, db store.DBTX,
	claims []string, year int, pack *countrypack.Pack,
) ([]RefundInterestStatementLine, int64, error) {
	if pack == nil {
		return nil, 0, domain.ErrUnavailable
	}
	lines := make([]RefundInterestStatementLine, 0)
	if len(claims) == 0 {
		return lines, 0, nil
	}
	rows, err := db.Query(ctx, refundInterestStatementQuery,
		claims, year, pack.Timezone)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	total := int64(0)
	for rows.Next() {
		var reference string
		var minor int64
		if err := rows.Scan(&reference, &minor); err != nil {
			return nil, 0, err
		}
		if minor <= 0 || total > math.MaxInt64-minor {
			return nil, 0, domain.ErrUnavailable
		}
		money, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
		if err != nil {
			return nil, 0, domain.ErrUnavailable
		}
		lines = append(lines, RefundInterestStatementLine{
			RefundReference: reference, Interest: money.String(),
		})
		total += minor
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	return lines, total, nil
}

const refundInterestStatementQuery = `WITH scoped AS (
	SELECT h.target AS claim_reference,
		COALESCE(max((h.metadata->>'interest_minor')::bigint) FILTER (
			WHERE date_part('year', h.recorded_at AT TIME ZONE $3) < $2), 0) AS before_minor,
		COALESCE(max((h.metadata->>'interest_minor')::bigint) FILTER (
			WHERE date_part('year', h.recorded_at AT TIME ZONE $3) <= $2), 0) AS end_minor,
		max(h.recorded_at) FILTER (
			WHERE date_part('year', h.recorded_at AT TIME ZONE $3) = $2) AS credited_at
	FROM core.history_record h
	WHERE h.target_kind = 'refund_claim' AND h.action = 'refund_interest_credited'
	  AND h.target = ANY($1::text[]) AND h.metadata ? 'interest_minor'
	  AND date_part('year', h.recorded_at AT TIME ZONE $3) <= $2
	GROUP BY h.target
)
SELECT claim_reference, end_minor - before_minor
FROM scoped WHERE end_minor > before_minor
ORDER BY credited_at, claim_reference`

func (s refundClaims) interestStatementResponse(w http.ResponseWriter, r *http.Request,
	actor auth.Principal,
) {
	statement, err := s.interestStatement(r.Context(), actor, r.URL.Query())
	if err != nil {
		writePayoutError(w, r, err)
		return
	}
	writePayoutJSON(w, http.StatusOK, statement)
}

// Keep handler wiring explicit: the statement shares the refund claim guard.
func (s refundClaims) statementAccess(pack *countrypack.Pack) httproute.Access {
	access := refundInterestStatementAccess
	if pack != nil {
		access.Roles = append([]string{string(auth.RoleApplicant)},
			pack.Permissions[PermissionMakeRefundDecision]...)
	}
	return access
}
