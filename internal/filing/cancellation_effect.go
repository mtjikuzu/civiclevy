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

// Cancellation events and causes introduced by F5f.
const (
	// ActionReturnCancelled is the Filing event published when the standing
	// pointer moves back after a cancellation.
	ActionReturnCancelled = "return_cancelled"
	// SchemaReturnCancelled names the version 1 return_cancelled payload.
	SchemaReturnCancelled = "ReturnCancelled"
	// ActionFilingCancellationNotice is the notice family published when a
	// cancellation is approved.
	ActionFilingCancellationNotice = "filing_cancellation_notice"
	// SchemaFilingCancellationNotice names the version 1 cancellation notice.
	SchemaFilingCancellationNotice = "FilingCancellationNotice"

	obligationCauseCancellation = "cancellation"
)

// ReturnCancelledPayload is the typed payload of a return_cancelled event.
type ReturnCancelledPayload struct {
	SchemaID         string `json:"schema_id"`
	SchemaVersion    int    `json:"schema_version"`
	Return           string `json:"return"`
	CancelledVersion int    `json:"cancelled_version"`
	RestoredVersion  int    `json:"restored_version,omitempty"`
}

// Schema names the version 1 return_cancelled payload.
func (ReturnCancelledPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaReturnCancelled)
}

// CancellationNoticePayload is the typed payload of a filing_cancellation_notice
// event. It carries no recipient contact details.
type CancellationNoticePayload struct {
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

// Schema names the version 1 filing_cancellation_notice payload.
func (CancellationNoticePayload) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaFilingCancellationNotice)
}

type cancellationDecisionRecord struct {
	returnRef       string
	obligationRef   string
	standingVersion int
	latestVersionNo int
	returnRevision  int
}

type cancellationVersionFacts struct {
	filedAt       time.Time
	filedOn       string
	assessedMinor int64
	currency      string
	lateness      LiabilityHandoffLateness
	refundFlag    bool
}

type cancellationHandoffEntry struct {
	kind        string
	versionNo   int
	sequence    int
	amountMinor int64
	amountText  string
	currency    string
	reverses    string
}

type cancellationHandoffPlan struct {
	handoffRef string
	record     assessmentVersionRecord
	input      assessmentInput
	entries    []cancellationHandoffEntry
}

func decodeCancellationPayload(req Request) (CancellationPayload, error) {
	var payload CancellationPayload
	if err := json.Unmarshal(req.Payload, &payload); err != nil {
		return CancellationPayload{}, fmt.Errorf(
			"decode cancellation payload for %s: %w", req.Reference, err)
	}
	if payload.Version < 1 {
		return CancellationPayload{}, fmt.Errorf(
			"cancellation request %s pins no standing version", req.Reference)
	}
	category, problem := normalizeCancellationCategory(
		payload.Category, payload.ReasonCategory)
	if problem != "" {
		return CancellationPayload{}, fmt.Errorf(
			"cancellation request %s has invalid category %q: %s",
			req.Reference, payload.Category, problem)
	}
	payload.Category = category
	payload.ReasonCategory = category
	return payload, nil
}

func loadCancellationDecisionRecord(ctx context.Context, tx pgx.Tx,
	req Request,
) (obligationRecord, *cancellationDecisionRecord, error) {
	// Amendments and withdrawals also take the obligation before the return.
	if err := lockReturnObligationFirst(ctx, tx, req.SubjectReference); err != nil {
		return obligationRecord{}, nil, err
	}
	subject := &cancellationDecisionRecord{}
	err := tx.QueryRow(ctx,
		`SELECT reference, obligation, standing_version, latest_version_no, revision
		 FROM tax_return WHERE reference = $1 FOR UPDATE`, req.SubjectReference).
		Scan(&subject.returnRef, &subject.obligationRef, &subject.standingVersion,
			&subject.latestVersionNo, &subject.returnRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return obligationRecord{}, nil, domain.ErrNotFound
	}
	if err != nil {
		return obligationRecord{}, nil, fmt.Errorf(
			"load return %s for cancellation decision: %w", req.SubjectReference, err)
	}
	record, found, err := loadObligationForRequest(ctx, tx, subject.obligationRef)
	if err != nil {
		return obligationRecord{}, nil, err
	}
	if !found {
		return obligationRecord{}, nil, domain.ErrNotFound
	}
	if record.ViewState != ViewReady {
		return obligationRecord{}, nil, registrationViewNotReady()
	}
	return record, subject, nil
}

