package filing

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const mandateScopePointer = "/mandate"

// mandateQueryer is the read capability mandate checks need. The Filing store
// and an open transaction both satisfy it.
type mandateQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// accessChecker reads Filing's own mandate view to decide whether a mandated
// agent may act for a client. The pack and clock supply today's statutory day.
type accessChecker struct {
	q     mandateQueryer
	pack  *countrypack.Pack
	clock clock.Clock
}

type returnCommandAuth struct {
	viewState         string
	owner             string
	taxpayerReference string
	taxType           string
	actor             auth.Principal
}

func applicantPrincipal(actor auth.Principal) bool {
	return actor.ID != "" && actor.HasRole(auth.RoleApplicant)
}

func mandateScopeMissing() error {
	return domain.NewForbidden(domain.ReasonMandateScopeMissing, mandateScopePointer,
		"no mandate covers this client, action, tax type and day")
}

// requireMandateAction allows actor to act for the client when an accepted
// mandate covers action, taxType and today. A client the caller holds no
// mandate for looks like a taxpayer that does not exist; an existing mandate
// whose scope, state or dates do not cover the act is refused with a reason.
func (a accessChecker) requireMandateAction(ctx context.Context, actor auth.Principal,
	clientReference, action, taxType string,
) error {
	if !applicantPrincipal(actor) || clientReference == "" {
		return domain.ErrNotFound
	}
	covered, hasMandate, err := a.mandateCoverage(ctx, string(actor.ID),
		clientReference, action, taxType)
	if err != nil {
		return err
	}
	if covered {
		return nil
	}
	if !hasMandate {
		return domain.ErrNotFound
	}
	return mandateScopeMissing()
}

func (a accessChecker) mandateCoverage(ctx context.Context, principal, clientReference,
	action, taxType string,
) (covered, hasMandate bool, err error) {
	if a.q == nil {
		return false, false, fmt.Errorf("filing mandate query unavailable")
	}
	day, err := packLocalDay(a.pack, a.clock)
	if err != nil {
		return false, false, err
	}
	err = a.q.QueryRow(ctx,
		`SELECT
		   EXISTS (SELECT 1 FROM mandate_view mv
		           WHERE mv.representative_principal = $1 AND mv.client_reference = $2),
		   EXISTS (SELECT 1 FROM mandate_view mv
		           JOIN mandate_view_scope ms ON ms.mandate_reference = mv.mandate_reference
		           WHERE mv.representative_principal = $1 AND mv.client_reference = $2
		             AND mv.state = $3 AND mv.valid_from <= $4 AND mv.valid_until > $4
		             AND ms.action = $5 AND ms.tax_type = $6)`,
		principal, clientReference, MandateStateAccepted, day, action, taxType).
		Scan(&hasMandate, &covered)
	if err != nil {
		return false, false, fmt.Errorf("check mandate for %s on %s: %w",
			principal, clientReference, err)
	}
	return covered, hasMandate, nil
}

// allowedTaxTypes returns the tax types action covers for the client today. A
// caller with no mandate for the client receives not found; an existing
// mandate without a covering scope on a valid day is refused.
func (a accessChecker) allowedTaxTypes(ctx context.Context, actor auth.Principal,
	clientReference, action string,
) ([]string, error) {
	if !applicantPrincipal(actor) || clientReference == "" {
		return nil, domain.ErrNotFound
	}
	hasMandate, err := a.hasMandate(ctx, string(actor.ID), clientReference)
	if err != nil {
		return nil, err
	}
	if !hasMandate {
		return nil, domain.ErrNotFound
	}
	taxTypes, err := a.mandateTaxTypes(ctx, string(actor.ID), clientReference, action)
	if err != nil {
		return nil, err
	}
	if len(taxTypes) == 0 {
		return nil, mandateScopeMissing()
	}
	return taxTypes, nil
}

func (a accessChecker) hasMandate(ctx context.Context, principal, clientReference string) (bool, error) {
	if a.q == nil {
		return false, fmt.Errorf("filing mandate query unavailable")
	}
	var found bool
	if err := a.q.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM mandate_view
		 WHERE representative_principal = $1 AND client_reference = $2)`,
		principal, clientReference).Scan(&found); err != nil {
		return false, fmt.Errorf("check mandate for %s on %s: %w",
			principal, clientReference, err)
	}
	return found, nil
}

func (a accessChecker) mandateTaxTypes(ctx context.Context, principal, clientReference,
	action string,
) ([]string, error) {
	day, err := packLocalDay(a.pack, a.clock)
	if err != nil {
		return nil, err
	}
	rows, err := a.q.Query(ctx,
		`SELECT DISTINCT ms.tax_type
		 FROM mandate_view mv
		 JOIN mandate_view_scope ms ON ms.mandate_reference = mv.mandate_reference
		 WHERE mv.representative_principal = $1 AND mv.client_reference = $2
		   AND mv.state = $3 AND mv.valid_from <= $4 AND mv.valid_until > $4
		   AND ms.action = $5
		 ORDER BY ms.tax_type`,
		principal, clientReference, MandateStateAccepted, day, action)
	if err != nil {
		return nil, fmt.Errorf("list mandate tax types for %s on %s: %w",
			principal, clientReference, err)
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var taxType string
		if err := rows.Scan(&taxType); err != nil {
			return nil, fmt.Errorf("scan mandate tax type: %w", err)
		}
		out = append(out, taxType)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate mandate tax types: %w", err)
	}
	return out, nil
}

func (a accessChecker) authorizeReturnCommand(ctx context.Context, in returnCommandAuth) error {
	if err := requireReadyReturnView(in.viewState); err != nil {
		return err
	}
	if ownsRegistration(in.actor, in.owner) {
		return nil
	}
	return a.requireMandateAction(ctx, in.actor, in.taxpayerReference,
		MandateActionFileReturn, in.taxType)
}

func (a accessChecker) authorizeReturnRead(ctx context.Context, actor auth.Principal,
	record returnRecord,
) error {
	applicant := actor.HasRole(auth.RoleApplicant)
	staff := actor.HasAnyRole(obligationStaffRoles...)
	if actor.ID == "" || (!applicant && !staff) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles",
			"caller lacks a role that may read returns")
	}
	if staff && !applicant && (actor.Office == "" || !actor.OfficeScoped(actor.Office)) {
		return domain.NewForbidden(domain.ReasonOfficeScope, "/office",
			"principal has no assigned active office")
	}
	if ownsRegistration(actor, record.owner) {
		return nil
	}
	assignment := Assignment{Office: record.office, Segment: record.segment}
	if staff && StaffScopeAllows(actor, assignment, a.pack) {
		return nil
	}
	if staff || !applicant {
		return domain.ErrNotFound
	}
	return a.requireMandateAction(ctx, actor, record.taxpayerReference,
		MandateActionFileReturn, record.taxType)
}

func (a accessChecker) authorizeObligationRead(ctx context.Context, actor auth.Principal,
	view RegistrationView, staff bool,
) error {
	if isTaxpayerOwner(actor, view) {
		return nil
	}
	if staff {
		if StaffScopeAllows(actor, Assignment{Office: view.Office, Segment: view.Segment}, a.pack) {
			return nil
		}
		return domain.ErrNotFound
	}
	return a.requireMandateAction(ctx, actor, view.TaxpayerReference,
		MandateActionReadObligations, view.TaxType)
}
