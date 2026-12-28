package registration

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func profileCutoffArg(cutoff time.Time) any {
	if cutoff.IsZero() {
		return nil
	}
	return cutoff.UTC().Truncate(time.Microsecond)
}

// recordProfileEffectiveRevision indexes one approved party profile revision by
// effective date and recording time, capturing every changed attribute as a
// sealed field change fact and writing field identifiers and timing metadata
// to the append-only history. Repeating the same approved revision is a no-op.
func (s *Service) recordProfileEffectiveRevision(ctx context.Context, db store.DBTX,
	in profileIntervalRecordInput) error {
	normalized, recordedAt, err := normalizeProfileIntervalInput(in, s.pack)
	if err != nil {
		return err
	}
	inserted, err := insertProfileEffectiveInterval(ctx, db, normalized, recordedAt)
	if err != nil {
		return err
	}
	if !inserted {
		return nil
	}
	paths, pairs, err := s.storeProfileEffectiveChanges(ctx, db, normalized, recordedAt)
	if err != nil {
		return err
	}
	mutationContext := audit.MutationContextFor(ctx, normalized.Actor, "", normalized.Reason)
	versionReference := normalized.ChangeSet
	if versionReference == "" {
		versionReference = fmt.Sprintf("%s@%d", normalized.Party, normalized.Revision)
	}
	if err := s.audit.WriteMutation(ctx, db, audit.MutationRecord{
		Target:               normalized.Party,
		TargetKind:           targetKindProfile,
		TargetRevision:       normalized.Revision,
		Action:               ActionProfileIntervalRecorded,
		Outcome:              audit.OutcomeSuccess,
		Purpose:              purposeProfileIntervals,
		CorrelationReference: normalized.RequestID,
		VersionReference:     versionReference,
		Context:              mutationContext,
		Changes:              pairs,
	}); err != nil {
		return fmt.Errorf("record profile effective revision: %w", err)
	}
	return insertProfileIntervalHistory(ctx, db, normalized, recordedAt, paths, mutationContext.Channel)
}

func normalizeProfileIntervalInput(in profileIntervalRecordInput, packs ...*countrypack.Pack) (profileIntervalRecordInput, time.Time, error) {
	in.Party = strings.TrimSpace(in.Party)
	if in.Party == "" || in.Revision < 1 {
		return in, time.Time{}, fmt.Errorf("record profile effective revision: party and positive revision are required")
	}
	if in.RecordedAt.IsZero() {
		return in, time.Time{}, fmt.Errorf("record profile effective revision: recorded time is required")
	}
	if strings.TrimSpace(in.EffectiveDate) == "" {
		var pack *countrypack.Pack
		if len(packs) > 0 {
			pack = packs[0]
		}
		in.EffectiveDate = localDay(pack, in.RecordedAt)
	}
	in.EffectiveDate = strings.TrimSpace(in.EffectiveDate)
	if err := validateProfileEffectiveDate(in.EffectiveDate); err != nil {
		return in, time.Time{}, fmt.Errorf("record profile effective revision: %w", err)
	}
	return in, in.RecordedAt.UTC().Truncate(time.Microsecond), nil
}

func (s *Service) storeProfileEffectiveChanges(ctx context.Context, db store.DBTX,
	in profileIntervalRecordInput, recordedAt time.Time) ([]string, []audit.ProtectedChange, error) {
	next, found, err := loadProfileForFact(ctx, db, in.Party, in.Revision)
	if err != nil {
		return nil, nil, err
	}
	if !found {
		return nil, nil, fmt.Errorf("record profile effective revision: profile revision missing for %s revision %d",
			in.Party, in.Revision)
	}
	previous, err := loadPreviousProfileForFact(ctx, db, in.Party, in.Revision)
	if err != nil {
		return nil, nil, err
	}
	changes, err := profileRevisionFieldChanges(previous, next)
	if err != nil {
		return nil, nil, err
	}
	paths := make([]string, 0, len(changes))
	pairs := make([]audit.ProtectedChange, 0, len(changes))
	rows := make([]profileEffectiveChangeRow, 0, len(changes))
	for _, change := range changes {
		paths = append(paths, change.FieldPath)
		pair, row, err := s.sealProfileEffectiveChange(change)
		if err != nil {
			return nil, nil, err
		}
		pairs = append(pairs, pair)
		rows = append(rows, row)
	}
	if err := insertProfileEffectiveChanges(ctx, db, in, recordedAt, rows); err != nil {
		return nil, nil, err
	}
	return paths, pairs, nil
}

func loadPreviousProfileForFact(ctx context.Context, db store.DBTX, partyRef string,
	revision int) (*party.Profile, error) {
	if revision <= 1 {
		return nil, nil
	}
	prior, found, err := loadProfileForFact(ctx, db, partyRef, revision-1)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return &prior, nil
}

func (s *Service) sealProfileEffectiveChange(change fieldDifference) (audit.ProtectedChange,
	profileEffectiveChangeRow, error,
) {
	var before, after []byte
	for _, item := range []struct {
		label string
		plain []byte
		out   *[]byte
	}{
		{label: "before", plain: change.Before, out: &before},
		{label: "after", plain: change.After, out: &after},
	} {
		sealed, err := s.protectedKey.Seal(item.plain)
		if err != nil {
			return audit.ProtectedChange{}, profileEffectiveChangeRow{},
				fmt.Errorf("protect profile interval %s value for %s: %w", item.label, change.FieldPath, err)
		}
		*item.out = sealed
	}
	pair := audit.ProtectedChange{
		FieldPath:        change.FieldPath,
		BeforeCiphertext: before,
		AfterCiphertext:  after,
	}
	row := profileEffectiveChangeRow{fieldPath: change.FieldPath, before: before, after: after}
	return pair, row, nil
}
