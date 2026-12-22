package registration

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/outbound"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	transferHomeCountry      = "HOME"
	transferHomeSouthRegion  = "SOUTH"
	transferReasonMaxLength  = 500
	transferSegmentMaxLength = 40
)

// PromotionProcessingResult reports automatic strategic-sector promotion
// requests consumed into pending transfer cases.
type PromotionProcessingResult struct {
	Opened  []TransferCase `json:"opened"`
	Skipped int            `json:"skipped"`
}

// TransferCaseView is the scoped read of a taxpayer's transfer cases.
type TransferCaseView struct {
	Taxpayer          TaxpayerSummary `json:"taxpayer"`
	HomeOffice        string          `json:"home_office"`
	ReservationHolder string          `json:"reservation_holder,omitempty"`
	Cases             []TransferCase  `json:"cases"`
}

type transferOpen struct {
	taxpayer        TaxpayerSummary
	party           partyRecord
	fromOffice      string
	toOffice        string
	fromSegment     string
	toSegment       string
	trigger         string
	state           string
	districtChecked bool
	companyChecked  bool
	sourceKey       string
	country         string
	region          string
	address         *party.Address
	reason          string
}

func transferCaseReference() string {
	return "transfer-" + strings.ToLower(rand.Text())
}

func (s *Service) runTransfer(ctx context.Context, actor auth.Principal, requestID string,
	fn func(context.Context, pgx.Tx) (TransferCase, error)) (TransferCase, error) {
	purpose := purposeTransfer
	if actor.ID != "" {
		ctx = auth.WithPrincipal(ctx, actor)
	}
	var out TransferCase
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		c, err := fn(ctx, tx)
		if err != nil {
			return s.recordTransferRefusal(ctx, tx, actor, requestID, purpose, err, &outcomeErr)
		}
		out = c
		return nil
	})
	if err != nil {
		return TransferCase{}, err
	}
	if outcomeErr != nil {
		return TransferCase{}, outcomeErr
	}
	return out, nil
}

// recordTransferRefusal audits a refusal and stores its cause in outcomeErr, or
// returns non-refusal errors directly. A nil return commits the transaction.
func (s *Service) recordTransferRefusal(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, purpose string, err error, outcomeErr *error,
) error {
	var ref refusal
	if !errors.As(err, &ref) {
		return err
	}
	if errors.Is(ref.cause, ErrTransferState) || errors.Is(ref.cause, ErrTransferBlocked) {
		*outcomeErr = ref.cause
		return s.audit.Refusal(ctx, tx, actor.ID, ref.office, requestID, ref.target, refusalReason(ref.cause))
	}
	if !ref.skipAudit {
		office := ref.office
		if office == "" {
			office = refusalOffice(actor)
		}
		if auditErr := s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: purpose, target: ref.target, reason: refusalReason(ref.cause)}); auditErr != nil {
			return auditErr
		}
	}
	*outcomeErr = ref.cause
	return nil
}

func (s *Service) loadTransferContext(ctx context.Context, tx pgx.Tx, tin string) (partyRecord, TaxpayerSummary, party.Profile, error) {
	if !s.pack.TINRule().ValidTIN(tin) {
		return partyRecord{}, TaxpayerSummary{}, party.Profile{},
			refuse(tinPointer, "", validationError(issueList{{
				Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN,
			}}))
	}
	info, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return partyRecord{}, TaxpayerSummary{}, party.Profile{}, err
	}
	if !found {
		return partyRecord{}, TaxpayerSummary{}, party.Profile{}, refuse(refusalTargetLookup, "", domain.ErrNotFound)
	}
	if taxpayer.Status != TaxpayerStatusActive {
		return partyRecord{}, TaxpayerSummary{}, party.Profile{},
			refuse(refusalTargetLookup, info.Office, domain.NewError(domain.CodeConflict, "taxpayer is not active"))
	}
	profile, ok, err := loadPartyProfile(ctx, tx, info.Reference, info.Revision)
	if err != nil {
		return partyRecord{}, TaxpayerSummary{}, party.Profile{}, err
	}
	if !ok {
		return partyRecord{}, TaxpayerSummary{}, party.Profile{}, fmt.Errorf("party profile missing for %s revision %d", info.Reference, info.Revision)
	}
	return info, taxpayer, profile, nil
}

func (s *Service) authorizeRelocation(actor auth.Principal, info partyRecord) error {
	if info.Owner != "" && actor.ID == domain.PrincipalID(info.Owner) {
		return nil
	}
	if actor.HasRole(auth.RoleMaker) {
		if s.assignmentMatches(actor, info.Office, info.segment) {
			return nil
		}
		return domain.ErrNotFound
	}
	if actor.HasRole(auth.RoleApplicant) {
		return domain.ErrNotFound
	}
	return domain.ErrForbidden
}

