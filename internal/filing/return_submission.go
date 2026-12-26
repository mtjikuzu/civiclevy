package filing

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/canon"
)

// Return submission states, kinds and channels fixed by F1l and F4f.
const (
	ReturnStateSubmitted = "submitted"

	ReturnKindOriginal = "original"

	ReturnChannelAPI     = countrypack.ReturnChannelAPI
	ReturnChannelPortal  = countrypack.ReturnChannelPortal
	ReturnChannelUpload  = countrypack.ReturnChannelUpload
	ReturnChannelBulk    = countrypack.ReturnChannelBulk
	ReturnChannelCounter = countrypack.ReturnChannelCounter

	ActionReturnSubmitted = "return_submitted"

	obligationCauseFiled = "filed"

	returnVersionCauseSubmitted = "submitted"
	returnVersionPointerDraft   = "/draft"
	returnVersionPointerObl     = "/obligation"
	submissionChannelPointer    = "/channel"
)

const (
	reasonWarningNotAcknowledged = "warning_not_acknowledged"
	reasonUnknownCode            = "unknown_code"
	reasonNilNotAllowed          = "nil_not_allowed"
	nilReturnPointer             = "/nil"
)

// ReturnSubmissionInput is the body of POST /api/v1/returns/{return}/submission.
type ReturnSubmissionInput struct {
	AcknowledgedWarnings []string `json:"acknowledged_warnings"`
	ConfirmSupersede     bool     `json:"confirm_supersede,omitempty"`
}

// ReturnVersionHistoryEntry is one append-only return version state change.
type ReturnVersionHistoryEntry struct {
	Sequence   int       `json:"sequence"`
	FromState  string    `json:"from_state"`
	ToState    string    `json:"to_state"`
	Cause      string    `json:"cause"`
	Actor      string    `json:"actor"`
	RecordedAt time.Time `json:"recorded_at"`
}

// ReturnVersionContent is submitted return content in wire form, the shape a
// client sent in the draft.
type ReturnVersionContent struct {
	Fields    map[string]json.RawMessage              `json:"fields"`
	Schedules map[string][]map[string]json.RawMessage `json:"schedules,omitempty"`
	Nil       bool                                    `json:"nil"`
}

// ReturnVersionView is the served shape of one submitted return version.
type ReturnVersionView struct {
	Return               string                      `json:"return"`
	Version              int                         `json:"version"`
	Kind                 string                      `json:"kind"`
	PriorVersion         int                         `json:"prior_version,omitempty"`
	State                string                      `json:"state"`
	Channel              string                      `json:"channel"`
	DefinitionCode       string                      `json:"definition_code"`
	DefinitionVersion    int                         `json:"definition_version"`
	Content              ReturnVersionContent        `json:"content"`
	Digest               string                      `json:"digest"`
	Nil                  bool                        `json:"nil"`
	Reason               string                      `json:"reason,omitempty"`
	AcknowledgedWarnings []string                    `json:"acknowledged_warnings"`
	SubmittedBy          string                      `json:"submitted_by"`
	OnBehalfOf           string                      `json:"on_behalf_of,omitempty"`
	FiledAt              time.Time                   `json:"filed_at"`
	FiledOn              string                      `json:"filed_on"`
	Revision             int                         `json:"revision"`
	Receipt              *ReturnReceiptView          `json:"receipt,omitempty"`
	History              []ReturnVersionHistoryEntry `json:"history,omitempty"`
	Findings             []PostFilingFindingView     `json:"findings,omitempty"`
}

// ReturnSubmittedPayload is the typed payload of a return_submitted event.
type ReturnSubmittedPayload struct {
	Return                string    `json:"return"`
	Version               int       `json:"version"`
	Kind                  string    `json:"kind"`
	Channel               string    `json:"channel"`
	FiledAt               time.Time `json:"filed_at"`
	FiledOn               string    `json:"filed_on"`
	Digest                string    `json:"digest"`
	Nil                   bool      `json:"nil"`
	TaxpayerReference     string    `json:"taxpayer_reference"`
	RegistrationReference string    `json:"registration_reference"`
}

// Schema names the version 1 return_submitted payload.
func (ReturnSubmittedPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("ReturnSubmitted")
}

type returnVersionRecord struct {
	Return               string
	Version              int
	Kind                 string
	PriorVersion         int
	State                string
	Channel              string
	DefinitionCode       string
	DefinitionVersion    int
	Content              json.RawMessage
	Digest               string
	Nil                  bool
	Reason               string
	AcknowledgedWarnings []string
	SubmittedBy          string
	OnBehalfOf           string
	FiledAt              time.Time
	FiledOn              string
	Revision             int
	StandingVersion      int
}

type returnSubmissionCommand struct {
	ref     string
	channel string
	input   ReturnSubmissionInput
	now     time.Time
	day     string
}

type returnSubmissionRecord struct {
	taxReturn         Return
	draft             ReturnDraft
	hasDraft          bool
	obligation        Obligation
	owner             string
	viewState         string
	taxpayerReference string
	taxType           string
	viewRevision      int
}

type returnVersionQueryer interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

const returnVersionColumns = `"return", version_no, kind, prior_version, state, channel,
	definition_code, definition_version, content, content_digest, nil, reason,
	acknowledged_warnings, submitted_by, on_behalf_of, filed_at, filed_on, revision`

// Submit accepts the saved draft as the return's next immutable version on
// the API channel, acknowledges its warnings, moves the obligation to filed
// and publishes return_submitted in the same transaction.
func (s *ReturnService) Submit(ctx context.Context, actor auth.Principal, ref string,
	in ReturnSubmissionInput,
) (ReturnVersionView, error) {
	return s.SubmitOnChannel(ctx, actor, ref, ReturnChannelAPI, in)
}

