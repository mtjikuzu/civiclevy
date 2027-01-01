package paper

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

// IntakeCorrectionsPath is the paper document intake correction route.
const IntakeCorrectionsPath = "/api/v1/paper-documents/{document}/intake-corrections"

// DocumentStateCorrected is the state of a paper document replaced by an
// approved intake correction.
const DocumentStateCorrected = "corrected"

const (
	correctionPointerPeriodStart     = "/period_start"
	correctionPointerBranchReference = "/branch_reference"
	correctionPointerFields          = "/fields"
	correctionPointerState           = "/state"
	correctionPointerDocument        = "/document"
	correctionPointerAttachments     = "/attachments"
	correctionPointerReason          = "/reason"

	correctionReasonNoChange    = "no_change"
	correctionReasonMismatch    = "mismatch"
	correctionReasonTooLong     = "too_long"
	correctionReasonReasonReq   = "reason_required"
	correctionReasonRequired    = "required"
	correctionReasonUnknownCode = "unknown_code"

	correctionCauseObligation = "intake_correction"
	correctionReasonMaxLength = 500
)

// IntakeCorrectionAttachment is one attachment detail corrected at intake.
type IntakeCorrectionAttachment = filing.IntakeCorrectionAttachment

// IntakeCorrectionInput is the body of
// POST /api/v1/paper-documents/{document}/intake-corrections.
type IntakeCorrectionInput struct {
	Reason          string                        `json:"reason"`
	PeriodStart     *string                       `json:"period_start,omitempty"`
	BranchReference *string                       `json:"branch_reference,omitempty"`
	Attachments     *[]IntakeCorrectionAttachment `json:"attachments,omitempty"`
}

type correctionDocument struct {
	reference             string
	receipt               string
	registrationReference string
	returnType            string
	obligation            string
	stampDate             string
	office                string
	captureMode           string
	state                 string
	receivedBy            string
	revision              int
	periodStart           string
	tin                   string
	taxType               string
	branchReference       string
	viewState             string
	segment               string
	attachments           []IntakeCorrectionAttachment
}

type correctionTarget struct {
	record          paperObligation
	registrationRef string
	periodStart     string
}

// ProposeIntakeCorrection records a request to correct a received paper
// document's period, branch or attachments for supervisor decision.
func (s *Service) ProposeIntakeCorrection(ctx context.Context, actor auth.Principal,
	documentRef string, in IntakeCorrectionInput,
) (filing.RequestView, error) {
	if err := s.requireAvailable(); err != nil {
		return filing.RequestView{}, err
	}
	if err := requireIntakeOfficer(actor); err != nil {
		return filing.RequestView{}, err
	}
	if err := requireOfficeAssigned(actor); err != nil {
		return filing.RequestView{}, err
	}
	in, issues := validateIntakeCorrectionInput(in)
	if len(issues) > 0 {
		return filing.RequestView{}, &ValidationError{Issues: issues}
	}
	now := s.clock.Now().UTC()
	var out filing.RequestView
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		view, err := s.proposeIntakeCorrectionTx(ctx, tx, actor, documentRef, in, now)
		if err != nil {
			return err
		}
		out = view
		return nil
	})
	if err != nil {
		return filing.RequestView{}, err
	}
	return out, nil
}

func (s *Service) proposeIntakeCorrectionTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, documentRef string, in IntakeCorrectionInput, now time.Time,
) (filing.RequestView, error) {
	doc, err := loadCorrectionDocument(ctx, tx, documentRef)
	if err != nil {
		return filing.RequestView{}, err
	}
	if doc.viewState != filing.ViewReady {
		return filing.RequestView{}, registrationViewNotReady()
	}
	assignment := filing.Assignment{Office: doc.office, Segment: doc.segment}
	if !filing.StaffScopeAllows(actor, assignment, s.pack) {
		return filing.RequestView{}, domain.NewForbidden(domain.ReasonOfficeScope,
			pointerOffice, "caller office or segment scope does not cover this paper document")
	}
	if doc.state != DocumentStateReceived {
		return filing.RequestView{}, correctionCaptureStarted()
	}
	payload, err := s.buildCorrectionPayload(ctx, tx, doc, in)
	if err != nil {
		return filing.RequestView{}, err
	}
	if err := lockCorrectionDocument(ctx, tx, doc); err != nil {
		return filing.RequestView{}, err
	}
	return filing.ProposeIntakeCorrectionRequest(ctx, tx, s.pack,
		filing.IntakeCorrectionProposal{
			Document: documentRef, SubjectRevision: doc.revision, Office: doc.office,
			Reason: strings.TrimSpace(in.Reason), ActorID: string(actor.ID),
			Payload: payload, Now: now,
		})
}

