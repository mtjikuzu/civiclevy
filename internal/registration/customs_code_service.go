package registration

import (
	"context"
	"crypto/rand"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	refusalTargetCustomsTraderCode = "customs-trader-code"
	customsTraderCodePurpose       = "customs-trader-code"
)

func customsTraderCodeReference() string {
	return "customscode-" + strings.ToLower(rand.Text())
}

// LinkCustomsCode links one separate customs trader code to an active taxpayer.
// The active link is one-to-one in both directions and is only available when
// the country pack enables separate customs trader codes.
func (s *Service) LinkCustomsCode(ctx context.Context, actor auth.Principal, requestID, tin string,
	req CustomsCodeLinkRequest) (CustomsCodeLink, error) {
	now := s.clock.Now().UTC()
	var out CustomsCodeLink
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		link, err := s.linkCustomsCodeCore(ctx, tx, actor, requestID, tin, req, now)
		if err == nil {
			out = link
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
			if auditErr := s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: customsTraderCodePurpose, target: ref.target, reason: refusalReason(ref.cause)}); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return CustomsCodeLink{}, err
	}
	if outcomeErr != nil {
		return CustomsCodeLink{}, outcomeErr
	}
	return out, nil
}

func (s *Service) linkCustomsCodeCore(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, tin string, req CustomsCodeLinkRequest, now time.Time) (CustomsCodeLink, error) {
	code, err := s.validateCustomsCodeLink(actor, tin, req)
	if err != nil {
		return CustomsCodeLink{}, err
	}
	partyInfo, taxpayer, err := s.authorizeCustomsCodeLink(ctx, tx, actor, tin)
	if err != nil {
		return CustomsCodeLink{}, err
	}
	if err := ensureCustomsCodeAvailable(ctx, tx, partyInfo, taxpayer, code); err != nil {
		return CustomsCodeLink{}, err
	}
	link := CustomsCodeLink{
		Reference: customsTraderCodeReference(), Taxpayer: taxpayer.Reference, TIN: taxpayer.TIN,
		CustomsCode: code, State: CustomsCodeStateActive, PackVersion: s.pack.Edition,
		Revision: 1, CreatedAt: now,
	}
	if err := insertCustomsTraderCode(ctx, tx, link); err != nil {
		if isUniqueViolation(err) {
			return CustomsCodeLink{}, refuse(partyInfo.Reference, partyInfo.Office,
				domain.NewConflict(domain.ReasonCustomsCodeConflict, pointerCustomsCode, "customs trader code link already exists"))
		}
		return CustomsCodeLink{}, err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: link.Reference, revision: link.Revision, action: ActionCustomsCodeLinked, actor: actor.ID, office: partyInfo.Office, previous: "", next: CustomsCodeStateActive, changed: []string{fieldTaxpayer, "customs_code", fieldState}, reason: "", purpose: customsTraderCodePurpose, channel: channelForActor(actor), requestID: requestID}); err != nil {
		return CustomsCodeLink{}, err
	}
	return link, s.publishCustomsParty(ctx, tx, taxpayer.Reference)
}

func (s *Service) validateCustomsCodeLink(actor auth.Principal, tin string,
	req CustomsCodeLinkRequest) (string, error) {
	if actor.ID == "" {
		return "", refuse(refusalTargetCustomsTraderCode, "", domain.ErrForbidden)
	}
	if !s.pack.CustomsTraderCodesEnabled() {
		return "", refuse(refusalTargetCustomsTraderCode, string(actor.Office), validationError(issueList{{
			Pointer: customsCodePointer, Reason: reasonCustomsCodesOff,
			Detail: "separate customs trader codes are not enabled by the country pack",
		}}))
	}
	code, err := s.normalizeCustomsCode(req)
	if err != nil {
		return "", refuse(refusalTargetCustomsTraderCode, string(actor.Office), err)
	}
	if !s.pack.TINRule().ValidTIN(tin) {
		return "", refuse(refusalTargetCustomsTraderCode, string(actor.Office),
			validationError(issueList{{Pointer: tinPointer, Reason: reasonInvalidFormat, Detail: detailInvalidTIN}}))
	}
	return code, nil
}

func (s *Service) authorizeCustomsCodeLink(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	tin string) (partyRecord, TaxpayerSummary, error) {
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return partyRecord{}, TaxpayerSummary{}, err
	}
	if !found {
		return partyRecord{}, TaxpayerSummary{}, refuse(refusalTargetCustomsTraderCode, refusalOffice(actor), domain.ErrNotFound)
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
	return partyInfo, taxpayer, nil
}

func ensureCustomsCodeAvailable(ctx context.Context, tx pgx.Tx, partyInfo partyRecord,
	taxpayer TaxpayerSummary, code string) error {
	if _, found, err := loadActiveCustomsTraderCodeByTaxpayer(ctx, tx, taxpayer.Reference); err != nil {
		return err
	} else if found {
		return refuse(partyInfo.Reference, partyInfo.Office,
			domain.NewConflict(domain.ReasonTaxpayerCodeLinked, pointerCustomsCode, "taxpayer already has a customs trader code"))
	}
	if _, found, err := loadCustomsLinkConflict(ctx, tx, taxpayer.Reference, code); err != nil {
		return err
	} else if found {
		return refuse(partyInfo.Reference, partyInfo.Office,
			domain.NewConflict(domain.ReasonCustomsCodeTaken, pointerCustomsCode, "customs trader code is already linked to another taxpayer"))
	}
	return nil
}

func (s *Service) normalizeCustomsCode(req CustomsCodeLinkRequest) (string, error) {
	if req.CustomsCode == nil || strings.TrimSpace(*req.CustomsCode) == "" {
		return "", validationError(issueList{{
			Pointer: customsCodePointer, Reason: reasonMissing, Detail: "customs_code is required",
		}})
	}
	normalized, err := countrypack.NormalizeIdentifier(*req.CustomsCode)
	if err != nil || !s.pack.CustomsTraderCodes.Format.Matches(normalized) {
		return "", validationError(issueList{{
			Pointer: customsCodePointer, Reason: reasonInvalidFormat,
			Detail: "customs_code does not match the configured customs trader code format",
		}})
	}
	return normalized, nil
}
