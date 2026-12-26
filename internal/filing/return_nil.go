package filing

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// FileNilReturn files a nil return for an obligation in one call where the
// form allows it: Filing builds the content from the form's nil template,
// marks the version nil and runs the shared submission, receipt, assessment
// and handoff path with a zero amount.
func (s *ReturnService) FileNilReturn(ctx context.Context, actor auth.Principal,
	obligationRef string,
) (ReturnVersionView, error) {
	if err := s.requireAvailable(); err != nil {
		return ReturnVersionView{}, err
	}
	now := s.clock.Now().UTC()
	day, err := s.pack.LocalDay(now)
	if err != nil {
		return ReturnVersionView{}, fmt.Errorf("nil return local day: %w", err)
	}
	command := returnSubmissionCommand{
		channel: ReturnChannelAPI, input: ReturnSubmissionInput{}, now: now, day: day,
	}
	var view ReturnVersionView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = s.fileNilReturnInTx(ctx, tx, actor, obligationRef, command)
		return err
	})
	if err != nil {
		return ReturnVersionView{}, err
	}
	if s.assessment != nil {
		s.assessment.AfterSubmission(ctx, view.Return, view.Version)
	}
	return view, nil
}

func (s *ReturnService) fileNilReturnInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, obligationRef string, command returnSubmissionCommand,
) (ReturnVersionView, error) {
	record, err := s.lockNilReturnRecord(ctx, tx, actor, obligationRef, command.day)
	if err != nil {
		return ReturnVersionView{}, err
	}
	definition, err := s.nilReturnDefinition(record.obligation)
	if err != nil {
		return ReturnVersionView{}, err
	}
	content := nilTemplateContent(definition)
	command.ref = record.taxReturn.Reference
	acknowledged, err := s.validateSubmissionContent(record, definition, content,
		command.input)
	if err != nil {
		return ReturnVersionView{}, err
	}
	versionNo, digest, kind, err := s.acceptVersionInTx(ctx, tx, actor, versionAcceptance{
		record: record, definition: definition, content: content,
		acknowledged: acknowledged, command: command, nilReturn: true,
	})
	if err != nil {
		return ReturnVersionView{}, err
	}
	if err := removeNilReturnDraft(ctx, tx, record.taxReturn.Reference); err != nil {
		return ReturnVersionView{}, err
	}
	if err := publishReturnSubmitted(ctx, tx, submittedVersionEvent{
		record: record, versionNo: versionNo, digest: digest, kind: kind,
		nilReturn: true, command: command,
	}); err != nil {
		return ReturnVersionView{}, err
	}
	return s.submittedVersionWithReceipt(ctx, tx, record, versionNo, digest, command)
}

func (s *ReturnService) lockNilReturnRecord(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, obligationRef, day string,
) (returnSubmissionRecord, error) {
	existing, err := returnReferenceForObligation(ctx, tx, obligationRef)
	if err != nil {
		return returnSubmissionRecord{}, err
	}
	if existing != "" {
		return s.lockExistingNilReturn(ctx, tx, actor, existing, day)
	}
	ob, err := lockObligationForReturn(ctx, tx, obligationRef)
	if err != nil {
		return returnSubmissionRecord{}, err
	}
	if err := s.access(tx).authorizeReturnCommand(ctx, returnCommandAuth{
		viewState: ob.viewState, owner: ob.owner,
		taxpayerReference: ob.taxpayerReference, taxType: ob.taxType,
		actor: actor,
	}); err != nil {
		return returnSubmissionRecord{}, err
	}
	if err := checkNilObligationOpen(ob.obligation, day); err != nil {
		return returnSubmissionRecord{}, err
	}
	existing, err = returnReferenceForObligation(ctx, tx, obligationRef)
	if err != nil {
		return returnSubmissionRecord{}, err
	}
	if existing != "" {
		return s.lockExistingNilReturn(ctx, tx, actor, existing, day)
	}
	return insertReturnForSubmission(ctx, tx, ob)
}