func (s *Service) buildCorrectionPayload(ctx context.Context, tx pgx.Tx,
	doc correctionDocument, in IntakeCorrectionInput,
) (filing.IntakeCorrectionPayload, error) {
	payload := filing.IntakeCorrectionPayload{ReturnType: doc.returnType}
	changed := correctionPayloadChanges(&payload, doc, in)
	if !changed {
		return filing.IntakeCorrectionPayload{}, correctionNoChange()
	}
	if payload.PeriodStart != nil || payload.BranchReference != nil {
		_, moved, err := resolveCorrectionTarget(ctx, tx, s.pack, doc, payload)
		if err != nil {
			return filing.IntakeCorrectionPayload{}, err
		}
		if !moved {
			return filing.IntakeCorrectionPayload{}, correctionNoChange()
		}
	}
	return payload, nil
}

func correctionPayloadChanges(payload *filing.IntakeCorrectionPayload,
	doc correctionDocument, in IntakeCorrectionInput,
) bool {
	changed := false
	if in.PeriodStart != nil {
		value := strings.TrimSpace(*in.PeriodStart)
		if value != doc.periodStart {
			payload.PeriodStart = &value
			changed = true
		}
	}
	if in.BranchReference != nil {
		value := strings.TrimSpace(*in.BranchReference)
		if value != doc.branchReference {
			payload.BranchReference = &value
			changed = true
		}
	}
	if in.Attachments != nil {
		normalized := canonicalCorrectionAttachments(*in.Attachments)
		if !correctionAttachmentsEqual(normalized, doc.attachments) {
			payload.Attachments = &normalized
			changed = true
		}
	}
	return changed
}

func correctionNoChange() error {
	return &ValidationError{Issues: []api.FieldError{{
		Pointer: correctionPointerFields, Reason: correctionReasonNoChange,
		Detail: "correction must change the period, branch or attachments",
	}}}
}

func validateIntakeCorrectionInput(in IntakeCorrectionInput) (IntakeCorrectionInput, []api.FieldError) {
	var issues []api.FieldError
	reason := strings.TrimSpace(in.Reason)
	issues = append(issues, validateCorrectionReason(reason)...)
	in.Reason = reason
	if in.PeriodStart != nil {
		value := strings.TrimSpace(*in.PeriodStart)
		issues = append(issues, validateCorrectionPeriod(value)...)
		in.PeriodStart = &value
	}
	if in.BranchReference != nil {
		value := strings.TrimSpace(*in.BranchReference)
		in.BranchReference = &value
	}
	if in.Attachments != nil {
		normalized, attachmentIssues := validateCorrectionAttachments(*in.Attachments)
		issues = append(issues, attachmentIssues...)
		in.Attachments = &normalized
	}
	if in.PeriodStart == nil && in.BranchReference == nil && in.Attachments == nil {
		issues = append(issues, api.FieldError{
			Pointer: correctionPointerFields, Reason: correctionReasonNoChange,
			Detail: "correction must change the period, branch or attachments",
		})
	}
	return in, issues
}

func validateCorrectionReason(reason string) []api.FieldError {
	switch {
	case reason == "":
		return []api.FieldError{{
			Pointer: correctionPointerReason, Reason: correctionReasonReasonReq,
			Detail: "a reason is required to correct intake details",
		}}
	case len(reason) > correctionReasonMaxLength:
		return []api.FieldError{{
			Pointer: correctionPointerReason, Reason: correctionReasonTooLong,
			Detail: "reason must be at most 500 characters",
		}}
	default:
		return nil
	}
}

func validateCorrectionPeriod(value string) []api.FieldError {
	switch {
	case value == "":
		return []api.FieldError{{
			Pointer: correctionPointerPeriodStart, Reason: correctionReasonRequired,
			Detail: "a corrected period_start is required",
		}}
	case !validDay(value):
		return []api.FieldError{{
			Pointer: correctionPointerPeriodStart, Reason: reasonInvalidFormat,
			Detail: "period_start must be a date in YYYY-MM-DD form",
		}}
	default:
		return nil
	}
}

