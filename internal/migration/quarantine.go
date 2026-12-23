package migration

import (
	"cmp"
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	targetKindScreening  = "migration-screening"
	targetKindQuarantine = "migration-quarantine"
	purposeScreening     = "migration_screening"

	reasonReleaseBlocked = "release_blocked"
	actionAdmitted       = "migration_admitted"
	actionQuarantined    = "migration_quarantined"
	actionReleased       = "migration_released"
	outcomeSuccess       = "success"

	kindIndividual   = "individual"
	kindOrganisation = "organisation"
)

// Screen parses format's migration batch and classifies each row: rows with
// complete identity evidence are admitted to the active register; rows missing
// required evidence are quarantined as dormant, unverified records with a
// partial correction draft. ActiveCount excludes quarantined records.
func (s *Service) Screen(ctx context.Context, actor auth.Principal, requestID, format string, data []byte) (ScreenResult, error) {
	var out ScreenResult
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, refused, txErr := s.screenInput(ctx, tx, actor, requestID, format, data)
		if txErr != nil {
			return txErr
		}
		if refused != nil {
			outcomeErr = refused.cause
			return nil
		}
		result, screenErr := s.screenRows(ctx, tx, actor, requestID, rows, format)
		if screenErr != nil {
			return screenErr
		}
		if auditErr := s.recordScreeningRead(ctx, tx, actor, requestID); auditErr != nil {
			return auditErr
		}
		out = result
		return nil
	})
	if err != nil {
		return ScreenResult{}, err
	}
	if outcomeErr != nil {
		return ScreenResult{}, outcomeErr
	}
	return out, nil
}

// screenInput authorizes the actor and parses the batch. A non-nil outcome is
// reported after the transaction commits, once the refusal is audited.
func (s *Service) screenInput(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, format string, data []byte,
) ([]batchRow, *txOutcome, error) {
	if authErr := s.authorize(actor); authErr != nil {
		return nil, &txOutcome{cause: authErr}, s.recordRefusalFor(ctx, tx, actor, requestID, targetKindScreening, purposeScreening, "forbidden")
	}
	rows, parseErr := parseBatch(format, data)
	if parseErr != nil {
		return nil, &txOutcome{cause: parseErr}, s.recordRefusalFor(ctx, tx, actor, requestID, targetKindScreening, purposeScreening, "malformed_batch")
	}
	return rows, nil, nil
}

func (s *Service) recordScreeningRead(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string) error {
	return s.audit.RecordRead(ctx, tx, audit.Event{
		Actor:       actor.ID,
		Office:      refusalOffice(actor),
		Channel:     channelForActor(actor),
		Purpose:     purposeScreening,
		Correlation: requestID,
		Target:      targetKindScreening,
		TargetKind:  targetKindScreening,
		Reason:      purposeScreening,
	})
}

func (s *Service) screenRows(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, rows []batchRow, format string) (ScreenResult, error) {
	result := ScreenResult{
		Format:    format,
		CheckedAt: s.clock.Now().UTC(),
		Total:     len(rows),
		Rows:      make([]ScreenRow, 0, len(rows)),
		Issues:    []PreviewIssue{},
	}
	seenTIN := map[string]int{}
	seenKey := map[string]int{}
	for _, row := range rows {
		issues, err := s.evaluateRow(ctx, tx, row, seenTIN, seenKey)
		if err != nil {
			return ScreenResult{}, err
		}
		result.Issues = append(result.Issues, issues...)
		if len(issues) == 0 {
			if err := s.admitRow(ctx, tx, actor, requestID, row); err != nil {
				return ScreenResult{}, err
			}
			result.Admitted++
			result.Rows = append(result.Rows, ScreenRow{Row: row.Row, Status: StatusAdmitted})
			continue
		}
		record, err := s.quarantineRow(ctx, tx, actor, requestID, row, issues)
		if err != nil {
			return ScreenResult{}, err
		}
		result.Quarantined++
		result.Rows = append(result.Rows, ScreenRow{
			Row: row.Row, Status: StatusQuarantined,
			QuarantineReference: record.Reference, DraftReference: record.DraftReference,
		})
	}
	count, err := activeRegisterCount(ctx, tx)
	if err != nil {
		return ScreenResult{}, err
	}
	result.ActiveCount = count
	return result, nil
}