func (s *Service) authorizeSegmentOfficer(actor auth.Principal, info partyRecord) error {
	if actor.ID == "" || !actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker) || !s.validStaffOffice(actor) {
		return domain.ErrForbidden
	}
	if !s.assignmentMatches(actor, info.Office, info.segment) {
		return domain.ErrNotFound
	}
	return nil
}

// RequestRelocation verifies a proposed physical address against the pack
// district and, for an organisation, the simulated company record, then opens
// one pending transfer case in the current home office with the proposed
// destination attached. The home office is never changed.
func (s *Service) RequestRelocation(ctx context.Context, actor auth.Principal, requestID, tin string,
	req RelocationRequest) (TransferCase, error) {
	now := s.clock.Now().UTC()
	return s.runTransfer(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TransferCase, error) {
		info, taxpayer, profile, err := s.loadTransferContext(ctx, tx, tin)
		if err != nil {
			return TransferCase{}, err
		}
		if err := s.authorizeRelocation(actor, info); err != nil {
			return TransferCase{}, refuse(refusalTargetLookup, info.Office, err)
		}
		toOffice, companyChecked, err := s.verifyRelocation(ctx, actor, requestID, info, profile, req)
		if err != nil {
			return TransferCase{}, err
		}
		return s.openTransferCaseTx(ctx, tx, actor, requestID, transferOpen{
			taxpayer: taxpayer, party: info, fromOffice: info.Office, toOffice: toOffice,
			fromSegment: currentSegment(ctx, tx, info.Reference), trigger: TransferTriggerRelocation,
			state: TransferStatePending, districtChecked: true,
			companyChecked: companyChecked, address: &req.Address,
			country: stringValue(req.Address.Country), region: stringValue(req.Address.Region),
			reason: req.Reason,
		}, now)
	})
}

func (s *Service) verifyRelocation(ctx context.Context, actor auth.Principal, requestID string,
	info partyRecord, profile party.Profile, req RelocationRequest) (string, bool, error) {
	if err := validateRelocationRequest(req); err != nil {
		return "", false, refuse(refusalTargetLookup, info.Office, err)
	}
	if issues := party.ValidateAddress(req.Address, s.pack); len(issues) > 0 {
		return "", false, refuse(refusalTargetLookup, info.Office, validationError(remapAddressIssues(issues)))
	}
	toOffice := s.districtOffice(req.Address)
	if !s.hasOffice(toOffice) {
		return "", false, refuse(refusalTargetLookup, info.Office,
			districtVerificationError("/address", "destination office is not configured in the pack"))
	}
	companyChecked, err := s.verifyDistrictDestination(ctx, actor, requestID, info, profile, req.Address, toOffice)
	if err != nil {
		return "", false, refuse(refusalTargetLookup, info.Office, err)
	}
	if toOffice == info.Office {
		return "", false, refuse(refusalTargetLookup, info.Office, validationError(issueList{{
			Pointer: addressPointer, Reason: reasonNotAllowed, Detail: "The destination is in the current office. Submit an ordinary address amendment.",
		}}))
	}
	return toOffice, companyChecked, nil
}

func validateRelocationRequest(req RelocationRequest) error {
	if req.Address.Use == nil || strings.TrimSpace(*req.Address.Use) == "" {
		issues := issueList{{Pointer: addressUsePointer, Reason: reasonMissing, Detail: "address use is required"}}
		return validationError(issues)
	}
	if *req.Address.Use != addressPhysicalUse {
		issues := issueList{{Pointer: addressUsePointer, Reason: reasonNotAllowed, Detail: "relocation requires a physical address"}}
		return validationError(issues)
	}
	return validateTransferReason(req.Reason)
}

func validateTransferReason(reason string) error {
	if strings.TrimSpace(reason) == "" {
		return validationError(issueList{{Pointer: reasonPointer, Reason: reasonMissing, Detail: "A transfer reason is required."}})
	}
	if len(reason) > transferReasonMaxLength {
		issues := issueList{{Pointer: reasonPointer, Reason: reasonTooLong, Detail: reasonTooLongDetail}}
		return validationError(issues)
	}
	return nil
}

func remapAddressIssues(issues []party.FieldIssue) issueList {
	out := make(issueList, 0, len(issues))
	prefix := "/profile/addresses/0"
	for _, issue := range issues {
		issue.Pointer = "/address" + strings.TrimPrefix(issue.Pointer, prefix)
		out = append(out, issue)
	}
	return out
}