func validateCorrectionAttachments(items []IntakeCorrectionAttachment,
) ([]IntakeCorrectionAttachment, []api.FieldError) {
	var issues []api.FieldError
	seen := make(map[string]bool, len(items))
	normalized := make([]IntakeCorrectionAttachment, 0, len(items))
	for index, item := range items {
		item.Code = strings.TrimSpace(item.Code)
		item.EvidenceReference = strings.TrimSpace(item.EvidenceReference)
		item.Digest = strings.TrimSpace(item.Digest)
		base := fmt.Sprintf("%s/%d", correctionPointerAttachments, index)
		issues = append(issues, validateCorrectionAttachment(item, base, seen)...)
		seen[item.Code] = true
		normalized = append(normalized, item)
	}
	return canonicalCorrectionAttachments(normalized), issues
}

func validateCorrectionAttachment(item IntakeCorrectionAttachment, base string,
	seen map[string]bool,
) []api.FieldError {
	var issues []api.FieldError
	switch {
	case item.Code == "":
		issues = append(issues, api.FieldError{
			Pointer: base + "/code", Reason: correctionReasonRequired,
			Detail: "an attachment code is required",
		})
	case seen[item.Code]:
		issues = append(issues, api.FieldError{
			Pointer: base + "/code", Reason: correctionReasonMismatch,
			Detail: "the attachment code is repeated",
		})
	}
	if item.EvidenceReference == "" {
		issues = append(issues, api.FieldError{
			Pointer: base + "/evidence_reference", Reason: correctionReasonRequired,
			Detail: "an evidence reference is required",
		})
	}
	if !validCorrectionDigest(item.Digest) {
		issues = append(issues, api.FieldError{
			Pointer: base + "/digest", Reason: reasonInvalidFormat,
			Detail: "digest must be a lowercase SHA-256 hex value",
		})
	}
	return issues
}

func validCorrectionDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	for _, c := range value {
		if c < '0' || (c > '9' && c < 'a') || c > 'f' {
			return false
		}
	}
	return true
}

func canonicalCorrectionAttachments(items []IntakeCorrectionAttachment,
) []IntakeCorrectionAttachment {
	out := make([]IntakeCorrectionAttachment, 0, len(items))
	for _, item := range items {
		out = append(out, IntakeCorrectionAttachment{
			Code:              strings.TrimSpace(item.Code),
			EvidenceReference: strings.TrimSpace(item.EvidenceReference),
			Digest:            strings.TrimSpace(item.Digest),
		})
	}
	slices.SortFunc(out, func(a, b IntakeCorrectionAttachment) int {
		return strings.Compare(a.Code, b.Code)
	})
	return out
}

func correctionAttachmentsEqual(a, b []IntakeCorrectionAttachment) bool {
	return slices.Equal(canonicalCorrectionAttachments(a), canonicalCorrectionAttachments(b))
}

func correctionCaptureStarted() error {
	return domain.NewConflict(domain.ReasonCaptureStarted, correctionPointerState,
		"capture has started; re-attribute the return instead")
}

func correctionRequestChanged() error {
	return domain.NewConflict(domain.ReasonRequestChanged, correctionPointerDocument,
		"the paper document changed after the request was proposed")
}

func loadCorrectionDocument(ctx context.Context, tx pgx.Tx, ref string) (correctionDocument, error) {
	query := `SELECT d.reference, d.receipt, d.registration_reference, d.return_type,
	        d.obligation, d.stamp_date, d.office, d.capture_mode, d.state,
	        d.received_by, d.revision, d.attachments,
	        o.period_start, rv.tin, COALESCE(rv.tax_type, ''),
	        COALESCE(rv.branch_reference, ''), COALESCE(rv.view_state, ''),
	        COALESCE(rv.segment, '')
	 FROM paper_document d
	 JOIN obligation o ON o.reference = d.obligation
	 LEFT JOIN registration_view rv
	   ON rv.registration_reference = d.registration_reference
	 WHERE d.reference = $1`
	var doc correctionDocument
	var raw []byte
	err := tx.QueryRow(ctx, query, ref).Scan(
		&doc.reference, &doc.receipt, &doc.registrationReference, &doc.returnType,
		&doc.obligation, &doc.stampDate, &doc.office, &doc.captureMode,
		&doc.state, &doc.receivedBy, &doc.revision, &raw,
		&doc.periodStart, &doc.tin, &doc.taxType,
		&doc.branchReference, &doc.viewState, &doc.segment)
	if errors.Is(err, pgx.ErrNoRows) {
		return correctionDocument{}, domain.ErrNotFound
	}
	if err != nil {
		return correctionDocument{}, fmt.Errorf("load paper document %s: %w", ref, err)
	}
	if err := json.Unmarshal(raw, &doc.attachments); err != nil {
		return correctionDocument{}, fmt.Errorf(
			"decode paper document %s attachments: %w", ref, err)
	}
	doc.attachments = canonicalCorrectionAttachments(doc.attachments)
	return doc, nil
}