func cancellationSubjectChanged() error {
	return domain.NewConflict(domain.ReasonRequestChanged, cancellationPointerVersion,
		"the standing version changed after the cancellation request was proposed")
}

func checkCancellationSubjectChanged(ctx context.Context, tx pgx.Tx,
	req Request, subject *cancellationDecisionRecord,
) error {
	if subject == nil {
		return cancellationSubjectChanged()
	}
	payload, err := decodeCancellationPayload(req)
	if err != nil {
		return err
	}
	if subject.standingVersion != payload.Version {
		return cancellationSubjectChanged()
	}
	kind, state, revision, found, err := loadCancellationStandingVersion(ctx, tx,
		subject.returnRef, payload.Version)
	if err != nil {
		return err
	}
	if !found || state != ReturnStatePosted || revision != payload.VersionRevision {
		return cancellationSubjectChanged()
	}
	if isAuthorityInitiatedKind(kind) {
		return domain.NewConflict(domain.ReasonAuthorityInitiatedNotCancellable,
			cancellationPointerVersion,
			"a deemed or officer-revision version cannot be cancelled this way")
	}
	inFlight, err := hasVersionInFlight(ctx, tx, subject.returnRef)
	if err != nil {
		return err
	}
	if inFlight {
		return domain.NewConflict(domain.ReasonVersionInFlight, cancellationPointerVersion,
			"a version of the return is still being processed")
	}
	return nil
}

func loadCancellationStandingVersion(ctx context.Context, tx pgx.Tx,
	returnRef string, versionNo int,
) (string, string, int, bool, error) {
	var kind, state string
	var revision int
	err := tx.QueryRow(ctx,
		`SELECT kind, state, revision FROM return_version
		 WHERE "return" = $1 AND version_no = $2`,
		returnRef, versionNo).Scan(&kind, &state, &revision)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", 0, false, nil
	}
	if err != nil {
		return "", "", 0, false, fmt.Errorf(
			"load standing version %s/v%d for cancellation: %w", returnRef, versionNo, err)
	}
	return kind, state, revision, true, nil
}

func (s *RequestService) applyCancellationApproval(ctx context.Context, tx pgx.Tx,
	d decisionContext, payload CancellationPayload,
) error {
	if d.cancellation == nil {
		return cancellationSubjectChanged()
	}
	restored, err := previousStandingVersionAfterCancel(ctx, tx,
		d.cancellation.returnRef, payload.Version)
	if err != nil {
		return err
	}
	plan, err := s.planCancellationHandoff(ctx, tx, d, payload.Version, restored)
	if err != nil {
		return err
	}
	if err := insertCancellationHandoff(ctx, tx, plan); err != nil {
		return err
	}
	if err := appendReturnStandingVersion(ctx, tx, d.cancellation.returnRef, restored,
		plan.handoffRef, returnStandingCauseCancel); err != nil {
		return err
	}
	if err := moveReturnStandingPointer(ctx, tx, d.cancellation.returnRef, restored,
		payload.Version); err != nil {
		return err
	}
	category, _ := normalizeCancellationCategory(payload.Category, payload.ReasonCategory)
	if category == CancellationReasonCategoryWrongTaxpayer {
		if err := flagReturnRecapturePending(ctx, tx, d.cancellation.returnRef, d.now); err != nil {
			return err
		}
	}
	if err := revokeCancelledReceipt(ctx, tx, d.cancellation.returnRef,
		payload.Version, d.now); err != nil {
		return err
	}
	if restored == 0 {
		if err := s.revertCancelledObligation(ctx, tx, d); err != nil {
			return err
		}
	}
	if err := publishLiabilityHandoffRequested(ctx, tx, plan.handoffRef, plan.record,
		plan.input, HandoffCauseCancel,
		cancellationHandoffInputs(plan.entries)); err != nil {
		return err
	}
	if err := publishReturnCancelled(ctx, tx, d, payload.Version, restored); err != nil {
		return err
	}
	return publishCancellationNotice(ctx, tx, d, payload.Version)
}

