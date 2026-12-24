package registration

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ReferTypeForAdvice keeps the type pending and binds the question to the
// completed application that holds the taxpayer's evidence.
func (s *Service) ReferTypeForAdvice(ctx context.Context, actor auth.Principal, requestID, tin, reference string, req LegalReferralRequest) (TypeRegistration, error) {
	return s.executeTypeRegistrationAction(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TypeRegistration, error) {
		if err := s.requireReferralRole(actor); err != nil {
			return TypeRegistration{}, refuse(reference, "", err)
		}
		data, err := s.loadTypeActionContext(ctx, tx, tin, reference)
		if err != nil {
			return TypeRegistration{}, err
		}
		info := data.partyInfo
		if !s.assignmentMatches(actor, info.Office, info.segment) {
			return TypeRegistration{}, refuse(reference, info.Office, domain.ErrNotFound)
		}
		question, err := typeReferralQuestion(data.reg, req)
		if err != nil {
			return TypeRegistration{}, refuse(reference, info.Office, err)
		}
		return data.reg, s.openTypeReferral(ctx, tx, data, actor, requestID, question)
	})
}

func (s *Service) openTypeReferral(ctx context.Context, tx pgx.Tx, data typeActionContext, actor auth.Principal, requestID, question string) error {
	reference, info := data.reg.Reference, data.partyInfo
	app, found, err := loadApplication(ctx, tx, info.Application, true)
	if err != nil {
		return err
	}
	if !found {
		return refuse(reference, info.Office, domain.NewConflict(domain.ReasonLegalReferralConflict, pointerLegalReferral, "type registration application is not available"))
	}
	now := s.clock.Now().UTC()
	referral := LegalReferral{Reference: legalReferralReference(), Registration: reference,
		Application: app.Reference, ApplicationRevision: app.Revision, Question: question,
		State: LegalReferralOpen, ReferredBy: string(actor.ID), Office: info.Office,
		PackVersion: data.reg.PackVersion, CreatedAt: now, UpdatedAt: now}
	if err := insertLegalReferral(ctx, tx, referral); err != nil {
		return refuse(reference, info.Office, err)
	}
	target := Application{Reference: reference, Office: info.Office, Revision: data.reg.Revision, State: data.reg.State}
	in := legalReferralInput{actor: actor, requestID: requestID, app: target, referral: referral, question: question, now: now}
	if err := s.typeReferralHistory(ctx, tx, target, actor, requestID, referral.Reference, ActionLegalReferralOpened); err != nil {
		return err
	}
	return s.notifyLegalReferral(ctx, tx, in, ActionLegalReferralOpened)
}

func typeReferralQuestion(reg TypeRegistration, req LegalReferralRequest) (string, error) {
	if reg.State != TypeRegistrationStatePending {
		return "", domain.NewConflict(domain.ReasonTypeStateRefused, pointerState, "type registration is not pending")
	}
	revision, question, err := parseLegalReferralRequest(Application{Revision: reg.Revision}, req)
	if err != nil {
		return "", err
	}
	if revision != reg.Revision {
		return "", ErrStaleRevision
	}
	return question, nil
}

func (s *Service) typeOpinionTarget(ctx context.Context, tx pgx.Tx, actor auth.Principal, referral LegalReferral) (Application, error) {
	data, err := s.loadTypeActionContextByReference(ctx, tx, referral.Registration)
	if err != nil {
		return Application{}, err
	}
	if !s.assignmentMatches(actor, data.partyInfo.Office, data.partyInfo.segment) {
		return Application{}, ErrLegalReferralNotFound
	}
	if data.reg.State != TypeRegistrationStatePending {
		return Application{}, domain.NewConflict(domain.ReasonTypeStateRefused, pointerState, "type registration is not pending")
	}
	return Application{Reference: data.reg.Reference, Revision: data.reg.Revision, State: data.reg.State, Office: data.partyInfo.Office}, nil
}

// Type histories are visible to the owner. Keep the question, opinion and
// evidence in the immutable legal dossier, linked here by reference only.
func (s *Service) typeReferralHistory(ctx context.Context, tx pgx.Tx, target Application, actor auth.Principal, requestID, reference, action string) error {
	return s.writeHistoryMetadata(ctx, tx, historyInput{
		target: target.Reference, revision: target.Revision, action: action, actor: actor.ID, office: target.Office,
		previous: target.State, next: target.State, changed: []string{fieldLegalReferral},
		purpose: purposeDecision, channel: channelStaff, requestID: requestID,
		metadata: map[string]any{fieldLegalReferral: reference},
	})
}
