package registration

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// WithPracticeCheckAdapter replaces the local practice-number simulator.
func WithPracticeCheckAdapter(adapter PracticeCheckAdapter) Option {
	return func(s *Service) {
		if adapter != nil {
			s.practiceCheck = adapter
		}
	}
}

// RegisterRepresentative links a verified representative role to an active full
// taxpayer. Validation and the simulated practice-number check run in the same
// transaction as the write and its history.
func (s *Service) RegisterRepresentative(ctx context.Context, actor auth.Principal, requestID, tin string,
	req RepresentativeRegistrationRequest) (RepresentativeAgent, error) {
	now := s.clock.Now().UTC()
	var out RepresentativeAgent
	var outcomeErr error
	err := s.store.WithTx(auth.WithPrincipal(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
		agent, err := s.registerRepresentativeCore(ctx, tx, actor, requestID, tin, req, now)
		if err == nil {
			out = agent
			return nil
		}
		var ref refusal
		if !errors.As(err, &ref) {
			return err
		}
		if !ref.skipAudit {
			office := ref.office
			if office == "" {
				office = refusalOffice(actor)
			}
			if auditErr := s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: representativePurpose, target: ref.target, reason: refusalReason(ref.cause)}); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return RepresentativeAgent{}, err
	}
	if outcomeErr != nil {
		return RepresentativeAgent{}, outcomeErr
	}
	return out, nil
}

func (s *Service) registerRepresentativeCore(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, tin string, req RepresentativeRegistrationRequest, now time.Time) (RepresentativeAgent, error) {
	kind, practice, err := s.validateRepresentativeRole(actor, req)
	if err != nil {
		return RepresentativeAgent{}, err
	}
	partyInfo, taxpayer, err := s.authorizeRepresentativeRole(ctx, tx, actor, tin)
	if err != nil {
		return RepresentativeAgent{}, err
	}
	if err := s.checkRepresentativePractice(ctx, partyInfo, kind, practice); err != nil {
		return RepresentativeAgent{}, err
	}
	if err := lockRepresentativePractice(ctx, tx, kind.Code, practice); err != nil {
		return RepresentativeAgent{}, err
	}
	if inUse, err := representativePracticeInUse(ctx, tx, kind.Code, practice); err != nil {
		return RepresentativeAgent{}, err
	} else if inUse {
		return RepresentativeAgent{}, refuse(partyInfo.Reference, partyInfo.Office, practiceInUseError())
	}
	if found, err := representativeAgentExists(ctx, tx, taxpayer.Reference, kind.Code); err != nil {
		return RepresentativeAgent{}, err
	} else if found {
		return RepresentativeAgent{}, refuse(partyInfo.Reference, partyInfo.Office,
			domain.NewConflict(domain.ReasonRoleAlreadyRegistered, "/representative_role", "representative role already registered"))
	}
	agent := RepresentativeAgent{
		Reference: representativeReference(), Taxpayer: taxpayer.Reference, TIN: taxpayer.TIN,
		Kind: kind.Code, PracticeNumber: practice, State: RepresentativeStateVerified,
		ClientCount: 0, PackVersion: s.pack.Edition, Revision: 1, CreatedAt: now,
	}
	if err := insertRepresentativeAgent(ctx, tx, agent); err != nil {
		if isUniqueViolation(err) {
			return RepresentativeAgent{}, refuse(partyInfo.Reference, partyInfo.Office,
				domain.NewConflict(domain.ReasonRoleAlreadyRegistered, "/representative_role", "representative role already registered"))
		}
		return RepresentativeAgent{}, err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: agent.Reference, revision: agent.Revision, action: ActionRepresentativeRegistered, actor: actor.ID, office: partyInfo.Office, previous: "", next: agent.State, changed: []string{fieldTaxpayer, fieldKind, fieldState}, reason: "", purpose: representativePurpose, channel: channelForActor(actor), requestID: requestID}); err != nil {
		return RepresentativeAgent{}, err
	}
	return agent, nil
}

func practiceInUseError() error {
	return validationError(issueList{{Pointer: practiceNumberPointer, Reason: reasonPracticeInUse,
		Detail: "practice_number is already held by an active role of this kind"}})
}