func (s *Service) officeFor(actor auth.Principal) string {
	if actor.Office != "" && s.hasOffice(string(actor.Office)) {
		return string(actor.Office)
	}
	if len(s.pack.Offices) > 0 {
		return s.pack.Offices[0].Code
	}
	return "A"
}

func subjectFromRow(row RowInput) duplicate.Subject {
	return duplicate.Subject{
		Kind:         derefTrim(row.Kind),
		Issuer:       derefTrim(row.Issuer),
		DocumentKind: derefTrim(row.DocumentKind),
		Number:       derefTrim(row.DocumentNumber),
		OfficialName: derefTrim(row.OfficialName),
	}
}

func derefTrim(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

func (s *Service) admitRow(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, row batchRow) error {
	tin := derefTrim(row.TIN)
	key, full, err := duplicate.NormalizeKey(subjectFromRow(row.RowInput), s.pack)
	if err != nil || !full {
		return fmt.Errorf("admit migration row %d: identity key is incomplete", row.Row)
	}
	now := s.clock.Now().UTC()
	taxpayerRef := "taxpayer-" + strings.ToLower(rand.Text())
	partyRef := "migrated-party-" + strings.ToLower(rand.Text())
	office := s.officeFor(actor)
	if err := insertAdmittedTaxpayer(ctx, tx, taxpayerRef, partyRef, tin, now); err != nil {
		return err
	}
	if err := insertActiveIdentity(ctx, tx, activeIdentityRecord{
		key: key, officialName: derefTrim(row.OfficialName), application: taxpayerRef,
		office: office, packVersion: s.pack.Edition, now: now,
	}); err != nil {
		return err
	}
	return s.recordAdmission(ctx, tx, actor, requestID, taxpayerRef, office)
}

func (s *Service) recordAdmission(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, taxpayerRef, office string) error {
	return s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: taxpayerRef, TargetKind: "migration-taxpayer", TargetRevision: 1,
		Action: actionAdmitted, Actor: actor.ID, Office: office, Outcome: outcomeSuccess,
		NextState: "active", ChangedFields: []string{"tin", fieldIdentity},
		Purpose: purposeScreening, Channel: channelForActor(actor),
		CorrelationReference: requestID,
	})
}

type quarantineInput struct {
	requestID string
	reference string
	source    string
	sourceRow int
	row       batchRow
	issues    []PreviewIssue
}

func (s *Service) quarantineRow(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, row batchRow, issues []PreviewIssue) (QuarantineRecord, error) {
	return s.persistQuarantineRow(ctx, tx, actor, quarantineInput{
		requestID: requestID, reference: "quarantine-" + strings.ToLower(rand.Text()),
		source: "migration_batch", sourceRow: row.Row, row: row, issues: issues,
	})
}

func (s *Service) persistQuarantineRow(ctx context.Context, tx pgx.Tx, actor auth.Principal, in quarantineInput) (QuarantineRecord, error) {
	now := s.clock.Now().UTC()
	kind := draftKindFor(in.row.RowInput)
	profile := profileFromRow(kind, in.row.RowInput)
	office := s.officeFor(actor)
	draft, err := s.party.CreateImportedPartialTx(ctx, tx, party.ImportedPartialInput{
		Actor: actor, RequestID: in.requestID, Kind: kind, Office: office, Profile: profile, Now: now,
	})
	if err != nil {
		return QuarantineRecord{}, err
	}
	record := QuarantineRecord{
		Reference:      in.reference,
		Source:         in.source,
		SourceRow:      in.sourceRow,
		TIN:            derefTrim(in.row.TIN),
		Kind:           derefTrim(in.row.Kind),
		Reason:         issueSummary(in.issues),
		DraftReference: draft.Reference,
		Office:         office,
		State:          StateQuarantined,
		Verified:       false,
		Dormant:        true,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	if err := insertQuarantineRecord(ctx, tx, record); err != nil {
		return QuarantineRecord{}, err
	}
	if err := s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: record.Reference, TargetKind: targetKindQuarantine, TargetRevision: 1,
		Action: actionQuarantined, Actor: actor.ID, Office: office, Outcome: outcomeSuccess,
		NextState: StateQuarantined, ChangedFields: []string{FieldState, "verified", "dormant", "draft_reference"},
		Reason: record.Reason, Purpose: purposeScreening, Channel: channelForActor(actor),
		CorrelationReference: in.requestID,
	}); err != nil {
		return QuarantineRecord{}, err
	}
	return record, nil
}