func (s *RequestService) planCancellationHandoff(ctx context.Context, tx pgx.Tx,
	d decisionContext, cancelled, restored int,
) (cancellationHandoffPlan, error) {
	if s.pack == nil {
		return cancellationHandoffPlan{}, errors.New("filing cancellation pack unavailable")
	}
	entries, header, err := buildCancellationEntries(ctx, tx,
		d.cancellation.returnRef, cancelled, restored, s.pack)
	if err != nil {
		return cancellationHandoffPlan{}, err
	}
	revision, err := registrationSubjectRevision(ctx, tx, d.record.RegistrationReference)
	if err != nil {
		return cancellationHandoffPlan{}, err
	}
	return cancellationHandoffPlan{
		handoffRef: newHandoffReference(),
		record: assessmentVersionRecord{
			returnRef:             d.cancellation.returnRef,
			versionNo:             headerVersion(restored, cancelled),
			registrationReference: d.record.RegistrationReference,
			taxpayerReference:     d.record.TaxpayerReference,
			taxType:               d.record.TaxType,
			returnType:            d.record.ReturnType,
			periodStart:           d.record.PeriodStart,
			periodEnd:             d.record.PeriodEnd,
			effectiveDueDate:      d.record.EffectiveDueDate,
			statutoryDueDate:      d.record.StatutoryDueDate,
			filedAt:               header.filedAt,
			filedOn:               header.filedOn,
			firstFiledOn:          firstNonEmpty(d.record.FirstFiledOn, header.filedOn),
			subjectRevision:       revision,
		},
		input: assessmentInput{
			view: AssessmentView{Lateness: header.lateness},
			now:  d.now,
			// A restored version is posted again, so its handoff carries the
			// hold its original posting carried. A cancellation that restores
			// nothing only reverses, and has no posting to hold.
			refundHold: restored > 0 && header.refundFlag,
		},
		entries: entries,
	}, nil
}

func headerVersion(restored, cancelled int) int {
	if restored > 0 {
		return restored
	}
	return cancelled
}

func buildCancellationEntries(ctx context.Context, tx pgx.Tx,
	returnRef string, cancelled, restored int, pack *countrypack.Pack,
) ([]cancellationHandoffEntry, cancellationVersionFacts, error) {
	prior, err := loadOpenPosting(ctx, tx, returnRef, cancelled)
	if err != nil {
		return nil, cancellationVersionFacts{}, err
	}
	reverseAmount, err := formatCancellationMoney(prior.currency,
		pack.FractionalDigits, prior.amount)
	if err != nil {
		return nil, cancellationVersionFacts{}, err
	}
	entries := []cancellationHandoffEntry{{
		kind: HandoffEntryReverse, versionNo: cancelled, sequence: prior.sequence,
		amountMinor: prior.amount, amountText: reverseAmount,
		currency: prior.currency, reverses: prior.businessReference,
	}}
	if restored == 0 {
		header, err := loadCancellationVersionFacts(ctx, tx, returnRef, cancelled)
		if err != nil {
			return nil, cancellationVersionFacts{}, err
		}
		return entries, header, nil
	}
	header, err := loadCancellationVersionFacts(ctx, tx, returnRef, restored)
	if err != nil {
		return nil, cancellationVersionFacts{}, err
	}
	postSequence, err := nextPostBusinessSequence(ctx, tx, returnRef, restored)
	if err != nil {
		return nil, cancellationVersionFacts{}, err
	}
	postAmount, err := formatCancellationMoney(header.currency,
		pack.FractionalDigits, header.assessedMinor)
	if err != nil {
		return nil, cancellationVersionFacts{}, err
	}
	entries = append(entries, cancellationHandoffEntry{
		kind: HandoffEntryPost, versionNo: restored, sequence: postSequence,
		amountMinor: header.assessedMinor, amountText: postAmount,
		currency: header.currency,
	})
	return entries, header, nil
}

