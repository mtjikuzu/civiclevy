package registration

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func (s *Service) reviewAnnualSegments(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, day string,
	now time.Time, result *DueWorkResult) error {
	date, err := parseDay(day)
	if err != nil {
		return err
	}
	candidates, err := annualCandidates(ctx, tx, date)
	if err != nil {
		return fmt.Errorf("load annual segmentation candidates: %w", err)
	}
	for _, c := range candidates {
		if err := s.reviewAnnualCandidate(ctx, tx, actor, requestID, c, date.Year(), now); err != nil {
			return err
		}
	}
	return s.deliverSegmentTransfers(ctx, tx, actor, requestID, now, result)
}

func (s *Service) reviewAnnualCandidate(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, c annualCandidate, currentYear int, now time.Time) error {
	previous := countrypack.AnnualReview{Boundary: c.PreviousBoundary, YearsBelow: c.PreviousYears, HysteresisYears: c.PreviousPeriod}
	for year := c.FirstYear; year <= currentYear; year++ {
		record, err := s.annualClassification(ctx, tx, c, year, currentYear)
		if err != nil {
			return err
		}
		review := s.pack.ReviewSegmentation(c.Boundary, record.SegmentationDecision, previous)
		if err := insertAnnualReview(ctx, tx, c.Taxpayer, year, record, review, now); err != nil {
			return fmt.Errorf("record annual segmentation: %w", err)
		}
		if err := s.writeHistory(ctx, tx, historyInput{
			target: c.Party, revision: record.ProfileRevision, action: "annual_segmentation", actor: actor.ID, office: c.Office,
			previous: c.Boundary, next: assignmentBoundary(record.SegmentationDecision),
			changed: []string{"annual_segmentation"}, reason: record.RuleID, purpose: purposeSegmentation, channel: channelService, requestID: requestID,
			metadata:          map[string]any{"review_year": year, "years_below": review.YearsBelow, "recommend_demotion": review.RecommendDemotion},
			taxpayerReference: c.Taxpayer, effectiveDate: localDay(s.pack, now),
			segment: c.Boundary, previousSegment: c.Boundary,
		}); err != nil {
			return err
		}
		if year == currentYear {
			return s.annualSegmentTransfer(ctx, tx, c, record, review, year)
		}
		previous = review
	}
	return nil
}

// Earlier years use their last immutable classification. The assessment
// table only holds current facts and must never be projected backwards.
func (s *Service) annualClassification(ctx context.Context, tx pgx.Tx, c annualCandidate, year, currentYear int) (SegmentationRecord, error) {
	if year < currentYear {
		return historicalSegmentation(ctx, tx, c.Party, year)
	}
	profile, found, err := loadPartyProfile(ctx, tx, c.Party, c.Revision)
	if err != nil {
		return SegmentationRecord{}, err
	}
	if !found {
		return SegmentationRecord{}, fmt.Errorf("annual segmentation: missing profile revision %d", c.Revision)
	}
	facts := party.SegmentationFacts(c.Kind, profile, false)
	if err := loadSegmentationAssessment(ctx, tx, c.Party, &facts); err != nil {
		return SegmentationRecord{}, err
	}
	return SegmentationRecord{Party: c.Party, ProfileRevision: c.Revision, SegmentationDecision: s.pack.EvaluateSegmentation(facts)}, nil
}
