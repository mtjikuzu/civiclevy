package registration

import (
	"context"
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

// CRS extract outcomes and grant field names.
const (
	ExtractOutcomeAllowed    = "allowed"
	ExtractOutcomeWithheld   = "withheld"
	ExtractPurposeCRS        = "crs extract"
	ExtractFieldCountry      = "tax_residency_country"
	ExtractFieldForeignTIN   = "foreign_tin"
	ExtractFieldCRSClass     = "crs_classification"
	ExtractFieldParentLEI    = "ultimate_parent_lei"
	extractRecipientUnknown  = "unknown_recipient"
	extractFieldNotPermitted = "field_not_permitted"
	pointerRecipient         = "/recipient"
)

// ResidencyPair is one active foreign tax residency with its foreign TIN. A
// field not granted to the recipient is omitted rather than empty.
type ResidencyPair struct {
	Country    string `json:"tax_residency_country,omitempty"`
	ForeignTIN string `json:"foreign_tin,omitempty"`
}

// CRSExtract is the recipient-shaped answer to a Common Reporting Standard
// extract. Only fields granted for the recipient and purpose are populated.
type CRSExtract struct {
	Recipient   string            `json:"recipient"`
	Purpose     string            `json:"purpose"`
	Outcome     string            `json:"outcome"`
	Reason      string            `json:"reason,omitempty"`
	Residencies []ResidencyPair   `json:"residencies,omitempty"`
	Fields      map[string]string `json:"fields,omitempty"`
}

// CRSExtract runs a permitted Common Reporting Standard extract for tin. It
// requires an enabled, in-date grant for the exact recipient and purpose and
// releases only granted fields. Active residencies are the taxpayer's foreign
// residencies covering the current UTC day.
func (s *Service) CRSExtract(ctx context.Context, actor auth.Principal, requestID, recipient, purpose, tin string) (CRSExtract, error) {
	if actor.ID == "" || s.pack == nil {
		return CRSExtract{}, s.denyExtract(ctx, actor, requestID, refusalReasonForbidden, domain.ErrForbidden)
	}
	recipient = strings.TrimSpace(recipient)
	purpose = strings.TrimSpace(purpose)
	if recipient == "" || purpose == "" {
		return CRSExtract{}, s.denyExtract(ctx, actor, requestID, refusalReasonValidationFailed, validationError(issueList{{
			Pointer: pointerRecipient, Reason: reasonMissing, Detail: "recipient and purpose are required",
		}}))
	}
	grant, known := s.findExtractGrant(recipient, purpose)
	if !known {
		return CRSExtract{}, s.denyExtract(ctx, actor, requestID, extractRecipientUnknown, domain.ErrNotFound)
	}
	var out CRSExtract
	var refusal error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		answer, cause, txErr := s.extractTx(ctx, tx, actor, requestID, tin, grant)
		if txErr != nil {
			return txErr
		}
		out, refusal = answer, cause
		return nil
	})
	if err != nil {
		return CRSExtract{}, err
	}
	if refusal != nil {
		return CRSExtract{}, refusal
	}
	return out, nil
}

func (s *Service) findExtractGrant(recipient, purpose string) (countrypack.Grant, bool) {
	for i := range s.pack.Grants {
		grant := &s.pack.Grants[i]
		if grant.Recipient == recipient && grant.Purpose == purpose {
			return *grant, true
		}
	}
	return countrypack.Grant{}, false
}

func (s *Service) extractTx(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, tin string,
	grant countrypack.Grant) (CRSExtract, error, error) {
	partyInfo, _, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return CRSExtract{}, nil, err
	}
	if !found {
		return CRSExtract{}, refuse(partyInfo.Reference, refusalOffice(actor), domain.ErrNotFound), nil
	}
	if !s.assignmentMatches(actor, partyInfo.Office, partyInfo.segment) {
		return s.refusedExtract(ctx, tx, actor, partyInfo.Office, requestID, domain.ErrForbidden)
	}
	answer, err := s.extractAnswer(ctx, tx, partyInfo, grant)
	if err != nil {
		return CRSExtract{}, nil, err
	}
	if err := s.recordRead(ctx, tx, actor, auditReadInput{office: partyInfo.Office, requestID: requestID, purpose: audit.PurposeReadRecipient, targetKind: refusalTargetTraderEnquiry, target: refusalTargetTraderEnquiry, reason: "crs_extract_read"}); err != nil {
		return CRSExtract{}, nil, err
	}
	return answer, nil, nil
}

