package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Intake correction request kind and subject fixed by F7n.
const (
	RequestKindIntakeCorrection = "intake_correction"
	RequestSubjectPaperDocument = "paper_document"
)

const (
	intakeCorrectionPointerDocument = "/document"
	intakeCorrectionPointerState    = "/state"
)

// IntakeCorrectionAttachment is one attachment detail in an intake correction
// request. The paper package stores the same wire shape.
type IntakeCorrectionAttachment struct {
	Code              string `json:"code"`
	EvidenceReference string `json:"evidence_reference"`
	Digest            string `json:"digest"`
}

// IntakeCorrectionPayload is pinned on an intake correction request. A nil
// field means that detail is not corrected; a non-nil field carries the
// requested replacement.
type IntakeCorrectionPayload struct {
	ReturnType        string                        `json:"return_type,omitempty"`
	PeriodStart       *string                       `json:"period_start,omitempty"`
	BranchReference   *string                       `json:"branch_reference,omitempty"`
	Attachments       *[]IntakeCorrectionAttachment `json:"attachments,omitempty"`
	ResultingDocument string                        `json:"resulting_document,omitempty"`
}

// IntakeCorrectionProposal is the pinned request header paper passes when an
// intake officer asks to correct a received document.
type IntakeCorrectionProposal struct {
	Document        string
	SubjectRevision int
	Office          string
	Reason          string
	ActorID         string
	Payload         IntakeCorrectionPayload
	Now             time.Time
}

// IntakeCorrectionApplier applies the paper-side effect of an approved
// intake correction in the decision transaction.
type IntakeCorrectionApplier interface {
	ApplyIntakeCorrection(ctx context.Context, tx pgx.Tx, req Request,
		payload IntakeCorrectionPayload, actor auth.Principal, now time.Time,
		day string) (string, error)
}

// RequestServiceOption configures a RequestService.
type RequestServiceOption func(*RequestService)

// WithIntakeCorrectionApplier supplies the paper applier for approved intake
// correction requests.
func WithIntakeCorrectionApplier(applier IntakeCorrectionApplier) RequestServiceOption {
	return func(s *RequestService) { s.intakeCorrection = applier }
}

// ProposeIntakeCorrectionRequest stores a proposed intake correction request
// with the pack's pinned approval chain and its first history row.
func ProposeIntakeCorrectionRequest(ctx context.Context, tx pgx.Tx,
	pack *countrypack.Pack, proposal IntakeCorrectionProposal,
) (RequestView, error) {
	encoded, err := json.Marshal(proposal.Payload)
	if err != nil {
		return RequestView{}, fmt.Errorf("encode intake correction payload: %w", err)
	}
	schedule, err := pinFilingApproval(pack, RequestKindIntakeCorrection)
	if err != nil {
		return RequestView{}, fmt.Errorf("pin intake correction approval chain: %w", err)
	}
	req := Request{
		Reference: newRequestReference(), Kind: RequestKindIntakeCorrection,
		SubjectKind: RequestSubjectPaperDocument, SubjectReference: proposal.Document,
		SubjectRevision: proposal.SubjectRevision, State: RequestStateProposed,
		ProposedBy: proposal.ActorID, Office: proposal.Office,
		Payload: encoded, Schedule: schedule, Reason: proposal.Reason, Revision: 1,
	}
	if err := insertRequest(ctx, tx, req); err != nil {
		return RequestView{}, err
	}
	if err := appendRequestHistory(ctx, tx, requestHistoryInsert{
		request: req.Reference, sequence: 1, toState: RequestStateProposed,
		cause: requestCauseProposed, actor: proposal.ActorID, at: proposal.Now,
	}); err != nil {
		return RequestView{}, err
	}
	history, err := loadRequestHistory(ctx, tx, req.Reference)
	if err != nil {
		return RequestView{}, err
	}
	return buildRequestView(req, history)
}

func decodeIntakeCorrectionPayload(req Request) (IntakeCorrectionPayload, error) {
	var payload IntakeCorrectionPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return IntakeCorrectionPayload{}, fmt.Errorf(
			"decode intake correction payload for %s: %w", req.Reference, err)
	}
	return payload, nil
}

func loadPaperDocumentDecisionRecord(ctx context.Context, tx pgx.Tx,
	ref string,
) (obligationRecord, error) {
	var record obligationRecord
	var registration, office, segment, viewState, taxType, owner string
	err := tx.QueryRow(ctx,
		`SELECT d.registration_reference, d.office,
		        COALESCE(rv.segment, ''), COALESCE(rv.view_state, ''),
		        COALESCE(rv.tax_type, ''), COALESCE(rv.owner_principal, '')
		 FROM paper_document d
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = d.registration_reference
		 WHERE d.reference = $1`, ref).
		Scan(&registration, &office, &segment, &viewState, &taxType, &owner)
	if errors.Is(err, pgx.ErrNoRows) {
		return obligationRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return obligationRecord{}, fmt.Errorf(
			"load paper document %s for request decision: %w", ref, err)
	}
	if viewState != ViewReady {
		return obligationRecord{}, registrationViewNotReady()
	}
	record.RegistrationReference = registration
	record.Office = office
	record.Segment = segment
	record.ViewState = viewState
	record.TaxType = taxType
	record.OwnerPrincipal = owner
	return record, nil
}

func checkIntakeCorrectionSubject(ctx context.Context, tx pgx.Tx, req Request) error {
	var state string
	var revision int
	err := tx.QueryRow(ctx,
		`SELECT state, revision FROM paper_document WHERE reference = $1`,
		req.SubjectReference).Scan(&state, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return domain.ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("load paper document %s for correction decision: %w",
			req.SubjectReference, err)
	}
	if state != "received" {
		return intakeCaptureStarted()
	}
	if revision != req.SubjectRevision {
		return domain.NewConflict(domain.ReasonRequestChanged,
			intakeCorrectionPointerDocument,
			"the paper document changed after the request was proposed")
	}
	return nil
}

func intakeCaptureStarted() error {
	return domain.NewConflict(domain.ReasonCaptureStarted,
		intakeCorrectionPointerState,
		"capture has started; re-attribute the return instead")
}

func (s *RequestService) applyIntakeCorrectionApproval(ctx context.Context,
	tx pgx.Tx, d *decisionContext, payload IntakeCorrectionPayload,
) error {
	if s.intakeCorrection == nil {
		return errors.New("intake correction applier unavailable")
	}
	resulting, err := s.intakeCorrection.ApplyIntakeCorrection(ctx, tx, d.req,
		payload, d.actor, d.now, d.day)
	if err != nil {
		return err
	}
	payload.ResultingDocument = resulting
	encoded, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode intake correction result: %w", err)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE request SET payload = $2 WHERE reference = $1 AND revision = $3`,
		d.req.Reference, encoded, d.req.Revision)
	if err != nil {
		return fmt.Errorf("store intake correction result on %s: %w",
			d.req.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonStaleRevision, "/revision",
			"request changed before the correction committed")
	}
	d.req.Payload = encoded
	return moveRequestState(ctx, tx, &d.req, RequestStateApproved,
		requestCauseApproved, d.actor, d.now)
}