// Take obligation locks before the document, as barcode decoding does.
// Even an attachment-only replacement references the original obligation.
// A concurrent capture may have changed the document while we waited.
func lockCorrectionDocument(ctx context.Context, tx pgx.Tx, doc correctionDocument) error {
	if _, err := tx.Exec(ctx, `SELECT reference FROM obligation WHERE reference=$1 FOR KEY SHARE`, doc.obligation); err != nil {
		return fmt.Errorf("lock correction obligation: %w", err)
	}
	var state string
	var revision int
	err := tx.QueryRow(ctx, `SELECT state, revision FROM paper_document
		WHERE reference=$1 FOR UPDATE`, doc.reference).Scan(&state, &revision)
	if err != nil {
		return fmt.Errorf("lock correction document: %w", err)
	}
	if state != DocumentStateReceived {
		return correctionCaptureStarted()
	}
	if revision != doc.revision {
		return correctionRequestChanged()
	}
	return nil
}

func resolveCorrectionTarget(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	doc correctionDocument, payload filing.IntakeCorrectionPayload,
) (correctionTarget, bool, error) {
	if payload.PeriodStart == nil && payload.BranchReference == nil {
		return correctionTarget{}, false, nil
	}
	registration := doc.registrationReference
	if payload.BranchReference != nil {
		next, err := correctionBranchRegistration(ctx, tx, doc, *payload.BranchReference)
		if err != nil {
			return correctionTarget{}, false, err
		}
		registration = next
	}
	periodStart := doc.periodStart
	if payload.PeriodStart != nil {
		periodStart = *payload.PeriodStart
	}
	target, found, err := lockCorrectionTarget(ctx, tx, registration, doc.returnType, periodStart)
	if err != nil {
		return correctionTarget{}, false, err
	}
	if !found {
		pointer := correctionPointerBranchReference
		if payload.PeriodStart != nil {
			pointer = correctionPointerPeriodStart
		}
		return correctionTarget{}, false, &ValidationError{Issues: []api.FieldError{{
			Pointer: pointer, Reason: correctionReasonUnknownCode,
			Detail: "no obligation exists for the corrected period and branch",
		}}}
	}
	if target.record.obligation.Reference == doc.obligation {
		return correctionTarget{}, false, nil
	}
	if target.record.viewState != filing.ViewReady {
		return correctionTarget{}, false, registrationViewNotReady()
	}
	if err := checkPaperObligation(target.record.obligation); err != nil {
		return correctionTarget{}, false, err
	}
	if err := checkCorrectionChannel(ctx, tx, pack, doc, registration, target); err != nil {
		return correctionTarget{}, false, err
	}
	return target, true, nil
}

func correctionBranchRegistration(ctx context.Context, tx pgx.Tx, doc correctionDocument,
	branch string,
) (string, error) {
	var registration, viewState string
	err := tx.QueryRow(ctx,
		`SELECT registration_reference, COALESCE(view_state, '')
		 FROM registration_view
		 WHERE tin = $1 AND tax_type = $2 AND branch_reference = $3
		 ORDER BY CASE WHEN view_state = $4 THEN 0 ELSE 1 END,
		          registration_reference
		 LIMIT 1`, doc.tin, doc.taxType, branch, filing.ViewReady).
		Scan(&registration, &viewState)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", &ValidationError{Issues: []api.FieldError{{
			Pointer: correctionPointerBranchReference, Reason: correctionReasonUnknownCode,
			Detail: "branch reference is not registered for this taxpayer and tax type",
		}}}
	}
	if err != nil {
		return "", fmt.Errorf("resolve correction branch for %s: %w", doc.reference, err)
	}
	if viewState != filing.ViewReady {
		return "", registrationViewNotReady()
	}
	return registration, nil
}

