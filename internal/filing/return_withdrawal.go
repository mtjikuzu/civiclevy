package filing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// ActionReturnVersionWithdrawn is the Filing event published when a return
	// version is withdrawn before assessment.
	ActionReturnVersionWithdrawn = "return_version_withdrawn"
	// SchemaReturnVersionWithdrawn names the return_version_withdrawn payload.
	SchemaReturnVersionWithdrawn = "ReturnVersionWithdrawn"

	returnVersionCauseWithdrawn     = "withdrawn"
	returnVersionPointerVersion     = "/version"
	returnVersionNotWithdrawableMsg = "the version is already assessed or ended"
)

// ReturnVersionWithdrawnPayload is the typed payload of a
// return_version_withdrawn event.
type ReturnVersionWithdrawnPayload struct {
	SchemaID      string `json:"schema_id"`
	SchemaVersion int    `json:"schema_version"`
	Return        string `json:"return"`
	Version       int    `json:"version"`
	Reason        string `json:"reason"`
}

// Schema names the version 1 return_version_withdrawn payload.
func (ReturnVersionWithdrawnPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaReturnVersionWithdrawn)
}

type returnWithdrawalCommand struct {
	ref     string
	version int
	actor   auth.Principal
	now     time.Time
}

// WithdrawVersion moves a version that is not yet assessed to withdrawn under
// the filer's authority, appends its history and publishes
// return_version_withdrawn. When the withdrawn version was the one in flight,
// the waiting version is released to submitted in the same transaction and
// assessed after it commits.
func (s *ReturnService) WithdrawVersion(ctx context.Context, actor auth.Principal,
	ref string, version int,
) (ReturnVersionView, error) {
	if err := s.requireAvailable(); err != nil {
		return ReturnVersionView{}, err
	}
	command := returnWithdrawalCommand{
		ref: ref, version: version, actor: actor, now: s.clock.Now().UTC(),
	}
	var view ReturnVersionView
	var released int
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, released, err = s.withdrawVersionInTx(ctx, tx, command)
		return err
	})
	if err != nil {
		return ReturnVersionView{}, err
	}
	if released > 0 && s.assessment != nil {
		s.assessment.AfterSubmission(ctx, ref, released)
	}
	return view, nil
}

func (s *ReturnService) withdrawVersionInTx(ctx context.Context, tx pgx.Tx,
	command returnWithdrawalCommand,
) (ReturnVersionView, int, error) {
	record, err := lockReturnForSubmission(ctx, tx, command.ref)
	if err != nil {
		return ReturnVersionView{}, 0, err
	}
	if err := s.access(tx).authorizeReturnCommand(ctx, returnCommandAuth{
		viewState: record.viewState, owner: record.owner,
		taxpayerReference: record.taxpayerReference, taxType: record.taxType,
		actor: command.actor,
	}); err != nil {
		return ReturnVersionView{}, 0, err
	}
	state, reason, err := lockReturnVersionForWithdrawal(ctx, tx, command.ref, command.version)
	if err != nil {
		return ReturnVersionView{}, 0, err
	}
	if !withdrawableReturnState(state) {
		return ReturnVersionView{}, 0, domain.NewConflict(
			domain.ReasonVersionNotWithdrawable, returnVersionPointerVersion,
			returnVersionNotWithdrawableMsg)
	}
	if err := moveVersionToWithdrawn(ctx, tx, command, state); err != nil {
		return ReturnVersionView{}, 0, err
	}
	if err := publishReturnVersionWithdrawn(ctx, tx, record, command, reason); err != nil {
		return ReturnVersionView{}, 0, err
	}
	released := 0
	if inFlightReturnState(state) {
		released, err = releaseWaitingVersion(ctx, tx, command.ref,
			command.actor.ID.String(), command.now)
		if err != nil {
			return ReturnVersionView{}, 0, err
		}
	}
	view, err := loadReturnVersion(ctx, tx, s.pack, command.ref, command.version, true)
	if err != nil {
		return ReturnVersionView{}, 0, err
	}
	return view, released, nil
}

func lockReturnVersionForWithdrawal(ctx context.Context, tx pgx.Tx, returnRef string,
	versionNo int,
) (string, string, error) {
	var state, reason string
	err := tx.QueryRow(ctx,
		`SELECT state, reason FROM return_version
		 WHERE "return" = $1 AND version_no = $2 FOR UPDATE`,
		returnRef, versionNo).Scan(&state, &reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", domain.ErrNotFound
	}
	if err != nil {
		return "", "", fmt.Errorf("lock return version %s/v%d for withdrawal: %w", returnRef, versionNo, err)
	}
	return state, reason, nil
}

func withdrawableReturnState(state string) bool {
	switch state {
	case ReturnStateSubmitted, ReturnStateAwaitingPrior, ReturnStateAwaitingApproval:
		return true
	default:
		return false
	}
}

func inFlightReturnState(state string) bool {
	return state == ReturnStateSubmitted || state == ReturnStateAwaitingApproval
}

func moveVersionToWithdrawn(ctx context.Context, tx pgx.Tx,
	command returnWithdrawalCommand, fromState string,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE return_version SET state = $3, revision = revision + 1
		 WHERE "return" = $1 AND version_no = $2 AND state = $4`,
		command.ref, command.version, ReturnStateWithdrawn, fromState)
	if err != nil {
		return fmt.Errorf("withdraw return version %s/v%d: %w", command.ref, command.version, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("withdraw return version %s/v%d: state changed concurrently", command.ref, command.version)
	}
	return appendReturnVersionHistoryRow(ctx, tx, versionHistoryRow{
		returnRef: command.ref, versionNo: command.version,
		fromState: fromState, toState: ReturnStateWithdrawn,
		cause: returnVersionCauseWithdrawn, actor: command.actor.ID.String(), now: command.now,
	})
}

func publishReturnVersionWithdrawn(ctx context.Context, tx pgx.Tx,
	record returnSubmissionRecord, command returnWithdrawalCommand, reason string,
) error {
	revision := record.viewRevision
	sequence, err := nextObligationEventSequence(ctx, tx,
		record.taxReturn.RegistrationReference, revision)
	if err != nil {
		return err
	}
	payload := ReturnVersionWithdrawnPayload{
		SchemaID:      SchemaReturnVersionWithdrawn,
		SchemaVersion: 1,
		Return:        command.ref,
		Version:       command.version,
		Reason:        reason,
	}
	event, err := NewEvent(
		fmt.Sprintf("return-version-withdrawn:%s:v%d", command.ref, command.version),
		ActionReturnVersionWithdrawn, record.taxReturn.RegistrationReference,
		revision, sequence, command.now, payload)
	if err != nil {
		return fmt.Errorf("build return_version_withdrawn event for %s: %w", command.ref, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append return_version_withdrawn event for %s: %w", command.ref, err)
	}
	return nil
}
