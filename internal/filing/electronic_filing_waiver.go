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

// Electronic filing waiver request constants fixed by F7q.
const (
	RequestKindElectronicFilingWaiver = "electronic_filing_waiver"

	electronicWaiverPointerTin        = "/tin"
	electronicWaiverPointerReturnType = "/return_type"
	electronicWaiverPointerPeriod     = "/period_start"
)

// ElectronicFilingWaiverRequestInput is the body of
// POST /api/v1/electronic-filing-waiver-requests.
type ElectronicFilingWaiverRequestInput struct {
	TIN         string `json:"tin"`
	ReturnType  string `json:"return_type"`
	PeriodStart string `json:"period_start"`
	Reason      string `json:"reason"`
}

// ElectronicFilingWaiverPayload pins the taxpayer, return type and period a
// waiver request was proposed for.
type ElectronicFilingWaiverPayload struct {
	TIN         string `json:"tin"`
	ReturnType  string `json:"return_type"`
	PeriodStart string `json:"period_start"`
}

type normalizedElectronicFilingWaiver struct {
	tin         string
	returnType  string
	periodStart string
	reason      string
}

type electronicWaiverProposal struct {
	actor auth.Principal
	in    normalizedElectronicFilingWaiver
	now   time.Time
}

// CreateElectronicFilingWaiverRequest proposes a one-time waiver of mandatory
// electronic filing for one taxpayer, return type and period. A supervisor
// decides it through the shared request decision path.
func (s *RequestService) CreateElectronicFilingWaiverRequest(ctx context.Context,
	actor auth.Principal, in ElectronicFilingWaiverRequestInput,
) (RequestView, error) {
	if err := requireRequestMaker(actor); err != nil {
		return RequestView{}, err
	}
	if err := s.validate(); err != nil {
		return RequestView{}, err
	}
	normalized, err := validateElectronicFilingWaiverInput(in, s.pack)
	if err != nil {
		return RequestView{}, err
	}
	now := s.clock.Now().UTC()
	var out RequestView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.proposeElectronicFilingWaiver(ctx, tx, electronicWaiverProposal{
			actor: actor, in: normalized, now: now,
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

func validateElectronicFilingWaiverInput(in ElectronicFilingWaiverRequestInput,
	pack *countrypack.Pack,
) (normalizedElectronicFilingWaiver, error) {
	var issues []RequestIssue
	tin := strings.TrimSpace(in.TIN)
	switch {
	case tin == "":
		issues = append(issues, RequestIssue{
			Pointer: electronicWaiverPointerTin, Reason: reasonFieldRequired,
			Detail: "a taxpayer TIN is required",
		})
	case pack == nil || !pack.TINRule().ValidTIN(tin):
		issues = append(issues, RequestIssue{
			Pointer: electronicWaiverPointerTin, Reason: "invalid_tin",
			Detail: "taxpayer TIN does not satisfy the pack format",
		})
	}
	returnType := strings.TrimSpace(in.ReturnType)
	switch returnType {
	case "":
		issues = append(issues, RequestIssue{
			Pointer: electronicWaiverPointerReturnType, Reason: reasonFieldRequired,
			Detail: "a return type is required",
		})
	default:
		if pack == nil {
			break
		}
		if _, found := pack.ReturnType(returnType); !found {
			issues = append(issues, RequestIssue{
				Pointer: electronicWaiverPointerReturnType, Reason: reasonObligationUnknownCode,
				Detail: "return type is not configured by the pack",
			})
		}
	}
	periodStart := strings.TrimSpace(in.PeriodStart)
	switch periodStart {
	case "":
		issues = append(issues, RequestIssue{
			Pointer: electronicWaiverPointerPeriod, Reason: reasonFieldRequired,
			Detail: "a period start is required",
		})
	default:
		parsed, err := parseStatutoryDay(periodStart)
		if err != nil || parsed.Format(time.DateOnly) != periodStart {
			issues = append(issues, RequestIssue{
				Pointer: electronicWaiverPointerPeriod, Reason: reasonObligationInvalidFormat,
				Detail: "period_start must be a date in YYYY-MM-DD form",
			})
		}
	}
	reason, reasonIssues := validateRequiredReason(in.Reason,
		"waive mandatory electronic filing")
	issues = append(issues, reasonIssues...)
	if len(issues) > 0 {
		return normalizedElectronicFilingWaiver{},
			&RequestValidationError{Issues: issues}
	}
	return normalizedElectronicFilingWaiver{
		tin: tin, returnType: returnType, periodStart: periodStart, reason: reason,
	}, nil
}

func (s *RequestService) proposeElectronicFilingWaiver(ctx context.Context, tx pgx.Tx,
	proposal electronicWaiverProposal,
) (RequestView, error) {
	record, found, err := loadObligationByPeriodForRequest(ctx, tx,
		proposal.in.tin, proposal.in.returnType, proposal.in.periodStart)
	if err != nil {
		return RequestView{}, err
	}
	if !found {
		return RequestView{}, domain.ErrNotFound
	}
	if record.ViewState != ViewReady {
		return RequestView{}, registrationViewNotReady()
	}
	if err := checkWaiverScope(proposal.actor, record, s.pack); err != nil {
		return RequestView{}, err
	}
	if err := checkWaiverObligationState(record); err != nil {
		return RequestView{}, err
	}
	if err := checkElectronicFilingWaiverOpenRequest(ctx, tx, record.Reference); err != nil {
		return RequestView{}, err
	}
	payload, err := json.Marshal(ElectronicFilingWaiverPayload{
		TIN: proposal.in.tin, ReturnType: proposal.in.returnType,
		PeriodStart: proposal.in.periodStart,
	})
	if err != nil {
		return RequestView{}, fmt.Errorf("encode electronic filing waiver payload: %w", err)
	}
	schedule, err := pinFilingApproval(s.pack, RequestKindElectronicFilingWaiver)
	if err != nil {
		return RequestView{}, fmt.Errorf("pin electronic filing waiver approval chain: %w", err)
	}
	req := Request{
		Reference: newRequestReference(), Kind: RequestKindElectronicFilingWaiver,
		SubjectKind: RequestSubjectObligation, SubjectReference: record.Reference,
		SubjectRevision: record.Revision, State: RequestStateProposed,
		ProposedBy: string(proposal.actor.ID), Office: record.Office,
		Payload: payload, Schedule: schedule, Reason: proposal.in.reason, Revision: 1,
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

func loadObligationByPeriodForRequest(ctx context.Context, tx pgx.Tx,
	tin, returnType, periodStart string,
) (obligationRecord, bool, error) {
	record, err := scanObligationRecord(tx.QueryRow(ctx,
		`SELECT `+obligationReadColumns+`
		 FROM obligation o JOIN registration_view rv
		   ON rv.registration_reference = o.registration_reference
		 WHERE rv.tin = $1 AND o.return_type = $2 AND o.period_start = $3
		 ORDER BY o.registration_reference
		 LIMIT 1
		 FOR UPDATE OF o`, tin, returnType, periodStart))
	if errors.Is(err, pgx.ErrNoRows) {
		return obligationRecord{}, false, nil
	}
	if err != nil {
		return obligationRecord{}, false,
			fmt.Errorf("load obligation for %s %s %s: %w", tin, returnType, periodStart, err)
	}
	return record, true, nil
}

func checkElectronicFilingWaiverOpenRequest(ctx context.Context, tx pgx.Tx,
	obligationRef string,
) error {
	var state string
	err := tx.QueryRow(ctx, requestOpenQuery, RequestKindElectronicFilingWaiver,
		RequestSubjectObligation, obligationRef).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load open electronic filing waiver request for %s: %w",
			obligationRef, err)
	}
	return domain.NewConflict(domain.ReasonRequestAlreadyOpen, requestPointerSubject,
		"a request of the same kind is already open for the obligation")
}

func applyElectronicFilingWaiverApproval(ctx context.Context, tx pgx.Tx,
	d decisionContext,
) error {
	taxpayer, err := registrationTaxpayerReference(ctx, tx, d.record.RegistrationReference)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO electronic_filing_waiver
		 (request, obligation, registration_reference, taxpayer_reference,
		  return_type, period_start, approved_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7)`,
		d.req.Reference, d.record.Reference, d.record.RegistrationReference, taxpayer,
		d.record.ReturnType, d.record.PeriodStart, d.now.UTC())
	if err != nil {
		return fmt.Errorf("record electronic filing waiver for %s: %w",
			d.record.Reference, err)
	}
	return nil
}

// ConsumeElectronicFilingWaiver uses the approved waiver for an obligation on
// the counter receipt that records document. It reports false when no unused
// approved waiver matches.
func ConsumeElectronicFilingWaiver(ctx context.Context, tx pgx.Tx,
	obligation, returnType, periodStart, document string, at time.Time,
) (bool, error) {
	var request string
	err := tx.QueryRow(ctx,
		`SELECT request FROM electronic_filing_waiver
		 WHERE obligation = $1 AND return_type = $2 AND period_start = $3
		   AND used_at IS NULL
		 ORDER BY approved_at, request
		 LIMIT 1
		 FOR UPDATE`, obligation, returnType, periodStart).Scan(&request)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock electronic filing waiver for %s: %w", obligation, err)
	}
	tag, err := tx.Exec(ctx,
		`UPDATE electronic_filing_waiver
		 SET used_at = $2, used_document = $3
		 WHERE request = $1 AND used_at IS NULL`,
		request, at.UTC(), document)
	if err != nil {
		return false, fmt.Errorf("consume electronic filing waiver for %s: %w", obligation, err)
	}
	if tag.RowsAffected() != 1 {
		return false, fmt.Errorf("consume electronic filing waiver for %s: not updated", obligation)
	}
	return true, nil
}