func lockCorrectionTarget(ctx context.Context, tx pgx.Tx, registration, returnType,
	periodStart string,
) (correctionTarget, bool, error) {
	var target correctionTarget
	o := &target.record.obligation
	err := tx.QueryRow(ctx,
		`SELECT o.reference, o.registration_reference, o.return_type, o.period_start,
		        o.period_end, o.opens_on, o.statutory_due_date, o.effective_due_date,
		        o.extended_due_date, o.state, o.cancel_reason, o.final_period,
		        o.original_period_end, o.filed_return, o.first_filed_on, o.escalated_on,
		        o.review_flag, o.revision, rv.taxpayer_reference,
		        COALESCE(rv.view_state, ''), COALESCE(rv.revision, 1)
		 FROM obligation o
		 JOIN registration_view rv
		   ON rv.registration_reference = o.registration_reference
		 WHERE o.registration_reference = $1 AND o.return_type = $2
		   AND o.period_start = $3
		 FOR UPDATE OF o`, registration, returnType, periodStart).
		Scan(&o.Reference, &o.RegistrationReference, &o.ReturnType, &o.PeriodStart,
			&o.PeriodEnd, &o.OpensOn, &o.StatutoryDueDate, &o.EffectiveDueDate,
			&o.ExtendedDueDate, &o.State, &o.CancelReason, &o.FinalPeriod,
			&o.OriginalPeriodEnd, &o.FiledReturn, &o.FirstFiledOn, &o.EscalatedOn,
			&o.ReviewFlag, &o.Revision, &target.record.taxpayerReference,
			&target.record.viewState, &target.record.viewRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return correctionTarget{}, false, nil
	}
	if err != nil {
		return correctionTarget{}, false, fmt.Errorf(
			"lock correction target for %s: %w", registration, err)
	}
	target.record.registrationReference = o.RegistrationReference
	target.registrationRef = registration
	target.periodStart = o.PeriodStart
	return target, true, nil
}

func checkCorrectionChannel(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	doc correctionDocument, registration string, target correctionTarget,
) error {
	svc := &Service{pack: pack}
	if _, err := svc.checkPaperChannel(doc.returnType, target.periodStart); err != nil {
		return err
	}
	segment, err := filing.RegistrationSegmentOn(ctx, tx, registration, doc.stampDate)
	if err != nil {
		return fmt.Errorf("resolve correction segment for %s: %w", doc.reference, err)
	}
	if pack.RequiresElectronicFiling(segment) {
		return domain.NewConflict(domain.ReasonElectronicFilingRequired, pointerChannel,
			"this taxpayer segment must file electronically")
	}
	return nil
}

// IntakeCorrectionApplier applies approved intake corrections to paper rows,
// obligations and receipts in the decision transaction.
type IntakeCorrectionApplier struct {
	pack   *countrypack.Pack
	signer filing.ReceiptSigner
}

// NewIntakeCorrectionApplier builds the paper applier for intake correction
// decisions.
func NewIntakeCorrectionApplier(pack *countrypack.Pack,
	signer filing.ReceiptSigner,
) *IntakeCorrectionApplier {
	return &IntakeCorrectionApplier{pack: pack, signer: signer}
}

type correctionApplyContext struct {
	actor auth.Principal
	now   time.Time
	day   string
}

// ApplyIntakeCorrection moves the received document to corrected, creates its
// replacement, and on a period or branch change restores and files obligations
// and revokes the old receipt while issuing a revised one.
func (a *IntakeCorrectionApplier) ApplyIntakeCorrection(ctx context.Context, tx pgx.Tx,
	req filing.Request, payload filing.IntakeCorrectionPayload, actor auth.Principal,
	now time.Time, day string,
) (string, error) {
	doc, err := loadCorrectionDocument(ctx, tx, req.SubjectReference)
	if err != nil {
		return "", err
	}
	if doc.viewState != filing.ViewReady {
		return "", registrationViewNotReady()
	}
	if doc.state != DocumentStateReceived {
		return "", correctionCaptureStarted()
	}
	if doc.revision != req.SubjectRevision {
		return "", correctionRequestChanged()
	}
	periodChanged := payload.PeriodStart != nil &&
		strings.TrimSpace(*payload.PeriodStart) != doc.periodStart
	branchChanged := payload.BranchReference != nil &&
		strings.TrimSpace(*payload.BranchReference) != doc.branchReference
	attachmentsChanged := payload.Attachments != nil &&
		!correctionAttachmentsEqual(*payload.Attachments, doc.attachments)
	if !periodChanged && !branchChanged && !attachmentsChanged {
		return "", correctionRequestChanged()
	}
	if periodChanged || branchChanged {
		decision := correctionApplyContext{actor: actor, now: now, day: day}
		return a.applyMovedCorrection(ctx, tx, req, payload, doc, decision)
	}
	if err := lockCorrectionDocument(ctx, tx, doc); err != nil {
		return "", err
	}
	return a.applyAttachmentCorrection(ctx, tx, payload, doc)
}