func draftKindFor(row RowInput) string {
	if strings.ToLower(derefTrim(row.Kind)) == kindOrganisation {
		return kindOrganisation
	}
	return kindIndividual
}

func profileFromRow(kind string, row RowInput) party.Profile {
	var profile party.Profile
	name := optionalTrim(row.OfficialName)
	if kind == kindOrganisation {
		profile.RegisteredName = name
	} else if name != nil {
		parts := strings.Fields(*name)
		switch len(parts) {
		case 0:
		case 1:
			profile.GivenNames = &parts[0]
		default:
			given := strings.Join(parts[:len(parts)-1], " ")
			family := parts[len(parts)-1]
			profile.GivenNames = &given
			profile.FamilyName = &family
		}
	}
	if phone := optionalTrim(row.Phone); phone != nil {
		profile.Contact = &party.Contact{Phone: phone}
	}
	profile.BirthDate = optionalTrim(row.BirthDate)
	profile.CompanyNumber = optionalTrim(row.CompanyNumber)
	if line := optionalTrim(row.Address); line != nil {
		profile.Addresses = []party.Address{{FirstLine: line}}
	}
	profile.Identity = identityFromRow(row)
	return profile
}

func identityFromRow(row RowInput) *party.Identity {
	issuer := optionalTrim(row.Issuer)
	docKind := optionalTrim(row.DocumentKind)
	number := optionalTrim(row.DocumentNumber)
	if issuer == nil && docKind == nil && number == nil {
		return nil
	}
	return &party.Identity{IssuingCountry: issuer, DocumentKind: docKind, DocumentNumber: number}
}

func optionalTrim(value *string) *string {
	if value == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

func issueSummary(issues []PreviewIssue) string {
	if len(issues) == 0 {
		return "incomplete_identity"
	}
	return issues[0].Field + ":" + issues[0].Reason
}

// Release rechecks a quarantined record's identity evidence and duplicate
// checks and, only when both pass, admits it to the active register. A record
// failing either check remains dormant and unverified outside the register.
func (s *Service) Release(ctx context.Context, actor auth.Principal, requestID, reference string) (ReleaseResult, error) {
	var out ReleaseResult
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		result, txErr := s.releaseInTx(ctx, tx, actor, requestID, reference, &outcomeErr)
		if txErr != nil {
			return txErr
		}
		out = result
		return nil
	})
	if err != nil {
		return ReleaseResult{}, err
	}
	if outcomeErr != nil {
		return ReleaseResult{}, outcomeErr
	}
	return out, nil
}

func (s *Service) releaseInTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, reference string, outcomeErr *error) (ReleaseResult, error) {
	record, found, err := loadQuarantineRecordForUpdate(ctx, tx, reference)
	if err != nil {
		return ReleaseResult{}, err
	}
	if !found {
		*outcomeErr = domain.ErrNotFound
		return ReleaseResult{}, s.auditReleaseRefusal(ctx, tx, actor, requestID, "not_found")
	}
	if authErr := s.authorize(actor); authErr != nil {
		*outcomeErr = authErr
		return ReleaseResult{}, s.auditReleaseRefusal(ctx, tx, actor, requestID, "forbidden")
	}
	if record.State != StateQuarantined {
		*outcomeErr = domain.ErrConflict
		return ReleaseResult{}, s.auditReleaseRefusal(ctx, tx, actor, requestID, "already_released")
	}
	result, err := s.releaseLoaded(ctx, tx, actor, requestID, record)
	if err != nil {
		return ReleaseResult{}, err
	}
	if !result.Released {
		if auditErr := s.auditReleaseRefusal(ctx, tx, actor, requestID, reasonReleaseBlocked); auditErr != nil {
			return ReleaseResult{}, auditErr
		}
	}
	return result, nil
}

