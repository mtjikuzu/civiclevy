package registration

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func (s *Service) isWalkInSubmission(app Application, req SubmitRequest) bool {
	return app.Source == sourceAssisted || req.WalkIn != nil
}

func normalizeProofReferences(inputs []string, pack *countrypack.Pack, pointer string,
	minimum int, noun string, out *issueList) []string {
	set := map[string]struct{}{}
	sawBlank, sawInvalid := false, false
	for _, raw := range inputs {
		value := strings.TrimSpace(raw)
		if value == "" {
			sawBlank = true
			continue
		}
		if !validEvidenceReference(value, pack) {
			sawInvalid = true
			continue
		}
		set[value] = struct{}{}
	}
	normalized := make([]string, 0, len(set))
	for value := range set {
		normalized = append(normalized, value)
	}
	sort.Strings(normalized)
	addProofIssue(normalized, sawBlank, sawInvalid, pointer, minimum, noun, out)
	if len(normalized) >= minimum && (sawBlank || sawInvalid) {
		out.add(pointer, reasonInvalidFormat, evidenceReferenceFormatDetail)
	}
	return normalized
}

func addProofIssue(valid []string, sawBlank, sawInvalid bool, pointer string,
	minimum int, noun string, out *issueList) {
	if len(valid) >= minimum {
		return
	}
	switch {
	case len(valid) == 0 && sawInvalid:
		out.add(pointer, reasonInvalidFormat, evidenceReferenceFormatDetail)
	case len(valid) == 0 && sawBlank:
		out.add(pointer, "blank", noun+" evidence references must not be blank")
	case len(valid) == 0:
		out.add(pointer, reasonMissing, noun+" evidence is required")
	default:
		out.add(pointer, reasonInsufficientProofs,
			fmt.Sprintf("at least %d valid %s evidence references are required", minimum, noun))
	}
}

func normalizeWalkInAuthority(input *WalkInRepresentative, pack *countrypack.Pack) (WalkInRepresentative, []party.FieldIssue) {
	issues := issueList{}
	if input == nil {
		issues.add("/walk_in", reasonMissing, "walk-in representative authority is required")
		return WalkInRepresentative{}, []party.FieldIssue(issues)
	}
	identity := normalizeProofReferences(input.IdentityEvidenceReferences, pack,
		walkInIdentityPointer, pack.Mandates.WalkInIdentityProofs, "representative identity", &issues)
	poa := normalizeProofReferences(input.PowerOfAttorneyReferences, pack,
		walkInPOAPointer, pack.Mandates.WalkInAttorneyProofs, "power of attorney", &issues)
	reference := strings.TrimSpace(input.DigitalBankAuthorityReference)
	if reference != "" && !strings.HasPrefix(reference, "mandate-") && !validEvidenceReference(reference, pack) {
		issues.add(walkInDigitalPointer, reasonInvalidFormat, evidenceReferenceFormatDetail)
	}
	if len(issues) > 0 {
		return WalkInRepresentative{}, []party.FieldIssue(issues)
	}
	return WalkInRepresentative{
		IdentityEvidenceReferences:    identity,
		PowerOfAttorneyReferences:     poa,
		DigitalBankAuthorityReference: reference,
	}, nil
}

func (s *Service) validateWalkInProofs(app Application, req SubmitRequest) (WalkInRepresentative, bool, error) {
	if !s.isWalkInSubmission(app, req) {
		return WalkInRepresentative{}, false, nil
	}
	normalized, issues := normalizeWalkInAuthority(req.WalkIn, s.pack)
	if len(issues) > 0 {
		return WalkInRepresentative{}, true, refuse(app.Reference, app.Office,
			&party.ValidationError{Issues: issues})
	}
	return normalized, true, nil
}

func (s *Service) requireBankMandate(ctx context.Context, tx pgx.Tx, app Application) (party.WalkInBank, error) {
	w, err := party.CapturedBank(ctx, tx, app.Reference)
	if err != nil {
		return w, err
	}
	authorized, err := w.Authorized(ctx, tx, s.pack, app.Party, s.clock.Now())
	if err != nil {
		return w, err
	}
	if app.Source != sourceAssisted || !authorized {
		return w, refuse(app.Reference, app.Office, ErrWalkInBankAuthority)
	}
	return w, nil
}

func (s *Service) enforceWalkInSubmission(ctx context.Context, tx pgx.Tx, app Application, walkIn *WalkInRepresentative, changed bool) error {
	refs := slices.Concat(walkIn.IdentityEvidenceReferences, walkIn.PowerOfAttorneyReferences)
	if err := s.checkAttachments(ctx, tx, app, refs, nil); err != nil {
		return refuse(app.Reference, app.Office, err)
	}
	if !changed {
		walkIn.DigitalBankAuthorityReference = ""
		return nil
	}
	w, err := s.requireBankMandate(ctx, tx, app)
	if err != nil {
		return err
	}
	if w.Mandate != walkIn.DigitalBankAuthorityReference {
		return refuse(app.Reference, app.Office, ErrWalkInBankAuthority)
	}
	walkIn.DigitalBankAuthority = true
	walkIn.agent = w.Representative
	return nil
}

