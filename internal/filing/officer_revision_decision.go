package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const returnVersionCauseOfficerRevision = "officer_revision"

type officerRevisionSubject struct {
	returnRef         string
	standingVersion   int
	latestVersionNo   int
	returnRevision    int
	office            string
	segment           string
	viewState         string
	taxpayerReference string
	standing          revisionStandingVersion
	payload           OfficerRevisionPayload
}

func officerRevisionChanged() error {
	return domain.NewConflict(domain.ReasonRequestChanged, revisionPointerVersion,
		"the standing version changed after the revision was proposed")
}

func loadReturnDecisionRecord(ctx context.Context, tx pgx.Tx,
	returnRef string,
) (obligationRecord, error) {
	var obligationRef string
	err := tx.QueryRow(ctx,
		`SELECT obligation FROM tax_return WHERE reference = $1`, returnRef).
		Scan(&obligationRef)
	if errors.Is(err, pgx.ErrNoRows) {
		return obligationRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return obligationRecord{}, fmt.Errorf(
			"load return %s obligation for decision: %w", returnRef, err)
	}
	record, found, err := loadObligationForRequest(ctx, tx, obligationRef)
	if err != nil {
		return obligationRecord{}, err
	}
	if !found {
		return obligationRecord{}, domain.ErrNotFound
	}
	return record, nil
}

func loadOfficerRevisionSubject(ctx context.Context, tx pgx.Tx,
	req Request, payload OfficerRevisionPayload,
) (officerRevisionSubject, error) {
	var subject officerRevisionSubject
	subject.returnRef = req.SubjectReference
	subject.payload = payload
	err := tx.QueryRow(ctx,
		`SELECT tr.standing_version, tr.latest_version_no, tr.revision,
		        COALESCE(rv.office, ''), COALESCE(rv.segment, ''),
		        COALESCE(rv.view_state, ''), COALESCE(rv.taxpayer_reference, '')
		 FROM tax_return tr
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE tr.reference = $1
		 FOR UPDATE OF tr`, req.SubjectReference).Scan(
		&subject.standingVersion, &subject.latestVersionNo, &subject.returnRevision,
		&subject.office, &subject.segment, &subject.viewState,
		&subject.taxpayerReference)
	if errors.Is(err, pgx.ErrNoRows) {
		return officerRevisionSubject{}, domain.ErrNotFound
	}
	if err != nil {
		return officerRevisionSubject{}, fmt.Errorf(
			"load return %s for officer revision decision: %w", req.SubjectReference, err)
	}
	if payload.Version < 1 || subject.standingVersion != payload.Version ||
		subject.latestVersionNo != payload.Version {
		return officerRevisionSubject{}, officerRevisionChanged()
	}
	standing, err := loadLockedStandingVersionForDecision(ctx, tx,
		req.SubjectReference, payload.Version)
	if err != nil {
		return officerRevisionSubject{}, err
	}
	if standing.state != ReturnStatePosted || standing.revision != payload.VersionRevision {
		return officerRevisionSubject{}, officerRevisionChanged()
	}
	subject.standing = standing
	return subject, nil
}

func loadLockedStandingVersionForDecision(ctx context.Context, tx pgx.Tx,
	returnRef string, version int,
) (revisionStandingVersion, error) {
	var standing revisionStandingVersion
	err := tx.QueryRow(ctx,
		`SELECT state, revision, channel, definition_code, definition_version,
		        content, content_digest, nil
		 FROM return_version
		 WHERE "return" = $1 AND version_no = $2
		 FOR UPDATE`, returnRef, version).Scan(
		&standing.state, &standing.revision, &standing.channel,
		&standing.definitionCode, &standing.definitionVersion,
		&standing.content, &standing.contentDigest, &standing.nilReturn)
	if errors.Is(err, pgx.ErrNoRows) {
		return revisionStandingVersion{}, officerRevisionChanged()
	}
	if err != nil {
		return revisionStandingVersion{}, fmt.Errorf(
			"load standing version %s/v%d for decision: %w", returnRef, version, err)
	}
	return standing, nil
}

func decodeOfficerRevisionPayload(req Request) (OfficerRevisionPayload, error) {
	var payload OfficerRevisionPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return OfficerRevisionPayload{}, fmt.Errorf(
			"decode officer revision payload for %s: %w", req.Reference, err)
	}
	return payload, nil
}

func (s *RequestService) applyOfficerRevisionApproval(ctx context.Context, tx pgx.Tx,
	d *decisionContext, subject officerRevisionSubject,
) (int, error) {
	definition, err := revisionDefinition(s.pack, subject.standing)
	if err != nil {
		return 0, err
	}
	canonical, digest, rows, err := canonicalSubmittedContent(definition, s.pack,
		ReturnDraftContent{
			Fields:    subject.payload.Content.Fields,
			Schedules: subject.payload.Content.Schedules,
		}, subject.standing.nilReturn)
	if err != nil {
		return 0, fmt.Errorf("canonicalise officer revision content for %s: %w",
			subject.returnRef, err)
	}
	versionNo := subject.latestVersionNo + 1
	if err := insertOfficerRevisionVersion(ctx, tx, d, subject, definition.Version,
		versionNo, canonical, digest); err != nil {
		return 0, err
	}
	if err := insertScheduleRows(ctx, tx, subject.returnRef, versionNo, rows); err != nil {
		return 0, err
	}
	if err := appendReturnVersionHistoryRow(ctx, tx, versionHistoryRow{
		returnRef: subject.returnRef, versionNo: versionNo,
		toState: ReturnStateSubmitted, cause: returnVersionCauseOfficerRevision,
		actor: string(d.actor.ID), now: d.now.UTC(),
	}); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx,
		`UPDATE tax_return SET latest_version_no = $2, revision = revision + 1
		 WHERE reference = $1 AND standing_version = $3 AND latest_version_no = $3`,
		subject.returnRef, versionNo, subject.standingVersion)
	if err != nil {
		return 0, fmt.Errorf("advance return %s for officer revision: %w",
			subject.returnRef, err)
	}
	if tag.RowsAffected() != 1 {
		return 0, officerRevisionChanged()
	}
	return versionNo, nil
}

func insertOfficerRevisionVersion(ctx context.Context, tx pgx.Tx,
	d *decisionContext, subject officerRevisionSubject, definitionVersion, versionNo int,
	canonical []byte, digest string,
) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO return_version
		 ("return", version_no, kind, prior_version, state, channel, definition_code,
		  definition_version, content, content_digest, nil, reason, acknowledged_warnings,
		  submitted_by, on_behalf_of, filed_at, filed_on, revision)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, '[]'::jsonb,
		         $13, $14, $15, $16, 1)`,
		subject.returnRef, versionNo, ReturnKindOfficerRevision,
		subject.standingVersion, ReturnStateSubmitted, subject.standing.channel,
		subject.standing.definitionCode, definitionVersion, canonical, digest,
		subject.standing.nilReturn, d.req.Reason, string(d.actor.ID),
		subject.taxpayerReference, d.now.UTC(), d.day)
	if err != nil {
		return fmt.Errorf("insert officer revision version %s/v%d: %w",
			subject.returnRef, versionNo, err)
	}
	return nil
}
