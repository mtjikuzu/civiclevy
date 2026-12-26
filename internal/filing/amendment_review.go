package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// Amendment review request kind, states, causes and events fixed by F2m.
const (
	RequestKindAmendmentReview = "amendment_review"

	ActionReturnVersionRejected = "return_version_rejected"
	SchemaReturnVersionRejected = "ReturnVersionRejected"
	ActionFilingRejectionNotice = "filing_rejection_notice"
	SchemaFilingRejectionNotice = "FilingRejectionNotice"

	returnVersionCauseAmendmentReview   = "amendment_review"
	returnVersionCauseAmendmentApproved = "amendment_review_approved"
	returnVersionCauseAmendmentRejected = "amendment_review_rejected"
)

// AmendmentReviewPayload is stored on an amendment_review request. It carries
// only the differences between the standing version and the amendment, never
// the full return content.
type AmendmentReviewPayload struct {
	Version         int            `json:"version"`
	VersionRevision int            `json:"version_revision"`
	PriorVersion    int            `json:"prior_version"`
	Trigger         string         `json:"trigger"`
	Changes         []ReturnChange `json:"changes"`
	TaxDueChange    string         `json:"tax_due_change,omitempty"`
}

// ReturnVersionRejectedPayload is the typed payload of a
// return_version_rejected event.
type ReturnVersionRejectedPayload struct {
	SchemaID      string `json:"schema_id"`
	SchemaVersion int    `json:"schema_version"`
	Return        string `json:"return"`
	Version       int    `json:"version"`
	Reason        string `json:"reason"`
}

// Schema names the version 1 return_version_rejected payload.
func (ReturnVersionRejectedPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaReturnVersionRejected)
}

// RejectionNoticePayload is the typed payload of a filing_rejection_notice
// notice event. It carries identifiers and filing facts only; recipient contact
// details are resolved by the shared notice receiver.
type RejectionNoticePayload struct {
	Issues                []AssessmentIssue `json:"issues,omitempty"`
	NoticeNumber          string            `json:"notice_number"`
	TaxpayerReference     string            `json:"taxpayer_reference"`
	RegistrationReference string            `json:"registration_reference"`
	Obligation            string            `json:"obligation"`
	ReturnType            string            `json:"return_type"`
	PeriodStart           string            `json:"period_start"`
	PeriodEnd             string            `json:"period_end"`
	Return                string            `json:"return"`
	Version               int               `json:"version"`
	Reason                string            `json:"reason"`
}

// Schema names the version 1 filing_rejection_notice payload.
func (RejectionNoticePayload) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaFilingRejectionNotice)
}

type amendmentReviewVersionRecord struct {
	returnRef         string
	versionNo         int
	kind              string
	priorVersion      int
	state             string
	revision          int
	definitionCode    string
	definitionVersion int
	content           json.RawMessage
	nilReturn         bool
	submittedBy       string
	reason            string
}

type amendmentReviewPriorRecord struct {
	versionNo         int
	definitionCode    string
	definitionVersion int
	content           json.RawMessage
}

func loadAmendmentReviewVersion(ctx context.Context, tx pgx.Tx,
	returnRef string, versionNo int,
) (amendmentReviewVersionRecord, bool, error) {
	var record amendmentReviewVersionRecord
	err := tx.QueryRow(ctx,
		`SELECT "return", version_no, kind, prior_version, state, revision,
		        definition_code, definition_version, content, nil, submitted_by, reason
		 FROM return_version
		 WHERE "return" = $1 AND version_no = $2 FOR UPDATE`,
		returnRef, versionNo).Scan(
		&record.returnRef, &record.versionNo, &record.kind, &record.priorVersion,
		&record.state, &record.revision, &record.definitionCode,
		&record.definitionVersion, &record.content, &record.nilReturn,
		&record.submittedBy, &record.reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return amendmentReviewVersionRecord{}, false, nil
	}
	if err != nil {
		return amendmentReviewVersionRecord{}, false,
			fmt.Errorf("load return version %s/v%d for amendment review: %w",
				returnRef, versionNo, err)
	}
	return record, true, nil
}