// SubmitOnChannel accepts the saved draft on the named filing channel. The
// form version pinned by the draft must allow the channel, and a counter
// filing is refused when the pack makes electronic filing mandatory for the
// taxpayer's segment.
func (s *ReturnService) SubmitOnChannel(ctx context.Context, actor auth.Principal,
	ref, channel string, in ReturnSubmissionInput,
) (ReturnVersionView, error) {
	if err := s.requireAvailable(); err != nil {
		return ReturnVersionView{}, err
	}
	now := s.clock.Now().UTC()
	day, err := s.pack.LocalDay(now)
	if err != nil {
		return ReturnVersionView{}, fmt.Errorf("submission local day: %w", err)
	}
	var view ReturnVersionView
	command := returnSubmissionCommand{
		ref: ref, channel: channel, input: in, now: now, day: day,
	}
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		view, err = s.submitInTx(ctx, tx, actor, command)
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

func (s *ReturnService) submitInTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	command returnSubmissionCommand,
) (ReturnVersionView, error) {
	record, err := lockReturnForSubmission(ctx, tx, command.ref)
	if err != nil {
		return ReturnVersionView{}, err
	}
	if err := s.access(tx).authorizeReturnCommand(ctx, returnCommandAuth{
		viewState: record.viewState, owner: record.owner,
		taxpayerReference: record.taxpayerReference, taxType: record.taxType,
		actor: actor,
	}); err != nil {
		return ReturnVersionView{}, err
	}
	if err := checkSubmittableDraft(ctx, tx, record); err != nil {
		return ReturnVersionView{}, err
	}
	if err := checkSubmissionConfirmation(record, command.input); err != nil {
		return ReturnVersionView{}, err
	}
	definition, content, acknowledged, err := s.validatedSubmissionDraft(ctx, tx, record, command)
	if err != nil {
		return ReturnVersionView{}, err
	}
	corrected, err := replaceSentBackCapture(ctx, tx, record, actor, command)
	if err != nil {
		return ReturnVersionView{}, err
	}
	// Review an amendment against the version it would supersede. A failed
	// capture may be incomplete and cannot supply a baseline for tax due.
	if corrected && record.taxReturn.StandingVersion > 0 {
		record.draft.BasedOnVersion = record.taxReturn.StandingVersion
	}
	versionNo, digest, kind, err := s.acceptVersionInTx(ctx, tx, actor, versionAcceptance{
		record: record, definition: definition, content: content,
		acknowledged: acknowledged, command: command,
	})
	if err != nil {
		return ReturnVersionView{}, err
	}
	if !corrected || record.taxReturn.StandingVersion > 0 {
		if _, err := applyAmendmentReviewIfNeeded(ctx, tx, s.pack, command.ref,
			versionNo, command.now); err != nil {
			return ReturnVersionView{}, err
		}
	}
	if err := removeSubmittedDraft(ctx, tx, command.ref); err != nil {
		return ReturnVersionView{}, err
	}
	if err := publishReturnSubmitted(ctx, tx, submittedVersionEvent{
		record: record, versionNo: versionNo, digest: digest, kind: kind, command: command,
	}); err != nil {
		return ReturnVersionView{}, err
	}
	return s.submittedVersionWithReceipt(ctx, tx, record, versionNo, digest, command)
}

func (s *ReturnService) validatedSubmissionDraft(ctx context.Context, tx pgx.Tx,
	record returnSubmissionRecord, command returnSubmissionCommand,
) (countrypack.ReturnDefinition, ReturnDraftContent, []string, error) {
	definition, err := s.submissionDefinitionOnChannel(ctx, tx, record,
		command.channel, command.day)
	if err != nil {
		return countrypack.ReturnDefinition{}, ReturnDraftContent{}, nil, err
	}
	content, err := decodeReturnDraftContent(record.draft.Content)
	if err != nil {
		return countrypack.ReturnDefinition{}, ReturnDraftContent{}, nil,
			domain.NewConflict(domain.ReasonDraftNotValid,
				returnVersionPointerDraft, "the return draft content is not valid")
	}
	acknowledged, err := s.validateSubmissionContent(record, definition, content,
		command.input)
	if err != nil {
		return countrypack.ReturnDefinition{}, ReturnDraftContent{}, nil, err
	}
	return definition, content, acknowledged, nil
}

func (s *ReturnService) validateSubmissionContent(record returnSubmissionRecord,
	definition countrypack.ReturnDefinition, content ReturnDraftContent,
	input ReturnSubmissionInput,
) ([]string, error) {
	validation, err := validateDraftContentForPeriod(definition, s.pack,
		record.obligation.PeriodStart, content)
	if err != nil {
		return nil, err
	}
	if len(validation.Issues) > 0 {
		return nil, &ReturnValidationError{Issues: validation.Issues}
	}
	return acknowledgeReturnWarnings(validation.Warnings, input.AcknowledgedWarnings)
}

type versionAcceptance struct {
	record       returnSubmissionRecord
	definition   countrypack.ReturnDefinition
	content      ReturnDraftContent
	acknowledged []string
	command      returnSubmissionCommand
	nilReturn    bool
}

// acceptVersionInTx stores validated content as the return's next immutable
// version and moves the obligation as the submission requires. Submission and
// the one-call nil return share this path.
func (s *ReturnService) acceptVersionInTx(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, in versionAcceptance,
) (int, string, string, error) {
	if err := checkOriginalSubmissionState(in.record); err != nil {
		return 0, "", "", err
	}
	versionNo, digest, kind, err := s.storeSubmittedVersion(ctx, tx, actor, in)
	if err != nil {
		return 0, "", "", err
	}
	if err := moveObligationAfterSubmission(ctx, tx, in.record, actor, in.command); err != nil {
		return 0, "", "", err
	}
	if err := autoRejectOpenDeemedAssessment(ctx, tx, in.record.obligation.Reference,
		actor, in.command.now); err != nil {
		return 0, "", "", err
	}
	return versionNo, digest, kind, nil
}