func (s *Service) districtOffice(address party.Address) string {
	if point, ok := addressPoint(address); ok {
		if district, found := s.pack.DistrictForPoint(point); found {
			return district.Office
		}
	}
	country := stringValue(address.Country)
	region := stringValue(address.Region)
	if country == transferHomeCountry && region == transferHomeSouthRegion {
		return s.pack.Routing.HomeSouth
	}
	return s.pack.Routing.Default
}

func (s *Service) verifyCompanyRecord(ctx context.Context, actor auth.Principal, requestID string,
	info partyRecord, profile party.Profile) error {
	proof := ""
	if profile.Evidence != nil {
		proof = stringValue(profile.Evidence.Reference)
	}
	var fields map[string]string
	if strings.TrimSpace(proof) != "" {
		fields = map[string]string{
			"incorporation_country": stringValue(profile.IncorporationCountry),
			"company_number":        stringValue(profile.CompanyNumber),
			"registered_name":       stringValue(profile.RegisteredName),
			"incorporation_date":    stringValue(profile.IncorporationDate),
		}
	}
	check := verification{
		recipient: company, purpose: "verify organisation", required: true,
		proof: proof, fields: fields,
	}
	reply := s.dispatchCheck(ctx, check, CheckRequest{
		Application: info.Application, Revision: info.Revision, PackVersion: info.PackVersion,
		Actor: actor.ID, Office: info.Office, RequestID: requestID,
	})
	if reply.outcome != passed {
		return &transferVerificationError{Reason: "company_" + reply.reason}
	}
	return nil
}

// ChangeSegment records an officer-initiated segment change by opening one
// pending transfer case with the target segment and destination office.
func (s *Service) ChangeSegment(ctx context.Context, actor auth.Principal, requestID, tin string,
	req SegmentChangeRequest) (TransferCase, error) {
	now := s.clock.Now().UTC()
	return s.runTransfer(ctx, actor, requestID, func(ctx context.Context, tx pgx.Tx) (TransferCase, error) {
		info, taxpayer, _, err := s.loadTransferContext(ctx, tx, tin)
		if err != nil {
			return TransferCase{}, err
		}
		if err := s.authorizeSegmentOfficer(actor, info); err != nil {
			return TransferCase{}, refuse(refusalTargetLookup, info.Office, err)
		}
		segment := strings.TrimSpace(req.Segment)
		if segment == "" || len(segment) > transferSegmentMaxLength || strings.ContainsAny(segment, " \t\n") {
			issues := issueList{{Pointer: "/segment", Reason: reasonInvalidFormat, Detail: "segment must be a nonempty code"}}
			return TransferCase{}, refuse(refusalTargetLookup, info.Office, validationError(issues))
		}
		if err := validateTransferReason(req.Reason); err != nil {
			return TransferCase{}, refuse(refusalTargetLookup, info.Office, err)
		}
		toOffice, err := s.segmentOffice(info, segment, req.Office)
		if err != nil {
			return TransferCase{}, refuse(refusalTargetLookup, info.Office, err)
		}
		fromSegment := currentSegment(ctx, tx, info.Reference)
		if segment == fromSegment {
			return TransferCase{}, refuse(refusalTargetLookup, info.Office,
				domain.NewError(domain.CodeConflict, "segment is unchanged"))
		}
		return s.openTransferCaseTx(ctx, tx, actor, requestID, transferOpen{
			taxpayer: taxpayer, party: info, fromOffice: info.Office, toOffice: toOffice,
			fromSegment: fromSegment, toSegment: segment, trigger: TransferTriggerOfficerSegmentChange,
			state: TransferStatePending, reason: req.Reason,
		}, now)
	})
}

func (s *Service) segmentOffice(info partyRecord, segment, requested string) (string, error) {
	office := strings.TrimSpace(requested)
	if office == "" && segment == s.pack.LargeTaxpayerSegmentCode() {
		office = s.pack.LargeTaxpayerOfficeCode()
	}
	if office == "" {
		office = info.Office
	}
	if !s.hasOffice(office) {
		issues := issueList{{Pointer: "/office", Reason: reasonUnknownCode, Detail: "office is not configured in the pack"}}
		return "", validationError(issues)
	}
	return office, nil
}

func currentSegment(ctx context.Context, db store.DBTX, partyRef string) string {
	current, found, err := loadCurrentSegmentation(ctx, db, partyRef)
	if err != nil || !found {
		return ""
	}
	return current.ServiceGroup
}