func formatCancellationMoney(currency string, digits int, minor int64) (string, error) {
	money, err := domain.NewMoney(currency, digits, minor)
	if err != nil {
		return "", fmt.Errorf("format cancellation amount: %w", err)
	}
	return money.String(), nil
}

func loadCancellationVersionFacts(ctx context.Context, tx pgx.Tx,
	returnRef string, versionNo int,
) (cancellationVersionFacts, error) {
	var facts cancellationVersionFacts
	var rawLateness []byte
	err := tx.QueryRow(ctx,
		`SELECT v.filed_at, v.filed_on, a.assessed_tax_due, a.currency,
		        COALESCE(a.lateness, '{}'::jsonb), COALESCE(a.refund_flag, false)
		 FROM return_version v
		 JOIN assessment a ON a."return" = v."return" AND a.version_no = v.version_no
		 WHERE v."return" = $1 AND v.version_no = $2`,
		returnRef, versionNo).Scan(&facts.filedAt, &facts.filedOn,
		&facts.assessedMinor, &facts.currency, &rawLateness, &facts.refundFlag)
	if errors.Is(err, pgx.ErrNoRows) {
		return cancellationVersionFacts{}, fmt.Errorf(
			"cancellation version %s/v%d has no assessment", returnRef, versionNo)
	}
	if err != nil {
		return cancellationVersionFacts{}, fmt.Errorf(
			"load cancellation version facts for %s/v%d: %w", returnRef, versionNo, err)
	}
	lateness, err := decodeAssessmentLateness(rawLateness)
	if err != nil {
		return cancellationVersionFacts{}, fmt.Errorf(
			"decode cancellation lateness for %s/v%d: %w", returnRef, versionNo, err)
	}
	facts.lateness = lateness
	return facts, nil
}

