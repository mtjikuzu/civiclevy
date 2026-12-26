package filing

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// ActionDeemedAssessmentApproved is the Filing event published when an
	// enforcement manager approves a deemed assessment.
	ActionDeemedAssessmentApproved = "deemed_assessment_approved"
	// SchemaDeemedAssessmentApproved names the approved payload.
	SchemaDeemedAssessmentApproved = "DeemedAssessmentApproved"

	returnVersionCauseDeemed = "deemed_assessment"
)

// DeemedAssessmentApprovedPayload is the typed payload of a
// deemed_assessment_approved event. ActualVersion is set when an actual
// return later replaces the deemed version.
type DeemedAssessmentApprovedPayload struct {
	Obligation    string `json:"obligation"`
	DeemedVersion int    `json:"deemed_version"`
	ActualVersion int    `json:"actual_version,omitempty"`
}

// Schema names the version 1 deemed_assessment_approved payload.
func (DeemedAssessmentApprovedPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaDeemedAssessmentApproved)
}

type deemedVersionContent struct {
	definition countrypack.ReturnDefinition
	content    []byte
	digest     string
	rows       []scheduleRowInsert
}

func (s *RequestService) deemedCompletingSubject(ctx context.Context, tx pgx.Tx,
	d decisionContext,
) (completingSubject, error) {
	return completingSubject{}, s.checkDeemedAssessmentSubject(ctx, tx, d)
}

func (s *RequestService) checkDeemedAssessmentSubject(ctx context.Context, tx pgx.Tx,
	d decisionContext,
) error {
	record, err := loadDeemedDecisionRecord(ctx, tx, d.req.Reference)
	if err != nil {
		return err
	}
	if record.ResultingVersion != 0 {
		return domain.NewConflict(domain.ReasonInvalidState, requestPointerRequest,
			"the deemed assessment already produced a return version")
	}
	if err := requireReadyDeemedObligation(d.record); err != nil {
		return err
	}
	if d.record.FiledReturn != "" || !isTimeDrivenObligationState(d.record.State) {
		return requestChanged()
	}
	if d.record.Revision != d.req.SubjectRevision {
		onlyClock, err := onlyClockRevisionChangesAllow(ctx, tx, d.record.Reference,
			d.req.SubjectRevision, d.record.Revision,
			obligationCauseOpened, obligationCauseOverdue, obligationCauseEscalated)
		if err != nil {
			return err
		}
		if !onlyClock {
			return requestChanged()
		}
	}
	return checkDeemedEligibility(ctx, tx, s.pack, d.record, d.day)
}

func (s *RequestService) applyDeemedAssessmentApproval(ctx context.Context, tx pgx.Tx,
	d *decisionContext,
) error {
	record, err := loadDeemedDecisionRecord(ctx, tx, d.req.Reference)
	if err != nil {
		return err
	}
	resolved, err := s.deemedVersionContent(d.record, record)
	if err != nil {
		return err
	}
	returnRef, standing, latest, err := lockOrCreateDeemedReturn(ctx, tx, d.record)
	if err != nil {
		return err
	}
	versionNo := latest + 1
	if err := insertDeemedReturnVersion(ctx, tx, d, resolved, returnRef, versionNo, standing); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx,
		`UPDATE deemed_assessment SET resulting_version = $2
		 WHERE request = $1 AND resulting_version = 0`, d.req.Reference, versionNo)
	if err != nil {
		return fmt.Errorf("record deemed assessment result %s: %w", d.req.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonInvalidState, requestPointerRequest,
			"the deemed assessment already produced a return version")
	}
	if _, err := NewAssessmentService(s.store, s.pack, s.clock).
		assessVersionTx(ctx, tx, returnRef, versionNo); err != nil {
		return err
	}
	return publishDeemedAssessmentApproved(ctx, tx, d, versionNo)
}

func loadDeemedDecisionRecord(ctx context.Context, tx pgx.Tx,
	requestRef string,
) (deemedAssessmentRecord, error) {
	var record deemedAssessmentRecord
	err := tx.QueryRow(ctx,
		`SELECT request, obligation, basis, baseline_return, baseline_version,
		        content, resulting_version
		 FROM deemed_assessment WHERE request = $1 FOR UPDATE`, requestRef).
		Scan(&record.Request, &record.Obligation, &record.Basis,
			&record.BaselineReturn, &record.BaselineVersion, &record.Content,
			&record.ResultingVersion)
	if errors.Is(err, pgx.ErrNoRows) {
		return deemedAssessmentRecord{}, fmt.Errorf(
			"deemed assessment %s has no estimate row", requestRef)
	}
	if err != nil {
		return deemedAssessmentRecord{}, fmt.Errorf(
			"load deemed assessment %s: %w", requestRef, err)
	}
	return record, nil
}