func loadAmendmentReviewPriorVersion(ctx context.Context, tx pgx.Tx,
	returnRef string, versionNo int,
) (amendmentReviewPriorRecord, error) {
	var record amendmentReviewPriorRecord
	err := tx.QueryRow(ctx,
		`SELECT version_no, definition_code, definition_version, content
		 FROM return_version WHERE "return" = $1 AND version_no = $2`,
		returnRef, versionNo).Scan(&record.versionNo, &record.definitionCode,
		&record.definitionVersion, &record.content)
	if errors.Is(err, pgx.ErrNoRows) {
		return amendmentReviewPriorRecord{}, fmt.Errorf(
			"amendment %s/v%d names missing prior version %d",
			returnRef, versionNo, versionNo)
	}
	if err != nil {
		return amendmentReviewPriorRecord{}, fmt.Errorf(
			"load prior version %s/v%d for amendment review: %w",
			returnRef, versionNo, err)
	}
	return record, nil
}

func amendmentReviewPayloadFor(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	record amendmentReviewVersionRecord,
) (AmendmentReviewPayload, bool, error) {
	if record.kind != ReturnKindTaxpayerAmendment || record.priorVersion < 1 {
		return AmendmentReviewPayload{}, false, nil
	}
	if pack == nil {
		return AmendmentReviewPayload{}, false, errors.New("filing pack unavailable")
	}
	prior, err := loadAmendmentReviewPriorVersion(ctx, tx, record.returnRef,
		record.priorVersion)
	if err != nil {
		return AmendmentReviewPayload{}, false, err
	}
	newDef, ok := returnDefinitionVersion(pack, record.definitionCode,
		record.definitionVersion)
	if !ok {
		return AmendmentReviewPayload{}, false, fmt.Errorf(
			"amendment %s/v%d pins missing definition %s version %d",
			record.returnRef, record.versionNo, record.definitionCode,
			record.definitionVersion)
	}
	priorDef, ok := returnDefinitionVersion(pack, prior.definitionCode,
		prior.definitionVersion)
	if !ok {
		return AmendmentReviewPayload{}, false, fmt.Errorf(
			"prior version %s/v%d pins missing definition %s version %d",
			record.returnRef, prior.versionNo, prior.definitionCode,
			prior.definitionVersion)
	}
	priorContent, err := decodeSubmittedContent(prior.content, priorDef, pack)
	if err != nil {
		return AmendmentReviewPayload{}, false, fmt.Errorf(
			"decode prior version %s/v%d content for amendment review: %w",
			record.returnRef, prior.versionNo, err)
	}
	newContent, err := decodeSubmittedContent(record.content, newDef, pack)
	if err != nil {
		return AmendmentReviewPayload{}, false, fmt.Errorf(
			"decode amendment %s/v%d content for review: %w",
			record.returnRef, record.versionNo, err)
	}
	priorMinor, err := amendmentTaxDueMinor(pack, priorDef, priorContent)
	if err != nil {
		return AmendmentReviewPayload{}, false, fmt.Errorf(
			"read prior tax due for %s/v%d: %w", record.returnRef, prior.versionNo, err)
	}
	newMinor, err := amendmentTaxDueMinor(pack, newDef, newContent)
	if err != nil {
		return AmendmentReviewPayload{}, false, fmt.Errorf(
			"read amendment tax due for %s/v%d: %w", record.returnRef, record.versionNo, err)
	}
	needed, trigger, err := pack.AmendmentReviewNeeded(priorMinor, newMinor)
	if err != nil {
		return AmendmentReviewPayload{}, false,
			fmt.Errorf("evaluate amendment review for %s/v%d: %w",
				record.returnRef, record.versionNo, err)
	}
	if !needed {
		return AmendmentReviewPayload{}, false, nil
	}
	changes, taxDueChange, err := CompareReturnContent(pack, priorContent, newContent,
		priorDef, newDef)
	if err != nil {
		return AmendmentReviewPayload{}, false, fmt.Errorf(
			"compare amendment %s/v%d with v%d: %w",
			record.returnRef, record.versionNo, prior.versionNo, err)
	}
	return AmendmentReviewPayload{
		Version:      record.versionNo,
		PriorVersion: record.priorVersion,
		Trigger:      trigger,
		Changes:      changes,
		TaxDueChange: taxDueChange,
	}, true, nil
}

