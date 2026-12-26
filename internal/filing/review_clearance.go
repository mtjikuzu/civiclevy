package filing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Review clearance subject kinds and automatic clearance vocabulary.
const (
	// ReviewFlagRecapturePending marks a wrong-taxpayer return whose version
	// was cancelled and whose content must be captured again under the right
	// taxpayer.
	ReviewFlagRecapturePending = "recapture_pending"

	ReviewClearanceSubjectObligation = "obligation"
	ReviewClearanceSubjectReturn     = "return"
	ReviewClearanceReasonNewVersion  = "new_version_stands"
	reviewClearanceAutoActor         = assessmentActor
	reviewClearancePointerFlag       = "/review_flag"
	reviewClearancePointerOffice     = "/office"
	reviewClearancePointerRoles      = "/roles"
	reviewClearanceNoFlagDetail      = "the subject carries no review flag"
	reviewClearanceScopeDetail       = "the subject is outside the caller's office or segment scope"
	reviewClearanceRoleMissingDetail = "caller lacks a role that may clear review flags"
)

// ReviewClearanceInput is the body of a review clearance command.
type ReviewClearanceInput struct {
	Reason       string `json:"reason"`
	LinkedReturn string `json:"linked_return,omitempty"`
}

// ReviewClearanceView is one appended review clearance history row.
type ReviewClearanceView struct {
	SubjectKind      string    `json:"subject_kind"`
	SubjectReference string    `json:"subject_reference"`
	Flag             string    `json:"flag"`
	Reason           string    `json:"reason"`
	LinkedReturn     string    `json:"linked_return"`
	Actor            string    `json:"actor"`
	RecordedAt       time.Time `json:"recorded_at"`
}

// ReviewClearanceService clears review flags on obligations and returns and
// records each clearance as an append-only history row.
type ReviewClearanceService struct {
	store *store.Store
	pack  *countrypack.Pack
	clock clock.Clock
}

// NewReviewClearanceService builds the review clearance service over a Filing
// store, pack and injected clock.
func NewReviewClearanceService(st *store.Store, pack *countrypack.Pack,
	c clock.Clock,
) *ReviewClearanceService {
	if c == nil {
		c = clock.RealClock{}
	}
	return &ReviewClearanceService{store: st, pack: pack, clock: c}
}

type reviewClearanceSubject struct {
	flag     string
	revision int
	office   string
	segment  string
}

// ClearObligation clears an obligation's review flag with a reason and records
// the clearance. A subject with no flag answers 409 invalid_state.
func (s *ReviewClearanceService) ClearObligation(ctx context.Context,
	actor auth.Principal, ref string, in ReviewClearanceInput,
) (ReviewClearanceView, error) {
	if err := s.available(); err != nil {
		return ReviewClearanceView{}, err
	}
	if err := requireReviewClearanceOfficer(actor); err != nil {
		return ReviewClearanceView{}, err
	}
	reason, linkedReturn, err := validateReviewClearanceInput(in)
	if err != nil {
		return ReviewClearanceView{}, err
	}
	now := s.now()
	var out ReviewClearanceView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.clearObligationTx(ctx, tx, actor, ref, reason, linkedReturn, now)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return ReviewClearanceView{}, err
	}
	return out, nil
}

// ClearReturn clears a return's review flag with a reason and an optional
// linked return, and records the clearance. A subject with no flag answers 409
// invalid_state.
func (s *ReviewClearanceService) ClearReturn(ctx context.Context,
	actor auth.Principal, ref string, in ReviewClearanceInput,
) (ReviewClearanceView, error) {
	if err := s.available(); err != nil {
		return ReviewClearanceView{}, err
	}
	if err := requireReviewClearanceOfficer(actor); err != nil {
		return ReviewClearanceView{}, err
	}
	reason, linkedReturn, err := validateReviewClearanceInput(in)
	if err != nil {
		return ReviewClearanceView{}, err
	}
	now := s.now()
	var out ReviewClearanceView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.clearReturnTx(ctx, tx, actor, ref, reason, linkedReturn, now)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return ReviewClearanceView{}, err
	}
	return out, nil
}

func (s *ReviewClearanceService) available() error {
	if s == nil || s.store == nil || s.pack == nil {
		return errors.New("filing review clearance service unavailable")
	}
	return nil
}

func (s *ReviewClearanceService) now() time.Time {
	if s.clock == nil {
		return clock.RealClock{}.Now().UTC()
	}
	return s.clock.Now().UTC()
}

