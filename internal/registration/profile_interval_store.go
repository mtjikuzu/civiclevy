package registration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func insertProfileEffectiveInterval(ctx context.Context, db store.DBTX, in profileIntervalRecordInput,
	recordedAt time.Time) (bool, error) {
	tag, err := db.Exec(ctx,
		`INSERT INTO profile_effective_interval
		 (party, revision, application, effective_date, recorded_at)
		 VALUES ($1, $2, $3, $4::date, $5)
		 ON CONFLICT (party, revision) DO NOTHING`,
		in.Party, in.Revision, in.Application, in.EffectiveDate, recordedAt,
	)
	if err != nil {
		return false, fmt.Errorf("insert profile effective interval: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func insertProfileEffectiveChange(ctx context.Context, db store.DBTX, in profileIntervalRecordInput,
	recordedAt time.Time, fieldPath string, before, after []byte) error {
	_, err := db.Exec(ctx,
		`INSERT INTO profile_effective_change
		 (party, revision, field_path, application, change_set, effective_date, recorded_at,
		  before_ciphertext, after_ciphertext)
		 VALUES ($1, $2, $3, $4, $5, $6::date, $7, $8, $9)
		 ON CONFLICT (party, revision, field_path) DO NOTHING`,
		in.Party, in.Revision, fieldPath, in.Application, in.ChangeSet,
		in.EffectiveDate, recordedAt, before, after,
	)
	if err != nil {
		return fmt.Errorf("insert profile effective change: %w", err)
	}
	return nil
}

const (
	intervalKeyParty         = "party"
	intervalKeyRevision      = "revision"
	intervalKeyApplication   = "application"
	intervalKeyChangeSet     = "change_set"
	intervalKeyEffectiveDate = "effective_date"
	intervalKeyRecordedAt    = "recorded_at"
	intervalKeyFieldPaths    = "field_paths"
)

func insertProfileIntervalHistory(ctx context.Context, db store.DBTX, in profileIntervalRecordInput,
	recordedAt time.Time, fieldPaths []string, channel string) error {
	metadata, err := json.Marshal(map[string]any{
		intervalKeyParty:         in.Party,
		intervalKeyRevision:      in.Revision,
		intervalKeyApplication:   in.Application,
		intervalKeyChangeSet:     in.ChangeSet,
		intervalKeyEffectiveDate: in.EffectiveDate,
		intervalKeyRecordedAt:    recordedAt.UTC().Format(time.RFC3339Nano),
		intervalKeyFieldPaths:    fieldPaths,
	})
	if err != nil {
		return fmt.Errorf("encode profile interval history metadata: %w", err)
	}
	basis := in.ChangeSet
	if basis == "" {
		basis = fmt.Sprintf("profile-interval-%s-%d", in.Party, in.Revision)
	}
	actor := string(in.Actor)
	if actor == "" {
		actor = "service"
	}
	office := in.Office
	if office == "" {
		office = fallbackOffice
	}
	if channel == "" {
		channel = channelStaff
	}
	_, err = db.Exec(ctx,
		`INSERT INTO history_record
		 (target, target_revision, action, actor, office, recorded_at, outcome,
		  previous_state, next_state, changed_fields, reason, purpose,
		  basis_reference, channel, correlation_reference, target_kind, metadata)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, '', '', $8, $9, $10, $11, $12, $13, $14, $15)`,
		in.Party, in.Revision, ActionProfileIntervalRecorded, actor, office, recordedAt,
		outcomeSuccess, fieldPaths, in.Reason, purposeProfileIntervals, basis, channel,
		in.RequestID, targetKindProfile, metadata,
	)
	if err != nil {
		return fmt.Errorf("write profile interval history: %w", err)
	}
	return nil
}

func loadEffectiveProfileAsOf(ctx context.Context, db store.DBTX, partyRef, effectiveDate string,
	cutoff any) (EffectiveProfile, bool, error) {
	var out EffectiveProfile
	var profileJSON []byte
	err := db.QueryRow(ctx,
		`SELECT i.party, i.revision, to_char(i.effective_date, 'YYYY-MM-DD'), i.recorded_at, v.profile
		 FROM profile_effective_interval i
		 JOIN party_profile_version v ON v.party = i.party AND v.revision = i.revision
		 WHERE i.party = $1
		   AND i.effective_date <= $2::date
		   AND ($3::timestamptz IS NULL OR i.recorded_at <= $3)
		 ORDER BY i.recorded_at DESC, i.effective_date DESC, i.revision DESC
		 LIMIT 1`,
		partyRef, effectiveDate, cutoff,
	).Scan(&out.Party, &out.Revision, &out.EffectiveDate, &out.RecordedAt, &profileJSON)
	if errors.Is(err, pgx.ErrNoRows) {
		return EffectiveProfile{}, false, nil
	}
	if err != nil {
		return EffectiveProfile{}, false, fmt.Errorf("load effective profile: %w", err)
	}
	out.RecordedAt = out.RecordedAt.UTC()
	if err := party.DecodeProfile(db, profileJSON, &out.Profile); err != nil {
		return EffectiveProfile{}, false, fmt.Errorf("decode effective profile: %w", err)
	}
	return out, true, nil
}

func loadProfileFieldFactsAsOf(ctx context.Context, db store.DBTX, partyRef, effectiveDate string,
	cutoff any) ([]storedFieldFactRow, error) {
	rows, err := db.Query(ctx,
		`SELECT party, revision, field_path, to_char(effective_date, 'YYYY-MM-DD'),
		        recorded_at, application, change_set, before_ciphertext, after_ciphertext
		 FROM profile_effective_change
		 WHERE party = $1
		   AND effective_date <= $2::date
		   AND ($3::timestamptz IS NULL OR recorded_at <= $3)
		 ORDER BY field_path, recorded_at DESC, effective_date DESC, revision DESC`,
		partyRef, effectiveDate, cutoff,
	)
	if err != nil {
		return nil, fmt.Errorf("load profile effective changes: %w", err)
	}
	defer rows.Close()
	out := make([]storedFieldFactRow, 0)
	for rows.Next() {
		var row storedFieldFactRow
		if err := rows.Scan(
			&row.Party, &row.Revision, &row.FieldPath, &row.EffectiveDate,
			&row.RecordedAt, &row.Application, &row.ChangeSet,
			&row.BeforeCipher, &row.AfterCipher,
		); err != nil {
			return nil, fmt.Errorf("scan profile effective change: %w", err)
		}
		row.RecordedAt = row.RecordedAt.UTC()
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate profile effective changes: %w", err)
	}
	return out, nil
}

func loadProfileForFact(ctx context.Context, db store.DBTX, partyRef string, revision int) (party.Profile, bool, error) {
	return loadPartyProfile(ctx, db, partyRef, revision)
}
