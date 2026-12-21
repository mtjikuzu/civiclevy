package registration

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Legal-form guard pointers and reasons exposed in problem responses and
// refusal records.
const (
	pointerLegalForm                    = "/profile/legal_form"
	reasonProhibitedLegalFormTransition = "prohibited_legal_form_transition"
	reasonInvalidatesActiveTaxType      = "invalidates_active_tax_type"
)

// Open tax-type registration states. Suspended still reserves the type, so it
// blocks a legal-form change that would invalidate the type just like active
// and pending registrations. Closed, rejected and cancelled types do not.
const openTaxTypeStateFilter = `('pending', 'approved', 'active', 'suspended')`

// Sentinel errors distinguish the two legal-form guard refusals for callers,
// while typed errors carry the blocked transition or invalidated tax types.
var (
	ErrProhibitedLegalFormTransition = errors.New("legal form transition prohibited")
	ErrLegalFormInvalidatesTaxType   = errors.New("legal form change invalidates an active tax type")
)

// ProhibitedLegalFormTransitionError reports a legal-form move blocked by the
// pack transition matrix. It carries both forms, the pack edition and the rule
// that blocks the move.
type ProhibitedLegalFormTransitionError struct {
	From        string
	To          string
	Rule        string
	PackVersion string
}

// Error implements the error interface.
func (e *ProhibitedLegalFormTransitionError) Error() string {
	return fmt.Sprintf("%v: %s -> %s blocked by pack %s rule %s, requires closure and fresh registration",
		ErrProhibitedLegalFormTransition, e.From, e.To, e.PackVersion, e.Rule)
}

// Unwrap exposes ErrProhibitedLegalFormTransition and the invalid domain code.
func (e *ProhibitedLegalFormTransitionError) Unwrap() []error {
	return []error{domain.ErrInvalid, ErrProhibitedLegalFormTransition}
}

// InvalidatesActiveTaxTypeError reports a legal-form change that would leave
// one or more open or current tax types invalid for the target form.
type InvalidatesActiveTaxTypeError struct {
	From        string
	To          string
	TaxTypes    []string
	PackVersion string
}

// Error implements the error interface.
func (e *InvalidatesActiveTaxTypeError) Error() string {
	return fmt.Sprintf("%v: %s -> %s would invalidate open tax type(s) %s under pack %s",
		ErrLegalFormInvalidatesTaxType, e.From, e.To, strings.Join(e.TaxTypes, ", "), e.PackVersion)
}

// Unwrap exposes ErrLegalFormInvalidatesTaxType and the invalid domain code.
func (e *InvalidatesActiveTaxTypeError) Unwrap() []error {
	return []error{domain.ErrInvalid, ErrLegalFormInvalidatesTaxType}
}

func profileLegalForm(profile party.Profile) string {
	if profile.LegalForm == nil {
		return ""
	}
	return strings.TrimSpace(*profile.LegalForm)
}

// validateLegalFormChange applies the pack transition matrix and then the
// pack tax-type eligibility guard to a legal-form change proposal. It runs at
// submission, revision and approval so a proposal that was valid when
// submitted is rechecked before it is applied.
func (s *Service) validateLegalFormChange(ctx context.Context, tx pgx.Tx, partyRef string,
	base, proposed party.Profile) error {
	if d := party.SubtypeTransition(base, proposed, s.pack); !d.Allowed {
		return &ProhibitedLegalFormTransitionError{From: d.From, To: d.To, Rule: d.Rule, PackVersion: d.PackVersion}
	}
	from := profileLegalForm(base)
	to := profileLegalForm(proposed)
	if from == to || to == "" {
		return nil
	}
	decision := s.pack.EvaluateLegalFormTransition(from, to)
	if !decision.Allowed {
		return &ProhibitedLegalFormTransitionError{
			From:        from,
			To:          to,
			Rule:        decision.Rule,
			PackVersion: decision.PackVersion,
		}
	}
	openTypes, err := loadOpenTaxTypesForParty(ctx, tx, partyRef)
	if err != nil {
		return err
	}
	invalidated := s.pack.InvalidatedTaxTypes(openTypes, to)
	if len(invalidated) > 0 {
		return &InvalidatesActiveTaxTypeError{
			From:        from,
			To:          to,
			TaxTypes:    invalidated,
			PackVersion: s.pack.Edition,
		}
	}
	return nil
}

func loadOpenTaxTypesForParty(ctx context.Context, db store.DBTX, partyRef string) ([]string, error) {
	rows, err := db.Query(ctx,
		`SELECT DISTINCT r.type
		 FROM type_registration r
		 JOIN taxpayer t ON t.reference = r.taxpayer
		 WHERE t.party = $1 AND r.state IN `+openTaxTypeStateFilter+`
		 ORDER BY r.type`, partyRef,
	)
	if err != nil {
		return nil, fmt.Errorf("load open tax types for party: %w", err)
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var code string
		if err := rows.Scan(&code); err != nil {
			return nil, fmt.Errorf("scan open tax type: %w", err)
		}
		out = append(out, code)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate open tax types: %w", err)
	}
	return out, nil
}
