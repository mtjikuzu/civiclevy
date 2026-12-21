package registration

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

type enquiryTarget struct {
	party          partyRecord
	taxpayer       *TaxpayerSummary
	profile        party.Profile
	pass           *TradingPass
	viaPass        bool
	traderID       string
	customsCode    string
	identifierKind string
}

// TraderEnquiry answers a simulated customs or single-window enquiry for a
// trader identified by TIN (or, for a light trader, by live pass identifier).
// Eligibility is evaluated before any granted field is projected.
func (s *Service) TraderEnquiry(ctx context.Context, actor auth.Principal, requestID, recipient, tin string) (TraderEnquiry, error) {
	if actor.ID == "" {
		return TraderEnquiry{}, s.denyTraderEnquiry(ctx, actor, requestID, refusalReasonForbidden, domain.ErrForbidden)
	}
	recipient = normalizeEnquiryRecipient(recipient)
	if recipient == "" {
		return TraderEnquiry{}, s.denyTraderEnquiry(ctx, actor, requestID, refusalReasonValidationFailed, validationError(issueList{{
			Pointer: "/recipient", Reason: reasonMissing, Detail: "recipient is required",
		}}))
	}
	grant, err := s.enquiryGrant(ctx, actor, requestID, recipient)
	if err != nil {
		return TraderEnquiry{}, err
	}
	return s.answerTraderEnquiry(ctx, actor, requestID, recipient, tin, grant)
}

func (s *Service) enquiryGrant(ctx context.Context, actor auth.Principal, requestID, recipient string) (countrypack.Grant, error) {
	grant, known, err := s.findEnquiryGrant(recipient)
	if err != nil {
		return countrypack.Grant{}, err
	}
	if !known {
		return countrypack.Grant{}, s.denyTraderEnquiry(ctx, actor, requestID, refusalReasonValidationFailed, unknownEnquiryRecipientError())
	}
	return grant, nil
}

type enquiryTxOutcome struct {
	answer  TraderEnquiry
	refusal error
}

func (s *Service) answerTraderEnquiry(ctx context.Context, actor auth.Principal, requestID, recipient, tin string,
	grant countrypack.Grant) (TraderEnquiry, error) {
	var outcome enquiryTxOutcome
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, err := s.enquiryTxAnswer(ctx, tx, actor, requestID, recipient, tin, grant)
		if err != nil {
			return err
		}
		outcome = result
		return nil
	})
	if err != nil {
		return TraderEnquiry{}, err
	}
	if outcome.refusal != nil {
		return TraderEnquiry{}, outcome.refusal
	}
	return outcome.answer, nil
}

func (s *Service) enquiryTxAnswer(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, recipient, tin string,
	grant countrypack.Grant) (enquiryTxOutcome, error) {
	target, err := s.resolveEnquiryTarget(ctx, tx, tin)
	if err != nil {
		return s.refusedEnquiryTx(ctx, tx, actor, refusalOffice(actor), requestID, err)
	}
	office := officeOr(target.party.Office, refusalOffice(actor))
	answer, err := s.enquiryOutcome(ctx, tx, recipient, target, grant)
	if err != nil {
		return s.refusedEnquiryTx(ctx, tx, actor, office, requestID, err)
	}
	if err := s.recordRead(ctx, tx, actor, auditReadInput{office: office, requestID: requestID, purpose: audit.PurposeReadRecipient, targetKind: refusalTargetTraderEnquiry, target: refusalTargetTraderEnquiry, reason: "trader_enquiry_read"}); err != nil {
		return enquiryTxOutcome{}, err
	}
	return enquiryTxOutcome{answer: answer}, nil
}

func (s *Service) refusedEnquiryTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, office, requestID string,
	cause error) (enquiryTxOutcome, error) {
	if !isRefusal(cause) {
		return enquiryTxOutcome{}, cause
	}
	if auditErr := s.recordReadDenied(ctx, tx, actor, auditReadInput{office: office, requestID: requestID, purpose: audit.PurposeReadRecipient, targetKind: refusalTargetTraderEnquiry, reason: refusalReason(cause)}); auditErr != nil {
		return enquiryTxOutcome{}, auditErr
	}
	return enquiryTxOutcome{refusal: cause}, nil
}

func (s *Service) enquiryOutcome(ctx context.Context, tx pgx.Tx, recipient string,
	target enquiryTarget, grant countrypack.Grant) (TraderEnquiry, error) {
	now := s.clock.Now().UTC()
	if reason := enquiryGrantValidity(grant, now); reason != "" {
		return restrictedTraderEnquiry(recipient, target.traderID, reason, grant.Fields)
	}
	return s.enquiryAnswer(ctx, tx, recipient, target, grant, now.Format(time.DateOnly), now)
}