func nextPostBusinessSequence(ctx context.Context, tx pgx.Tx,
	returnRef string, versionNo int,
) (int, error) {
	rows, err := tx.Query(ctx,
		`SELECT e.business_reference
		 FROM liability_handoff_entry e
		 JOIN liability_handoff h ON h.reference = e.handoff
		 WHERE h."return" = $1 AND e.kind = $2 AND e.version_no = $3`,
		returnRef, HandoffEntryPost, versionNo)
	if err != nil {
		return 0, fmt.Errorf("load postings for %s/v%d: %w", returnRef, versionNo, err)
	}
	defer rows.Close()
	next := 1
	for rows.Next() {
		var reference string
		if err := rows.Scan(&reference); err != nil {
			return 0, fmt.Errorf("scan posting for %s/v%d: %w", returnRef, versionNo, err)
		}
		parts, err := ParseBusinessReference(reference)
		if err != nil {
			return 0, fmt.Errorf("parse posting reference %q: %w", reference, err)
		}
		if parts.ReturnReference != returnRef || parts.VersionNo != versionNo ||
			parts.Kind != HandoffEntryPost {
			return 0, fmt.Errorf("posting reference %q does not match %s/v%d",
				reference, returnRef, versionNo)
		}
		if parts.Sequence >= next {
			next = parts.Sequence + 1
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate postings for %s/v%d: %w", returnRef, versionNo, err)
	}
	return next, nil
}

func insertCancellationHandoff(ctx context.Context, tx pgx.Tx,
	plan cancellationHandoffPlan,
) error {
	if err := insertLiabilityHandoff(ctx, tx, plan.handoffRef, plan.record,
		HandoffCauseCancel, plan.input.now, plan.input.refundHold); err != nil {
		return err
	}
	for index, entry := range plan.entries {
		businessRef, err := BusinessReference(plan.record.returnRef,
			entry.versionNo, entry.kind, entry.sequence)
		if err != nil {
			return fmt.Errorf("build cancellation business reference: %w", err)
		}
		if err := insertLiabilityHandoffEntry(ctx, tx, liabilityHandoffEntryInsert{
			handoff: plan.handoffRef, sequence: index + 1, kind: entry.kind,
			businessRef: businessRef, versionNo: entry.versionNo,
			amount: entry.amountMinor, currency: entry.currency,
			reverses: entry.reverses,
		}); err != nil {
			return err
		}
	}
	return nil
}

func cancellationHandoffInputs(entries []cancellationHandoffEntry) []HandoffEntryInput {
	out := make([]HandoffEntryInput, 0, len(entries))
	for _, entry := range entries {
		out = append(out, HandoffEntryInput{
			Kind: entry.kind, VersionNo: entry.versionNo, Sequence: entry.sequence,
			Amount: entry.amountText, Currency: entry.currency,
			Reverses: entry.reverses,
		})
	}
	return out
}

func previousStandingVersionAfterCancel(ctx context.Context, tx pgx.Tx,
	returnRef string, cancelledVersion int,
) (int, error) {
	rows, err := tx.Query(ctx,
		`SELECT sequence, version_no, cause FROM return_standing
		 WHERE "return" = $1 ORDER BY sequence`, returnRef)
	if err != nil {
		return 0, fmt.Errorf("load standing history for %s: %w", returnRef, err)
	}
	defer rows.Close()
	stack := make([]int, 0)
	for rows.Next() {
		var sequence int
		var versionNo *int
		var cause string
		if err := rows.Scan(&sequence, &versionNo, &cause); err != nil {
			return 0, fmt.Errorf("scan standing history for %s: %w", returnRef, err)
		}
		stack, err = replayStandingRow(stack, sequence, versionNo, cause)
		if err != nil {
			return 0, err
		}
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate standing history for %s: %w", returnRef, err)
	}
	if len(stack) == 0 || stack[len(stack)-1] != cancelledVersion {
		return 0, fmt.Errorf(
			"standing pointer %d for %s does not match its history", cancelledVersion, returnRef)
	}
	if len(stack) == 1 {
		return 0, nil
	}
	return stack[len(stack)-2], nil
}

func replayStandingRow(stack []int, sequence int,
	versionNo *int, cause string,
) ([]int, error) {
	switch cause {
	case returnStandingCauseFirst, returnStandingCauseSupersede:
		if versionNo == nil {
			return nil, fmt.Errorf(
				"standing history row %d has no version for cause %q", sequence, cause)
		}
		return append(stack, *versionNo), nil
	case returnStandingCauseCancel:
		if len(stack) == 0 {
			return nil, fmt.Errorf(
				"standing history row %d cancels an empty stack", sequence)
		}
		stack = stack[:len(stack)-1]
		if !standingTopMatches(stack, versionNo) {
			return nil, fmt.Errorf(
				"standing history row %d does not match the remaining stack", sequence)
		}
		return stack, nil
	default:
		return nil, fmt.Errorf(
			"standing history row %d has unknown cause %q", sequence, cause)
	}
}

func standingTopMatches(stack []int, versionNo *int) bool {
	if versionNo == nil {
		return len(stack) == 0
	}
	return len(stack) > 0 && stack[len(stack)-1] == *versionNo
}

func flagReturnRecapturePending(ctx context.Context, tx pgx.Tx,
	returnRef string, now time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE tax_return
		 SET review_flag = $2, review_flagged_at = $3, revision = revision + 1
		 WHERE reference = $1`,
		returnRef, ReviewFlagRecapturePending, now.UTC())
	if err != nil {
		return fmt.Errorf("flag return %s for recapture: %w", returnRef, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("flag return %s for recapture: return not found", returnRef)
	}
	return nil
}

func revokeCancelledReceipt(ctx context.Context, tx pgx.Tx,
	returnRef string, versionNo int, now time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE filing_receipt SET revoked_at = $3
		 WHERE "return" = $1 AND version_no = $2 AND revoked_at IS NULL`,
		returnRef, versionNo, now.UTC())
	if err != nil {
		return fmt.Errorf("revoke receipt for %s/v%d: %w", returnRef, versionNo, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("cancelled version %s/v%d has no revocable receipt",
			returnRef, versionNo)
	}
	return nil
}

func (s *RequestService) revertCancelledObligation(ctx context.Context, tx pgx.Tx,
	d decisionContext,
) error {
	return s.restoreFilingClock(ctx, tx, d, obligationCauseCancellation)
}

func (s *RequestService) restoreFilingClock(ctx context.Context, tx pgx.Tx, d decisionContext, cause string) error {
	o := d.record.Obligation
	baseState := obligationStateOpen
	if o.EscalatedOn != "" {
		baseState = obligationStateEscalated
	}
	state := ObligationClockState(Obligation{
		OpensOn: o.OpensOn, EffectiveDueDate: o.EffectiveDueDate,
		State: baseState,
	}, d.day, s.pack.EscalationDays(d.record.TaxType, d.record.Segment))
	tag, err := tx.Exec(ctx,
		`UPDATE obligation
		 SET state = $2, filed_return = '', first_filed_on = '', revision = revision + 1
		 WHERE reference = $1 AND revision = $3 AND state = $4`,
		o.Reference, state, o.Revision, obligationStateFiled)
	if err != nil {
		return fmt.Errorf("restore obligation %s to clock state: %w", o.Reference, err)
	}
	if tag.RowsAffected() != 1 {
		return cancellationSubjectChanged()
	}
	sequence, err := nextObligationHistorySequence(ctx, tx, o.Reference)
	if err != nil {
		return err
	}
	return appendObligationHistoryRow(ctx, tx, obligationHistoryRow{
		reference: o.Reference, sequence: sequence,
		fromState: obligationStateFiled, toState: state,
		cause: cause, sourceEvent: d.req.Reference,
		actor: d.actor.ID.String(), now: d.now,
	})
}

func publishReturnCancelled(ctx context.Context, tx pgx.Tx,
	d decisionContext, cancelled, restored int,
) error {
	registration := d.record.RegistrationReference
	revision, err := registrationSubjectRevision(ctx, tx, registration)
	if err != nil {
		return err
	}
	sequence, err := nextObligationEventSequence(ctx, tx, registration, revision)
	if err != nil {
		return err
	}
	payload := ReturnCancelledPayload{
		SchemaID: SchemaReturnCancelled, SchemaVersion: LiabilityHandoffSchemaVersion,
		Return: d.cancellation.returnRef, CancelledVersion: cancelled,
		RestoredVersion: restored,
	}
	event, err := NewEvent(
		fmt.Sprintf("return-cancelled:%s:v%d", payload.Return, cancelled),
		ActionReturnCancelled, registration, revision, sequence, d.now, payload)
	if err != nil {
		return fmt.Errorf("build return_cancelled event for %s: %w",
			d.cancellation.returnRef, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append return_cancelled event for %s: %w",
			d.cancellation.returnRef, err)
	}
	return nil
}

func publishCancellationNotice(ctx context.Context, tx pgx.Tx,
	d decisionContext, cancelled int,
) error {
	noticeNumber, err := nextFilingNoticeNumber(ctx, tx)
	if err != nil {
		return err
	}
	payload := CancellationNoticePayload{
		NoticeNumber:          noticeNumber,
		TaxpayerReference:     d.record.TaxpayerReference,
		RegistrationReference: d.record.RegistrationReference,
		Obligation:            d.record.Reference,
		ReturnType:            d.record.ReturnType,
		PeriodStart:           d.record.PeriodStart,
		PeriodEnd:             d.record.PeriodEnd,
		Return:                d.cancellation.returnRef,
		Version:               cancelled,
	}
	registration := d.record.RegistrationReference
	revision, err := registrationSubjectRevision(ctx, tx, registration)
	if err != nil {
		return err
	}
	sequence, err := nextObligationEventSequence(ctx, tx, registration, revision)
	if err != nil {
		return err
	}
	event, err := NewEvent(
		fmt.Sprintf("filing-cancellation-notice:%s:v%d", payload.Return, cancelled),
		ActionFilingCancellationNotice, registration, revision, sequence, d.now, payload)
	if err != nil {
		return fmt.Errorf("build filing_cancellation_notice event for %s: %w",
			d.cancellation.returnRef, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append filing_cancellation_notice event for %s: %w",
			d.cancellation.returnRef, err)
	}
	return nil
}