// storeSubmittedVersion is shared with counter intake, where the obligation
// was already filed and the receipt already issued before keying.
func (s *ReturnService) storeSubmittedVersion(ctx context.Context, tx pgx.Tx,
	actor auth.Principal, in versionAcceptance,
) (int, string, string, error) {
	state, err := submissionInitialState(ctx, tx, in.record.taxReturn.Reference)
	if err != nil {
		return 0, "", "", err
	}
	canonical, digest, rows, err := canonicalVersionContent(in.definition, s.pack,
		in.content, in.nilReturn, in.command.channel)
	if err != nil {
		return 0, "", "", err
	}
	kind, priorVersion, reason := ReturnKindOriginal, 0, ""
	if !in.nilReturn {
		kind, priorVersion, reason, err = submissionVersionFacts(ctx, tx, in.record, digest)
		if err != nil {
			return 0, "", "", err
		}
	}
	versionNo := in.record.taxReturn.LatestVersionNo + 1
	if err := insertReturnVersion(ctx, tx, returnVersionInsert{
		record: in.record, definition: in.definition, versionNo: versionNo,
		channel: in.command.channel, kind: kind, priorVersion: priorVersion,
		reason: reason, nilReturn: in.nilReturn, content: canonical, digest: digest,
		rows: rows, acknowledged: in.acknowledged, actor: actor,
		now: in.command.now, day: in.command.day, state: state,
	}); err != nil {
		return 0, "", "", err
	}
	return versionNo, digest, kind, nil
}

func (s *ReturnService) submittedVersionWithReceipt(ctx context.Context, tx pgx.Tx,
	record returnSubmissionRecord, versionNo int, digest string,
	command returnSubmissionCommand,
) (ReturnVersionView, error) {
	view, err := loadReturnVersion(ctx, tx, s.pack, command.ref, versionNo, true)
	if err != nil {
		return ReturnVersionView{}, err
	}
	receipt, err := s.issueReceipt(ctx, tx, record, versionNo, digest, command.now, command.day)
	if err != nil {
		return ReturnVersionView{}, err
	}
	if err := publishFilingReceiptNotice(ctx, tx, record, versionNo, receipt, command.now); err != nil {
		return ReturnVersionView{}, err
	}
	view.Receipt = &receipt
	return view, nil
}

func checkSubmittableDraft(ctx context.Context, tx pgx.Tx, record returnSubmissionRecord) error {
	if record.taxReturn.LatestVersionNo > 0 {
		if isAmendmentDraft(record) {
			return nil
		}
		deemed, err := latestVersionIsDeemedOnly(ctx, tx, record.taxReturn.Reference,
			record.taxReturn.LatestVersionNo)
		if err != nil {
			return err
		}
		if !deemed || record.obligation.FiledReturn != "" ||
			record.obligation.State == obligationStateFiled {
			return returnAlreadyFiled(record.taxReturn.Reference)
		}
	}
	if !record.hasDraft {
		return domain.NewConflict(domain.ReasonDraftMissing,
			returnVersionPointerDraft, "the return has no draft to submit")
	}
	return rejectActiveUpload(ctx, tx, record.taxReturn.Reference)
}

func isAmendmentDraft(record returnSubmissionRecord) bool {
	return record.hasDraft && record.draft.BasedOnVersion > 0
}

func checkSubmissionConfirmation(record returnSubmissionRecord,
	input ReturnSubmissionInput,
) error {
	if !isAmendmentDraft(record) || input.ConfirmSupersede {
		return nil
	}
	return &ReturnValidationError{Issues: []api.FieldError{{
		Pointer: pointerConfirmSupersede,
		Reason:  reasonConfirmationRequired,
		Detail:  "confirm_supersede must be true to replace the filed version",
	}}}
}

func checkOriginalSubmissionState(record returnSubmissionRecord) error {
	if isAmendmentDraft(record) || filedFromObligationState(record.obligation.State) {
		return nil
	}
	return domain.NewConflict(domain.ReasonInvalidState,
		returnVersionPointerObl, "the obligation cannot be filed from its current state")
}

func submissionVersionFacts(ctx context.Context, tx pgx.Tx, record returnSubmissionRecord,
	digest string,
) (string, int, string, error) {
	if !isAmendmentDraft(record) {
		return ReturnKindOriginal, 0, "", nil
	}
	if err := checkAmendmentChanged(ctx, tx, record, digest); err != nil {
		return "", 0, "", err
	}
	return ReturnKindTaxpayerAmendment, record.draft.BasedOnVersion, record.draft.Reason, nil
}

func moveObligationAfterSubmission(ctx context.Context, tx pgx.Tx,
	record returnSubmissionRecord, actor auth.Principal,
	command returnSubmissionCommand,
) error {
	if isAmendmentDraft(record) {
		return nil
	}
	return moveObligationToFiled(ctx, tx, record, actor, command.now, command.day)
}

func checkAmendmentChanged(ctx context.Context, tx pgx.Tx,
	record returnSubmissionRecord, digest string,
) error {
	prior := record.taxReturn.StandingVersion
	if prior < 1 {
		prior = record.draft.BasedOnVersion
	}
	var standingDigest string
	if err := tx.QueryRow(ctx,
		`SELECT content_digest FROM return_version
		 WHERE "return" = $1 AND version_no = $2`,
		record.taxReturn.Reference, prior).Scan(&standingDigest); err != nil {
		return fmt.Errorf("read standing digest for %s/v%d: %w",
			record.taxReturn.Reference, prior, err)
	}
	if digest == standingDigest {
		return domain.NewConflict(domain.ReasonNothingChanged, amendmentPointerFields,
			"the amendment content is identical to the standing version")
	}
	return nil
}