func (s *Service) finishAmendmentAuthority(ctx context.Context, tx pgx.Tx, app Application,
	plan tierRoutePlan, walkIn WalkInRepresentative, walkInRequired bool, now time.Time) error {
	if walkInRequired {
		if err := s.insertWalkInAuthority(ctx, tx, app, walkIn, now); err != nil {
			return err
		}
	}
	if !plan.bankDetailsChanged || app.Profile.BankReference == nil {
		return nil
	}
	taxpayer, found, err := loadTaxpayerByParty(ctx, tx, app.Party)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("taxpayer missing for party %s", app.Party)
	}
	return s.evaluateSharedBankProposal(ctx, tx, app, taxpayer.Reference,
		*app.Profile.BankReference, now)
}

func (s *Service) insertWalkInAuthority(ctx context.Context, tx pgx.Tx, app Application,
	walkIn WalkInRepresentative, now time.Time) error {
	record := WalkInAuthorityRecord{
		Reference:                     generatedAuthorityReference(walkInAuthorityPrefix),
		Application:                   app.Reference,
		ApplicationRevision:           app.Revision,
		Representative:                app.Maker,
		IdentityEvidenceReferences:    walkIn.IdentityEvidenceReferences,
		PowerOfAttorneyReferences:     walkIn.PowerOfAttorneyReferences,
		DigitalBankAuthority:          walkIn.DigitalBankAuthority,
		DigitalBankAuthorityReference: walkIn.DigitalBankAuthorityReference,
		CreatedAt:                     now,
	}
	if walkIn.agent != "" {
		record.Representative = walkIn.agent
	}
	_, err := tx.Exec(ctx,
		`INSERT INTO walk_in_authority
		 (reference, application, application_revision, representative,
		  identity_evidence_references, power_of_attorney_references,
		  digital_bank_authority, digital_bank_authority_reference, created_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		 ON CONFLICT (application, application_revision) DO NOTHING`,
		record.Reference, record.Application, record.ApplicationRevision, record.Representative,
		record.IdentityEvidenceReferences, record.PowerOfAttorneyReferences,
		record.DigitalBankAuthority, record.DigitalBankAuthorityReference, record.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("insert walk-in authority: %w", err)
	}
	return nil
}

func loadWalkInAuthority(ctx context.Context, db store.DBTX, application string,
	revision int) (WalkInAuthorityRecord, bool, error) {
	var record WalkInAuthorityRecord
	err := db.QueryRow(ctx,
		`SELECT reference, application, application_revision, representative,
		        identity_evidence_references, power_of_attorney_references,
		        digital_bank_authority, digital_bank_authority_reference, created_at
		 FROM walk_in_authority
		 WHERE application = $1 AND application_revision = $2`, application, revision,
	).Scan(&record.Reference, &record.Application, &record.ApplicationRevision,
		&record.Representative, &record.IdentityEvidenceReferences,
		&record.PowerOfAttorneyReferences, &record.DigitalBankAuthority,
		&record.DigitalBankAuthorityReference, &record.CreatedAt)
	if isNoRows(err) {
		return WalkInAuthorityRecord{}, false, nil
	}
	if err != nil {
		return WalkInAuthorityRecord{}, false, fmt.Errorf("load walk-in authority: %w", err)
	}
	return record, true, nil
}

func (s *Service) enforceWalkInApproval(ctx context.Context, tx pgx.Tx, app Application,
	route TierRouting) error {
	record, found, err := loadWalkInAuthority(ctx, tx, app.Reference, app.Revision)
	if err != nil {
		return err
	}
	if !found {
		if app.Source == sourceAssisted {
			return refuse(app.Reference, app.Office,
				domain.NewError(domain.CodeConflict, "walk-in representative authority is missing"))
		}
		return nil
	}
	if len(record.IdentityEvidenceReferences) < s.pack.Mandates.WalkInIdentityProofs ||
		len(record.PowerOfAttorneyReferences) < s.pack.Mandates.WalkInAttorneyProofs {
		return refuse(app.Reference, app.Office,
			domain.NewError(domain.CodeConflict, "walk-in representative authority is incomplete"))
	}
	refs := slices.Concat(record.IdentityEvidenceReferences, record.PowerOfAttorneyReferences)
	if err := s.checkAttachments(ctx, tx, app, refs, nil); err != nil {
		return refuse(app.Reference, app.Office, err)
	}
	if !route.BankDetailsChanged {
		return nil
	}
	w, err := s.requireBankMandate(ctx, tx, app)
	if err != nil {
		return err
	}
	if w.Representative != record.Representative || w.Mandate != record.DigitalBankAuthorityReference {
		return refuse(app.Reference, app.Office, ErrWalkInBankAuthority)
	}
	return nil
}

func (s *Service) precheckAmendmentAuthority(ctx context.Context, tx pgx.Tx, app Application,
	confirmation string) error {
	shared, found, err := loadSharedBankRequest(ctx, tx, app.Reference, app.Revision)
	if err != nil {
		return err
	}
	if found && shared.Shared && !shared.Cleared {
		if _, err := s.validateBankConfirmation(ctx, tx, app, confirmation); err != nil {
			return err
		}
	}
	if app.Source != sourceAssisted {
		return nil
	}
	route, _, err := loadTierRoute(ctx, tx, app.Reference, app.Revision)
	if err != nil {
		return err
	}
	return s.enforceWalkInApproval(ctx, tx, app, route)
}