func (s *Service) denyTraderEnquiry(ctx context.Context, actor auth.Principal, requestID, reason string, cause error) error {
	office := officeOr(string(actor.Office), refusalOffice(actor))
	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.recordReadDenied(ctx, tx, actor, auditReadInput{office: office, requestID: requestID, purpose: audit.PurposeReadRecipient, targetKind: refusalTargetTraderEnquiry, reason: reason})
	}); err != nil {
		return err
	}
	return cause
}

func (s *Service) enquiryAnswer(ctx context.Context, tx pgx.Tx, recipient string, target enquiryTarget,
	grant countrypack.Grant, today string, now time.Time) (TraderEnquiry, error) {
	customsActive, err := s.enquiryCustomsActive(ctx, tx, target, today)
	if err != nil {
		return TraderEnquiry{}, err
	}
	reason, err := s.enquiryRestriction(ctx, tx, recipient, target, today, now, customsActive)
	if err != nil {
		return TraderEnquiry{}, err
	}
	if reason != "" {
		return restrictedTraderEnquiry(recipient, target.traderID, reason, grant.Fields)
	}
	flagged, err := enquiryFlagged(ctx, tx, target.party)
	if err != nil {
		return TraderEnquiry{}, err
	}
	return s.buildTraderEnquiry(recipient, target, grant.Fields, flagged, customsActive, now)
}

// EnquireTrader is an alias for TraderEnquiry.
func (s *Service) EnquireTrader(ctx context.Context, actor auth.Principal, requestID, recipient, tin string) (TraderEnquiry, error) {
	return s.TraderEnquiry(ctx, actor, requestID, recipient, tin)
}

func normalizeEnquiryRecipient(recipient string) string {
	trimmed := strings.TrimSpace(recipient)
	if trimmed == EnquiryRecipientSingleWindowAlias {
		return EnquiryRecipientSingleWindow
	}
	return trimmed
}

func unknownEnquiryRecipientError() error {
	return validationError(issueList{{
		Pointer: "/recipient", Reason: "unknown_recipient",
		Detail: "recipient is not recognised for trader enquiries",
	}})
}

func (s *Service) findEnquiryGrant(recipient string) (countrypack.Grant, bool, error) {
	if s.pack == nil {
		return countrypack.Grant{}, false, domain.ErrUnavailable
	}
	now := s.clock.Now().UTC()
	var fallback *countrypack.Grant
	for i := range s.pack.Grants {
		grant := &s.pack.Grants[i]
		if grant.Recipient != recipient || grant.Purpose != enquiryPurpose {
			continue
		}
		if fallback == nil {
			fallback = grant
		}
		if enquiryGrantValidity(*grant, now) == "" {
			return *grant, true, nil
		}
	}
	if fallback != nil {
		return *fallback, true, nil
	}
	return countrypack.Grant{}, false, nil
}

func enquiryGrantValidity(grant countrypack.Grant, at time.Time) string {
	if !grant.Enabled {
		return "disabled"
	}
	from, errFrom := time.Parse(time.DateOnly, grant.ValidFrom)
	until, errUntil := time.Parse(time.DateOnly, grant.ValidUntil)
	switch {
	case errFrom != nil || errUntil != nil || !from.Before(until):
		return "invalid_dates"
	case at.Before(from):
		return "not_yet_valid"
	case !at.Before(until):
		return "expired"
	default:
		return ""
	}
}

func (s *Service) resolveEnquiryTarget(ctx context.Context, tx pgx.Tx, identifier string) (enquiryTarget, error) {
	if strings.TrimSpace(identifier) == "" {
		return enquiryTarget{}, validationError(issueList{{
			Pointer: tinPointer, Reason: reasonMissing, Detail: "trader identifier is required",
		}})
	}
	if s.pack.TINRule().ValidTIN(identifier) {
		return s.resolveTINTarget(ctx, tx, identifier)
	}
	return s.resolvePassTarget(ctx, tx, identifier)
}

func (s *Service) resolveTINTarget(ctx context.Context, tx pgx.Tx, tin string) (enquiryTarget, error) {
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return enquiryTarget{}, err
	}
	if !found {
		return enquiryTarget{}, domain.ErrNotFound
	}
	profile, pass, err := loadEnquiryPartyDetails(ctx, tx, partyInfo)
	if err != nil {
		return enquiryTarget{}, err
	}
	code, err := s.enquiryCustomsCode(ctx, tx, taxpayer.Reference)
	if err != nil {
		return enquiryTarget{}, err
	}
	return enquiryTarget{
		party: partyInfo, taxpayer: &taxpayer, profile: profile, pass: pass,
		traderID: taxpayer.TIN, customsCode: code, identifierKind: enquiryIdentifierTIN,
	}, nil
}

