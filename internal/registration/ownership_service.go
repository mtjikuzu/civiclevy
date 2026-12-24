package registration

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	refusalTargetOwnership   = "ownership-declaration"
	ownershipPurposeRequired = "ownership-declaration"
	reasonTotalExceeds       = "total_exceeds_limit"
	purposeOwnershipRead     = "read_ownership"
)

func ownershipReference() string {
	return "ownership-" + strings.ToLower(rand.Text())
}

type ownershipSubject struct {
	partyInfo partyRecord
	taxpayer  TaxpayerSummary
}

// SubmitOwnershipDeclaration validates direct ownership percentages, protects
// the party declarations at rest and records one submitted declaration for an
// active full taxpayer. Invalid totals change no approved ownership version.
func (s *Service) SubmitOwnershipDeclaration(ctx context.Context, actor auth.Principal, requestID, tin string,
	req OwnershipRequest) (OwnershipDeclaration, error) {
	now := s.clock.Now().UTC()
	var out OwnershipDeclaration
	var outcomeErr error
	err := s.store.WithTx(auth.WithPrincipal(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
		decl, err := s.submitOwnershipCore(ctx, tx, actor, requestID, tin, req, now)
		if err == nil {
			out = decl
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
			if auditErr := s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: ownershipPurposeRequired, target: ref.target, reason: refusalReason(ref.cause)}); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return OwnershipDeclaration{}, err
	}
	if outcomeErr != nil {
		return OwnershipDeclaration{}, outcomeErr
	}
	return out, nil
}

func (s *Service) submitOwnershipCore(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, tin string, req OwnershipRequest, now time.Time) (OwnershipDeclaration, error) {
	subject, err := s.authorizeOwnershipActor(ctx, tx, actor, tin)
	if err != nil {
		return OwnershipDeclaration{}, err
	}
	if err := s.checkDeclarationForm(ctx, tx, subject, req, now); err != nil {
		return OwnershipDeclaration{}, err
	}
	payload, err := s.sealOwnershipPayload(req.Declarations)
	if err != nil {
		return OwnershipDeclaration{}, err
	}
	decl := s.newOwnershipDeclaration(subject.taxpayer.TIN, subject.taxpayer, req.EntityKind)
	if err := insertOwnershipDeclaration(ctx, tx, ownershipDeclarationInput{
		decl: decl, partyRef: subject.partyInfo.Reference, submittedBy: string(actor.ID),
		office: subject.partyInfo.Office, payloadCipher: payload, submittedAt: now,
	}); err != nil {
		return OwnershipDeclaration{}, err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: decl.Reference, revision: decl.Version, action: ownershipActionSubmitted, actor: actor.ID, office: subject.partyInfo.Office, previous: "", next: ownershipStateSubmitted, changed: []string{fieldState, fieldKind}, reason: "", purpose: ownershipPurposeRequired, channel: channelForActor(actor), requestID: requestID}); err != nil {
		return OwnershipDeclaration{}, err
	}
	return decl, nil
}

func (s *Service) checkDeclarationForm(ctx context.Context, tx pgx.Tx, subject ownershipSubject, req OwnershipRequest, now time.Time) error {
	info := subject.partyInfo
	profile, found, err := loadPartyProfile(ctx, tx, info.Reference, info.Revision)
	if err != nil {
		return err
	}
	if !found || profile.LegalForm == nil {
		return refuse(info.Reference, info.Office, domain.ErrInvalid)
	}
	var issues issueList
	validateOwnershipHeader(req, &issues)
	if (req.EntityKind == ownershipEntityKindTrust) != (*profile.LegalForm == ownershipEntityKindTrust) {
		issues.add("/entity_kind", "not_allowed", "entity kind must match the registered legal form")
	}
	for _, issue := range checkApplicationPeople(req.Declarations, s.pack.OwnershipByForm[*profile.LegalForm], now.Format(time.DateOnly)) {
		issue.Pointer = declarationsPointer + strings.TrimPrefix(issue.Pointer, ownershipPath)
		issues = append(issues, issue)
	}
	if len(issues) > 0 {
		return refuse(info.Reference, info.Office, validationError(issues))
	}
	return nil
}

func (s *Service) sealOwnershipPayload(parties []OwnershipParty) ([]byte, error) {
	encoded, err := json.Marshal(parties)
	if err != nil {
		return nil, fmt.Errorf("encode ownership parties: %w", err)
	}
	sealed, err := s.protectedKey.Seal(encoded)
	if err != nil {
		return nil, fmt.Errorf("protect ownership parties: %w", err)
	}
	return sealed, nil
}