func (s *Service) openTransferCaseTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string,
	open transferOpen, now time.Time) (TransferCase, error) {
	if open.sourceKey != "" {
		existing, found, err := loadTransferCaseBySourceKey(ctx, tx, open.sourceKey)
		if err != nil {
			return TransferCase{}, err
		}
		if found {
			return existing, nil
		}
	}
	locked, err := lockTaxpayer(ctx, tx, open.taxpayer.Reference)
	if err != nil {
		return TransferCase{}, err
	}
	if !locked {
		return TransferCase{}, refuse(refusalTargetLookup, open.fromOffice, domain.ErrNotFound)
	}

	c := TransferCase{
		Reference: transferCaseReference(), Taxpayer: open.taxpayer.Reference, Party: open.party.Reference,
		FromOffice: open.fromOffice, ToOffice: open.toOffice, FromSegment: open.fromSegment,
		ToSegment: open.toSegment, TriggerSource: open.trigger, State: open.state,
		DistrictVerified: open.districtChecked, CompanyVerified: open.companyChecked,
		SourceKey: open.sourceKey, DestinationCountry: open.country,
		DestinationRegion: open.region, destinationAddress: open.address, Reason: open.reason,
		RequestedBy: string(actor.ID), EvidenceReferences: []string{}, Revision: 1,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := Reserve(ctx, tx, Reservation{
		Taxpayer: c.Taxpayer, HolderKind: ReservationHolderTransfer, HolderID: c.Reference,
	}, now); err != nil {
		if errors.Is(err, ErrReservationConflict) {
			return TransferCase{}, refuse(transferTarget, c.FromOffice, err)
		}
		return TransferCase{}, fmt.Errorf("reserve taxpayer for transfer: %w", err)
	}
	if err := insertTransferCase(ctx, tx, c); err != nil {
		return TransferCase{}, err
	}
	action := ActionTransferCaseOpened
	changed := []string{fieldState, fieldToOffice, "trigger_source", fieldReservation}
	if open.trigger == TransferTriggerOfficerSegmentChange {
		action = ActionTransferSegmentChanged
		changed = append(changed, "from_segment", "to_segment")
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: c.Reference, revision: c.Revision, action: action, actor: actor.ID, office: c.FromOffice, previous: "unassigned", next: c.State, changed: changed, reason: open.reason, purpose: purposeTransfer, channel: channelForActor(actor), requestID: requestID}); err != nil {
		return TransferCase{}, err
	}
	return c, nil
}

// ProcessPromotionRequests consumes queued automatic strategic-sector promotion
// requests. Repeated delivery of the same deterministic request is idempotent:
// exactly one pending case opens, routed to the configured large-taxpayer
// office and segment while the current home office stays unchanged.
func (s *Service) ProcessPromotionRequests(ctx context.Context, actor auth.Principal, requestID string) (PromotionProcessingResult, error) {
	requests, err := outbound.ListByKind(ctx, s.store, outbound.KindSectorTransfer)
	if err != nil {
		return PromotionProcessingResult{}, err
	}
	result := PromotionProcessingResult{Opened: make([]TransferCase, 0)}
	for _, req := range requests {
		c, opened, err := s.consumePromotionRequest(ctx, actor, requestID, req)
		if err != nil {
			if errors.Is(err, ErrTaxpayerReserved) {
				result.Skipped++
				continue
			}
			return PromotionProcessingResult{}, err
		}
		if !opened {
			result.Skipped++
			continue
		}
		result.Opened = append(result.Opened, c)
	}
	return result, nil
}

func (s *Service) consumePromotionRequest(ctx context.Context, actor auth.Principal, requestID string,
	req outbound.Request) (TransferCase, bool, error) {
	now := s.clock.Now().UTC()
	ctx = audit.WithOrigin(auth.WithPrincipal(ctx, actor), "promotion_requests")
	opened := false
	var out TransferCase
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if req.Taxpayer != "" {
			if _, err := lockTaxpayer(ctx, tx, req.Taxpayer); err != nil {
				return err
			}
		}
		existing, found, err := loadTransferCaseBySourceKey(ctx, tx, req.Key)
		if err != nil {
			return err
		}
		if found {
			out = existing
			return nil
		}
		c, err := s.openPromotionTransferTx(ctx, tx, actor, requestID, req, now)
		if err != nil {
			return err
		}
		out = c
		opened = true
		return nil
	})
	if err != nil {
		return TransferCase{}, false, err
	}
	return out, opened, nil
}

