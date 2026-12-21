package registration

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const (
	districtUnverifiedReason = "district_unverified"
	refusalTargetSupervisor  = "supervisor-transfer-queue"
	reasonPointer            = "/reason"
	addressPointer           = "/address"
	addressUsePointer        = addressPointer + "/use"
	reasonTooLongDetail      = "reason is too long"
)

// AuthorityTransferRequest asks an officer to promote or demote a taxpayer to
// another office and segment. The destination must be verified before a case
// opens.
type AuthorityTransferRequest struct {
	Tin       string
	ToOffice  string
	ToSegment string
	Promote   bool
	Address   party.Address
	Reason    string
}

// districtCheckError is both a validation error (for handlers and callers
// matching *party.ValidationError) and carries the stable district_unverified
// reason in its text.
type districtCheckError struct {
	error
}

// NewDistrictCheckError wraps a validation error with the district reason.
func districtVerificationError(pointer, detail string) error {
	return &districtCheckError{
		validationError(issueList{{
			Pointer: pointer, Reason: districtUnverifiedReason, Detail: detail,
		}}),
	}
}

func (e *districtCheckError) Error() string {
	return "district verification failed: " + districtUnverifiedReason
}

func (e *districtCheckError) Unwrap() error { return e.error }

func addressPoint(address party.Address) (countrypack.Point, bool) {
	if address.GeoPoint == nil {
		return countrypack.Point{}, false
	}
	return countrypack.Point{
		Latitude:  address.GeoPoint.Latitude,
		Longitude: address.GeoPoint.Longitude,
	}, true
}

// verifyDistrictDestination confirms that address belongs to toOffice either
// through the pack district polygon or through the business register (the
// existing simulated company-record confirmation). Both confirmation paths
// produce the same verified destination state.
func (s *Service) verifyDistrictDestination(ctx context.Context, actor auth.Principal, requestID string,
	info partyRecord, profile party.Profile, address party.Address, toOffice string) (bool, error) {
	if !s.hasOffice(toOffice) {
		return false, districtVerificationError(addressPointer, "destination office is not configured in the pack")
	}
	confirmed := false
	if info.Kind == organisationKind {
		if err := s.verifyCompanyRecord(ctx, actor, requestID, info, profile); err == nil {
			confirmed = true
		}
	}
	district, hasPolygon := s.pack.DistrictForOffice(toOffice)
	point, hasPoint := addressPoint(address)
	if hasPoint && hasPolygon && district.Polygon.ContainsPoint(point) {
		return confirmed, nil
	}
	if !hasPoint {
		// Without a coordinate the legacy address-route district check stays
		// authoritative for taxpayer relocations. Organisations additionally
		// keep the business-register (company record) alternative.
		if info.Kind == organisationKind && !confirmed {
			return false, districtVerificationError(addressPointer, "business register did not confirm the organisation")
		}
		return confirmed, nil
	}
	if confirmed {
		return true, nil
	}
	return false, districtVerificationError("/address/geo_point",
		"destination lies outside the district polygon and the business register did not confirm it")
}

// RequestAuthorityTransfer opens a pending transfer for an officer-driven
// promotion or demotion only when the destination has been verified by
// polygon or business register confirmation. The current office is unchanged.
func (s *Service) RequestAuthorityTransfer(ctx context.Context, actor auth.Principal, requestID string,
	req AuthorityTransferRequest) (TransferCase, error) {
	now := s.clock.Now().UTC()
	return s.runTransfer(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TransferCase, error) {
		info, taxpayer, profile, err := s.loadTransferContext(ctx, tx, req.Tin)
		if err != nil {
			return TransferCase{}, err
		}
		if err := s.authorizeSegmentOfficer(actor, info); err != nil {
			return TransferCase{}, refuse(refusalTargetLookup, info.Office, err)
		}
		if err := s.validateAuthorityTransfer(req); err != nil {
			return TransferCase{}, refuse(refusalTargetLookup, info.Office, err)
		}
		if issues := party.ValidateAddress(req.Address, s.pack); len(issues) > 0 {
			return TransferCase{}, refuse(refusalTargetLookup, info.Office,
				validationError(remapAddressIssues(issues)))
		}
		companyChecked, err := s.verifyDistrictDestination(ctx, actor, requestID, info, profile, req.Address, req.ToOffice)
		if err != nil {
			return TransferCase{}, refuse(refusalTargetLookup, info.Office, err)
		}
		trigger := TransferTriggerStrategicSectorDemotion
		if req.Promote {
			trigger = TransferTriggerStrategicSectorPromotion
		}
		return s.openTransferCaseTx(ctx, tx, actor, requestID, transferOpen{
			taxpayer: taxpayer, party: info, fromOffice: info.Office, toOffice: req.ToOffice,
			fromSegment: currentSegment(ctx, tx, info.Reference), toSegment: req.ToSegment,
			trigger: trigger, state: TransferStatePending, districtChecked: true,
			companyChecked: companyChecked,
			country:        stringValue(req.Address.Country), region: stringValue(req.Address.Region),
			reason: req.Reason,
		}, now)
	})
}