func (s *Service) auditReleaseRefusal(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, reason string) error {
	return s.recordRefusalFor(ctx, tx, actor, requestID, targetKindQuarantine, purposeScreening, reason)
}

func (s *Service) releaseLoaded(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, record QuarantineRecord) (ReleaseResult, error) {
	draft, found, err := s.party.LoadDraftTx(ctx, tx, record.DraftReference, true)
	if err != nil {
		return ReleaseResult{}, err
	}
	if !found {
		return ReleaseResult{}, fmt.Errorf("load quarantine draft %s: not found", record.DraftReference)
	}
	row := rowFromDraft(record, draft)
	issues, err := s.releaseIssues(ctx, tx, row)
	if err != nil {
		return ReleaseResult{}, err
	}
	return s.releaseRecord(ctx, tx, actor, requestID, record, row, issues)
}

func (s *Service) releaseRecord(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string,
	record QuarantineRecord, row RowInput, issues []PreviewIssue) (ReleaseResult, error) {
	result := ReleaseResult{
		Reference: record.Reference, State: record.State, Released: false,
		Verified: record.Verified, Dormant: record.Dormant, TIN: record.TIN, Issues: issues,
	}
	count, err := activeRegisterCount(ctx, tx)
	if err != nil {
		return ReleaseResult{}, err
	}
	result.ActiveCount = count
	if len(issues) > 0 {
		return result, nil
	}
	tin := derefTrim(row.TIN)
	key, full, err := duplicate.NormalizeKey(subjectFromRow(row), s.pack)
	if err != nil || !full {
		return ReleaseResult{}, fmt.Errorf("release quarantine %s: identity key is incomplete", record.Reference)
	}
	now := s.clock.Now().UTC()
	taxpayerRef := "taxpayer-" + strings.ToLower(rand.Text())
	partyRef := "migrated-party-" + strings.ToLower(rand.Text())
	if err := insertAdmittedTaxpayer(ctx, tx, taxpayerRef, partyRef, tin, now); err != nil {
		return ReleaseResult{}, err
	}
	if err := insertActiveIdentity(ctx, tx, activeIdentityRecord{
		key: key, officialName: derefTrim(row.OfficialName), application: taxpayerRef,
		office: record.Office, packVersion: s.pack.Edition, now: now,
	}); err != nil {
		return ReleaseResult{}, err
	}
	if err := markQuarantineReleased(ctx, tx, record.Reference, taxpayerRef, now); err != nil {
		return ReleaseResult{}, err
	}
	if err := s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
		Target: record.Reference, TargetKind: targetKindQuarantine, TargetRevision: 1,
		Action: actionReleased, Actor: actor.ID, Office: record.Office, Outcome: outcomeSuccess,
		PreviousState: StateQuarantined, NextState: StateReleased,
		ChangedFields: []string{FieldState, "verified", "dormant", "taxpayer_reference"},
		Purpose:       purposeScreening, Channel: channelForActor(actor), CorrelationReference: requestID,
	}); err != nil {
		return ReleaseResult{}, err
	}
	count, err = activeRegisterCount(ctx, tx)
	if err != nil {
		return ReleaseResult{}, err
	}
	result.State = StateReleased
	result.Released = true
	result.Verified = true
	result.Dormant = false
	result.TaxpayerReference = taxpayerRef
	result.TIN = tin
	result.ActiveCount = count
	result.Issues = []PreviewIssue{}
	return result, nil
}