func (s *ReviewClearanceService) clearObligationTx(ctx context.Context,
	tx pgx.Tx, actor auth.Principal, ref, reason, linkedReturn string, now time.Time,
) (ReviewClearanceView, error) {
	subject, err := lockObligationForReviewClearance(ctx, tx, ref)
	if err != nil {
		return ReviewClearanceView{}, err
	}
	if err := checkReviewClearanceScope(actor, subject, s.pack); err != nil {
		return ReviewClearanceView{}, err
	}
	if subject.flag == "" {
		return ReviewClearanceView{}, reviewNothingFlagged()
	}
	tag, err := tx.Exec(ctx,
		`UPDATE obligation
		 SET review_flag = '', review_flagged_at = NULL, revision = revision + 1
		 WHERE reference = $1 AND revision = $2 AND review_flag = $3`,
		ref, subject.revision, subject.flag)
	if err != nil {
		return ReviewClearanceView{}, fmt.Errorf("clear review flag on obligation %s: %w", ref, err)
	}
	if tag.RowsAffected() != 1 {
		return ReviewClearanceView{}, fmt.Errorf(
			"clear review flag on obligation %s: state changed concurrently", ref)
	}
	view := ReviewClearanceView{
		SubjectKind:      ReviewClearanceSubjectObligation,
		SubjectReference: ref,
		Flag:             subject.flag,
		Reason:           reason,
		LinkedReturn:     linkedReturn,
		Actor:            string(actor.ID),
		RecordedAt:       now,
	}
	if err := insertReviewClearance(ctx, tx, view); err != nil {
		return ReviewClearanceView{}, err
	}
	return view, nil
}

func (s *ReviewClearanceService) clearReturnTx(ctx context.Context,
	tx pgx.Tx, actor auth.Principal, ref, reason, linkedReturn string, now time.Time,
) (ReviewClearanceView, error) {
	subject, err := lockReturnForReviewClearance(ctx, tx, ref)
	if err != nil {
		return ReviewClearanceView{}, err
	}
	if err := checkReviewClearanceScope(actor, subject, s.pack); err != nil {
		return ReviewClearanceView{}, err
	}
	if subject.flag == "" {
		return ReviewClearanceView{}, reviewNothingFlagged()
	}
	tag, err := tx.Exec(ctx,
		`UPDATE tax_return
		 SET review_flag = '', review_flagged_at = NULL, linked_return = $2,
		     revision = revision + 1
		 WHERE reference = $1 AND revision = $3 AND review_flag = $4`,
		ref, linkedReturn, subject.revision, subject.flag)
	if err != nil {
		return ReviewClearanceView{}, fmt.Errorf("clear review flag on return %s: %w", ref, err)
	}
	if tag.RowsAffected() != 1 {
		return ReviewClearanceView{}, fmt.Errorf(
			"clear review flag on return %s: state changed concurrently", ref)
	}
	view := ReviewClearanceView{
		SubjectKind:      ReviewClearanceSubjectReturn,
		SubjectReference: ref,
		Flag:             subject.flag,
		Reason:           reason,
		LinkedReturn:     linkedReturn,
		Actor:            string(actor.ID),
		RecordedAt:       now,
	}
	if err := insertReviewClearance(ctx, tx, view); err != nil {
		return ReviewClearanceView{}, err
	}
	if subject.flag == ReviewFlagRecapturePending {
		if err := linkRecapturedReturn(ctx, tx, view); err != nil {
			return ReviewClearanceView{}, err
		}
	}
	return view, nil
}

