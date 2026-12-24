package registration

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

type detailProposal struct {
	Version int                              `json:"version"`
	Start   string                           `json:"effective_start"`
	Details *countrypack.RegistrationDetails `json:"details"`
}

type detailVersion struct {
	detailProposal
	Pending  bool `json:"pending"`
	maker    domain.PrincipalID
	revision int
}

type detailCommand struct {
	actor                     auth.Principal
	requestID, tin, reference string
	approve                   bool
	detailProposal
}

func (s *Service) changeDetails(ctx context.Context, cmd detailCommand) (detailVersion, error) {
	var out detailVersion
	var denied error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		v, err := s.changeDetailsTx(ctx, tx, cmd)
		if err != nil {
			return s.handleExecuteRefusal(ctx, tx, cmd.actor, cmd.requestID, taxTypeRegistrationPurpose, err, &denied)
		}
		out = v
		return nil
	})
	if err != nil {
		return detailVersion{}, err
	}
	return out, denied
}

func (s *Service) changeDetailsTx(ctx context.Context, tx pgx.Tx, cmd detailCommand) (detailVersion, error) {
	data, err := s.loadTypeActionContextByTIN(ctx, tx, cmd.tin, cmd.reference)
	if err != nil {
		return detailVersion{}, err
	}
	v, err := latestDetails(ctx, tx, data.reg)
	if err != nil {
		return detailVersion{}, err
	}
	if err := s.prepareDetails(ctx, tx, cmd, data, &v); err != nil {
		return detailVersion{}, refuse(cmd.reference, data.partyInfo.Office, err)
	}
	if err := s.persistDetails(ctx, tx, cmd, data, v); err != nil {
		return detailVersion{}, err
	}
	var change *outbox.DetailChange
	action, previous, next := "details_proposed", "", TypeRegistrationStatePending
	if cmd.approve {
		change = &outbox.DetailChange{EffectiveDate: v.Start, Version: v.Version, CorrectsVersion: v.Version - 1}
		action, previous, next = "details_approved", TypeRegistrationStatePending, TypeRegistrationStateApproved
	}
	return v, s.writeHistory(ctx, tx, historyInput{detailChange: change, target: cmd.reference, revision: data.reg.Revision, action: action,
		actor: cmd.actor.ID, office: data.partyInfo.Office, previous: previous, next: next, changed: []string{"details"},
		reason: action, purpose: taxTypeRegistrationPurpose, channel: channelForActor(cmd.actor), requestID: cmd.requestID,
		metadata: map[string]any{"details_version": v.Version, "effective_start": v.Start, fieldPackVersion: s.pack.Edition}})
}

func (s *Service) prepareDetails(ctx context.Context, tx pgx.Tx, cmd detailCommand, data typeActionContext, v *detailVersion) error {
	if err := s.authorizeDetails(ctx, tx, cmd, data, v.maker); err != nil {
		return err
	}
	if data.reg.State != TypeRegistrationStateActive || data.taxpayer.Status != TaxpayerStatusActive || data.reg.Archived {
		return domain.NewConflict(domain.ReasonTypeStateRefused, "/type_registration", "type details cannot change in the current registration state")
	}
	if cmd.Version != v.Version {
		return domain.NewConflict(domain.ReasonStaleRevision, "/version", "type details version does not match")
	}
	if cmd.approve != v.Pending {
		return domain.NewConflict(domain.ReasonTypeStateRefused, pointerState, "type details version is not awaiting approval")
	}
	if !cmd.approve {
		if err := v.propose(cmd, s.clock.Now().UTC().Format(isoDateLayout)); err != nil {
			return err
		}
	}
	data.reg.Details = v.Details
	issues, err := s.typeChoiceEligibilityIssues(ctx, tx, data.reg, v.Start)
	if err != nil {
		return err
	}
	if len(issues) > 0 {
		for i := range issues {
			issues[i].Pointer = strings.TrimPrefix(issues[i].Pointer, "/selections/0")
		}
		return validationError(issueList(issues))
	}
	v.Pending = !cmd.approve
	return nil
}

func (v *detailVersion) propose(cmd detailCommand, today string) error {
	if !validDay(cmd.Start) || cmd.Start <= v.Start {
		return validationError(issueList{{Pointer: "/effective_start", Reason: reasonInvalidDate, Detail: "choose a day after the current version starts"}})
	}
	if v.Start > today {
		return domain.NewConflict(domain.ReasonTypeStateRefused, "/effective_start", "current type details version has not started")
	}
	if cmd.Details == nil {
		return validationError(issueList{{Pointer: "/details", Reason: "missing", Detail: "provide registration details"}})
	}
	v.detailProposal = cmd.detailProposal
	v.Version++
	v.maker = cmd.actor.ID
	return nil
}

func (s *Service) persistDetails(ctx context.Context, tx pgx.Tx, cmd detailCommand, data typeActionContext, v detailVersion) error {
	reg := data.reg
	holder := "details-" + reg.Reference
	if v.Pending {
		err := Reserve(ctx, tx, Reservation{Taxpayer: reg.Taxpayer, Registration: reg.Reference, HolderKind: ReservationHolderTypeEdit, HolderID: holder}, s.clock.Now())
		if err != nil {
			return refuse(reg.Reference, data.partyInfo.Office, reserveConflict(err))
		}
		return insertDetailProposal(ctx, tx, reg.Reference, v)
	}
	tax, _ := s.pack.TaxDefinition(reg.Type)
	category := tax.Category(v.Details)
	reg.Provisional, reg.Dormant, reg.Exempt = tax.Provisional || category.Provisional, category.Dormant, category.Exempt
	if err := approveDetails(ctx, tx, reg, v, cmd.actor.ID); err != nil {
		return err
	}
	return Release(ctx, tx, reg.Taxpayer, holder)
}

func (s *Service) authorizeDetails(ctx context.Context, tx pgx.Tx, cmd detailCommand, data typeActionContext, maker domain.PrincipalID) error {
	if !cmd.approve {
		return s.authorizeTypeRequest(cmd.actor, data.partyInfo)
	}
	if cmd.actor.ID == maker {
		return domain.ErrForbidden
	}
	return s.typeCheckerError(ctx, tx, cmd.actor, data.partyInfo, cmd.reference)
}
