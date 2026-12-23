package registration

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// evaluateRisk is the single pack-rule evaluation path shared by preview and
// final risk evaluation.
func (s *Service) evaluateRisk(kind string, profile party.Profile, firstImportIntentOn, assessedOn string) countrypack.RiskDecision {
	return party.EvaluateRisk(kind, profile, s.pack, firstImportIntentOn, assessedOn)
}

func (s *Service) previewRisk(ctx context.Context, app Application, now time.Time) (*RiskAssessment, error) {
	today := now.UTC().Format(time.DateOnly)
	first, err := previewFirstImportIntentOn(ctx, s.store, app, today)
	if err != nil {
		return nil, err
	}
	decision := s.evaluateRisk(app.Kind, app.Profile, first, today)
	subject := app.Party
	if subject == "" {
		subject = app.Reference
	}
	revision := 1
	if app.Party != "" && (app.Purpose == party.PurposeConversion || app.Purpose == PurposeProfileAmendment) {
		revision = app.PriorPartyRevision + 1
	}
	return &RiskAssessment{
		Subject:             subject,
		Revision:            revision,
		Application:         app.Reference,
		ApplicationRevision: app.Revision,
		PackVersion:         s.pack.Edition,
		Band:                decision.Outcome,
		RuleID:              decision.RuleID,
		Reasons:             decision.Reasons,
		AssessedAt:          now,
	}, nil
}

func previewFirstImportIntentOn(ctx context.Context, db store.DBTX, app Application, today string) (string, error) {
	if app.Party != "" {
		existing, err := loadFirstImportIntentOn(ctx, db, app.Party)
		if err != nil {
			return "", err
		}
		if existing != "" {
			return existing, nil
		}
	}
	if party.ImportIntentDeclared(app.Profile) {
		return today, nil
	}
	return "", nil
}

type riskPersistInput struct {
	app             Application
	partyRef        string
	profileRevision int
	actor           domain.PrincipalID
	now             time.Time
	requestID       string
}

func (s *Service) persistFinalRisk(ctx context.Context, tx pgx.Tx, in riskPersistInput) (*RiskAssessment, error) {
	app, partyRef, profileRevision := in.app, in.partyRef, in.profileRevision
	actor, now, requestID := in.actor, in.now, in.requestID
	today := now.UTC().Format(time.DateOnly)
	first, err := recordFirstImportIntent(ctx, tx, partyRef, party.ImportIntentDeclared(app.Profile), today)
	if err != nil {
		return nil, err
	}
	decision := s.evaluateRisk(app.Kind, app.Profile, first, today)
	assessment := RiskAssessment{
		Subject:             partyRef,
		Revision:            profileRevision,
		Application:         app.Reference,
		ApplicationRevision: app.Revision,
		PackVersion:         s.pack.Edition,
		Band:                decision.Outcome,
		RuleID:              decision.RuleID,
		Reasons:             decision.Reasons,
		AssessedAt:          now,
	}
	inserted, err := insertRiskAssessment(ctx, tx, assessment)
	if err != nil {
		return nil, err
	}
	if inserted {
		if err := s.writeHistory(ctx, tx, historyInput{target: partyRef, revision: profileRevision, action: ActionRiskAssessed, actor: actor, office: app.Office, previous: "", next: assessment.Band, changed: []string{"risk"}, reason: strings.Join(assessment.Reasons, ","), purpose: "risk_assessment", channel: channelService, requestID: requestID}); err != nil {
			return nil, err
		}
	}
	stored, found, err := loadRiskAssessment(ctx, tx, partyRef, profileRevision)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("risk assessment missing for %s revision %d", partyRef, profileRevision)
	}
	if err := s.ensureReviewDelivery(ctx, tx, app, partyRef, profileRevision, stored, now); err != nil {
		return nil, err
	}
	return &stored, nil
}

func loadProfileRisk(ctx context.Context, db store.DBTX, subject string, revision int) (*RiskAssessment, error) {
	assessment, found, err := loadRiskAssessment(ctx, db, subject, revision)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return &assessment, nil
}

func loadProfileViewDetails(ctx context.Context, db store.DBTX, partyRef string, revision int) (string, *RiskAssessment, *SegmentationRecord, error) {
	risk, err := loadProfileRisk(ctx, db, partyRef, revision)
	if err != nil {
		return "", nil, nil, err
	}
	if risk != nil {
		risk.TrustedTrader, err = loadTrustedTrader(ctx, db, partyRef)
		if err != nil {
			return "", nil, nil, err
		}
	}
	firstImport, err := loadFirstImportIntentOn(ctx, db, partyRef)
	if err != nil {
		return "", nil, nil, err
	}
	var segmentation *SegmentationRecord
	current, found, err := loadCurrentSegmentation(ctx, db, partyRef)
	if err != nil {
		return "", nil, nil, err
	}
	if found {
		segmentation = &current
	}
	return firstImport, risk, segmentation, nil
}
