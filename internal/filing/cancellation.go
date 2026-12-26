package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Cancellation request kind, subject and payload fixed by F5e.
const (
	RequestKindCancellation = "cancellation"
	RequestSubjectReturn    = "return"

	// CancellationReasonCategoryWrongTaxpayer marks a cancellation made because
	// the return was filed under the wrong taxpayer. On approval the return is
	// flagged for recapture. CancellationCategoryWrongTaxpayer is its short
	// alias.
	CancellationReasonCategoryWrongTaxpayer = "wrong_taxpayer"
	CancellationCategoryWrongTaxpayer       = CancellationReasonCategoryWrongTaxpayer

	cancellationPointerVersion        = "/version"
	cancellationPointerReturn         = "/return"
	cancellationPointerCategory       = "/category"
	cancellationPointerReasonCategory = "/reason_category"
	cancellationReasonMismatch        = "mismatch"
)

// CancellationRequestInput is the body of POST
// /api/v1/returns/{return}/cancellation-requests. Category and ReasonCategory
// are aliases for the optional reason category; only wrong_taxpayer is
// accepted when present.
type CancellationRequestInput struct {
	Reason         string `json:"reason"`
	Category       string `json:"category,omitempty"`
	ReasonCategory string `json:"reason_category,omitempty"`
}

// CancellationPayload pins the standing version and revision a cancellation
// request asks to cancel, so a later decision can detect a changed subject.
// Category and ReasonCategory both expose the optional reason category.
type CancellationPayload struct {
	Version         int    `json:"version"`
	VersionRevision int    `json:"version_revision"`
	Category        string `json:"category,omitempty"`
	ReasonCategory  string `json:"reason_category,omitempty"`
}

// UnmarshalJSON accepts either category key and mirrors it into both fields.
func (p *CancellationPayload) UnmarshalJSON(data []byte) error {
	type payloadAlias CancellationPayload
	var decoded payloadAlias
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if decoded.Category == "" {
		decoded.Category = decoded.ReasonCategory
	}
	if decoded.ReasonCategory == "" {
		decoded.ReasonCategory = decoded.Category
	}
	*p = CancellationPayload(decoded)
	return nil
}

type cancellationReturnRecord struct {
	reference             string
	obligationRef         string
	registrationReference string
	returnType            string
	taxpayerReference     string
	standingVersion       int
	revision              int
	office                string
	segment               string
	viewState             string
}

type cancellationProposal struct {
	actor     auth.Principal
	returnRef string
	reason    string
	category  string
	now       time.Time
}

// CreateCancellationRequest proposes cancelling the standing version of a
// return for a maker in the return's office and segment scope. The request
// never changes the return, its standing version or its obligation.
func (s *RequestService) CreateCancellationRequest(ctx context.Context,
	actor auth.Principal, returnRef string, in CancellationRequestInput,
) (RequestView, error) {
	if err := requireRequestMaker(actor); err != nil {
		return RequestView{}, err
	}
	if s == nil || s.store == nil {
		return RequestView{}, errors.New("filing store unavailable")
	}
	if s.pack == nil {
		return RequestView{}, errors.New("filing pack unavailable")
	}
	reason, category, err := validateCancellationRequest(in)
	if err != nil {
		return RequestView{}, err
	}
	now := s.clock.Now().UTC()
	var out RequestView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.proposeCancellation(ctx, tx, cancellationProposal{
			actor: actor, returnRef: returnRef, reason: reason,
			category: category, now: now,
		})
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return RequestView{}, err
	}
	return out, nil
}

func validateCancellationRequest(in CancellationRequestInput) (string, string, error) {
	reason, issues := validateRequiredReason(in.Reason, "cancel a return version")
	category, categoryIssues := validateCancellationCategory(in)
	issues = append(issues, categoryIssues...)
	if len(issues) > 0 {
		return "", "", &RequestValidationError{Issues: issues}
	}
	return reason, category, nil
}

func validateCancellationCategory(in CancellationRequestInput) (string, []RequestIssue) {
	category, problem := normalizeCancellationCategory(in.Category, in.ReasonCategory)
	switch problem {
	case "":
		return category, nil
	case cancellationReasonMismatch:
		return "", []RequestIssue{{
			Pointer: cancellationPointerReasonCategory, Reason: cancellationReasonMismatch,
			Detail: "category and reason_category must agree when both are sent",
		}}
	default:
		pointer := cancellationPointerCategory
		if strings.TrimSpace(in.Category) == "" {
			pointer = cancellationPointerReasonCategory
		}
		return "", []RequestIssue{{
			Pointer: pointer, Reason: reasonFieldNotAChoice,
			Detail: "category must be wrong_taxpayer",
		}}
	}
}

func normalizeCancellationCategory(category, alias string) (string, string) {
	category = strings.TrimSpace(category)
	alias = strings.TrimSpace(alias)
	if category != "" && alias != "" && category != alias {
		return "", cancellationReasonMismatch
	}
	if category == "" {
		category = alias
	}
	if category == "" || category == CancellationReasonCategoryWrongTaxpayer {
		return category, ""
	}
	return "", reasonFieldNotAChoice
}

