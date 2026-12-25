package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
)

// Return version facts for arithmetic auto-correction.
const (
	// ReturnKindAutoCorrection is the immutable version kind created when
	// assessment corrects a declared total within the pack tolerance.
	ReturnKindAutoCorrection = "auto_correction"
	// ReturnStateReplaced is the processing state of a version replaced by
	// its auto-correction.
	ReturnStateReplaced = "replaced"

	returnVersionCauseAutoCorrected = "auto_corrected"
)

type autoCorrectionContent struct {
	content []byte
	digest  string
	rows    []scheduleRowInsert
}

func assessmentCorrectionContent(definition countrypack.ReturnDefinition,
	pack *countrypack.Pack, content ReturnVersionContent,
	corrections []formula.Correction, record assessmentVersionRecord,
) (*autoCorrectionContent, error) {
	if len(corrections) == 0 {
		return nil, nil
	}
	fields := make(map[string]json.RawMessage, len(content.Fields)+len(corrections))
	for id, raw := range content.Fields {
		fields[id] = raw
	}
	for _, correction := range corrections {
		raw, err := json.Marshal(correction.Corrected.String())
		if err != nil {
			return nil, fmt.Errorf("encode corrected field %s on %s/v%d: %w",
				correction.Target, record.returnRef, record.versionNo, err)
		}
		fields[correction.Target] = raw
	}
	canonical, digest, rows, err := canonicalSubmittedContent(definition, pack,
		ReturnDraftContent{Fields: fields, Schedules: content.Schedules}, record.nil)
	if err != nil {
		return nil, fmt.Errorf("canonicalise auto corrected content for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	return &autoCorrectionContent{content: canonical, digest: digest, rows: rows}, nil
}

func replaceWithAutoCorrection(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, input assessmentInput, now time.Time,
) (int, error) {
	if input.corrected == nil {
		return 0, errors.New("auto correction assessment has no corrected content")
	}
	if err := moveVersionToReplaced(ctx, tx, record, now); err != nil {
		return 0, err
	}
	if err := publishReturnAssessed(ctx, tx, record, input); err != nil {
		return 0, err
	}
	return insertAutoCorrectionVersion(ctx, tx, record, input, now)
}

func moveVersionToReplaced(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, now time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE return_version SET state = $3, revision = revision + 1
		 WHERE "return" = $1 AND version_no = $2 AND state = $4`,
		record.returnRef, record.versionNo, ReturnStateReplaced, ReturnStateSubmitted)
	if err != nil {
		return fmt.Errorf("replace return version %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("replace return version %s/v%d: state changed concurrently",
			record.returnRef, record.versionNo)
	}
	return appendReturnVersionTransition(ctx, tx, returnVersionTransition{
		returnRef: record.returnRef, versionNo: record.versionNo,
		fromState: ReturnStateSubmitted, toState: ReturnStateReplaced,
		cause: returnVersionCauseAutoCorrected, actor: assessmentActor, now: now,
	})
}

func insertAutoCorrectionVersion(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, input assessmentInput, now time.Time,
) (int, error) {
	versionNo := record.latestVersionNo + 1
	if _, err := tx.Exec(ctx,
		`INSERT INTO return_version
		 ("return", version_no, kind, prior_version, state, channel, definition_code,
		  definition_version, content, content_digest, nil, reason, acknowledged_warnings,
		  submitted_by, on_behalf_of, filed_at, filed_on, revision)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, '', $12, $13, $14,
		         $15, $16, 1)`,
		record.returnRef, versionNo, ReturnKindAutoCorrection, record.versionNo,
		ReturnStateSubmitted, record.channel, record.definitionCode,
		record.definitionVersion, input.corrected.content, input.corrected.digest,
		record.nil, record.acknowledgedWarnings, record.submittedBy, record.onBehalfOf,
		record.filedAt.UTC(), record.filedOn); err != nil {
		return 0, fmt.Errorf("insert auto correction version %s/v%d: %w",
			record.returnRef, versionNo, err)
	}
	if err := insertScheduleRows(ctx, tx, record.returnRef, versionNo,
		input.corrected.rows); err != nil {
		return 0, err
	}
	if err := appendReturnVersionTransition(ctx, tx, returnVersionTransition{
		returnRef: record.returnRef, versionNo: versionNo,
		toState: ReturnStateSubmitted, cause: returnVersionCauseAutoCorrected,
		actor: assessmentActor, now: now,
	}); err != nil {
		return 0, err
	}
	tag, err := tx.Exec(ctx,
		`UPDATE tax_return SET latest_version_no = $2, revision = revision + 1
		 WHERE reference = $1`, record.returnRef, versionNo)
	if err != nil {
		return 0, fmt.Errorf("advance tax return %s for auto correction: %w",
			record.returnRef, err)
	}
	if tag.RowsAffected() != 1 {
		return 0, fmt.Errorf("advance tax return %s for auto correction: return disappeared",
			record.returnRef)
	}
	if err := insertCorrectionItems(ctx, tx, record.returnRef, versionNo,
		input.corrections); err != nil {
		return 0, err
	}
	return versionNo, nil
}

func insertCorrectionItems(ctx context.Context, tx pgx.Tx, returnRef string,
	versionNo int, corrections []formula.Correction,
) error {
	for _, correction := range corrections {
		if _, err := tx.Exec(ctx,
			`INSERT INTO correction_item
			 ("return", version_no, pointer, schedule_ref, original, corrected, difference)
			 VALUES ($1, $2, $3, '', $4, $5, $6)`,
			returnRef, versionNo, correction.Pointer,
			correction.Original.MinorUnits(), correction.Corrected.MinorUnits(),
			correction.Difference.MinorUnits()); err != nil {
			return fmt.Errorf("insert correction item %s/v%d %s: %w",
				returnRef, versionNo, correction.Pointer, err)
		}
	}
	return nil
}

type returnVersionTransition struct {
	returnRef string
	versionNo int
	fromState string
	toState   string
	cause     string
	actor     string
	now       time.Time
}

func appendReturnVersionTransition(ctx context.Context, tx pgx.Tx,
	transition returnVersionTransition,
) error {
	var sequence int
	if err := tx.QueryRow(ctx,
		`SELECT COALESCE(MAX(sequence), 0) + 1 FROM return_version_history
		 WHERE "return" = $1 AND version_no = $2`,
		transition.returnRef, transition.versionNo).Scan(&sequence); err != nil {
		return fmt.Errorf("next version history sequence for %s/v%d: %w",
			transition.returnRef, transition.versionNo, err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO return_version_history
		 ("return", version_no, sequence, from_state, to_state, cause, actor, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		transition.returnRef, transition.versionNo, sequence, transition.fromState,
		transition.toState, transition.cause, transition.actor, transition.now); err != nil {
		return fmt.Errorf("append version history for %s/v%d: %w",
			transition.returnRef, transition.versionNo, err)
	}
	return nil
}