func linkRecapturedReturn(ctx context.Context, tx pgx.Tx,
	cleared ReviewClearanceView,
) error {
	if cleared.LinkedReturn == "" || cleared.LinkedReturn == cleared.SubjectReference {
		return nil
	}
	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM tax_return WHERE reference = $1)`,
		cleared.LinkedReturn).Scan(&exists); err != nil {
		return fmt.Errorf("check linked return %s for recapture clearance: %w",
			cleared.LinkedReturn, err)
	}
	if !exists {
		return nil
	}
	tag, err := tx.Exec(ctx,
		`UPDATE tax_return SET linked_return = $2, revision = revision + 1
		 WHERE reference = $1`, cleared.LinkedReturn, cleared.SubjectReference)
	if err != nil {
		return fmt.Errorf("record recapture source on return %s: %w",
			cleared.LinkedReturn, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("record recapture source on return %s: return not found",
			cleared.LinkedReturn)
	}
	return insertReviewClearance(ctx, tx, ReviewClearanceView{
		SubjectKind:      ReviewClearanceSubjectReturn,
		SubjectReference: cleared.LinkedReturn,
		Flag:             cleared.Flag,
		Reason:           cleared.Reason,
		LinkedReturn:     cleared.SubjectReference,
		Actor:            cleared.Actor,
		RecordedAt:       cleared.RecordedAt,
	})
}

func lockObligationForReviewClearance(ctx context.Context, tx pgx.Tx,
	ref string,
) (reviewClearanceSubject, error) {
	var subject reviewClearanceSubject
	err := tx.QueryRow(ctx,
		`SELECT o.review_flag, o.revision, COALESCE(rv.office, ''),
		        COALESCE(rv.segment, '')
		 FROM obligation o
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = o.registration_reference
		 WHERE o.reference = $1
		 FOR UPDATE OF o`, ref).
		Scan(&subject.flag, &subject.revision, &subject.office, &subject.segment)
	if errors.Is(err, pgx.ErrNoRows) {
		return reviewClearanceSubject{}, domain.ErrNotFound
	}
	if err != nil {
		return reviewClearanceSubject{}, fmt.Errorf("lock obligation %s for review clearance: %w", ref, err)
	}
	return subject, nil
}

func lockReturnForReviewClearance(ctx context.Context, tx pgx.Tx,
	ref string,
) (reviewClearanceSubject, error) {
	var subject reviewClearanceSubject
	err := tx.QueryRow(ctx,
		`SELECT tr.review_flag, tr.revision, COALESCE(rv.office, ''),
		        COALESCE(rv.segment, '')
		 FROM tax_return tr
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE tr.reference = $1
		 FOR UPDATE OF tr`, ref).
		Scan(&subject.flag, &subject.revision, &subject.office, &subject.segment)
	if errors.Is(err, pgx.ErrNoRows) {
		return reviewClearanceSubject{}, domain.ErrNotFound
	}
	if err != nil {
		return reviewClearanceSubject{}, fmt.Errorf("lock return %s for review clearance: %w", ref, err)
	}
	return subject, nil
}

func checkReviewClearanceScope(actor auth.Principal, subject reviewClearanceSubject,
	pack *countrypack.Pack,
) error {
	if !StaffScopeAllows(actor, Assignment{
		Office: subject.office, Segment: subject.segment,
	}, pack) {
		return domain.NewForbidden(domain.ReasonOfficeScope, reviewClearancePointerOffice,
			reviewClearanceScopeDetail)
	}
	return nil
}

func requireReviewClearanceOfficer(actor auth.Principal) error {
	if actor.ID == "" || !actor.HasAnyRole(decisionStaffRoles...) {
		return domain.NewForbidden(domain.ReasonRoleMissing, reviewClearancePointerRoles,
			reviewClearanceRoleMissingDetail)
	}
	return nil
}

func reviewNothingFlagged() error {
	return domain.NewConflict(domain.ReasonInvalidState, reviewClearancePointerFlag,
		reviewClearanceNoFlagDetail)
}

func validateReviewClearanceInput(in ReviewClearanceInput) (string, string, error) {
	reason, issues := validateRequiredReason(in.Reason, "clear a review flag")
	if len(issues) > 0 {
		return "", "", &RequestValidationError{Issues: issues}
	}
	return reason, strings.TrimSpace(in.LinkedReturn), nil
}

func insertReviewClearance(ctx context.Context, tx pgx.Tx,
	view ReviewClearanceView,
) error {
	if _, err := tx.Exec(ctx,
		`INSERT INTO review_clearance
		 (subject_kind, subject_reference, flag, reason, linked_return, actor, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		view.SubjectKind, view.SubjectReference, view.Flag, view.Reason,
		view.LinkedReturn, view.Actor, view.RecordedAt.UTC()); err != nil {
		return fmt.Errorf("insert review clearance for %s %s: %w",
			view.SubjectKind, view.SubjectReference, err)
	}
	return nil
}

// clearReviewFlagsOnNewVersion clears any return flag and obligation flag when
// a newer version of the return stands, recording each automatic clearance.
func clearReviewFlagsOnNewVersion(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, now time.Time,
) error {
	if record.returnReviewFlag != "" {
		if err := clearReturnFlagOnNewVersion(ctx, tx, record, now); err != nil {
			return err
		}
	}
	if record.obligationRef == "" || record.obligationReviewFlag == "" {
		return nil
	}
	return clearObligationFlagOnNewVersion(ctx, tx, record, now)
}

func clearReturnFlagOnNewVersion(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, now time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE tax_return
		 SET review_flag = '', review_flagged_at = NULL, revision = revision + 1
		 WHERE reference = $1 AND review_flag = $2`,
		record.returnRef, record.returnReviewFlag)
	if err != nil {
		return fmt.Errorf("clear review flag on return %s for new version: %w", record.returnRef, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("clear review flag on return %s: state changed concurrently",
			record.returnRef)
	}
	return insertReviewClearance(ctx, tx, ReviewClearanceView{
		SubjectKind: ReviewClearanceSubjectReturn, SubjectReference: record.returnRef,
		Flag: record.returnReviewFlag, Reason: ReviewClearanceReasonNewVersion,
		LinkedReturn: record.returnLinkedReturn, Actor: reviewClearanceAutoActor,
		RecordedAt: now,
	})
}

func clearObligationFlagOnNewVersion(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, now time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE obligation
		 SET review_flag = '', review_flagged_at = NULL, revision = revision + 1
		 WHERE reference = $1 AND review_flag = $2`,
		record.obligationRef, record.obligationReviewFlag)
	if err != nil {
		return fmt.Errorf("clear review flag on obligation %s for new version: %w",
			record.obligationRef, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("clear review flag on obligation %s: state changed concurrently",
			record.obligationRef)
	}
	return insertReviewClearance(ctx, tx, ReviewClearanceView{
		SubjectKind: ReviewClearanceSubjectObligation, SubjectReference: record.obligationRef,
		Flag: record.obligationReviewFlag, Reason: ReviewClearanceReasonNewVersion,
		LinkedReturn: "", Actor: reviewClearanceAutoActor, RecordedAt: now,
	})
}