func amendmentTaxDueMinor(pack *countrypack.Pack, definition countrypack.ReturnDefinition,
	content ReturnVersionContent,
) (int64, error) {
	if definition.TaxDueField == "" {
		return 0, errors.New("return definition has no tax due field")
	}
	raw, ok := content.Fields[definition.TaxDueField]
	if !ok {
		return 0, fmt.Errorf("field %s is missing", definition.TaxDueField)
	}
	money, err := wireMoney(pack, raw)
	if err != nil {
		return 0, err
	}
	return money.MinorUnits(), nil
}

// applyAmendmentReviewIfNeeded sends a submitted taxpayer amendment to review
// when the pack rule fires. It moves the version to awaiting_approval and opens
// the amendment_review request in the same transaction. A version that is not
// a submitted taxpayer amendment, or an amendment the rule does not catch, is
// left untouched and reports false.
func applyAmendmentReviewIfNeeded(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	returnRef string, versionNo int, at time.Time,
) (bool, error) {
	record, found, err := loadAmendmentReviewVersion(ctx, tx, returnRef, versionNo)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	if record.state != ReturnStateSubmitted ||
		record.kind != ReturnKindTaxpayerAmendment {
		return false, nil
	}
	payload, needed, err := amendmentReviewPayloadFor(ctx, tx, pack, record)
	if err != nil {
		return false, err
	}
	if !needed {
		return false, nil
	}
	revision, err := transitionAmendmentReviewVersion(ctx, tx,
		amendmentVersionTransition{
			record: record, fromState: ReturnStateSubmitted,
			toState: ReturnStateAwaitingApproval,
			cause:   returnVersionCauseAmendmentReview, actor: record.submittedBy, at: at,
		})
	if err != nil {
		return false, err
	}
	payload.VersionRevision = revision
	if _, err := openVersionReviewRequest(ctx, tx, pack, record, RequestKindAmendmentReview, payload, at); err != nil {
		return false, err
	}
	return true, nil
}

type amendmentVersionTransition struct {
	record    amendmentReviewVersionRecord
	fromState string
	toState   string
	cause     string
	actor     string
	at        time.Time
}

func transitionAmendmentReviewVersion(ctx context.Context, tx pgx.Tx,
	transition amendmentVersionTransition,
) (int, error) {
	record := transition.record
	var revision int
	err := tx.QueryRow(ctx,
		`UPDATE return_version SET state = $4, revision = revision + 1
		 WHERE "return" = $1 AND version_no = $2 AND state = $3 AND revision = $5
		 RETURNING revision`,
		record.returnRef, record.versionNo, transition.fromState, transition.toState,
		record.revision).Scan(&revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, domain.NewConflict(domain.ReasonRequestChanged, requestPointerRequest,
			"the return version changed before the decision committed")
	}
	if err != nil {
		return 0, fmt.Errorf("move return version %s/v%d to %s: %w",
			record.returnRef, record.versionNo, transition.toState, err)
	}
	if err := appendReturnVersionHistoryRow(ctx, tx, versionHistoryRow{
		returnRef: record.returnRef, versionNo: record.versionNo,
		fromState: transition.fromState, toState: transition.toState,
		cause: transition.cause, actor: transition.actor, now: transition.at,
	}); err != nil {
		return 0, err
	}
	return revision, nil
}

func openVersionReviewRequest(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	record amendmentReviewVersionRecord, kind string, payload any, at time.Time,
) (string, error) {
	subjectRevision, office, err := loadAmendmentReviewSubject(ctx, tx, record.returnRef)
	if err != nil {
		return "", err
	}
	schedule, err := pinFilingApproval(pack, kind)
	if err != nil {
		return "", fmt.Errorf("pin version review approval chain: %w", err)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return "", fmt.Errorf("encode version review payload: %w", err)
	}
	req := Request{
		Reference: newRequestReference(), Kind: kind,
		SubjectKind: RequestSubjectReturn, SubjectReference: record.returnRef,
		SubjectRevision: subjectRevision, State: RequestStateProposed,
		ProposedBy: record.submittedBy, Office: office,
		Payload: encoded, Schedule: schedule, Reason: record.reason, Revision: 1,
	}
	if err := insertRequest(ctx, tx, req); err != nil {
		return "", err
	}
	if err := appendRequestHistory(ctx, tx, requestHistoryInsert{
		request: req.Reference, sequence: 1, toState: RequestStateProposed,
		cause: requestCauseProposed, actor: record.submittedBy, at: at,
	}); err != nil {
		return "", err
	}
	return req.Reference, nil
}