func (s *Service) validateRepresentativeRole(actor auth.Principal,
	req RepresentativeRegistrationRequest) (countrypack.MandateKind, string, error) {
	if actor.ID == "" {
		return countrypack.MandateKind{}, "", refuse(refusalTargetRepresentative, "", domain.ErrForbidden)
	}
	kind, found := s.pack.MandateKind(req.Kind)
	if !found {
		return countrypack.MandateKind{}, "", refuse(refusalTargetRepresentative, string(actor.Office),
			validationError(issueList{{Pointer: kindPointer, Reason: reasonUnknownRepresentative,
				Detail: "representative kind is not configured by the country pack"}}))
	}
	practice, err := s.normalizePracticeNumber(kind, req.PracticeNumber)
	if err != nil {
		return countrypack.MandateKind{}, "", refuse(refusalTargetRepresentative, string(actor.Office), err)
	}
	return kind, practice, nil
}

func (s *Service) normalizePracticeNumber(kind countrypack.MandateKind, raw string) (string, error) {
	value := strings.ToUpper(strings.TrimSpace(raw))
	if kind.LicenceFormat == "" {
		return value, nil
	}
	if value == "" {
		return "", validationError(issueList{{Pointer: practiceNumberPointer, Reason: reasonMissing,
			Detail: "practice_number is required for this representative kind"}})
	}
	format, err := countrypack.ParseLicenceFormat(kind.LicenceFormat)
	if err != nil || !format.Matches(value) {
		return "", validationError(issueList{{Pointer: practiceNumberPointer, Reason: reasonInvalidFormat,
			Detail: "practice_number does not match the configured licence format"}})
	}
	return value, nil
}

func (s *Service) authorizeRepresentativeRole(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	tin string) (partyRecord, TaxpayerSummary, error) {
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return partyRecord{}, TaxpayerSummary{}, err
	}
	if !found {
		return partyRecord{}, TaxpayerSummary{}, refuse(refusalTargetRepresentative, refusalOffice(actor), domain.ErrNotFound)
	}
	if err := s.authorizeTypeRequest(actor, partyInfo); err != nil {
		return partyRecord{}, TaxpayerSummary{}, refuse(partyInfo.Reference, partyInfo.Office, err)
	}
	locked, err := lockTaxpayer(ctx, tx, taxpayer.Reference)
	if err != nil {
		return partyRecord{}, TaxpayerSummary{}, err
	}
	if !locked {
		return partyRecord{}, TaxpayerSummary{}, refuse(partyInfo.Reference, partyInfo.Office, domain.ErrNotFound)
	}
	if taxpayer.Status != TaxpayerStatusActive {
		return partyRecord{}, TaxpayerSummary{}, refuse(partyInfo.Reference, partyInfo.Office,
			domain.NewConflict(domain.ReasonTaxpayerNotActive, "/taxpayer", "taxpayer is not active"))
	}
	full, err := loadFullTaxpayer(ctx, tx, partyInfo.Application)
	if err != nil {
		return partyRecord{}, TaxpayerSummary{}, err
	}
	if !full {
		return partyRecord{}, TaxpayerSummary{}, refuse(partyInfo.Reference, partyInfo.Office,
			domain.NewConflict(domain.ReasonTaxpayerNotFull, "/taxpayer", "taxpayer is not a full taxpayer"))
	}
	return partyInfo, taxpayer, nil
}

func (s *Service) checkRepresentativePractice(ctx context.Context, partyInfo partyRecord,
	kind countrypack.MandateKind, practice string) error {
	if kind.LicenceFormat == "" {
		return nil
	}
	verified, err := s.practiceCheck.CheckPractice(ctx, kind.Code, practice)
	if err != nil {
		return err
	}
	if !verified {
		return refuse(partyInfo.Reference, partyInfo.Office, validationError(issueList{{
			Pointer: practiceNumberPointer, Reason: reasonPracticeCheckFailed,
			Detail: "practice number did not pass the professional practice check",
		}}))
	}
	return nil
}