func (s *ReturnService) submissionDefinitionOnChannel(ctx context.Context, tx pgx.Tx,
	record returnSubmissionRecord, channel, day string,
) (countrypack.ReturnDefinition, error) {
	definition, err := submissionDefinition(s.pack, record)
	if err != nil {
		return countrypack.ReturnDefinition{}, err
	}
	if err := s.checkSubmissionChannel(ctx, tx, record, definition, channel, day); err != nil {
		return countrypack.ReturnDefinition{}, err
	}
	return definition, nil
}

func (s *ReturnService) checkSubmissionChannel(ctx context.Context, tx pgx.Tx,
	record returnSubmissionRecord, definition countrypack.ReturnDefinition,
	channel, day string,
) error {
	if !validReturnChannel(channel) || !slices.Contains(definition.Channels, channel) {
		return domain.NewConflict(domain.ReasonChannelNotAllowed, submissionChannelPointer,
			"the return form does not accept this filing channel")
	}
	if channel != ReturnChannelCounter {
		return nil
	}
	segment, err := RegistrationSegmentOn(ctx, tx,
		record.taxReturn.RegistrationReference, day)
	if err != nil {
		return fmt.Errorf("resolve segment for counter filing: %w", err)
	}
	if s.pack.RequiresElectronicFiling(segment) {
		return domain.NewConflict(domain.ReasonElectronicFilingRequired,
			submissionChannelPointer, "this taxpayer segment must file electronically")
	}
	return nil
}

func validReturnChannel(channel string) bool {
	switch channel {
	case ReturnChannelAPI, ReturnChannelPortal, ReturnChannelUpload,
		ReturnChannelBulk, ReturnChannelCounter:
		return true
	default:
		return false
	}
}
func submissionDefinition(pack *countrypack.Pack,
	record returnSubmissionRecord,
) (countrypack.ReturnDefinition, error) {
	definition, found := returnDefinitionVersion(pack,
		record.taxReturn.ReturnType, record.draft.DefinitionVersion)
	if !found {
		return countrypack.ReturnDefinition{}, domain.NewConflict(domain.ReasonDraftNotValid,
			returnVersionPointerDraft, "the draft's pinned return definition is unavailable")
	}
	return definition, nil
}

func filedFromObligationState(state string) bool {
	switch state {
	case obligationStateOpen, obligationStateOverdue, obligationStateEscalated:
		return true
	default:
		return false
	}
}

func acknowledgeReturnWarnings(raised []ReturnValidationWarning,
	sent []string,
) ([]string, error) {
	raisedCodes := make(map[string]bool, len(raised))
	for _, warning := range raised {
		raisedCodes[warning.Code] = true
	}
	issues := make([]api.FieldError, 0)
	sentCodes := make(map[string]bool, len(sent))
	acknowledged := make([]string, 0, len(sent))
	for index, code := range sent {
		if !raisedCodes[code] {
			issues = append(issues, api.FieldError{
				Pointer: fmt.Sprintf("/acknowledged_warnings/%d", index),
				Reason:  reasonUnknownCode,
				Detail:  "warning code was not raised by the draft",
			})
			continue
		}
		if !sentCodes[code] {
			sentCodes[code] = true
			acknowledged = append(acknowledged, code)
		}
	}
	for _, warning := range raised {
		if !sentCodes[warning.Code] {
			issues = append(issues, api.FieldError{
				Pointer: "/acknowledged_warnings",
				Reason:  reasonWarningNotAcknowledged,
				Detail:  "warning code " + warning.Code + " must be acknowledged",
			})
		}
	}
	if len(issues) > 0 {
		return nil, &ReturnValidationError{Issues: issues}
	}
	return acknowledged, nil
}

func canonicalSubmittedContent(definition countrypack.ReturnDefinition, pack *countrypack.Pack,
	content ReturnDraftContent, nilReturn bool,
) ([]byte, string, []scheduleRowInsert, error) {
	return canonicalVersionContent(definition, pack, content, nilReturn, "")
}

func canonicalVersionContent(definition countrypack.ReturnDefinition, pack *countrypack.Pack,
	content ReturnDraftContent, nilReturn bool, channel string,
) ([]byte, string, []scheduleRowInsert, error) {
	typed := make(map[string]any, len(content.Fields))
	for _, field := range definition.Fields {
		raw, present := content.Fields[field.ID]
		if !present {
			continue
		}
		value, err := canonicalFieldValue(field, pack, raw)
		if err != nil {
			return nil, "", nil, fmt.Errorf("canonicalise field %s: %w", field.ID, err)
		}
		typed[field.ID] = value
	}
	document := map[string]any{"fields": typed, "nil": nilReturn}
	var rows []scheduleRowInsert
	if len(definition.Schedules) > 0 {
		schedules, scheduleRows, err := canonicalSchedules(definition, pack, content.Schedules, channel)
		if err != nil {
			return nil, "", nil, err
		}
		document["schedules"] = schedules
		rows = scheduleRows
	}
	canonical, err := canon.Canonicalise(document)
	if err != nil {
		return nil, "", nil, fmt.Errorf("canonicalise submitted content: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return canonical, hex.EncodeToString(sum[:]), rows, nil
}

func canonicalFieldValue(field countrypack.ReturnField, pack *countrypack.Pack,
	raw json.RawMessage,
) (any, error) {
	switch field.Type {
	case countrypack.FieldTypeMoney:
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, fmt.Errorf("decode money: %w", err)
		}
		return parseDraftMoney(text, pack)
	case countrypack.FieldTypeWholeNumber:
		var value int64
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, fmt.Errorf("decode whole number: %w", err)
		}
		return value, nil
	case countrypack.FieldTypeRate, countrypack.FieldTypeDate,
		countrypack.FieldTypeText, countrypack.FieldTypeChoice:
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, fmt.Errorf("decode string: %w", err)
		}
		return value, nil
	case countrypack.FieldTypeBoolean:
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, fmt.Errorf("decode boolean: %w", err)
		}
		return value, nil
	default:
		return nil, fmt.Errorf("unsupported field type %q", field.Type)
	}
}