func loadAmendmentReviewSubject(ctx context.Context, tx pgx.Tx, returnRef string,
) (int, string, error) {
	var office string
	var revision int
	err := tx.QueryRow(ctx,
		`SELECT tr.revision, COALESCE(rv.office, '')
		 FROM tax_return tr
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE tr.reference = $1`, returnRef).Scan(&revision, &office)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, "", domain.ErrNotFound
	}
	if err != nil {
		return 0, "", fmt.Errorf("load amendment review subject for %s: %w",
			returnRef, err)
	}
	if revision < 1 {
		revision = 1
	}
	return revision, office, nil
}

func decodeAmendmentReviewPayload(req Request) (AmendmentReviewPayload, error) {
	var payload AmendmentReviewPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return AmendmentReviewPayload{}, fmt.Errorf(
			"decode amendment review payload for %s: %w", req.Reference, err)
	}
	return payload, nil
}

// rejectAmendmentReviewVersion moves the amendment to rejected, records its
// history and publishes the rejection event and owner notice. The standing
// version is not touched.
func (s *RequestService) rejectAmendmentReviewVersion(ctx context.Context, tx pgx.Tx,
	d decisionContext, reason string,
) error {
	payload, err := decodeAmendmentReviewPayload(d.req)
	if err != nil {
		return err
	}
	record, found, err := loadAmendmentReviewVersion(ctx, tx, d.req.SubjectReference,
		payload.Version)
	if err != nil {
		return err
	}
	if !found || record.state != ReturnStateAwaitingApproval ||
		record.revision != payload.VersionRevision {
		return requestChanged()
	}
	if _, err := transitionAmendmentReviewVersion(ctx, tx, amendmentVersionTransition{
		record: record, fromState: ReturnStateAwaitingApproval,
		toState: ReturnStateRejected, cause: returnVersionCauseAmendmentRejected,
		actor: string(d.actor.ID), at: d.now,
	}); err != nil {
		return err
	}
	if err := publishVersionRejection(ctx, tx, d, record, reason); err != nil {
		return err
	}
	return s.releaseAfterAmendmentRejection(ctx, tx, d)
}

func (s *RequestService) releaseAfterAmendmentRejection(ctx context.Context, tx pgx.Tx,
	d decisionContext,
) error {
	released, err := releaseWaitingVersion(ctx, tx, d.req.SubjectReference,
		string(d.actor.ID), d.now)
	if err != nil {
		return err
	}
	return assessReleasedVersion(ctx, tx, s.pack, d.req.SubjectReference, released, d.now)
}

func publishVersionRejection(ctx context.Context, tx pgx.Tx, d decisionContext,
	record amendmentReviewVersionRecord, reason string,
) error {
	revision, err := registrationSubjectRevision(ctx, tx,
		d.record.RegistrationReference)
	if err != nil {
		return err
	}
	sequence, err := nextObligationEventSequence(ctx, tx,
		d.record.RegistrationReference, revision)
	if err != nil {
		return err
	}
	event, err := NewEvent(
		fmt.Sprintf("return-version-rejected:%s:v%d", record.returnRef, record.versionNo),
		ActionReturnVersionRejected, d.record.RegistrationReference,
		revision, sequence, d.now, ReturnVersionRejectedPayload{
			SchemaID: SchemaReturnVersionRejected, SchemaVersion: 1,
			Return: record.returnRef, Version: record.versionNo, Reason: reason,
		})
	if err != nil {
		return fmt.Errorf("build return_version_rejected event for %s: %w",
			record.returnRef, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append return_version_rejected event for %s: %w",
			record.returnRef, err)
	}
	if d.req.Kind == RequestKindRejectionReview && (record.kind == ReturnKindOfficerRevision || record.kind == ReturnKindDeemed) {
		return nil
	}
	return publishFilingRejectionNotice(ctx, tx, d, record, reason, revision)
}

