package registration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
)

func (s *Service) profileSegmentTransfer(ctx context.Context, tx pgx.Tx, in segmentationPersistInput, d countrypack.SegmentationDecision) error {
	boundary, err := assignedBoundary(ctx, tx, in.partyRef)
	if err != nil {
		return err
	}
	target := s.pack.TransferTarget(boundary, d, false)
	if target == "" {
		return clearSegmentRecommendation(ctx, tx, in.taxpayer)
	}
	r := segmentRecommendation{Taxpayer: in.taxpayer, Boundary: boundary, Target: target, Size: d.Size, Source: "profile:" + in.application}
	// Give the approved sector request precedence over a simultaneous size change.
	requests, err := outbound.ListByAmendment(ctx, tx, in.application)
	if err != nil {
		return err
	}
	for _, req := range requests {
		if req.Kind == outbound.KindSectorTransfer {
			return clearSegmentRecommendation(ctx, tx, in.taxpayer)
		}
	}
	if err := saveSegmentRecommendation(ctx, tx, r); err != nil {
		return err
	}
	return s.deliverSegmentTransfer(ctx, tx, ScheduledServicePrincipal(), in.requestID, r, in.now)
}

func (s *Service) annualSegmentTransfer(ctx context.Context, tx pgx.Tx, c annualCandidate, record SegmentationRecord, review countrypack.AnnualReview, year int) error {
	// Catch-up may have crossed the cooling boundary in an earlier year.
	cooled := review.YearsBelow >= review.HysteresisYears
	target := s.pack.TransferTarget(c.Boundary, record.SegmentationDecision, cooled)
	if target == "" {
		return clearSegmentRecommendation(ctx, tx, c.Taxpayer)
	}
	return saveSegmentRecommendation(ctx, tx, segmentRecommendation{Taxpayer: c.Taxpayer, Boundary: c.Boundary, Target: target, Size: record.Size, Source: fmt.Sprintf("annual:%s:%d", c.Taxpayer, year)})
}

func deferredTransfer(err error) bool {
	var check *districtCheckError
	return errors.Is(err, ErrReservationConflict) || errors.As(err, &check)
}

func (s *Service) deliverSegmentTransfers(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string,
	now time.Time, result *DueWorkResult) error {
	if err := s.processPromotionRequestsTx(ctx, tx, actor, requestID, now, result); err != nil {
		return err
	}
	pending, err := pendingSegmentRecommendations(ctx, tx)
	if err != nil {
		return err
	}
	for _, r := range pending {
		if err := s.deliverSegmentTransfer(ctx, tx, actor, requestID, r, now); err != nil {
			return err
		}
	}
	return nil
}

// processPromotionRequestsTx is the daily run's consumer of queued automatic
// strategic-sector promotion requests. Each unconsumed request opens one
// pending case in the current home office, routed to the configured
// large-taxpayer office and segment; the home office is never changed. A
// consumed request has a case carrying its source key and is not listed again,
// so repeated runs and duplicate deliveries converge on one case. A
// reservation conflict or an unconfirmed destination leaves the request queued
// for a later run. The sector request takes precedence over a size
// recommendation for the same taxpayer, which is cleared.
func (s *Service) processPromotionRequestsTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, now time.Time, result *DueWorkResult) error {
	requests, err := pendingSectorPromotions(ctx, tx)
	if err != nil {
		return err
	}
	for _, req := range requests {
		c, err := s.openPromotionTransferTx(ctx, tx, actor, requestID, req, now)
		switch {
		case err == nil:
			result.Order = append(result.Order, DailyWorkStep{
				Stage: stageOpenPromotionTransfers, Kind: c.TriggerSource,
				Target: c.Taxpayer, Reference: c.Reference,
			})
		case !deferredTransfer(err):
			return err
		}
		if err := clearSegmentRecommendation(ctx, tx, req.Taxpayer); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) deliverSegmentTransfer(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, r segmentRecommendation, now time.Time) error {
	taxpayer, info, err := loadPromotionTarget(ctx, tx, outbound.Request{Taxpayer: r.Taxpayer})
	if err != nil {
		return err
	}
	boundary, err := assignedBoundary(ctx, tx, info.Reference)
	if err != nil {
		return err
	}
	if boundary != r.Boundary {
		return clearSegmentRecommendation(ctx, tx, r.Taxpayer)
	}
	holder, err := taxpayerReservationHolder(ctx, tx, r.Taxpayer)
	if err != nil || holder != "" {
		return err
	}
	_, err = s.openVerifiedSegmentTransfer(ctx, tx, actor, requestID, transferOpen{
		taxpayer: taxpayer, party: info, fromOffice: info.Office,
		fromSegment: boundary, toSegment: r.Target, trigger: purposeSegmentation, state: TransferStatePending,
		sourceKey: r.Source, reason: purposeSegmentation,
	}, r.Size, now)
	if deferredTransfer(err) {
		return nil
	}
	if err != nil {
		return err
	}
	return clearSegmentRecommendation(ctx, tx, r.Taxpayer)
}

func (s *Service) openVerifiedSegmentTransfer(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, open transferOpen, size string, now time.Time) (TransferCase, error) {
	info := open.party
	profile, found, err := loadPartyProfile(ctx, tx, info.Reference, info.Revision)
	if err != nil {
		return TransferCase{}, err
	}
	if !found {
		return TransferCase{}, fmt.Errorf("missing transfer profile revision %d", info.Revision)
	}
	if open.toOffice == "" {
		facts := profile.RoutingFacts(s.pack, info.Kind)
		facts.DeclaredSize = size
		open.toOffice = s.pack.RouteApplication(facts, "").Office
	}
	confirmed, err := s.verifyPromotionDestination(ctx, actor, requestID, info, profile, open.toOffice)
	if err != nil {
		return TransferCase{}, err
	}
	open.districtChecked = true
	open.companyChecked = confirmed
	return s.openTransferCaseTx(ctx, tx, actor, requestID, open, now)
}