type returnVersionInsert struct {
	record       returnSubmissionRecord
	definition   countrypack.ReturnDefinition
	versionNo    int
	channel      string
	kind         string
	priorVersion int
	reason       string
	content      []byte
	digest       string
	rows         []scheduleRowInsert
	nilReturn    bool
	acknowledged []string
	actor        auth.Principal
	now          time.Time
	day          string
	state        string
}

func submittedOnBehalfOf(actor auth.Principal, record returnSubmissionRecord) string {
	if ownsRegistration(actor, record.owner) {
		return ""
	}
	return record.taxpayerReference
}

func insertReturnVersion(ctx context.Context, tx pgx.Tx, in returnVersionInsert) error {
	acknowledged, err := json.Marshal(in.acknowledged)
	if err != nil {
		return fmt.Errorf("encode acknowledged warnings: %w", err)
	}
	state, revision := in.state, 1
	if state == ReturnStateAwaitingPrior {
		revision = 2
	}
	_, err = tx.Exec(ctx,
		`INSERT INTO return_version
		 ("return", version_no, kind, prior_version, state, channel, definition_code,
		  definition_version, content, content_digest, nil, reason, acknowledged_warnings,
		  submitted_by, on_behalf_of, filed_at, filed_on, revision)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18)`,
		in.record.taxReturn.Reference, in.versionNo, in.kind, in.priorVersion,
		state, in.channel, in.definition.ReturnType, in.definition.Version,
		in.content, in.digest, in.nilReturn, in.reason, acknowledged, in.actor.ID.String(),
		submittedOnBehalfOf(in.actor, in.record), in.now.UTC(), in.day, revision)
	if err != nil {
		return fmt.Errorf("insert return version %s/v%d: %w",
			in.record.taxReturn.Reference, in.versionNo, err)
	}
	if err := insertScheduleRows(ctx, tx, in.record.taxReturn.Reference,
		in.versionNo, in.rows); err != nil {
		return err
	}
	if err := appendReturnVersionHistoryRow(ctx, tx, versionHistoryRow{
		returnRef: in.record.taxReturn.Reference, versionNo: in.versionNo,
		fromState: "", toState: ReturnStateSubmitted,
		cause: returnVersionCauseSubmitted, actor: in.actor.ID.String(), now: in.now.UTC(),
	}); err != nil {
		return err
	}
	if state == ReturnStateAwaitingPrior {
		if err := appendReturnVersionHistoryRow(ctx, tx, versionHistoryRow{
			returnRef: in.record.taxReturn.Reference, versionNo: in.versionNo,
			fromState: ReturnStateSubmitted, toState: ReturnStateAwaitingPrior,
			cause: returnVersionCauseAwaitingPrior, actor: in.actor.ID.String(), now: in.now.UTC(),
		}); err != nil {
			return err
		}
	}
	tag, err := tx.Exec(ctx,
		`UPDATE tax_return SET latest_version_no = $2, revision = revision + 1
		 WHERE reference = $1`,
		in.record.taxReturn.Reference, in.versionNo)
	if err != nil {
		return fmt.Errorf("advance tax return %s: %w", in.record.taxReturn.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("advance tax return %s: return disappeared", in.record.taxReturn.Reference)
	}
	return nil
}

func moveObligationToFiled(ctx context.Context, tx pgx.Tx, record returnSubmissionRecord,
	actor auth.Principal, now time.Time, day string,
) error {
	o := record.obligation
	tag, err := tx.Exec(ctx,
		`UPDATE obligation
		 SET state = $2, filed_return = $3,
		     first_filed_on = CASE WHEN first_filed_on = '' THEN $4 ELSE first_filed_on END,
		     revision = revision + 1
		 WHERE reference = $1 AND state = $5 AND revision = $6`,
		o.Reference, obligationStateFiled, record.taxReturn.Reference, day,
		o.State, o.Revision)
	if err != nil {
		return fmt.Errorf("file obligation %s: %w", o.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonInvalidState, returnVersionPointerObl,
			"the obligation changed while the return was being submitted")
	}
	sequence, err := nextObligationHistorySequence(ctx, tx, o.Reference)
	if err != nil {
		return err
	}
	return appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: o.Reference, sequence: sequence, fromState: o.State,
		toState: obligationStateFiled, cause: obligationCauseFiled,
		sourceEvent: record.taxReturn.Reference, actor: actor.ID.String(), now: now,
	})
}

func removeSubmittedDraft(ctx context.Context, tx pgx.Tx, ref string) error {
	tag, err := tx.Exec(ctx, `DELETE FROM return_draft WHERE "return" = $1`, ref)
	if err != nil {
		return fmt.Errorf("remove submitted draft %s: %w", ref, err)
	}
	if tag.RowsAffected() != 1 {
		return domain.NewConflict(domain.ReasonDraftMissing, returnVersionPointerDraft,
			"the return draft disappeared before submission completed")
	}
	return nil
}

type submittedVersionEvent struct {
	record    returnSubmissionRecord
	versionNo int
	digest    string
	kind      string
	nilReturn bool
	command   returnSubmissionCommand
}