func (s *Service) newOwnershipDeclaration(tin string, taxpayer TaxpayerSummary, entityKind string) OwnershipDeclaration {
	return OwnershipDeclaration{
		Reference:        ownershipReference(),
		Taxpayer:         taxpayer.Reference,
		TIN:              tin,
		EntityKind:       entityKind,
		State:            ownershipStateSubmitted,
		Version:          0,
		PackVersion:      s.pack.Edition,
		ThresholdPercent: s.pack.ControllingPersons.ThresholdPercent,
	}
}

func (s *Service) authorizeOwnershipActor(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	tin string) (ownershipSubject, error) {
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return ownershipSubject{}, err
	}
	if !found {
		return ownershipSubject{}, refuse(refusalTargetOwnership, refusalOffice(actor), domain.ErrNotFound)
	}
	if err := s.authorizeTypeRequest(actor, partyInfo); err != nil {
		return ownershipSubject{}, refuse(partyInfo.Reference, partyInfo.Office, err)
	}
	if err := s.requireActiveFullTaxpayer(ctx, tx, partyInfo, taxpayer); err != nil {
		return ownershipSubject{}, err
	}
	return ownershipSubject{partyInfo: partyInfo, taxpayer: taxpayer}, nil
}

func (s *Service) requireActiveFullTaxpayer(ctx context.Context, tx pgx.Tx, partyInfo partyRecord,
	taxpayer TaxpayerSummary) error {
	locked, err := lockTaxpayer(ctx, tx, taxpayer.Reference)
	if err != nil {
		return err
	}
	if !locked {
		return refuse(partyInfo.Reference, partyInfo.Office, domain.ErrNotFound)
	}
	if taxpayer.Status != TaxpayerStatusActive {
		return refuse(partyInfo.Reference, partyInfo.Office,
			domain.NewConflict(domain.ReasonTaxpayerNotActive, "/taxpayer", "taxpayer is not active"))
	}
	full, err := loadFullTaxpayer(ctx, tx, partyInfo.Application)
	if err != nil {
		return err
	}
	if !full {
		return refuse(partyInfo.Reference, partyInfo.Office,
			domain.NewConflict(domain.ReasonTaxpayerNotFull, "/taxpayer", "taxpayer is not a full taxpayer"))
	}
	return nil
}

// ApproveOwnershipDeclaration creates the next immutable, append-only ownership
// version for the taxpayer. Approval requires an independent checker and leaves
// the version count unchanged when the declaration fails or is rejected.
func (s *Service) ApproveOwnershipDeclaration(ctx context.Context, actor auth.Principal, requestID, tin, reference string) (OwnershipVersion, error) {
	now := s.clock.Now().UTC()
	var out OwnershipVersion
	var outcomeErr error
	err := s.store.WithTx(auth.WithPrincipal(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
		version, err := s.approveOwnershipCore(ctx, tx, actor, requestID, tin, reference, now)
		if err == nil {
			out = version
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
			if auditErr := s.recordActionFailed(ctx, tx, actor, actionFailedInput{office: office, requestID: requestID, purpose: ownershipPurposeRequired, target: ref.target, reason: refusalReason(ref.cause)}); auditErr != nil {
				return auditErr
			}
		}
		outcomeErr = ref.cause
		return nil
	})
	if err != nil {
		return OwnershipVersion{}, err
	}
	if outcomeErr != nil {
		return OwnershipVersion{}, outcomeErr
	}
	return out, nil
}

func (s *Service) approveOwnershipCore(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, tin, reference string, now time.Time) (OwnershipVersion, error) {
	subject, row, err := s.authorizeOwnershipApproval(ctx, tx, actor, tin, reference)
	if err != nil {
		return OwnershipVersion{}, err
	}
	parties, err := s.openOwnershipPayload(row.Payload)
	if err != nil {
		return OwnershipVersion{}, err
	}
	if err := s.checkDeclarationForm(ctx, tx, subject, OwnershipRequest{EntityKind: row.Decl.EntityKind, Declarations: parties}, now); err != nil {
		return OwnershipVersion{}, err
	}
	return s.commitOwnership(ctx, tx, subject, row, parties, ownershipApproval{actor: actor, requestID: requestID, now: now})
}