func (s *Service) resolvePassTarget(ctx context.Context, tx pgx.Tx, identifier string) (enquiryTarget, error) {
	pass, found, err := loadPassByIdentifier(ctx, tx, identifier)
	if err != nil {
		return enquiryTarget{}, err
	}
	if !found {
		return enquiryTarget{}, validationError(issueList{{
			Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN,
		}})
	}
	partyInfo, found, err := loadPartyByReference(ctx, tx, pass.Party, false)
	if err != nil {
		return enquiryTarget{}, err
	}
	if !found {
		return enquiryTarget{}, domain.ErrNotFound
	}
	profile, err := loadEnquiryProfile(ctx, tx, partyInfo)
	if err != nil {
		return enquiryTarget{}, err
	}
	taxpayer, hasTaxpayer, err := loadTaxpayerByParty(ctx, tx, partyInfo.Reference)
	if err != nil {
		return enquiryTarget{}, err
	}
	target := enquiryTarget{
		party: partyInfo, profile: profile, pass: &pass, viaPass: true,
		traderID: pass.Identifier, identifierKind: enquiryIdentifierPass,
	}
	if hasTaxpayer {
		target.taxpayer = &taxpayer
		target.traderID = taxpayer.TIN
		target.identifierKind = enquiryIdentifierTIN
		code, err := s.enquiryCustomsCode(ctx, tx, taxpayer.Reference)
		if err != nil {
			return enquiryTarget{}, err
		}
		target.customsCode = code
	}
	return target, nil
}

func (s *Service) enquiryCustomsCode(ctx context.Context, tx pgx.Tx, taxpayer string) (string, error) {
	if !s.pack.CustomsTraderCodesEnabled() {
		return "", nil
	}
	code, err := loadActiveCustomsCode(ctx, tx, taxpayer)
	return code, err
}

func loadEnquiryPartyDetails(ctx context.Context, db pgx.Tx, partyInfo partyRecord) (party.Profile, *TradingPass, error) {
	profile, err := loadEnquiryProfile(ctx, db, partyInfo)
	if err != nil {
		return party.Profile{}, nil, err
	}
	pass, found, err := loadPassByIdentifierOrParty(ctx, db, partyInfo.Reference)
	if err != nil {
		return party.Profile{}, nil, err
	}
	if !found {
		return profile, nil, nil
	}
	return profile, &pass, nil
}

func loadEnquiryProfile(ctx context.Context, db pgx.Tx, partyInfo partyRecord) (party.Profile, error) {
	profile, found, err := loadPartyProfile(ctx, db, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return party.Profile{}, err
	}
	if !found {
		return party.Profile{}, fmt.Errorf("party profile missing for %s", partyInfo.Reference)
	}
	return profile, nil
}

func loadPassByIdentifierOrParty(ctx context.Context, db pgx.Tx, partyRef string) (TradingPass, bool, error) {
	pass, err := loadPass(ctx, db, partyRef)
	if errors.Is(err, pgx.ErrNoRows) {
		return TradingPass{}, false, nil
	}
	if err != nil {
		return TradingPass{}, false, err
	}
	return pass, true, nil
}

func loadPassByIdentifier(ctx context.Context, db storeDBTX, identifier string) (TradingPass, bool, error) {
	pass, err := scanPass(db.QueryRow(ctx, passSelect+` WHERE identifier = $1`, identifier))
	if errors.Is(err, pgx.ErrNoRows) {
		return TradingPass{}, false, nil
	}
	if err != nil {
		return TradingPass{}, false, err
	}
	return pass, true, nil
}

type storeDBTX interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *Service) enquiryCustomsActive(ctx context.Context, tx pgx.Tx, target enquiryTarget, today string) (bool, error) {
	if target.taxpayer == nil {
		return false, nil
	}
	registrations, err := loadDatedMemberships(ctx, tx, target.taxpayer.Reference, today)
	if err != nil {
		return false, err
	}
	for i := range registrations {
		if registrations[i].Type != countrypack.TaxTypeCustomsExcise ||
			registrations[i].State != TypeRegistrationStateActive {
			continue
		}
		if err := hydrateTypeRegistration(ctx, tx, &registrations[i]); err != nil {
			return false, err
		}
		if membershipStateAsOf(registrations[i], today) == TypeRegistrationStateActive {
			return true, nil
		}
	}
	return false, nil
}

func (s *Service) enquiryRestriction(ctx context.Context, tx pgx.Tx, recipient string, target enquiryTarget,
	today string, now time.Time, customsActive bool) (string, error) {
	if reason := enquiryPassRestriction(target.pass, target.viaPass, now); reason != "" {
		return reason, nil
	}
	if target.taxpayer != nil {
		reason, err := enquiryParentRestriction(ctx, tx, *target.taxpayer, today)
		if err != nil || reason != "" {
			return reason, err
		}
	}
	if recipient == EnquiryRecipientCustoms && target.taxpayer != nil && !customsActive {
		return EnquiryReasonMissingCustomsMembership, nil
	}
	return "", nil
}

