package accounting

import (
	"context"
	"errors"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const readAccount = "read_account"

// AccountRead carries trusted account and registration facts and the signed-in
// actor. Owner is a principal ID, while Taxpayer is the client's reference.
type AccountRead struct {
	Actor     auth.Principal
	RequestID string
	Account   string
	Taxpayer  string
	Owner     domain.PrincipalID
	TaxType   string
	Mandates  []AccountMandate
}

// AccountMandate carries one representative's mandate from the registry.
// Dates are statutory days (YYYY-MM-DD), with an exclusive end.
type AccountMandate struct {
	Representative domain.PrincipalID
	Client         string
	State          string
	ValidFrom      string
	ValidUntil     string
	Actions        []string
	TaxTypes       []string
}

func hasAccountRole(actor auth.Principal, roles []string) bool {
	return slices.ContainsFunc(roles, func(role string) bool {
		return actor.HasRole(auth.Role(role))
	})
}

// Authorize checks current scope before releasing the account. Officer reads
// and refusals must commit their audit and history records before returning.
func (r AccountRead) Authorize(ctx context.Context, st *Store, pack *countrypack.Pack, c clock.Clock, office OfficeLookup) error {
	officer := hasAccountRole(r.Actor, pack.Permissions[readAccount])
	denied := r.checkScope(officer, pack, c)
	if !officer && denied == nil {
		return nil
	}
	err := st.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if officer && denied == nil {
			var err error
			denied, err = r.checkOffice(ctx, tx, office)
			if err != nil {
				return err
			}
		}
		return r.auditRead(ctx, tx, c, officer, denied)
	})
	if err != nil {
		return err
	}
	if denied != nil {
		return denied
	}
	return nil
}

// OfficeLookup resolves today's office and can observe a stale projection.
type OfficeLookup func(ctx context.Context, taxpayer string, projected auth.Office) (auth.Office, error)

func projectedOffice(_ context.Context, _ string, office auth.Office) (auth.Office, error) {
	return office, nil
}

func (r AccountRead) checkOffice(ctx context.Context, tx pgx.Tx, lookup OfficeLookup) (*domain.Error, error) {
	var office *auth.Office
	err := tx.QueryRow(ctx, `SELECT (
		SELECT v.office FROM registration_view v
		WHERE v.registration_reference = a.registration_reference
		  AND v.tax_type = a.tax_type AND v.taxpayer_reference = a.taxpayer_reference
		FOR SHARE
	) FROM taxpayer_account a
	WHERE a.account_reference = $1 AND a.taxpayer_reference = $2 AND a.tax_type = $3`,
		r.Account, r.Taxpayer, r.TaxType).Scan(&office)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound, nil
	}
	if err != nil {
		return nil, err
	}
	if office == nil || lookup == nil {
		return unknownOffice(), nil
	}
	current, err := lookup(ctx, r.Taxpayer, *office)
	if err != nil || current == "" {
		return unknownOffice(), nil
	}
	if !r.Actor.InOffice(current) || !r.Actor.OfficeScoped(current) {
		return domain.ErrNotFound, nil
	}
	return nil, nil
}

func unknownOffice() *domain.Error {
	return domain.NewForbidden("office_scope_unknown", "/registration_reference",
		"the account's office is not yet known")
}

func (r AccountRead) auditRead(ctx context.Context, tx pgx.Tx, c clock.Clock, officer bool, denied *domain.Error) error {
	event := audit.Event{
		Actor: r.Actor.ID, Office: string(r.Actor.Office), Channel: audit.ChannelStaff,
		Correlation: r.RequestID, TargetKind: "account", Purpose: readAccount,
		Target: r.Account, Reason: readAccount,
	}
	if !officer && r.Actor.HasRole(auth.RoleApplicant) {
		event.Channel = audit.ChannelSelfService
	}
	writer := audit.NewWriter(c)
	if denied != nil {
		event.Target = event.TargetKind
		event.Reason = string(denied.Reason())
		return writer.RecordReadDenied(ctx, tx, event)
	}
	return writer.RecordRead(ctx, tx, event)
}

func (r AccountRead) checkRole(officer bool) *domain.Error {
	if r.Actor.ID == "" || (!officer && !r.Actor.HasRole(auth.RoleApplicant)) {
		return domain.NewForbidden(domain.ReasonRoleMissing, "/roles", "caller lacks an account read role")
	}
	return nil
}

func (r AccountRead) checkScope(officer bool, pack *countrypack.Pack, c clock.Clock) *domain.Error {
	if denied := r.checkRole(officer); denied != nil {
		return denied
	}
	if r.Account == "" || r.Taxpayer == "" {
		return domain.ErrNotFound
	}
	if officer || r.Owner == r.Actor.ID {
		return nil
	}
	return r.checkMandates(pack, countrypack.StatutoryDay(pack, c.Now()))
}

func (r AccountRead) checkMandates(pack *countrypack.Pack, day string) *domain.Error {
	missing := domain.ErrNotFound
	for _, m := range r.Mandates {
		if m.Representative != r.Actor.ID || m.Client != r.Taxpayer {
			continue
		}
		if m.covers(pack, r.TaxType, day) {
			return nil
		}
		missing = domain.NewForbidden("mandate_action_missing", "/mandate",
			"no mandate covers reading this account today")
	}
	return missing
}

// An empty tax type list covers every enabled type under the registry policy.
func (m AccountMandate) covers(pack *countrypack.Pack, taxType, day string) bool {
	if m.State != "accepted" || m.ValidFrom == "" || day < m.ValidFrom || day >= m.ValidUntil {
		return false
	}
	return slices.Contains(m.Actions, readAccount) && pack.HasTaxType(taxType) &&
		(len(m.TaxTypes) == 0 || slices.Contains(m.TaxTypes, taxType))
}