type ownershipApproval struct {
	actor     auth.Principal
	requestID string
	now       time.Time
}

func (s *Service) commitOwnership(ctx context.Context, tx pgx.Tx, subject ownershipSubject, row ownershipDeclarationRow,
	parties []OwnershipParty, approval ownershipApproval) (OwnershipVersion, error) {
	next, err := currentOwnershipVersion(ctx, tx, subject.taxpayer.Reference)
	if err != nil {
		return OwnershipVersion{}, err
	}
	updated, err := approveOwnershipDeclaration(ctx, tx, row.Decl.Reference, string(approval.actor.ID), approval.now)
	if err != nil {
		return OwnershipVersion{}, err
	}
	if !updated {
		return OwnershipVersion{}, refuse(subject.partyInfo.Reference, subject.partyInfo.Office, domain.NewConflict(domain.ReasonOwnershipStateRefused, "/ownership_declaration", "ownership declaration was already decided"))
	}
	version := OwnershipVersion{
		Taxpayer: subject.taxpayer.Reference, Version: next + 1,
		Declaration: row.Decl.Reference, EntityKind: row.Decl.EntityKind,
		PackVersion: row.Decl.PackVersion, ThresholdPercent: row.Decl.ThresholdPercent,
		Parties: parties,
	}
	if err := insertOwnershipVersion(ctx, tx, ownershipVersionInput{
		personKeys: s.personKeys(parties),
		version:    version, declaration: version.Declaration, partyRef: subject.partyInfo.Reference,
		approvedBy: string(approval.actor.ID), payloadCipher: row.Payload, approvedAt: approval.now,
	}); err != nil {
		return OwnershipVersion{}, err
	}
	if err := s.writeHistory(ctx, tx, historyInput{target: version.Declaration, revision: version.Version, action: ownershipActionApproved, actor: approval.actor.ID, office: subject.partyInfo.Office, previous: ownershipStateSubmitted, next: ownershipStateApproved, changed: []string{fieldState, "version"}, reason: "", purpose: ownershipPurposeRequired, channel: channelForActor(approval.actor), requestID: approval.requestID}); err != nil {
		return OwnershipVersion{}, err
	}
	return version, nil
}

func (s *Service) authorizeOwnershipApproval(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	tin, reference string) (ownershipSubject, ownershipDeclarationRow, error) {
	partyInfo, taxpayer, found, err := loadPartyByTIN(ctx, tx, tin)
	if err != nil {
		return ownershipSubject{}, ownershipDeclarationRow{}, err
	}
	if !found {
		return ownershipSubject{}, ownershipDeclarationRow{}, refuse(refusalTargetOwnership,
			refusalOffice(actor), domain.ErrNotFound)
	}
	row, rowFound, err := loadOwnershipDeclaration(ctx, tx, reference, true)
	if err != nil {
		return ownershipSubject{}, ownershipDeclarationRow{}, err
	}
	if !rowFound || row.Decl.Taxpayer != taxpayer.Reference {
		return ownershipSubject{}, ownershipDeclarationRow{}, refuse(partyInfo.Reference,
			partyInfo.Office, domain.ErrNotFound)
	}
	contributors := []domain.PrincipalID{domain.PrincipalID(row.SubmittedBy)}
	if err := s.authorizeChecker(actor, Application{Office: partyInfo.Office, segment: partyInfo.segment}, contributors); err != nil {
		return ownershipSubject{}, ownershipDeclarationRow{}, refuse(partyInfo.Reference,
			partyInfo.Office, err)
	}
	if err := s.requireActiveFullTaxpayer(ctx, tx, partyInfo, taxpayer); err != nil {
		return ownershipSubject{}, ownershipDeclarationRow{}, err
	}
	if row.Decl.State != ownershipStateSubmitted {
		return ownershipSubject{}, ownershipDeclarationRow{}, refuse(partyInfo.Reference,
			partyInfo.Office, domain.NewConflict(domain.ReasonOwnershipStateRefused, "/ownership_declaration", "ownership declaration is not submitted"))
	}
	return ownershipSubject{partyInfo: partyInfo, taxpayer: taxpayer}, row, nil
}

func (s *Service) openOwnershipPayload(payload []byte) ([]OwnershipParty, error) {
	plaintext, err := s.protectedKey.Open(payload)
	if err != nil {
		return nil, fmt.Errorf("open ownership parties: %w", err)
	}
	return decodeOwnershipParties(plaintext)
}