func publishReturnSubmitted(ctx context.Context, tx pgx.Tx, in submittedVersionEvent) error {
	revision := in.record.viewRevision
	if revision < 1 {
		revision = 1
	}
	sequence, err := nextObligationEventSequence(ctx, tx,
		in.record.taxReturn.RegistrationReference, revision)
	if err != nil {
		return err
	}
	payload := ReturnSubmittedPayload{
		Return:                in.record.taxReturn.Reference,
		Version:               in.versionNo,
		Kind:                  in.kind,
		Channel:               in.command.channel,
		FiledAt:               in.command.now.UTC(),
		FiledOn:               in.command.day,
		Digest:                in.digest,
		Nil:                   in.nilReturn,
		TaxpayerReference:     in.record.taxpayerReference,
		RegistrationReference: in.record.taxReturn.RegistrationReference,
	}
	event, err := NewEvent(
		fmt.Sprintf("return-submitted:%s:v%d", in.record.taxReturn.Reference, in.versionNo),
		ActionReturnSubmitted, in.record.taxReturn.RegistrationReference,
		revision, sequence, in.command.now, payload)
	if err != nil {
		return fmt.Errorf("build return_submitted event for %s: %w",
			in.record.taxReturn.Reference, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append return_submitted event for %s: %w",
			in.record.taxReturn.Reference, err)
	}
	return nil
}

func lockReturnForSubmission(ctx context.Context, tx pgx.Tx,
	ref string,
) (returnSubmissionRecord, error) {
	if err := lockReturnObligationFirst(ctx, tx, ref); err != nil {
		return returnSubmissionRecord{}, err
	}
	var record returnSubmissionRecord
	tr, o := &record.taxReturn, &record.obligation
	err := tx.QueryRow(ctx,
		`SELECT tr.reference, tr.obligation, tr.registration_reference, tr.return_type,
		        tr.standing_version, tr.latest_version_no, tr.review_flag, tr.linked_return,
		        tr.revision,
		        o.reference, o.registration_reference, o.return_type, o.period_start,
		        o.period_end, o.opens_on, o.statutory_due_date, o.effective_due_date,
		        o.extended_due_date, o.state, o.cancel_reason, o.final_period,
		        o.original_period_end, o.filed_return, o.first_filed_on, o.escalated_on,
		        o.review_flag, o.revision,
		        COALESCE(rv.owner_principal, ''), COALESCE(rv.view_state, ''),
		        COALESCE(rv.taxpayer_reference, ''), COALESCE(rv.tax_type, ''),
		        COALESCE(rv.revision, 1)
		 FROM tax_return tr
		 JOIN obligation o ON o.reference = tr.obligation
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE tr.reference = $1
		 FOR UPDATE OF tr, o`, ref).
		Scan(&tr.Reference, &tr.Obligation, &tr.RegistrationReference, &tr.ReturnType,
			&tr.StandingVersion, &tr.LatestVersionNo, &tr.ReviewFlag, &tr.LinkedReturn,
			&tr.Revision,
			&o.Reference, &o.RegistrationReference, &o.ReturnType, &o.PeriodStart,
			&o.PeriodEnd, &o.OpensOn, &o.StatutoryDueDate, &o.EffectiveDueDate,
			&o.ExtendedDueDate, &o.State, &o.CancelReason, &o.FinalPeriod,
			&o.OriginalPeriodEnd, &o.FiledReturn, &o.FirstFiledOn, &o.EscalatedOn,
			&o.ReviewFlag, &o.Revision,
			&record.owner, &record.viewState, &record.taxpayerReference,
			&record.taxType, &record.viewRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return returnSubmissionRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return returnSubmissionRecord{}, fmt.Errorf("lock return %s for submission: %w", ref, err)
	}
	d := &record.draft
	err = tx.QueryRow(ctx,
		`SELECT based_on_version, definition_version, content, reason, revision, updated_by
		 FROM return_draft WHERE "return" = $1 FOR UPDATE`, ref).
		Scan(&d.BasedOnVersion, &d.DefinitionVersion, &d.Content, &d.Reason,
			&d.Revision, &d.UpdatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return record, nil
	}
	if err != nil {
		return returnSubmissionRecord{}, fmt.Errorf("lock return draft %s for submission: %w", ref, err)
	}
	record.hasDraft = true
	d.Return = tr.Reference
	return record, nil
}

func loadReturnAccessRecord(ctx context.Context, q ViewQueryer, ref string) (returnRecord, error) {
	if q == nil {
		return returnRecord{}, errors.New("filing return query unavailable")
	}
	var record returnRecord
	tr := &record.taxReturn
	err := q.QueryRow(ctx,
		`SELECT tr.reference, tr.obligation, tr.registration_reference, tr.return_type,
		        tr.standing_version, tr.latest_version_no, tr.review_flag, tr.linked_return,
		        tr.revision, COALESCE(rv.owner_principal, ''), COALESCE(rv.office, ''),
		        COALESCE(rv.segment, ''), COALESCE(rv.view_state, ''),
		        COALESCE(rv.taxpayer_reference, ''), COALESCE(rv.tax_type, '')
		 FROM tax_return tr
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE tr.reference = $1`, ref).
		Scan(&tr.Reference, &tr.Obligation, &tr.RegistrationReference, &tr.ReturnType,
			&tr.StandingVersion, &tr.LatestVersionNo, &tr.ReviewFlag, &tr.LinkedReturn,
			&tr.Revision, &record.owner, &record.office, &record.segment, &record.viewState,
			&record.taxpayerReference, &record.taxType)
	if errors.Is(err, pgx.ErrNoRows) {
		return returnRecord{}, domain.ErrNotFound
	}
	if err != nil {
		return returnRecord{}, fmt.Errorf("load return %s: %w", ref, err)
	}
	return record, nil
}

