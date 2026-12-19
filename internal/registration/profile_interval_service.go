package registration

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/protected"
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
	normalized, recordedAt, err := normalizeProfileIntervalInput(in)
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

func normalizeProfileIntervalInput(in profileIntervalRecordInput) (profileIntervalRecordInput, time.Time, error) {
	in.Party = strings.TrimSpace(in.Party)
	if in.Party == "" || in.Revision < 1 {
		return in, time.Time{}, fmt.Errorf("record profile effective revision: party and positive revision are required")
	}
	if in.RecordedAt.IsZero() {
		return in, time.Time{}, fmt.Errorf("record profile effective revision: recorded time is required")
	}
	if strings.TrimSpace(in.EffectiveDate) == "" {
		in.EffectiveDate = in.RecordedAt.UTC().Format(time.DateOnly)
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
	for _, change := range changes {
		paths = append(paths, change.FieldPath)
		pair, err := s.storeProfileEffectiveChange(ctx, db, in, recordedAt, change)
		if err != nil {
			return nil, nil, err
		}
		pairs = append(pairs, pair)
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

func (s *Service) storeProfileEffectiveChange(ctx context.Context, db store.DBTX,
	in profileIntervalRecordInput, recordedAt time.Time, change fieldDifference) (audit.ProtectedChange, error) {
	before, err := s.protectedKey.Seal(change.Before)
	if err != nil {
		return audit.ProtectedChange{}, fmt.Errorf("protect profile interval before value for %s: %w", change.FieldPath, err)
	}
	after, err := s.protectedKey.Seal(change.After)
	if err != nil {
		return audit.ProtectedChange{}, fmt.Errorf("protect profile interval after value for %s: %w", change.FieldPath, err)
	}
	if err := insertProfileEffectiveChange(ctx, db, in, recordedAt, change.FieldPath, before, after); err != nil {
		return audit.ProtectedChange{}, err
	}
	return audit.ProtectedChange{
		FieldPath:        change.FieldPath,
		BeforeCiphertext: before,
		AfterCiphertext:  after,
	}, nil
}

// EffectiveProfileAsOf returns the single profile revision that supplies every
// field for effectiveDate, considering only facts recorded at or before
// recordingCutoff. A zero cutoff considers every recorded fact.
func (s *Service) EffectiveProfileAsOf(ctx context.Context, partyRef, effectiveDate string,
	recordingCutoff time.Time) (EffectiveProfile, error) {
	effectiveDate = strings.TrimSpace(effectiveDate)
	if err := validateProfileEffectiveDate(effectiveDate); err != nil {
		return EffectiveProfile{}, err
	}
	if strings.TrimSpace(partyRef) == "" {
		return EffectiveProfile{}, domain.ErrNotFound
	}
	out, found, err := loadEffectiveProfileAsOf(ctx, s.store, partyRef, effectiveDate,
		profileCutoffArg(recordingCutoff))
	if err != nil {
		return EffectiveProfile{}, err
	}
	if !found {
		return EffectiveProfile{}, domain.ErrNotFound
	}
	return out, nil
}

// ProfileChangeFacts returns every indexed profile field change visible for
// effectiveDate and recordingCutoff, with protected values decrypted for an
// authorised caller.
func (s *Service) ProfileChangeFacts(ctx context.Context, partyRef, effectiveDate string,
	recordingCutoff time.Time) ([]ProfileFieldFact, error) {
	effectiveDate = strings.TrimSpace(effectiveDate)
	if err := validateProfileEffectiveDate(effectiveDate); err != nil {
		return nil, err
	}
	rows, err := loadProfileFieldFactsAsOf(ctx, s.store, partyRef, effectiveDate,
		profileCutoffArg(recordingCutoff))
	if err != nil {
		return nil, err
	}
	facts := make([]ProfileFieldFact, 0, len(rows))
	for _, row := range rows {
		before, openErr := s.protectedKey.Open(row.BeforeCipher)
		if openErr != nil {
			return nil, fmt.Errorf("open profile interval before value for %s: %w", row.FieldPath, openErr)
		}
		after, openErr := s.protectedKey.Open(row.AfterCipher)
		if openErr != nil {
			return nil, fmt.Errorf("open profile interval after value for %s: %w", row.FieldPath, openErr)
		}
		facts = append(facts, ProfileFieldFact{
			Party:         row.Party,
			Revision:      row.Revision,
			FieldPath:     row.FieldPath,
			EffectiveDate: row.EffectiveDate,
			RecordedAt:    row.RecordedAt,
			Application:   row.Application,
			ChangeSet:     row.ChangeSet,
			Before:        protected.NewValue(before),
			After:         protected.NewValue(after),
		})
	}
	return facts, nil
}