func (s *Service) validateAuthorityTransfer(req AuthorityTransferRequest) error {
	if strings.TrimSpace(req.ToSegment) == "" ||
		len(req.ToSegment) > transferSegmentMaxLength ||
		strings.ContainsAny(req.ToSegment, " \t\n") {
		return validationError(issueList{{
			Pointer: "/segment", Reason: reasonInvalidFormat, Detail: "segment must be a nonempty code",
		}})
	}
	if !s.hasOffice(strings.TrimSpace(req.ToOffice)) {
		return validationError(issueList{{
			Pointer: "/office", Reason: reasonUnknownCode, Detail: "office is not configured in the pack",
		}})
	}
	if len(req.Reason) > transferReasonMaxLength {
		return validationError(issueList{{Pointer: reasonPointer, Reason: reasonTooLong, Detail: reasonTooLongDetail}})
	}
	if req.Address.Use == nil || strings.TrimSpace(*req.Address.Use) != addressPhysicalUse {
		return validationError(issueList{{
			Pointer: addressUsePointer, Reason: reasonMissing, Detail: "relocation requires a physical address",
		}})
	}
	return nil
}

// SupervisorTransferQueue returns the pending transfer cases whose losing
// office is the supervisor's own office. It uses the same own-office queue and
// audit-read convention as the other supervisor-visible queues.
func (s *Service) SupervisorTransferQueue(ctx context.Context, actor auth.Principal,
	requestID string) ([]TransferCase, error) {
	if s.store == nil {
		return nil, fmt.Errorf("supervisor transfer queue: store unavailable")
	}
	if actor.ID == "" || !actor.HasRole(auth.RoleSupervisor) || !s.validStaffOffice(actor) {
		err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return s.recordReadDenied(ctx, tx, actor, auditReadInput{office: refusalOffice(actor), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetSupervisor, reason: refusalReasonForbidden})
		})
		if err != nil {
			return nil, err
		}
		return nil, domain.ErrForbidden
	}
	var out []TransferCase
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		cases, listErr := listPendingTransferCasesByFromOffice(ctx, tx, string(actor.Office))
		if listErr != nil {
			return listErr
		}
		if err := s.recordRead(ctx, tx, actor, auditReadInput{office: string(actor.Office), requestID: requestID, purpose: audit.PurposeReadSearch, targetKind: refusalTargetSupervisor, target: refusalTargetSupervisor, reason: "supervisor_transfer_queue_read"}); err != nil {
			return err
		}
		out = cases
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// verifyPromotionDestination verifies the configured large-taxpayer office for
// an automatic sector transfer using the polygon when a coordinate exists, or
// the business register (company record) otherwise.
func (s *Service) verifyPromotionDestination(ctx context.Context, actor auth.Principal, requestID string,
	info partyRecord, profile party.Profile, toOffice string) error {
	address, ok := physicalAddress(profile)
	if !ok {
		if info.Kind == organisationKind {
			if err := s.verifyCompanyRecord(ctx, actor, requestID, info, profile); err != nil {
				return districtVerificationError(addressPointer, "business register did not confirm the organisation")
			}
		}
		return nil
	}
	_, err := s.verifyDistrictDestination(ctx, actor, requestID, info, profile, address, toOffice)
	return err
}

func physicalAddress(profile party.Profile) (party.Address, bool) {
	for _, address := range profile.Addresses {
		if address.Use != nil && *address.Use == addressPhysicalUse {
			return address, true
		}
	}
	return party.Address{}, false
}