func (a *IntakeCorrectionApplier) applyMovedCorrection(ctx context.Context, tx pgx.Tx,
	req filing.Request, payload filing.IntakeCorrectionPayload, doc correctionDocument,
	decision correctionApplyContext,
) (string, error) {
	target, changed, err := resolveCorrectionTarget(ctx, tx, a.pack, doc, payload)
	if err != nil {
		var validation *ValidationError
		if errors.As(err, &validation) {
			return "", correctionRequestChanged()
		}
		return "", err
	}
	if !changed {
		return "", correctionRequestChanged()
	}
	original, found, err := lockCorrectionTarget(ctx, tx, doc.registrationReference,
		doc.returnType, doc.periodStart)
	if err != nil {
		return "", err
	}
	if !found || !correctionObligationMatches(original.record.obligation, doc) ||
		target.record.obligation.Reference == original.record.obligation.Reference {
		return "", correctionRequestChanged()
	}
	if err := lockCorrectionDocument(ctx, tx, doc); err != nil {
		return "", err
	}
	newRef, err := a.replaceMovedDocument(ctx, tx, doc, payload, target, decision.now)
	if err != nil {
		return "", err
	}
	if err := revertCorrectionObligation(ctx, tx, original.record.obligation,
		req.Reference, decision,
		a.pack.EscalationDays(doc.taxType, doc.segment)); err != nil {
		return "", err
	}
	if err := filePaperObligation(ctx, tx, target.record, newRef, decision.actor,
		decision.now, doc.stampDate); err != nil {
		return "", err
	}
	if err := markDocumentCorrected(ctx, tx, doc.reference, doc.revision); err != nil {
		return "", err
	}
	return newRef, nil
}

func correctionObligationMatches(o filing.Obligation, doc correctionDocument) bool {
	return o.State == obligationStateFiled && o.FiledReturn == "" &&
		o.FirstFiledOn == doc.stampDate
}

func (a *IntakeCorrectionApplier) replaceMovedDocument(ctx context.Context, tx pgx.Tx,
	doc correctionDocument, payload filing.IntakeCorrectionPayload,
	target correctionTarget, now time.Time,
) (string, error) {
	newRef := documentReferencePrefix + strings.ToLower(rand.Text())
	attachments := doc.attachments
	if payload.Attachments != nil {
		attachments = canonicalCorrectionAttachments(*payload.Attachments)
	}
	receiptIn := ReceiptInput{
		TIN: doc.tin, ReturnType: doc.returnType, PeriodStart: target.periodStart,
		StampDate: doc.stampDate, Office: doc.office,
	}
	receivedBy := auth.Principal{ID: domain.PrincipalID(doc.receivedBy)}
	digest, err := paperDocumentDigest(newRef, target.record, receiptIn, receivedBy)
	if err != nil {
		return "", err
	}
	issuer := &Service{pack: a.pack, signer: a.signer}
	receipt, err := issuer.issueFactReceipt(ctx, tx,
		fmt.Sprintf("filing_receipt:%s:1", newRef), target.record, receiptIn, digest, now)
	if err != nil {
		return "", err
	}
	if err := revokeCorrectionReceipt(ctx, tx, doc.receipt, now); err != nil {
		return "", err
	}
	if err := insertCorrectionDocument(ctx, tx, correctionDocumentInsert{
		reference: newRef, receipt: receipt.Reference,
		registrationReference: target.registrationRef, returnType: doc.returnType,
		obligation: target.record.obligation.Reference, stampDate: doc.stampDate,
		office: doc.office, captureMode: doc.captureMode, receivedBy: doc.receivedBy,
		attachments: attachments,
	}); err != nil {
		return "", err
	}
	if err := publishFactReceipt(ctx, tx, target.record, newRef, receipt, receiptIn, now); err != nil {
		return "", err
	}
	return newRef, nil
}

