package registration

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

type registryView struct {
	EffectivePermissionsView
	members        []TypeRegistration
	parentRevision int
	profileKnown   bool
	fiscalYearEnd  string
}

func (s *Service) registryRead(ctx context.Context, actor auth.Principal, tin, day, recorded string, event auditReadInput) (registryView, error) {
	at, validation := s.registryQuery(tin, day, recorded)
	if actor.ID == "" {
		validation = domain.ErrForbidden
	}
	return auditedSnapshot(ctx, s, actor, event, validation, func(ctx context.Context, tx pgx.Tx, event *auditReadInput) (registryView, error, error) {
		info, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
		if err != nil {
			return registryView{}, nil, err
		}
		if !found {
			return registryView{}, domain.ErrNotFound, nil
		}
		err = s.authorizeDossierRead(ctx, tx, actor, info)
		if isRefusal(err) {
			return registryView{}, err, nil
		}
		if err != nil {
			return registryView{}, nil, err
		}
		view, err := s.registryProjection(ctx, tx, taxpayer, at)
		event.office, event.target = info.Office, info.Reference
		return view, nil, err
	})
}

func (s *Service) registryProjection(ctx context.Context, tx pgx.Tx, taxpayer TaxpayerSummary, at registryTime) (registryView, error) {
	view, err := s.datedRegistrations(ctx, tx, taxpayer, at, "")
	if err != nil {
		return registryView{}, err
	}
	for i := range view.members {
		if err := hydrateMembershipAt(ctx, tx, &view.members[i], at, s.pack); err != nil {
			return registryView{}, err
		}
	}
	return view, nil
}

func (s *Service) datedRegistrations(ctx context.Context, tx pgx.Tx, taxpayer TaxpayerSummary, at registryTime, includeClosed string) (registryView, error) {
	history, err := audit.ReadHistory(ctx, tx, taxpayer.Reference)
	if err != nil {
		return registryView{}, err
	}
	transition := parentTransitionAsOf(knownHistory(history, at.Cutoff), at.Date, s.pack)
	parent := transition.NextState
	if parent == "" {
		parent = ParentStateUnknown
	}
	members, err := membershipsAt(ctx, tx, taxpayer.Reference, at, includeClosed)
	if err != nil {
		return registryView{}, err
	}
	view := registryView{members: members, parentRevision: transition.TargetRevision, EffectivePermissionsView: EffectivePermissionsView{
		Taxpayer: taxpayer.Reference, TIN: taxpayer.TIN, Date: at.Date, Cutoff: at.Cutoff, ParentState: parent, Permissions: []EffectivePermission{},
	}}
	_, view.ParentRestriction = DeriveEffectivePermission(parent, TypeRegistrationStateActive)
	if len(members) == 0 {
		return view, nil
	}
	profile, found, err := loadEffectiveProfileAsOf(ctx, tx, taxpayer.Party, at.Date, at.Cutoff)
	if err != nil {
		return registryView{}, err
	}
	view.profileKnown = found
	if found && profile.Profile.FinancialYearEnd != nil {
		view.fiscalYearEnd = *profile.Profile.FinancialYearEnd
	}
	var available []string
	for _, reg := range members {
		if reg.State == TypeRegistrationStateActive {
			available = append(available, reg.Type)
		}
	}
	opts := append(s.evalOptions(), countrypack.WithAvailableTypes(available))
	for i := range members {
		reg := &members[i]
		if err := projectMembershipAt(ctx, tx, reg, at); err != nil {
			return registryView{}, err
		}
		reg.ParentState = parent
		permission := s.registryPermission(*reg, at.Date, profile, found, opts)
		reg.EffectiveState, reg.EffectiveReason = permission.EffectiveState, permission.Reason
		view.Permissions = append(view.Permissions, permission)
	}
	return view, nil
}

func (s *Service) registryPermission(reg TypeRegistration, day string, profile EffectiveProfile, found bool, opts []countrypack.EvalOption) EffectivePermission {
	allowed, reason := DeriveEffectivePermission(reg.ParentState, reg.State)
	permission := EffectivePermission{
		Type: reg.Type, Registration: reg.Reference, Date: day, ParentState: reg.ParentState, TypeState: reg.State,
		EffectiveStart: reg.EffectiveStart, EffectiveEnd: reg.EffectiveEnd, EffectiveState: "restricted",
	}
	if allowed {
		choices := []countrypack.TaxChoice{{Type: reg.Type, BranchReference: reg.BranchReference, RequestedStart: reg.RequestedStart, Voluntary: reg.Voluntary, Details: reg.Details}}
		issues := party.RecheckTaxChoices(profile.Profile, choices, s.pack, day, opts...)
		if !found || len(issues) > 0 {
			allowed = false
			reason = RestrictionIneligible
			permission.EligibilityReasons = issueReasons(issues)
		}
	}
	permission.Allowed, permission.Reason = allowed, reason
	if allowed {
		permission.EffectiveState = TypeRegistrationStateActive
	}
	return permission
}

func knownHistory(history []audit.HistoryEntry, cutoff time.Time) []audit.HistoryEntry {
	return slices.DeleteFunc(history, func(e audit.HistoryEntry) bool { return e.RecordedAt.After(cutoff) })
}

func projectMembershipAt(ctx context.Context, tx pgx.Tx, reg *TypeRegistration, at registryTime) error {
	if err := projectFrequencyAt(ctx, tx, reg, at.Date, &at.Cutoff); err != nil {
		return err
	}
	return projectDetailsAt(ctx, tx, reg, at.Date, &at.Cutoff)
}

func hydrateMembershipAt(ctx context.Context, tx pgx.Tx, reg *TypeRegistration, at registryTime,
	pack *countrypack.Pack) error {
	if err := hydrateTypeRegistration(ctx, tx, reg, pack); err != nil {
		return err
	}
	// Archive and retention fields are written in the closure transaction.
	if reg.EffectiveEnd == "" {
		reg.Archived, reg.ReadOnly = false, false
		reg.ArchivedAt, reg.TerminalEventDate, reg.RetentionUntil = "", "", ""
		reg.RetentionYears = 0
	}
	reg.History = knownHistory(reg.History, at.Cutoff)
	reg.Decisions = slices.DeleteFunc(reg.Decisions, func(d Decision) bool { return d.RecordedAt.After(at.Cutoff) })
	reg.StatusRequests = slices.DeleteFunc(reg.StatusRequests, func(r TypeStatusRequest) bool {
		return r.CreatedAt.After(at.Cutoff) || r.DecidedAt != nil && r.DecidedAt.After(at.Cutoff)
	})
	reg.EffectiveDate = typeRegistrationEffectiveDate(reg.StatusRequests, "")
	return nil
}
