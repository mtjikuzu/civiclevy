package party

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func assertPartyConflictInfo(t *testing.T, err error, pointer string, reason domain.Code) {
	t.Helper()
	var conflict domain.ConflictError
	if !errors.As(err, &conflict) {
		t.Fatalf("error = %v, want conflict", err)
	}
	info := conflict.Conflict()
	if info.Pointer != pointer || info.Reason != reason {
		t.Fatalf("conflict info = %+v, want %s %s", info, pointer, reason)
	}
}

func TestPartyConflictGuards(t *testing.T) {
	t.Parallel()
	pack, err := countrypack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatal(err)
	}
	_, err = uploadRequest{Revision: 1, Replaces: -1}.validate(Draft{Revision: 1, State: string(StateDraft)}, pack, fixedInstant)
	assertPartyConflictInfo(t, err, pointerEvidence, domain.ReasonEvidenceConflict)

	draft := Draft{Revision: 1, State: string(StateDraft)}
	stale := &Attachment{Revision: 1, ReviewState: ReviewAttached}
	assertPartyConflictInfo(t, stale.transition(Draft{Revision: 2, State: string(StateDraft)}, evidenceRequest{}, fixedInstant), pointerRevision, domain.ReasonStaleRevision)
	invalidState := &Attachment{Revision: 1, ReviewState: ReviewAttached}
	assertPartyConflictInfo(t, invalidState.transition(Draft{Revision: 1, State: "unknown"}, evidenceRequest{}, fixedInstant), "/state", domain.ReasonInvalidState)
	unverified := &Attachment{Revision: 1, ReviewState: ReviewAttached, Verified: false}
	assertPartyConflictInfo(t, unverified.transition(draft, evidenceRequest{Action: "verify"}, fixedInstant), "/review_state", domain.ReasonEvidenceConflict)

	writerErr := (&Service{}).authorizeWrite(auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}, Draft{State: string(StateProgramme)})
	assertPartyConflictInfo(t, writerErr, "/state", domain.ReasonDraftStateNotEditable)
}

func TestPartyEvidenceReviewConflictGuard(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	err := s.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		q := evidenceRequest{id: "missing", Revision: 1, Version: 1, Action: "verify", ref: "PROOF12345"}
		return persistReview(ctx, tx, q, Attachment{ReviewState: ReviewVerified}, auth.Principal{ID: "principal-checker-a"})
	})
	assertPartyConflictInfo(t, err, pointerEvidence, domain.ReasonEvidenceConflict)
}