func revokeCorrectionReceipt(ctx context.Context, tx pgx.Tx, receipt string,
	now time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE filing_receipt SET revoked_at = $2
		 WHERE reference = $1 AND revoked_at IS NULL`, receipt, now.UTC())
	if err != nil {
		return fmt.Errorf("revoke receipt %s: %w", receipt, err)
	}
	if tag.RowsAffected() != 1 {
		return correctionRequestChanged()
	}
	return nil
}

func revertCorrectionObligation(ctx context.Context, tx pgx.Tx, o filing.Obligation,
	requestRef string, decision correctionApplyContext, escalationDays int,
) error {
	state := filing.ObligationClockState(filing.Obligation{
		OpensOn: o.OpensOn, EffectiveDueDate: o.EffectiveDueDate,
		State: filing.ObligationOpen,
	}, decision.day, escalationDays)
	tag, err := tx.Exec(ctx,
		`UPDATE obligation
		 SET state = $2, first_filed_on = '', revision = revision + 1
		 WHERE reference = $1 AND revision = $3 AND state = $4`,
		o.Reference, state, o.Revision, obligationStateFiled)
	if err != nil {
		return fmt.Errorf("restore obligation %s on intake correction: %w", o.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return correctionRequestChanged()
	}
	sequence, err := nextHistorySequence(ctx, tx, o.Reference)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO obligation_history
		 (obligation, sequence, from_state, to_state, cause, source_event, actor, recorded_at)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		o.Reference, sequence, obligationStateFiled, state,
		correctionCauseObligation, requestRef, decision.actor.ID.String(), decision.now.UTC())
	if err != nil {
		return fmt.Errorf("append corrective obligation history for %s: %w", o.Reference, err)
	}
	return nil
}

type correctionDocumentInsert struct {
	reference             string
	receipt               string
	registrationReference string
	returnType            string
	obligation            string
	stampDate             string
	office                string
	captureMode           string
	receivedBy            string
	attachments           []IntakeCorrectionAttachment
}

func insertCorrectionDocument(ctx context.Context, tx pgx.Tx,
	insert correctionDocumentInsert,
) error {
	attachments := insert.attachments
	if attachments == nil {
		attachments = []IntakeCorrectionAttachment{}
	}
	encoded, err := json.Marshal(attachments)
	if err != nil {
		return fmt.Errorf("encode corrected attachments: %w", err)
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO paper_document
		 (reference, receipt, registration_reference, return_type, obligation,
		  stamp_date, office, capture_mode, state, batch, barcode_token,
		  received_by, resulting_return, resulting_version, revision, attachments)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, '', '', $10, '', 0, 1, $11)`,
		insert.reference, insert.receipt, insert.registrationReference,
		insert.returnType, insert.obligation, insert.stampDate, insert.office,
		insert.captureMode, DocumentStateReceived, insert.receivedBy, encoded)
	if err != nil {
		return fmt.Errorf("insert corrected paper document %s: %w", insert.reference, err)
	}
	return nil
}

func markDocumentCorrected(ctx context.Context, tx pgx.Tx, reference string,
	revision int,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE paper_document
		 SET state = $2, revision = revision + 1
		 WHERE reference = $1 AND revision = $3 AND state = $4`,
		reference, DocumentStateCorrected, revision, DocumentStateReceived)
	if err != nil {
		return fmt.Errorf("mark paper document %s corrected: %w", reference, err)
	}
	if tag.RowsAffected() != 1 {
		return correctionRequestChanged()
	}
	return nil
}

func (a *IntakeCorrectionApplier) applyAttachmentCorrection(ctx context.Context,
	tx pgx.Tx, payload filing.IntakeCorrectionPayload, doc correctionDocument,
) (string, error) {
	attachments := canonicalCorrectionAttachments(*payload.Attachments)
	newRef := documentReferencePrefix + strings.ToLower(rand.Text())
	if err := insertCorrectionDocument(ctx, tx, correctionDocumentInsert{
		reference: newRef, receipt: doc.receipt,
		registrationReference: doc.registrationReference, returnType: doc.returnType,
		obligation: doc.obligation, stampDate: doc.stampDate, office: doc.office,
		captureMode: doc.captureMode, receivedBy: doc.receivedBy,
		attachments: attachments,
	}); err != nil {
		return "", err
	}
	if err := markDocumentCorrected(ctx, tx, doc.reference, doc.revision); err != nil {
		return "", err
	}
	return newRef, nil
}
