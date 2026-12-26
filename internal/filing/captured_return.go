package filing

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// SubmitCaptured stores the original version in the caller's capture transaction.
// Intake already filed the obligation, so keep its history and receipt intact.
// Assessment checks blocking rules after commit, including missing boxes.
func (s *ReturnService) SubmitCaptured(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	obligation, stampDate string, content ReturnDraftContent,
) (string, int, error) {
	record, err := lockCapturedReturn(ctx, tx, obligation)
	if err != nil {
		return "", 0, err
	}
	definition, err := s.definitionForObligation(record.obligation)
	if err != nil {
		return "", 0, err
	}
	cmd := returnSubmissionCommand{
		ref: record.taxReturn.Reference, channel: ReturnChannelCounter,
		now: s.clock.Now().UTC(), day: stampDate,
	}
	// An open digital draft contributes neither values nor amendment facts.
	record.draft = ReturnDraft{}
	version, digest, kind, err := s.storeSubmittedVersion(ctx, tx, actor, versionAcceptance{
		record: record, definition: definition, content: content, acknowledged: []string{}, command: cmd,
	})
	if err != nil {
		return "", 0, err
	}
	event := submittedVersionEvent{record: record, versionNo: version, digest: digest, kind: kind, command: cmd}
	if err := linkCapturedReturn(ctx, tx, actor, event); err != nil {
		return "", 0, err
	}
	return cmd.ref, version, nil
}

func lockCapturedReturn(ctx context.Context, tx pgx.Tx, obligation string) (returnSubmissionRecord, error) {
	ob, err := lockObligationForReturn(ctx, tx, obligation)
	if err != nil {
		return returnSubmissionRecord{}, err
	}
	if ob.obligation.State != obligationStateFiled || ob.obligation.FiledReturn != "" {
		return returnSubmissionRecord{}, domain.NewConflict(domain.ReasonInvalidState, pointerObligation,
			"the obligation is no longer awaiting capture")
	}
	ref, err := returnReferenceForObligation(ctx, tx, obligation)
	if err != nil {
		return returnSubmissionRecord{}, err
	}
	if ref == "" {
		return insertReturnForSubmission(ctx, tx, ob)
	}
	return lockReturnForSubmission(ctx, tx, ref)
}

func linkCapturedReturn(ctx context.Context, tx pgx.Tx, actor auth.Principal, event submittedVersionEvent) error {
	o, cmd := event.record.obligation, event.command
	tag, err := tx.Exec(ctx, `UPDATE obligation SET filed_return = $2, revision = revision + 1
		WHERE reference = $1 AND revision = $3 AND state = 'filed' AND filed_return = ''`,
		o.Reference, cmd.ref, o.Revision)
	if err != nil {
		return fmt.Errorf("link captured return: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonInvalidState, pointerObligation, "the filed obligation changed during capture")
	}
	if err := autoRejectOpenDeemedAssessment(ctx, tx, o.Reference, actor, cmd.now); err != nil {
		return err
	}
	if err := publishReturnSubmitted(ctx, tx, event); err != nil {
		return err
	}
	if !event.record.hasDraft {
		return nil
	}
	if err := removeSubmittedDraft(ctx, tx, cmd.ref); err != nil {
		return err
	}
	return publishDraftDiscarded(ctx, tx, event)
}

// ActionFilingDraftDiscarded notifies the owner when capture displaces a draft.
const ActionFilingDraftDiscarded = "filing_draft_discarded"

// DraftDiscardedPayload identifies the period and the version that displaced the draft.
type DraftDiscardedPayload struct {
	NoticeNumber          string `json:"notice_number"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	RegistrationReference string `json:"registration_reference"`
	Obligation            string `json:"obligation"`
	ReturnType            string `json:"return_type"`
	PeriodStart           string `json:"period_start"`
	PeriodEnd             string `json:"period_end"`
	Return                string `json:"return"`
	Version               int    `json:"version"`
}

// Schema names the draft discard notice payload.
func (DraftDiscardedPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("FilingDraftDiscarded")
}

func publishDraftDiscarded(ctx context.Context, tx pgx.Tx, in submittedVersionEvent) error {
	o := in.record.obligation
	seq, err := nextObligationEventSequence(ctx, tx, o.RegistrationReference, in.record.viewRevision)
	if err != nil {
		return err
	}
	number, err := nextFilingNoticeNumber(ctx, tx)
	if err != nil {
		return err
	}
	payload := DraftDiscardedPayload{
		NoticeNumber: number, TaxpayerReference: in.record.taxpayerReference, RegistrationReference: o.RegistrationReference,
		Obligation: o.Reference, ReturnType: o.ReturnType, PeriodStart: o.PeriodStart, PeriodEnd: o.PeriodEnd,
		Return: in.command.ref, Version: in.versionNo,
	}
	event, err := NewEvent(fmt.Sprintf("draft-discarded:%s:v%d", payload.Return, payload.Version),
		ActionFilingDraftDiscarded, o.RegistrationReference, in.record.viewRevision, seq, in.command.now, payload)
	if err != nil {
		return err
	}
	_, err = Append(ctx, tx, event)
	return err
}
