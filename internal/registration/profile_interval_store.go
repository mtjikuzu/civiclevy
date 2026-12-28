package registration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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

type profileEffectiveChangeRow struct {
	fieldPath string
	before    []byte
	after     []byte
}

func insertProfileEffectiveChanges(ctx context.Context, db store.DBTX, in profileIntervalRecordInput,
	recordedAt time.Time, rows []profileEffectiveChangeRow,
) error {
	if len(rows) == 0 {
		return nil
	}
	var query strings.Builder
	query.WriteString(`INSERT INTO profile_effective_change
		(party, revision, field_path, application, change_set, effective_date, recorded_at,
		 before_ciphertext, after_ciphertext) VALUES `)
	args := make([]any, 0, len(rows)*9)
	for i, row := range rows {
		if i > 0 {
			query.WriteString(", ")
		}
		base := len(args) + 1
		fmt.Fprintf(&query, "($%d, $%d, $%d, $%d, $%d, $%d::date, $%d, $%d, $%d)",
			base, base+1, base+2, base+3, base+4, base+5, base+6, base+7, base+8)
		args = append(args, in.Party, in.Revision, row.fieldPath, in.Application, in.ChangeSet,
			in.EffectiveDate, recordedAt, row.before, row.after)
	}
	query.WriteString(" ON CONFLICT (party, revision, field_path) DO NOTHING")
	if _, err := db.Exec(ctx, query.String(), args...); err != nil {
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
		intervalKeyRecordedAt:    recordedAt.In(time.UTC).Format(time.RFC3339Nano),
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

func loadProfileForFact(ctx context.Context, db store.DBTX, partyRef string, revision int) (party.Profile, bool, error) {
	return loadPartyProfile(ctx, db, partyRef, revision)
}
