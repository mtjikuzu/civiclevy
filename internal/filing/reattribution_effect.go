package filing

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Return copy facts fixed by F5i.
const (
	// ReturnKindCopy is the immutable version kind created when a return is
	// copied to another period of the same taxpayer.
	ReturnKindCopy = "copy"

	returnVersionCauseCopied = "copy"
)

type reattributionSubject struct {
	payload ReattributionPayload
	target  obligationRecord
}

type reattributionSourceVersion struct {
	channel              string
	content              json.RawMessage
	contentDigest        string
	nilReturn            bool
	acknowledgedWarnings []byte
	submittedBy          string
	onBehalfOf           string
	filedAt              time.Time
	filedOn              string
}

type reattributionCopy struct {
	actor           string
	reason          string
	now             time.Time
	target          obligationRecord
	source          reattributionSourceVersion
	targetReturnRef string
}

func checkReattributionSubjectChanged(ctx context.Context, tx pgx.Tx,
	d decisionContext,
) (reattributionSubject, error) {
	payload, err := decodeReattributionPayload(d.req)
	if err != nil {
		return reattributionSubject{}, err
	}
	if err := checkCancellationSubjectChanged(ctx, tx, d.req, d.cancellation); err != nil {
		return reattributionSubject{}, err
	}
	target, err := loadReattributionTarget(ctx, tx, d.record.TaxpayerReference,
		d.record.ReturnType, payload.TargetObligation)
	if err != nil {
		return reattributionSubject{}, err
	}
	return reattributionSubject{payload: payload, target: target}, nil
}

func (s *RequestService) applyReattributionDecision(ctx context.Context, tx pgx.Tx,
	d *decisionContext, subject reattributionSubject,
) (decisionEffect, error) {
	if err := s.applyReattributionApproval(ctx, tx, *d, subject); err != nil {
		return decisionEffect{}, err
	}
	if err := moveRequestState(ctx, tx, &d.req, RequestStateApproved,
		requestCauseApproved, d.actor, d.now); err != nil {
		return decisionEffect{}, err
	}
	return decisionEffect{}, nil
}

func (s *RequestService) applyReattributionApproval(ctx context.Context, tx pgx.Tx,
	d decisionContext, subject reattributionSubject,
) error {
	if d.cancellation == nil {
		return cancellationSubjectChanged()
	}
	cancellation := CancellationPayload{
		Version: subject.payload.Version, VersionRevision: subject.payload.VersionRevision,
	}
	if err := s.applyCancellationApproval(ctx, tx, d, cancellation); err != nil {
		return err
	}
	source, err := loadReattributionSourceVersion(ctx, tx,
		d.cancellation.returnRef, subject.payload.Version)
	if err != nil {
		return err
	}
	targetReturnRef, err := insertReattributionReturn(ctx, tx, subject.target)
	if err != nil {
		return err
	}
	if err := s.insertReattributionCopy(ctx, tx, reattributionCopy{
		actor: string(d.actor.ID), reason: d.req.Reason, now: d.now,
		target: subject.target, source: source, targetReturnRef: targetReturnRef,
	}); err != nil {
		return err
	}
	if err := copyReattributionSchedules(ctx, tx, d.cancellation.returnRef,
		subject.payload.Version, targetReturnRef); err != nil {
		return err
	}
	if err := moveObligationToFiled(ctx, tx, returnSubmissionRecord{
		taxReturn:  Return{Reference: targetReturnRef},
		obligation: subject.target.Obligation,
	}, d.actor, d.now, source.filedOn); err != nil {
		return err
	}
	if err := assessReleasedVersion(ctx, tx, s.pack, targetReturnRef, 1, d.now); err != nil {
		return fmt.Errorf("assess reattributed copy %s/v1: %w", targetReturnRef, err)
	}
	return nil
}