func (s *ReturnService) lockExistingNilReturn(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, returnRef, day string,
) (returnSubmissionRecord, error) {
	record, err := lockReturnForSubmission(ctx, tx, returnRef)
	if err != nil {
		return returnSubmissionRecord{}, err
	}
	if err := s.access(tx).authorizeReturnCommand(ctx, returnCommandAuth{
		viewState: record.viewState, owner: record.owner,
		taxpayerReference: record.taxpayerReference, taxType: record.taxType,
		actor: actor,
	}); err != nil {
		return returnSubmissionRecord{}, err
	}
	if err := checkNilObligationOpen(record.obligation, day); err != nil {
		return returnSubmissionRecord{}, err
	}
	if record.taxReturn.LatestVersionNo > 0 {
		deemed, err := latestVersionIsDeemedOnly(ctx, tx, record.taxReturn.Reference,
			record.taxReturn.LatestVersionNo)
		if err != nil {
			return returnSubmissionRecord{}, err
		}
		if !deemed || record.obligation.FiledReturn != "" ||
			record.obligation.State == obligationStateFiled {
			return returnSubmissionRecord{}, returnAlreadyFiled(record.taxReturn.Reference)
		}
	}
	return record, nil
}

func checkNilObligationOpen(o Obligation, day string) error {
	live, err := ClockObligation(o, day)
	if err != nil {
		return err
	}
	if err := refusedObligationState(live.State); err != nil {
		return err
	}
	if live.State == obligationStateFiled || o.FiledReturn != "" {
		filedRef := o.FiledReturn
		if filedRef == "" {
			filedRef = o.Reference
		}
		return returnAlreadyFiled(filedRef)
	}
	return nil
}

func insertReturnForSubmission(ctx context.Context, tx pgx.Tx,
	ob returnObligationRecord,
) (returnSubmissionRecord, error) {
	o := ob.obligation
	reference := returnReferencePrefix + strings.ToLower(rand.Text())
	_, err := tx.Exec(ctx,
		`INSERT INTO tax_return
		 (reference, obligation, registration_reference, return_type, revision)
		 VALUES ($1, $2, $3, $4, 1)`,
		reference, o.Reference, o.RegistrationReference, o.ReturnType)
	if err != nil {
		if isUniqueReturnViolation(err) {
			return returnSubmissionRecord{}, domain.NewConflict(domain.ReasonReturnAlreadyExists,
				pointerObligation, "a return already exists for this obligation")
		}
		return returnSubmissionRecord{}, fmt.Errorf("insert return for %s: %w", o.Reference, err)
	}
	return returnSubmissionRecord{
		taxReturn: Return{
			Reference:             reference,
			Obligation:            o.Reference,
			RegistrationReference: o.RegistrationReference,
			ReturnType:            o.ReturnType,
			Revision:              1,
		},
		obligation:        o,
		owner:             ob.owner,
		viewState:         ob.viewState,
		taxpayerReference: ob.taxpayerReference,
		taxType:           ob.taxType,
		viewRevision:      ob.viewRevision,
	}, nil
}

func (s *ReturnService) nilReturnDefinition(o Obligation) (countrypack.ReturnDefinition, error) {
	definition, err := s.definitionForObligation(o)
	if err != nil {
		return countrypack.ReturnDefinition{}, err
	}
	if !s.pack.NilAllowed(o.ReturnType) || len(definition.NilTemplate) == 0 {
		return countrypack.ReturnDefinition{}, &ReturnValidationError{Issues: []api.FieldError{{
			Pointer: nilReturnPointer,
			Reason:  reasonNilNotAllowed,
			Detail:  "the return form does not allow a nil return",
		}}}
	}
	return definition, nil
}

func nilTemplateContent(definition countrypack.ReturnDefinition) ReturnDraftContent {
	fields := make(map[string]json.RawMessage, len(definition.NilTemplate))
	for id, value := range definition.NilTemplate {
		fields[id] = append(json.RawMessage(nil), value...)
	}
	return ReturnDraftContent{Fields: fields}
}

func removeNilReturnDraft(ctx context.Context, tx pgx.Tx, ref string) error {
	if _, err := tx.Exec(ctx,
		`DELETE FROM return_draft WHERE "return" = $1`, ref); err != nil {
		return fmt.Errorf("remove nil return draft %s: %w", ref, err)
	}
	return nil
}