// ListVersions returns every submitted version of a return in version order.
func (s *ReturnService) ListVersions(ctx context.Context, actor auth.Principal,
	ref string,
) ([]ReturnVersionView, error) {
	if err := s.requireAvailable(); err != nil {
		return nil, err
	}
	record, err := loadReturnAccessRecord(ctx, s.store, ref)
	if err != nil {
		return nil, err
	}
	if err := s.access(s.store).authorizeReturnRead(ctx, actor, record); err != nil {
		return nil, err
	}
	if record.viewState == ViewBootstrapping {
		return nil, registrationViewNotReady()
	}
	return listReturnVersions(ctx, s.store, s.pack, ref,
		readsAsOfficer(actor, record, s.pack))
}

// GetVersion returns one submitted version of a return with its state
// history.
func (s *ReturnService) GetVersion(ctx context.Context, actor auth.Principal,
	ref string, version int,
) (ReturnVersionView, error) {
	if err := s.requireAvailable(); err != nil {
		return ReturnVersionView{}, err
	}
	record, err := loadReturnAccessRecord(ctx, s.store, ref)
	if err != nil {
		return ReturnVersionView{}, err
	}
	if err := s.access(s.store).authorizeReturnRead(ctx, actor, record); err != nil {
		return ReturnVersionView{}, err
	}
	if record.viewState == ViewBootstrapping {
		return ReturnVersionView{}, registrationViewNotReady()
	}
	view, err := loadReturnVersion(ctx, s.store, s.pack, ref, version, true)
	if err != nil {
		return ReturnVersionView{}, err
	}
	view.Findings, err = loadPostFilingFindings(ctx, s.store, ref, version,
		readsAsOfficer(actor, record, s.pack))
	if err != nil {
		return ReturnVersionView{}, err
	}
	return view, nil
}

func listReturnVersions(ctx context.Context, q returnVersionQueryer, pack *countrypack.Pack,
	ref string, includeOfficer bool,
) ([]ReturnVersionView, error) {
	rows, err := q.Query(ctx,
		`SELECT `+returnVersionColumns+` FROM return_version
		 WHERE "return" = $1 ORDER BY version_no`, ref)
	if err != nil {
		return nil, fmt.Errorf("list return versions %s: %w", ref, err)
	}
	records := make([]returnVersionRecord, 0)
	for rows.Next() {
		record, err := scanReturnVersion(rows)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan return version %s: %w", ref, err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("iterate return versions %s: %w", ref, err)
	}
	rows.Close()
	standing, err := standingVersionOfReturn(ctx, q, ref)
	if err != nil {
		return nil, err
	}
	out := make([]ReturnVersionView, 0, len(records))
	for _, record := range records {
		record.StandingVersion = standing
		scheduleRows, err := loadScheduleRows(ctx, q, ref, record.Version)
		if err != nil {
			return nil, err
		}
		view, err := returnVersionView(pack, record, nil, scheduleRows)
		if err != nil {
			return nil, err
		}
		view.Findings, err = loadPostFilingFindings(ctx, q, ref, record.Version,
			includeOfficer)
		if err != nil {
			return nil, err
		}
		out = append(out, view)
	}
	return out, nil
}

func loadReturnVersion(ctx context.Context, q returnVersionQueryer, pack *countrypack.Pack,
	ref string, version int, includeHistory bool,
) (ReturnVersionView, error) {
	row := q.QueryRow(ctx,
		`SELECT `+returnVersionColumns+` FROM return_version
		 WHERE "return" = $1 AND version_no = $2`, ref, version)
	record, err := scanReturnVersion(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ReturnVersionView{}, domain.ErrNotFound
	}
	if err != nil {
		return ReturnVersionView{}, fmt.Errorf("load return version %s/v%d: %w", ref, version, err)
	}
	var history []ReturnVersionHistoryEntry
	if includeHistory {
		history, err = loadReturnVersionHistory(ctx, q, ref, version)
		if err != nil {
			return ReturnVersionView{}, err
		}
	}
	scheduleRows, err := loadScheduleRows(ctx, q, ref, version)
	if err != nil {
		return ReturnVersionView{}, err
	}
	standing, err := standingVersionOfReturn(ctx, q, ref)
	if err != nil {
		return ReturnVersionView{}, err
	}
	record.StandingVersion = standing
	return returnVersionView(pack, record, history, scheduleRows)
}

func standingVersionOfReturn(ctx context.Context, q returnVersionQueryer,
	ref string,
) (int, error) {
	var standing int
	if err := q.QueryRow(ctx,
		`SELECT standing_version FROM tax_return WHERE reference = $1`, ref).
		Scan(&standing); err != nil {
		return 0, fmt.Errorf("load standing version for return %s: %w", ref, err)
	}
	return standing, nil
}

func scanReturnVersion(row interface{ Scan(...any) error }) (returnVersionRecord, error) {
	var record returnVersionRecord
	var acknowledged []byte
	err := row.Scan(&record.Return, &record.Version, &record.Kind, &record.PriorVersion,
		&record.State, &record.Channel, &record.DefinitionCode, &record.DefinitionVersion,
		&record.Content, &record.Digest, &record.Nil, &record.Reason, &acknowledged,
		&record.SubmittedBy, &record.OnBehalfOf, &record.FiledAt, &record.FiledOn,
		&record.Revision)
	if err != nil {
		return returnVersionRecord{}, err
	}
	if err := json.Unmarshal(acknowledged, &record.AcknowledgedWarnings); err != nil {
		return returnVersionRecord{}, fmt.Errorf("decode acknowledged warnings: %w", err)
	}
	if record.AcknowledgedWarnings == nil {
		record.AcknowledgedWarnings = []string{}
	}
	return record, nil
}