func loadReattributionSourceVersion(ctx context.Context, tx pgx.Tx,
	returnRef string, versionNo int,
) (reattributionSourceVersion, error) {
	var source reattributionSourceVersion
	err := tx.QueryRow(ctx,
		`SELECT channel, content, content_digest, nil, acknowledged_warnings,
		        submitted_by, on_behalf_of, filed_at, filed_on
		 FROM return_version WHERE "return" = $1 AND version_no = $2`,
		returnRef, versionNo).Scan(
		&source.channel, &source.content, &source.contentDigest, &source.nilReturn,
		&source.acknowledgedWarnings, &source.submittedBy, &source.onBehalfOf,
		&source.filedAt, &source.filedOn)
	if errors.Is(err, pgx.ErrNoRows) {
		return reattributionSourceVersion{}, domain.NewConflict(
			domain.ReasonInvalidState, cancellationPointerVersion,
			"the source return has no standing version to copy")
	}
	if err != nil {
		return reattributionSourceVersion{}, fmt.Errorf(
			"load source version %s/v%d for reattribution: %w", returnRef, versionNo, err)
	}
	source.filedAt = source.filedAt.UTC()
	return source, nil
}

func insertReattributionReturn(ctx context.Context, tx pgx.Tx,
	target obligationRecord,
) (string, error) {
	reference := returnReferencePrefix + strings.ToLower(rand.Text())
	_, err := tx.Exec(ctx,
		`INSERT INTO tax_return
		 (reference, obligation, registration_reference, return_type, revision)
		 VALUES ($1, $2, $3, $4, 1)`,
		reference, target.Reference, target.RegistrationReference, target.ReturnType)
	if err != nil {
		if isUniqueReturnViolation(err) {
			return "", targetAlreadyFiled()
		}
		return "", fmt.Errorf("insert reattributed return for %s: %w", target.Reference, err)
	}
	return reference, nil
}

func (s *RequestService) insertReattributionCopy(ctx context.Context, tx pgx.Tx,
	in reattributionCopy,
) error {
	definition, found := s.pack.ReturnDefinition(in.target.ReturnType,
		in.target.PeriodStart)
	if !found {
		return fmt.Errorf("reattribution target %s has no return definition in force",
			in.target.Reference)
	}
	_, err := tx.Exec(ctx,
		`INSERT INTO return_version
		 ("return", version_no, kind, prior_version, state, channel, definition_code,
		  definition_version, content, content_digest, nil, reason, acknowledged_warnings,
		  submitted_by, on_behalf_of, filed_at, filed_on, revision)
		 VALUES ($1, 1, $2, 0, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, 1)`,
		in.targetReturnRef, ReturnKindCopy, ReturnStateSubmitted, in.source.channel,
		definition.ReturnType, definition.Version, in.source.content,
		in.source.contentDigest, in.source.nilReturn, in.reason,
		in.source.acknowledgedWarnings, in.source.submittedBy, in.source.onBehalfOf,
		in.source.filedAt, in.source.filedOn)
	if err != nil {
		return fmt.Errorf("insert reattributed copy %s/v1: %w", in.targetReturnRef, err)
	}
	if err := appendReturnVersionHistoryRow(ctx, tx, versionHistoryRow{
		returnRef: in.targetReturnRef, versionNo: 1,
		toState: ReturnStateSubmitted, cause: returnVersionCauseCopied,
		actor: in.actor, now: in.now.UTC(),
	}); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx,
		`UPDATE tax_return SET latest_version_no = 1, revision = revision + 1
		 WHERE reference = $1`, in.targetReturnRef)
	if err != nil {
		return fmt.Errorf("advance reattributed return %s: %w", in.targetReturnRef, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("advance reattributed return %s: return disappeared",
			in.targetReturnRef)
	}
	return nil
}

func copyReattributionSchedules(ctx context.Context, tx pgx.Tx,
	sourceReturn string, sourceVersion int, targetReturn string,
) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO return_schedule_row
		 ("return", version_no, schedule_code, row_no, row_key, content)
		 SELECT $1, 1, schedule_code, row_no, row_key, content
		 FROM return_schedule_row
		 WHERE "return" = $2 AND version_no = $3`,
		targetReturn, sourceReturn, sourceVersion)
	if err != nil {
		return fmt.Errorf("copy schedule rows from %s/v%d to %s/v1: %w",
			sourceReturn, sourceVersion, targetReturn, err)
	}
	return nil
}