func (s *RequestService) deemedVersionContent(rec obligationRecord,
	record deemedAssessmentRecord,
) (deemedVersionContent, error) {
	definition, found := s.pack.ReturnDefinition(rec.ReturnType, rec.PeriodStart)
	if !found {
		return deemedVersionContent{}, fmt.Errorf(
			"no return definition is in force for return type %s at %s",
			rec.ReturnType, rec.PeriodStart)
	}
	fields, err := decodeDeemedContent(record.Content)
	if err != nil {
		return deemedVersionContent{}, err
	}
	canonical, digest, rows, err := canonicalSubmittedContent(definition, s.pack,
		ReturnDraftContent{Fields: fields}, false)
	if err != nil {
		return deemedVersionContent{}, fmt.Errorf(
			"canonicalise deemed assessment %s: %w", record.Request, err)
	}
	return deemedVersionContent{
		definition: definition, content: canonical, digest: digest, rows: rows,
	}, nil
}

func lockOrCreateDeemedReturn(ctx context.Context, tx pgx.Tx,
	rec obligationRecord,
) (string, int, int, error) {
	var reference string
	var standing, latest int
	err := tx.QueryRow(ctx,
		`SELECT reference, standing_version, latest_version_no
		 FROM tax_return WHERE obligation = $1 FOR UPDATE`, rec.Reference).
		Scan(&reference, &standing, &latest)
	if !errors.Is(err, pgx.ErrNoRows) {
		if err != nil {
			return "", 0, 0, fmt.Errorf(
				"lock return for obligation %s: %w", rec.Reference, err)
		}
		return reference, standing, latest, nil
	}
	reference = returnReferencePrefix + strings.ToLower(rand.Text())
	if _, err := tx.Exec(ctx,
		`INSERT INTO tax_return
		 (reference, obligation, registration_reference, return_type, revision)
		 VALUES ($1, $2, $3, $4, 1)`,
		reference, rec.Reference, rec.RegistrationReference, rec.ReturnType); err != nil {
		return "", 0, 0, fmt.Errorf("insert return for deemed obligation %s: %w",
			rec.Reference, err)
	}
	return reference, 0, 0, nil
}

func insertDeemedReturnVersion(ctx context.Context, tx pgx.Tx, d *decisionContext,
	resolved deemedVersionContent, returnRef string, versionNo, priorVersion int,
) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO return_version
		 ("return", version_no, kind, prior_version, state, channel, definition_code,
		  definition_version, content, content_digest, nil, reason, acknowledged_warnings,
		  submitted_by, on_behalf_of, filed_at, filed_on, revision)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, false, $11, '[]'::jsonb,
		         $12, '', $13, $14, 1)`,
		returnRef, versionNo, ReturnKindDeemed, priorVersion, ReturnStateSubmitted,
		ReturnChannelAPI, resolved.definition.ReturnType, resolved.definition.Version,
		resolved.content, resolved.digest, d.req.Reason, d.actor.ID.String(),
		d.now.UTC(), d.day)
	if err != nil {
		return fmt.Errorf("insert deemed return version %s/v%d: %w",
			returnRef, versionNo, err)
	}
	if err := insertScheduleRows(ctx, tx, returnRef, versionNo, resolved.rows); err != nil {
		return err
	}
	if err := appendReturnVersionHistoryRow(ctx, tx, versionHistoryRow{
		returnRef: returnRef, versionNo: versionNo,
		toState: ReturnStateSubmitted, cause: returnVersionCauseDeemed,
		actor: d.actor.ID.String(), now: d.now.UTC(),
	}); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx,
		`UPDATE tax_return SET latest_version_no = $2, revision = revision + 1
		 WHERE reference = $1`, returnRef, versionNo)
	if err != nil {
		return fmt.Errorf("advance return %s for deemed version: %w", returnRef, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("advance return %s for deemed version: return disappeared", returnRef)
	}
	return nil
}

func publishDeemedAssessmentApproved(ctx context.Context, tx pgx.Tx,
	d *decisionContext, versionNo int,
) error {
	revision, err := handoffEventRevision(ctx, tx, d.record.RegistrationReference)
	if err != nil {
		return err
	}
	sequence, err := nextObligationEventSequence(ctx, tx,
		d.record.RegistrationReference, revision)
	if err != nil {
		return err
	}
	event, err := NewEvent(
		fmt.Sprintf("deemed-assessment-approved:%s:v%d", d.req.Reference, versionNo),
		ActionDeemedAssessmentApproved, d.record.RegistrationReference,
		revision, sequence, d.now, DeemedAssessmentApprovedPayload{
			Obligation: d.record.Reference, DeemedVersion: versionNo,
		})
	if err != nil {
		return fmt.Errorf("build deemed_assessment_approved event for %s: %w",
			d.req.Reference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append deemed_assessment_approved event for %s: %w",
			d.req.Reference, err)
	}
	return nil
}