func loadReturnVersionHistory(ctx context.Context, q returnVersionQueryer,
	ref string, version int,
) ([]ReturnVersionHistoryEntry, error) {
	rows, err := q.Query(ctx,
		`SELECT sequence, from_state, to_state, cause, actor, recorded_at
		 FROM return_version_history
		 WHERE "return" = $1 AND version_no = $2 ORDER BY sequence`, ref, version)
	if err != nil {
		return nil, fmt.Errorf("list version history %s/v%d: %w", ref, version, err)
	}
	defer rows.Close()
	history := make([]ReturnVersionHistoryEntry, 0)
	for rows.Next() {
		var entry ReturnVersionHistoryEntry
		if err := rows.Scan(&entry.Sequence, &entry.FromState, &entry.ToState,
			&entry.Cause, &entry.Actor, &entry.RecordedAt); err != nil {
			return nil, fmt.Errorf("scan version history %s/v%d: %w", ref, version, err)
		}
		entry.RecordedAt = entry.RecordedAt.UTC()
		history = append(history, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate version history %s/v%d: %w", ref, version, err)
	}
	return history, nil
}

func returnVersionView(pack *countrypack.Pack, record returnVersionRecord,
	history []ReturnVersionHistoryEntry,
	scheduleRows map[string][]scheduleRowRecord,
) (ReturnVersionView, error) {
	definition, found := returnDefinitionVersion(pack, record.DefinitionCode,
		record.DefinitionVersion)
	if !found {
		return ReturnVersionView{}, fmt.Errorf("return version %s/v%d pins missing definition %s version %d",
			record.Return, record.Version, record.DefinitionCode, record.DefinitionVersion)
	}
	content, err := decodeSubmittedContent(record.Content, definition, pack)
	if err != nil {
		return ReturnVersionView{}, fmt.Errorf("decode return version %s/v%d content: %w",
			record.Return, record.Version, err)
	}
	if len(scheduleRows) > 0 {
		content.Schedules, err = scheduledRowRecordsContent(definition, pack, scheduleRows)
		if err != nil {
			return ReturnVersionView{}, fmt.Errorf("decode return version %s/v%d schedule rows: %w",
				record.Return, record.Version, err)
		}
	}
	state := record.State
	if record.Kind == ReturnKindDeemed && record.State == ReturnStatePosted &&
		record.StandingVersion > 0 && record.StandingVersion != record.Version {
		state = ReturnStateReplaced
	}
	return ReturnVersionView{
		Return:               record.Return,
		Version:              record.Version,
		Kind:                 record.Kind,
		PriorVersion:         record.PriorVersion,
		State:                state,
		Channel:              record.Channel,
		DefinitionCode:       record.DefinitionCode,
		DefinitionVersion:    record.DefinitionVersion,
		Content:              content,
		Digest:               record.Digest,
		Nil:                  record.Nil,
		Reason:               record.Reason,
		AcknowledgedWarnings: record.AcknowledgedWarnings,
		SubmittedBy:          record.SubmittedBy,
		OnBehalfOf:           record.OnBehalfOf,
		FiledAt:              record.FiledAt.UTC(),
		FiledOn:              record.FiledOn,
		Revision:             record.Revision,
		History:              history,
	}, nil
}

func decodeSubmittedContent(raw json.RawMessage, definition countrypack.ReturnDefinition,
	pack *countrypack.Pack,
) (ReturnVersionContent, error) {
	var stored struct {
		Fields    map[string]any                          `json:"fields"`
		Schedules map[string][]map[string]json.RawMessage `json:"schedules"`
		Nil       bool                                    `json:"nil"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&stored); err != nil {
		return ReturnVersionContent{}, err
	}
	fields := make(map[string]json.RawMessage, len(stored.Fields))
	for _, field := range definition.Fields {
		value, present := stored.Fields[field.ID]
		if !present {
			continue
		}
		wire, err := submittedFieldWire(field, pack, value)
		if err != nil {
			return ReturnVersionContent{}, fmt.Errorf("field %s: %w", field.ID, err)
		}
		fields[field.ID] = wire
	}
	schedules, err := decodeStoredSchedules(definition, pack, stored.Schedules)
	if err != nil {
		return ReturnVersionContent{}, err
	}
	return ReturnVersionContent{Fields: fields, Schedules: schedules, Nil: stored.Nil}, nil
}

func submittedFieldWire(field countrypack.ReturnField, pack *countrypack.Pack, value any) (json.RawMessage, error) {
	switch field.Type {
	case countrypack.FieldTypeMoney:
		number, ok := value.(json.Number)
		if !ok {
			return nil, fmt.Errorf("money value %T is not a number", value)
		}
		minor, err := number.Int64()
		if err != nil {
			return nil, fmt.Errorf("money minor units: %w", err)
		}
		money, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
		if err != nil {
			return nil, err
		}
		return json.Marshal(money.String())
	case countrypack.FieldTypeWholeNumber:
		number, ok := value.(json.Number)
		if !ok {
			return nil, fmt.Errorf("whole number value %T is not a number", value)
		}
		whole, err := number.Int64()
		if err != nil {
			return nil, fmt.Errorf("whole number: %w", err)
		}
		return json.RawMessage(strconv.FormatInt(whole, 10)), nil
	case countrypack.FieldTypeRate, countrypack.FieldTypeDate,
		countrypack.FieldTypeText, countrypack.FieldTypeChoice:
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("string value %T is not a string", value)
		}
		return json.Marshal(text)
	case countrypack.FieldTypeBoolean:
		flag, ok := value.(bool)
		if !ok {
			return nil, fmt.Errorf("boolean value %T is not a bool", value)
		}
		return json.Marshal(flag)
	default:
		return nil, fmt.Errorf("unsupported field type %q", field.Type)
	}
}