func (s *Service) openPromotionTransferTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, req outbound.Request, now time.Time,
) (TransferCase, error) {
	taxpayer, info, err := loadPromotionTarget(ctx, tx, req)
	if err != nil {
		return TransferCase{}, err
	}
	toOffice, toSegment, err := s.promotionTarget(req)
	if err != nil {
		return TransferCase{}, err
	}
	boundary, err := assignedBoundary(ctx, tx, info.Reference)
	if err != nil {
		return TransferCase{}, err
	}
	return s.openVerifiedSegmentTransfer(ctx, tx, actor, requestID, transferOpen{
		taxpayer: taxpayer, party: info, fromOffice: info.Office, toOffice: toOffice,
		fromSegment: boundary, toSegment: toSegment,
		trigger: TransferTriggerStrategicSectorPromotion, state: TransferStatePending,
		sourceKey: req.Key, reason: TransferTriggerStrategicSectorPromotion,
	}, "", now)
}

func loadPromotionTarget(ctx context.Context, tx pgx.Tx, req outbound.Request) (TaxpayerSummary, partyRecord, error) {
	var (
		taxpayer TaxpayerSummary
		found    bool
		err      error
	)
	if req.Taxpayer != "" {
		taxpayer, found, err = loadTaxpayerByReference(ctx, tx, req.Taxpayer)
	} else {
		taxpayer, found, err = loadTaxpayerByParty(ctx, tx, req.Party)
	}
	if err != nil {
		return TaxpayerSummary{}, partyRecord{}, err
	}
	if !found {
		return TaxpayerSummary{}, partyRecord{}, fmt.Errorf("promotion taxpayer %q not found", req.Taxpayer)
	}
	info, found, err := loadPartyByReference(ctx, tx, taxpayer.Party, false)
	if err != nil {
		return TaxpayerSummary{}, partyRecord{}, err
	}
	if !found {
		return TaxpayerSummary{}, partyRecord{}, fmt.Errorf("promotion party %q not found", taxpayer.Party)
	}
	return taxpayer, info, nil
}

func (s *Service) promotionTarget(req outbound.Request) (string, string, error) {
	toOffice := s.pack.LargeTaxpayerOfficeCode()
	if !s.hasOffice(toOffice) {
		return "", "", fmt.Errorf("large taxpayer office is not configured for request %q", req.Key)
	}
	return toOffice, s.pack.LargeTaxpayerSegmentCode(), nil
}

// ListTransferCases returns the pending cases for one taxpayer to scoped
// owner or staff and reports any reservation holder.
func (s *Service) ListTransferCases(ctx context.Context, actor auth.Principal, tin string) (TransferCaseView, error) {
	if !s.pack.TINRule().ValidTIN(tin) {
		return TransferCaseView{}, validationError(issueList{{
			Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN,
		}})
	}
	info, taxpayer, found, err := loadPartyByTIN(ctx, s.store, tin)
	if err != nil {
		return TransferCaseView{}, err
	}
	if !found {
		return TransferCaseView{}, domain.ErrNotFound
	}
	if err := s.authorizeTransferRead(ctx, s.store, actor, info); err != nil {
		return TransferCaseView{}, err
	}
	holder, err := taxpayerReservationHolder(ctx, s.store, taxpayer.Reference)
	if err != nil {
		return TransferCaseView{}, err
	}
	cases, err := listTransferCases(ctx, s.store, taxpayer.Reference)
	if err != nil {
		return TransferCaseView{}, err
	}
	return TransferCaseView{Taxpayer: taxpayer, HomeOffice: info.Office, ReservationHolder: holder, Cases: cases}, nil
}

func (s *Service) authorizeTransferRead(ctx context.Context, db store.DBTX, actor auth.Principal, info partyRecord) error {
	if info.Owner != "" && actor.ID == domain.PrincipalID(info.Owner) {
		return nil
	}
	if !actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor) {
		return domain.ErrForbidden
	}
	if s.assignmentMatches(actor, info.Office, info.segment) {
		return nil
	}
	return s.authorizeTransferredTransferRead(ctx, db, actor, info)
}

func (s *Service) authorizeTransferredTransferRead(ctx context.Context, db store.DBTX, actor auth.Principal,
	info partyRecord) error {
	if s.assignmentMatches(actor, string(actor.Office), info.segment) {
		taxpayer, found, err := loadTaxpayerByParty(ctx, db, info.Reference)
		if err != nil {
			return err
		}
		if found {
			ok, accessErr := hasTransferredDossierAccess(ctx, db, taxpayer.Reference, string(actor.Office))
			if accessErr != nil {
				return accessErr
			}
			if ok {
				return nil
			}
		}
	}
	return domain.ErrNotFound
}

// ListAllTransferCases returns every case in creation order for internal
// inspection and tests.
func (s *Service) ListAllTransferCases(ctx context.Context) ([]TransferCase, error) {
	return listTransferCases(ctx, s.store, "")
}