func (s *RequestService) proposeCancellation(ctx context.Context, tx pgx.Tx,
	proposal cancellationProposal,
) (RequestView, error) {
	record, found, err := loadReturnForCancellation(ctx, tx, proposal.returnRef)
	if err != nil {
		return RequestView{}, err
	}
	if !found {
		return RequestView{}, domain.ErrNotFound
	}
	if record.viewState != ViewReady {
		return RequestView{}, registrationViewNotReady()
	}
	if err := checkCancellationScope(proposal.actor, record, s.pack); err != nil {
		return RequestView{}, err
	}
	payload, err := checkCancellationSubject(ctx, tx, record)
	if err != nil {
		return RequestView{}, err
	}
	payload.Category = proposal.category
	payload.ReasonCategory = proposal.category
	schedule, err := pinFilingApproval(s.pack, RequestKindCancellation)
	if err != nil {
		return RequestView{}, fmt.Errorf("pin cancellation approval chain: %w", err)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return RequestView{}, fmt.Errorf("encode cancellation payload: %w", err)
	}
	req := Request{
		Reference: newRequestReference(), Kind: RequestKindCancellation,
		SubjectKind: RequestSubjectReturn, SubjectReference: record.reference,
		SubjectRevision: record.revision, State: RequestStateProposed,
		ProposedBy: string(proposal.actor.ID), Office: record.office,
		Payload: encoded, Schedule: schedule, Reason: proposal.reason, Revision: 1,
	}
	if err := insertRequest(ctx, tx, req); err != nil {
		return RequestView{}, err
	}
	if err := appendRequestHistory(ctx, tx, requestHistoryInsert{
		request: req.Reference, sequence: 1, toState: RequestStateProposed,
		cause: requestCauseProposed, actor: string(proposal.actor.ID), at: proposal.now,
	}); err != nil {
		return RequestView{}, err
	}
	history, err := loadRequestHistory(ctx, tx, req.Reference)
	if err != nil {
		return RequestView{}, err
	}
	return buildRequestView(req, history)
}

func loadReturnForCancellation(ctx context.Context, tx pgx.Tx,
	ref string,
) (cancellationReturnRecord, bool, error) {
	var record cancellationReturnRecord
	err := tx.QueryRow(ctx,
		`SELECT tr.reference, tr.obligation, tr.registration_reference,
		        tr.return_type, COALESCE(rv.taxpayer_reference, ''),
		        tr.standing_version, tr.revision,
		        COALESCE(rv.office, ''), COALESCE(rv.segment, ''),
		        COALESCE(rv.view_state, '')
		 FROM tax_return tr LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE tr.reference = $1
		 FOR UPDATE OF tr`, ref).Scan(
		&record.reference, &record.obligationRef, &record.registrationReference,
		&record.returnType, &record.taxpayerReference,
		&record.standingVersion, &record.revision,
		&record.office, &record.segment, &record.viewState)
	if errors.Is(err, pgx.ErrNoRows) {
		return cancellationReturnRecord{}, false, nil
	}
	if err != nil {
		return cancellationReturnRecord{}, false,
			fmt.Errorf("load return %s for cancellation: %w", ref, err)
	}
	return record, true, nil
}

func checkCancellationScope(actor auth.Principal, record cancellationReturnRecord,
	pack *countrypack.Pack,
) error {
	if !StaffScopeAllows(actor,
		Assignment{Office: record.office, Segment: record.segment}, pack) {
		return domain.NewForbidden(domain.ReasonOfficeScope, "/office",
			"the return is outside the caller's office or segment scope")
	}
	return nil
}

func checkCancellationSubject(ctx context.Context, tx pgx.Tx,
	record cancellationReturnRecord,
) (CancellationPayload, error) {
	var payload CancellationPayload
	var kind, state string
	if record.standingVersion >= 1 {
		err := tx.QueryRow(ctx,
			`SELECT kind, state, revision FROM return_version
			 WHERE "return" = $1 AND version_no = $2`,
			record.reference, record.standingVersion).Scan(
			&kind, &state, &payload.VersionRevision)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return CancellationPayload{}, fmt.Errorf(
				"load standing version for %s: %w", record.reference, err)
		}
		if err == nil {
			payload.Version = record.standingVersion
			if isAuthorityInitiatedKind(kind) {
				return CancellationPayload{}, domain.NewConflict(
					domain.ReasonAuthorityInitiatedNotCancellable,
					cancellationPointerVersion,
					"a deemed or officer-revision version cannot be cancelled this way")
			}
		}
	}
	inFlight, err := hasVersionInFlight(ctx, tx, record.reference)
	if err != nil {
		return CancellationPayload{}, err
	}
	if inFlight {
		return CancellationPayload{}, domain.NewConflict(
			domain.ReasonVersionInFlight, cancellationPointerVersion,
			"a version of the return is still being processed")
	}
	if payload.Version == 0 {
		return CancellationPayload{}, domain.NewConflict(
			domain.ReasonInvalidState, cancellationPointerVersion,
			"the return has no standing version to cancel")
	}
	if state != "posted" {
		return CancellationPayload{}, domain.NewConflict(
			domain.ReasonInvalidState, cancellationPointerVersion,
			"only a posted standing version can be cancelled")
	}
	return payload, nil
}

func isAuthorityInitiatedKind(kind string) bool {
	return kind == "deemed" || kind == "officer_revision"
}

func hasVersionInFlight(ctx context.Context, tx pgx.Tx, returnRef string) (bool, error) {
	var exists bool
	if err := tx.QueryRow(ctx,
		`SELECT EXISTS (
		   SELECT 1 FROM return_version
		   WHERE "return" = $1
		     AND state IN ('submitted', 'awaiting_prior', 'awaiting_approval',
		                   'assessed', 'handed_over'))`,
		returnRef).Scan(&exists); err != nil {
		return false, fmt.Errorf("check versions in flight for %s: %w", returnRef, err)
	}
	return exists, nil
}
