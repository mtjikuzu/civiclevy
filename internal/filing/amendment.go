package filing

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ReturnKindTaxpayerAmendment is the immutable version kind created when a
// taxpayer amends a filed return.
const ReturnKindTaxpayerAmendment = "taxpayer_amendment"

const (
	reasonConfirmationRequired = "confirmation_required"
	pointerConfirmSupersede    = "/confirm_supersede"
	amendmentPointerFields     = "/fields"
)

// ReturnAmendmentInput is the body of POST /api/v1/returns/{return}/amendments.
type ReturnAmendmentInput struct {
	Reason string `json:"reason"`
}

// StartAmendment copies the standing version into a new draft with a required
// reason. The earlier version, the standing pointer and the obligation are not
// changed here.
func (s *ReturnService) StartAmendment(ctx context.Context, actor auth.Principal,
	ref string, in ReturnAmendmentInput,
) (ReturnView, error) {
	if err := s.requireAvailable(); err != nil {
		return ReturnView{}, err
	}
	reason, err := validateAmendmentReason(in.Reason)
	if err != nil {
		return ReturnView{}, err
	}
	var view ReturnView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = s.startAmendmentInTx(ctx, tx, actor, ref, reason)
		return err
	})
	if err != nil {
		return ReturnView{}, err
	}
	return view, nil
}

func validateAmendmentReason(reason string) (string, error) {
	trimmed, issues := validateRequiredReason(reason, "amend a filed return")
	if len(issues) == 0 {
		return trimmed, nil
	}
	converted := make([]api.FieldError, 0, len(issues))
	for _, issue := range issues {
		converted = append(converted, api.FieldError{
			Pointer: issue.Pointer, Reason: issue.Reason, Detail: issue.Detail,
		})
	}
	return "", &ReturnValidationError{Issues: converted}
}

func (s *ReturnService) startAmendmentInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, ref, reason string,
) (ReturnView, error) {
	record, err := lockReturnForSubmission(ctx, tx, ref)
	if err != nil {
		return ReturnView{}, err
	}
	if err := s.access(tx).authorizeReturnCommand(ctx, returnCommandAuth{
		viewState: record.viewState, owner: record.owner,
		taxpayerReference: record.taxpayerReference, taxType: record.taxType,
		actor: actor,
	}); err != nil {
		return ReturnView{}, err
	}
	if record.hasDraft {
		return ReturnView{}, domain.NewConflict(domain.ReasonReturnAlreadyExists,
			pointerReturn, "a draft is already open for this return")
	}
	if record.taxReturn.StandingVersion < 1 {
		return ReturnView{}, domain.NewConflict(domain.ReasonInvalidState,
			pointerReturn, "the return has no standing version to amend")
	}
	standing, err := loadReturnVersion(ctx, tx, s.pack, ref,
		record.taxReturn.StandingVersion, false)
	if err != nil {
		return ReturnView{}, err
	}
	return createVersionDraft(ctx, tx, s.pack.Currency, record, standing, actor, reason)
}

func createVersionDraft(ctx context.Context, tx pgx.Tx, currency string,
	record returnSubmissionRecord, standing ReturnVersionView, actor auth.Principal, reason string,
) (ReturnView, error) {
	ref := record.taxReturn.Reference
	content, err := json.Marshal(ReturnDraftContent{
		Fields: standing.Content.Fields, Schedules: standing.Content.Schedules,
	})
	if err != nil {
		return ReturnView{}, fmt.Errorf("encode amendment draft %s: %w", ref, err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO return_draft
		 ("return", based_on_version, definition_version, content, reason, revision, updated_by)
		 VALUES ($1, $2, $3, $4, $5, 1, $6)`,
		ref, standing.Version, standing.DefinitionVersion, content, reason,
		actor.ID.String()); err != nil {
		if isUniqueReturnViolation(err) {
			return ReturnView{}, domain.NewConflict(domain.ReasonReturnAlreadyExists,
				pointerReturn, "a draft is already open for this return")
		}
		return ReturnView{}, fmt.Errorf("insert amendment draft %s: %w", ref, err)
	}
	return ReturnView{
		Reason:                reason,
		Reference:             ref,
		Obligation:            record.taxReturn.Obligation,
		RegistrationReference: record.taxReturn.RegistrationReference,
		ReturnType:            record.taxReturn.ReturnType,
		DefinitionVersion:     standing.DefinitionVersion,
		State:                 ReturnStateDraft,
		Currency:              currency,
		Revision:              1,
		UpdatedBy:             actor.ID.String(),
		Fields:                standing.Content.Fields,
		Schedules:             standing.Content.Schedules,
	}, nil
}