func (s *Service) refusedExtract(ctx context.Context, tx pgx.Tx, actor auth.Principal, office, requestID string, cause error) (CRSExtract, error, error) {
	if auditErr := s.recordReadDenied(ctx, tx, actor, auditReadInput{office: officeOr(office, refusalOffice(actor)), requestID: requestID, purpose: audit.PurposeReadRecipient, targetKind: refusalTargetTraderEnquiry, reason: refusalReason(cause)}); auditErr != nil {
		return CRSExtract{}, nil, auditErr
	}
	return CRSExtract{}, cause, nil
}

func (s *Service) denyExtract(ctx context.Context, actor auth.Principal, requestID, reason string, cause error) error {
	office := officeOr(string(actor.Office), refusalOffice(actor))
	if err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.recordReadDenied(ctx, tx, actor, auditReadInput{office: office, requestID: requestID, purpose: audit.PurposeReadRecipient, targetKind: refusalTargetTraderEnquiry, reason: reason})
	}); err != nil {
		return err
	}
	return cause
}

func (s *Service) extractAnswer(ctx context.Context, tx pgx.Tx, partyInfo partyRecord, grant countrypack.Grant) (CRSExtract, error) {
	now := s.clock.Now().UTC()
	answer := CRSExtract{Recipient: grant.Recipient, Purpose: grant.Purpose, Outcome: ExtractOutcomeAllowed}
	if reason := enquiryGrantValidity(grant, now); reason != "" {
		answer.Outcome = ExtractOutcomeWithheld
		answer.Reason = reason
		return answer, nil
	}
	profile, found, err := loadPartyProfile(ctx, tx, partyInfo.Reference, partyInfo.Revision)
	if err != nil {
		return CRSExtract{}, err
	}
	if !found {
		return CRSExtract{}, fmt.Errorf("party profile missing for %s", partyInfo.Reference)
	}
	granted := fieldSet(grant.Fields)
	answer.Residencies = activeResidencyPairs(profile.TaxResidencies, now.Format(time.DateOnly), granted)
	answer.Fields = extractScalarFields(profile, granted, partyInfo.Kind)
	return answer, nil
}

func fieldSet(fields []string) map[string]bool {
	out := make(map[string]bool, len(fields))
	for _, field := range fields {
		out[field] = true
	}
	return out
}

func activeResidencyPairs(residencies []party.TaxResidency, day string, granted map[string]bool) []ResidencyPair {
	if !granted[ExtractFieldCountry] && !granted[ExtractFieldForeignTIN] {
		return nil
	}
	out := make([]ResidencyPair, 0, len(residencies))
	for _, residency := range residencies {
		if residency.EffectiveStart == "" || residency.EffectiveStart > day ||
			(residency.EffectiveEnd != "" && residency.EffectiveEnd <= day) {
			continue
		}
		var pair ResidencyPair
		if granted[ExtractFieldCountry] {
			pair.Country = residency.Country
		}
		if granted[ExtractFieldForeignTIN] {
			pair.ForeignTIN = residency.TIN
		}
		if pair.Country == "" && pair.ForeignTIN == "" {
			continue
		}
		out = append(out, pair)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func extractScalarFields(profile party.Profile, granted map[string]bool, kind string) map[string]string {
	fields := map[string]string{}
	if granted[ExtractFieldCRSClass] && profile.CRSClassification != nil {
		fields[ExtractFieldCRSClass] = *profile.CRSClassification
	}
	if granted[ExtractFieldParentLEI] && kind == "organisation" {
		if lei := ultimateParentLEI(profile.Relationships); lei != "" {
			fields[ExtractFieldParentLEI] = lei
		}
	}
	if len(fields) == 0 {
		return nil
	}
	return fields
}

func ultimateParentLEI(relationships []party.Relationship) string {
	for _, rel := range relationships {
		if rel.Kind == "parent" && rel.LEI != "" {
			return rel.LEI
		}
	}
	return ""
}