func enquiryPassRestriction(pass *TradingPass, viaPass bool, now time.Time) string {
	if pass == nil {
		return ""
	}
	if !viaPass && pass.State == passConverted {
		return ""
	}
	switch pass.stateAt(now) {
	case passLive:
		return ""
	case passExpired:
		return EnquiryReasonExpiredPass
	case passRevoked:
		return EnquiryReasonPassRevoked
	case passConverted:
		return EnquiryReasonPassConverted
	case "not_started":
		return EnquiryReasonPassNotStarted
	default:
		return EnquiryReasonPassUnusable
	}
}

func enquiryParentRestriction(ctx context.Context, tx pgx.Tx, taxpayer TaxpayerSummary, today string) (string, error) {
	state := taxpayer.Status
	if state == TaxpayerStatusActive {
		history, err := audit.ReadHistory(ctx, tx, taxpayer.Reference)
		if err != nil {
			return "", err
		}
		state = parentStateAsOf(history, today, taxpayer.Status)
	}
	switch state {
	case TaxpayerStatusActive:
		return "", nil
	case TaxpayerStatusSuspended:
		return EnquiryReasonSuspendedParent, nil
	case TaxpayerStatusDormant:
		return EnquiryReasonDormantParent, nil
	default:
		return EnquiryReasonInactiveParent, nil
	}
}

// enquiryFlagged reads current risk only. Alert acknowledgement state is
// deliberately not consulted: an outstanding or acknowledged alert can never
// clear a review requirement or downgrade the answer.
func enquiryFlagged(ctx context.Context, db pgx.Tx, partyInfo partyRecord) (bool, error) {
	risk, found, err := loadLatestRiskAssessment(ctx, db, partyInfo.Reference)
	if err != nil || !found {
		return false, err
	}
	return risk.IsReview(), nil
}

func loadLatestRiskAssessment(ctx context.Context, db pgx.Tx, subject string) (RiskAssessment, bool, error) {
	assessment, err := scanRiskAssessment(db.QueryRow(ctx,
		riskAssessmentSelect+` WHERE subject = $1 ORDER BY revision DESC, id DESC LIMIT 1`, subject))
	if errors.Is(err, pgx.ErrNoRows) {
		return RiskAssessment{}, false, nil
	}
	if err != nil {
		return RiskAssessment{}, false, fmt.Errorf("load current risk assessment: %w", err)
	}
	return assessment, true, nil
}

func (s *Service) buildTraderEnquiry(recipient string, target enquiryTarget, granted []string,
	flagged, customsActive bool, now time.Time) (TraderEnquiry, error) {
	outcome := enquiryEligibleValue
	review := enquiryStandardValue
	if flagged {
		outcome = enquiryReviewValue
		review = enquiryReviewValue
	}
	values := map[string]string{
		enquiryFieldTraderID:         target.traderID,
		enquiryFieldIdentifierKind:   target.identifierKind,
		enquiryFieldIssuer:           s.enquiryIssuer(),
		enquiryFieldEligibility:      outcome,
		enquiryFieldReviewIndication: review,
		enquiryFieldCustomsTraderID:  target.customsCode,
	}
	if target.pass != nil && target.pass.stateAt(now) == passLive {
		values[enquiryFieldPassEnd] = target.pass.Ends
	}
	if target.taxpayer != nil && customsActive {
		values[enquiryFieldDisplayName] = target.party.DisplayName
		values[enquiryFieldImportRole] = enquiryRole(target.profile.ImportIntent, enquiryImportRole)
		values[enquiryFieldExportRole] = enquiryRole(target.profile.ExportIntent, enquiryExportRole)
	}
	fields, err := enquiryCrosswalk.project(values, granted)
	if err != nil {
		return TraderEnquiry{}, err
	}
	return TraderEnquiry{Recipient: recipient, Outcome: outcome, Fields: fields}, nil
}

func restrictedTraderEnquiry(recipient, traderID, reason string, granted []string) (TraderEnquiry, error) {
	fields, err := enquiryCrosswalk.project(map[string]string{
		enquiryFieldTraderID:    traderID,
		enquiryFieldEligibility: EnquiryOutcomeRestricted,
	}, granted)
	if err != nil {
		return TraderEnquiry{}, err
	}
	return TraderEnquiry{Recipient: recipient, Outcome: EnquiryOutcomeRestricted, Reason: reason, Fields: fields}, nil
}

func (s *Service) enquiryIssuer() string {
	if s.pack == nil || len(s.pack.Jurisdictions) == 0 {
		return ""
	}
	return s.pack.Jurisdictions[0].Code
}

func enquiryRole(declared *bool, role string) string {
	if declared != nil && *declared {
		return role
	}
	return enquiryRoleNone
}