func publishFilingRejectionNotice(ctx context.Context, tx pgx.Tx, d decisionContext,
	record amendmentReviewVersionRecord, reason string, revision int,
) error {
	taxpayer := d.record.TaxpayerReference
	if taxpayer == "" {
		var err error
		taxpayer, err = registrationTaxpayerReference(ctx, tx,
			d.record.RegistrationReference)
		if err != nil {
			return err
		}
	}
	if taxpayer == "" {
		return fmt.Errorf("filing rejection notice for %s has no taxpayer reference",
			record.returnRef)
	}
	noticeNumber, err := nextFilingNoticeNumber(ctx, tx)
	if err != nil {
		return err
	}
	sequence, err := nextObligationEventSequence(ctx, tx,
		d.record.RegistrationReference, revision)
	if err != nil {
		return err
	}
	payload := RejectionNoticePayload{
		NoticeNumber:          noticeNumber,
		TaxpayerReference:     taxpayer,
		RegistrationReference: d.record.RegistrationReference,
		Obligation:            d.record.Reference,
		ReturnType:            d.record.ReturnType,
		PeriodStart:           d.record.PeriodStart,
		PeriodEnd:             d.record.PeriodEnd,
		Return:                record.returnRef,
		Version:               record.versionNo,
		Reason:                reason,
	}
	if d.req.Kind == RequestKindRejectionReview {
		payload.Issues, err = loadAssessmentIssues(ctx, tx, record.returnRef, record.versionNo)
		if err != nil {
			return err
		}
		payload.Reason = rejectionNoticeReason(reason, payload.Issues)
	}
	event, err := NewEvent(
		fmt.Sprintf("filing-rejection-notice:%s:v%d", record.returnRef, record.versionNo),
		ActionFilingRejectionNotice, d.record.RegistrationReference,
		revision, sequence, d.now, payload)
	if err != nil {
		return fmt.Errorf("build filing_rejection_notice event for %s: %w",
			record.returnRef, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append filing_rejection_notice event for %s: %w",
			record.returnRef, err)
	}
	return nil
}

// approveAmendmentReviewVersion moves the version back to submitted and
// assesses it in the same transaction, so approval releases it to assessment
// and the normal handoff path replaces the standing version.
func (s *RequestService) approveAmendmentReviewVersion(ctx context.Context, tx pgx.Tx,
	d *decisionContext,
) (decisionEffect, error) {
	payload, err := decodeAmendmentReviewPayload(d.req)
	if err != nil {
		return decisionEffect{}, err
	}
	record, found, err := loadAmendmentReviewVersion(ctx, tx, d.req.SubjectReference,
		payload.Version)
	if err != nil {
		return decisionEffect{}, err
	}
	if !found || record.state != ReturnStateAwaitingApproval ||
		record.revision != payload.VersionRevision {
		return decisionEffect{}, requestChanged()
	}
	if _, err := transitionAmendmentReviewVersion(ctx, tx, amendmentVersionTransition{
		record: record, fromState: ReturnStateAwaitingApproval,
		toState: ReturnStateSubmitted, cause: returnVersionCauseAmendmentApproved,
		actor: string(d.actor.ID), at: d.now,
	}); err != nil {
		return decisionEffect{}, err
	}
	if err := assessReleasedVersion(ctx, tx, s.pack, d.req.SubjectReference,
		payload.Version, d.now); err != nil {
		return decisionEffect{}, err
	}
	return decisionEffect{}, moveRequestState(ctx, tx, &d.req, RequestStateApproved,
		requestCauseApproved, d.actor, d.now)
}

func checkAmendmentReviewSubject(ctx context.Context, tx pgx.Tx,
	d *decisionContext,
) error {
	payload, err := decodeAmendmentReviewPayload(d.req)
	if err != nil {
		return err
	}
	record, found, err := loadAmendmentReviewVersion(ctx, tx, d.req.SubjectReference,
		payload.Version)
	if err != nil {
		return err
	}
	if !found || record.state != ReturnStateAwaitingApproval ||
		record.revision != payload.VersionRevision {
		return requestChanged()
	}
	return nil
}