func (s *Service) releaseIssues(ctx context.Context, tx pgx.Tx, row RowInput) ([]PreviewIssue, error) {
	var issues []PreviewIssue
	tin, tinOK := validateRowTIN(row, s.pack, &issues)
	key, keyOK := validateRowKey(row, s.pack, &issues)
	if tinOK {
		if err := checkTINReservation(ctx, tx, tin, &issues); err != nil {
			return nil, err
		}
	}
	if keyOK {
		registered, err := identityRegistered(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		if registered {
			issues = append(issues, PreviewIssue{Field: FieldDocumentNumber, Reason: ReasonAlreadyRegistered,
				Detail: "identifier is already assigned in the register"})
		}
	}
	return issues, nil
}

func rowFromDraft(record QuarantineRecord, draft party.Draft) RowInput {
	profile := draft.Profile
	tin := strings.TrimSpace(record.TIN)
	kind := strings.TrimSpace(record.Kind)
	row := RowInput{
		TIN:  optionalTrim(&tin),
		Kind: optionalTrim(&kind),
	}
	if draft.Kind == kindOrganisation {
		name := derefTrim(profile.RegisteredName)
		if name == "" {
			name = derefTrim(profile.TradingName)
		}
		row.OfficialName = optionalTrim(&name)
	} else {
		name := joinOfficialName(profile.GivenNames, profile.FamilyName)
		row.OfficialName = optionalTrim(&name)
	}
	if profile.Identity != nil {
		row.Issuer = optionalTrim(profile.Identity.IssuingCountry)
		row.DocumentKind = optionalTrim(profile.Identity.DocumentKind)
		row.DocumentNumber = optionalTrim(profile.Identity.DocumentNumber)
	}
	return row
}

func joinOfficialName(given, family *string) string {
	parts := make([]string, 0, 2)
	if value := derefTrim(given); value != "" {
		parts = append(parts, value)
	}
	if value := derefTrim(family); value != "" {
		parts = append(parts, value)
	}
	return strings.Join(parts, " ")
}

// ActiveRegisterCount returns the number of active taxpayers in the register.
// Quarantined records are never inserted as taxpayers, so they contribute
// zero to this count.
func (s *Service) ActiveRegisterCount(ctx context.Context) (int64, error) {
	var count int64
	if err := s.store.QueryRow(ctx,
		`SELECT count(*) FROM taxpayer WHERE status = 'active'`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count active register: %w", err)
	}
	return count, nil
}

func activeRegisterCount(ctx context.Context, db store.DBTX) (int64, error) {
	var count int64
	if err := db.QueryRow(ctx,
		`SELECT count(*) FROM taxpayer WHERE status = 'active'`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count active register: %w", err)
	}
	return count, nil
}

func insertAdmittedTaxpayer(ctx context.Context, db store.DBTX, reference, partyRef, tin string, now time.Time) error {
	_, err := db.Exec(ctx,
		`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		 VALUES ($1, $2, $3, $4, 'active', $5)`,
		reference, partyRef, tin, now.Format(time.DateOnly), now,
	)
	if err != nil {
		return fmt.Errorf("insert admitted taxpayer: %w", err)
	}
	return nil
}

type activeIdentityRecord struct {
	party, birthDate string
	key              duplicate.Key
	officialName     string
	application      string
	office           string
	packVersion      string
	now              time.Time
}

func insertActiveIdentity(ctx context.Context, db store.DBTX, rec activeIdentityRecord) error {
	reference := "identity-" + strings.ToLower(rand.Text())
	_, err := db.Exec(ctx,
		`INSERT INTO identity_record
		 (reference, kind, issuer, document_kind, number, official_name, alias, birth_date,
		  locality, application, revision, lineage, party, office, state, pack_version,
		  created_at, updated_at)
		 VALUES ($1, $2, $3, $4, $5, $6, '', $12, '', $7, 1, $7, $8, $9, 'active', $10, $11, $11)`,
		reference, rec.key.Kind, rec.key.Issuer, rec.key.DocumentKind, rec.key.Number,
		rec.officialName, rec.application, cmp.Or(rec.party, rec.application), rec.office, rec.packVersion, rec.now, rec.birthDate,
	)
	if err != nil {
		return fmt.Errorf("insert active identity: %w", err)
	}
	return nil
}

// release serves the release route: a blank reference is a malformed request.
func (s *Service) release(ctx context.Context, actor auth.Principal, requestID string, in ReleaseRequest) (ReleaseResult, error) {
	reference := strings.TrimSpace(in.Reference)
	if reference == "" {
		return ReleaseResult{}, domain.ErrBadRequest
	}
	return s.Release(ctx, actor, requestID, reference)
}
