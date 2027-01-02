package filing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"reflect"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/canon"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Assessment outcomes fixed by section 3.4. A digital return can only pass.
const (
	AssessmentOutcomePassed    = "passed"
	AssessmentOutcomeCorrected = "corrected"
	AssessmentOutcomeFailed    = "failed"
)

const (
	// ActionReturnAssessed is the Filing event published when an assessment
	// is stored.
	ActionReturnAssessed = "return_assessed"
	// AssessmentSweepJob is the claimed job that assesses versions left in
	// submitted.
	AssessmentSweepJob = "filing_assessment_sweep"
	// ReturnStateAssessed is the processing state of an assessed version.
	ReturnStateAssessed = "assessed"

	assessmentSweepScope       = "all"
	assessmentSweepPageSize    = 100
	assessmentActor            = "filing_assessment"
	returnVersionCauseAssessed = "assessed"
	assessmentFieldsKey        = "fields"
	assessmentNilKey           = "nil"

	replayPointerAssessment = "/assessment"
	replayPointerEdition    = "/pack_edition"
	replayPointerChecksum   = "/pack_checksum"
	// ReturnKindDeemed is the version kind of an approved deemed assessment.
	ReturnKindDeemed = "deemed"
)

// ReturnAssessedPayload is the typed payload of a return_assessed event.
type ReturnAssessedPayload struct {
	Return      string `json:"return"`
	Version     int    `json:"version"`
	Outcome     string `json:"outcome"`
	TaxDue      string `json:"tax_due"`
	PackEdition string `json:"pack_edition"`
}

// Schema names the version 1 return_assessed payload.
func (ReturnAssessedPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("ReturnAssessed")
}

// AssessmentView is the served assessment of one return version with every
// input needed to repeat it. Money values are decimal strings at the pack
// scale.
type AssessmentView struct {
	Issues            []AssessmentIssue        `json:"issues,omitempty"`
	Return            string                   `json:"return"`
	Version           int                      `json:"version"`
	Outcome           string                   `json:"outcome"`
	DefinitionCode    string                   `json:"definition_code"`
	DefinitionVersion int                      `json:"definition_version"`
	PackEdition       string                   `json:"pack_edition"`
	PackChecksum      string                   `json:"pack_checksum"`
	EngineVersion     int                      `json:"engine_version"`
	RuleRows          []formula.RuleRow        `json:"rule_rows"`
	InputsDigest      string                   `json:"inputs_digest"`
	Computed          map[string]any           `json:"computed"`
	DeclaredTaxDue    string                   `json:"declared_tax_due,omitempty"`
	AssessedTaxDue    string                   `json:"assessed_tax_due,omitempty"`
	Currency          string                   `json:"currency"`
	DueDate           string                   `json:"due_date"`
	FiledOn           string                   `json:"filed_on"`
	DaysLate          int                      `json:"days_late"`
	Lateness          LiabilityHandoffLateness `json:"lateness"`
}

// AssessmentService computes and records immutable assessments and exposes
// the claimed sweep that retries any version left submitted.
type AssessmentService struct {
	store *store.Store
	pack  *countrypack.Pack
	clock clock.Clock
}

// NewAssessmentService builds an assessment service over a Filing store.
func NewAssessmentService(st *store.Store, pack *countrypack.Pack, c clock.Clock) *AssessmentService {
	if c == nil {
		c = clock.RealClock{}
	}
	return &AssessmentService{store: st, pack: pack, clock: c}
}

type assessmentVersionRecord struct {
	returnRef             string
	versionNo             int
	kind                  string
	state                 string
	channel               string
	obligationRef         string
	definitionCode        string
	definitionVersion     int
	content               json.RawMessage
	nil                   bool
	acknowledgedWarnings  []byte
	submittedBy           string
	onBehalfOf            string
	filedOn               string
	filedAt               time.Time
	standingVersion       int
	standingKind          string
	latestVersionNo       int
	returnType            string
	registrationReference string
	periodStart           string
	periodEnd             string
	effectiveDueDate      string
	statutoryDueDate      string
	firstFiledOn          string
	taxpayerReference     string
	taxType               string
	subjectRevision       int
	lateness              LiabilityHandoffLateness
	returnReviewFlag      string
	returnLinkedReturn    string
	obligationReviewFlag  string
}

type assessmentInput struct {
	view           AssessmentView
	payload        ReturnAssessedPayload
	declaredMinor  int64
	assessedMinor  int64
	refundHold     bool
	storedComputed map[string]any
	corrections    []formula.Correction
	corrected      *autoCorrectionContent
	now            time.Time
}

// AfterSubmission attempts to assess the version in its own transaction right
// after the submission committed. A failure is recorded and left for the
// claimed sweep; the submission itself never fails because of assessment.
func (a *AssessmentService) AfterSubmission(ctx context.Context, returnRef string, versionNo int) {
	if a == nil || a.store == nil || a.pack == nil || returnRef == "" || versionNo < 1 {
		return
	}
	a.store.AfterCommit(ctx, func(ctx context.Context) {
		a.assessAfterCommit(ctx, returnRef, versionNo)
	})
}

func (a *AssessmentService) assessAfterCommit(ctx context.Context, returnRef string, versionNo int) {
	if err := a.assessIfSubmitted(ctx, returnRef, versionNo, nil); err == nil {
		return
	}
	if ctx.Err() != nil {
		return
	}
	_ = a.Sweep(ctx)
}

// Sweep claims the continuous assessment job and assesses every version left
// in submitted, oldest first per return. A failed item is counted through the
// job lease and the lease is released so the next sweep retries it.
func (a *AssessmentService) Sweep(ctx context.Context) error {
	if a == nil || a.store == nil || a.pack == nil {
		return errors.New("filing assessment service unavailable")
	}
	now := a.clock.Now().UTC()
	key := jobs.Key{
		Job: AssessmentSweepJob, Scope: assessmentSweepScope,
		Window: now.Truncate(time.Microsecond),
	}
	lease, err := jobs.Claim(ctx, a.store, a.clock, key, now)
	if err != nil {
		return fmt.Errorf("claim %s: %w", AssessmentSweepJob, err)
	}
	if lease == nil {
		return nil
	}
	return lease.Run(ctx, func(ctx context.Context) error {
		return a.sweepSubmitted(ctx, lease)
	})
}

type assessmentSweepItem struct {
	returnRef string
	versionNo int
}

type assessmentSweepState struct {
	failed   int
	firstErr error
}

func (a *AssessmentService) sweepSubmitted(ctx context.Context, lease *jobs.Lease) error {
	afterReturn := emptyCursorBase
	afterVersion := 0
	state := assessmentSweepState{}
	for {
		items, err := a.submittedPage(ctx, afterReturn, afterVersion, lease.Cutoff())
		if err != nil {
			return err
		}
		if len(items) == 0 {
			return assessmentSweepFailure(state.failed, state.firstErr)
		}
		for _, item := range items {
			if err := state.visit(ctx, a, lease, item); err != nil {
				return err
			}
			afterReturn = item.returnRef
			afterVersion = item.versionNo
		}
	}
}

func (s *assessmentSweepState) visit(ctx context.Context, a *AssessmentService,
	lease *jobs.Lease, item assessmentSweepItem,
) error {
	err := a.sweepItem(ctx, lease, item)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	s.failed++
	if s.firstErr == nil {
		s.firstErr = err
	}
	return nil
}

func (a *AssessmentService) sweepItem(ctx context.Context, lease *jobs.Lease,
	item assessmentSweepItem,
) error {
	err := a.assessIfSubmitted(ctx, item.returnRef, item.versionNo, lease)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if recordErr := lease.RecordFailure(ctx,
		assessmentItemID(item.returnRef, item.versionNo)); recordErr != nil {
		return errors.Join(err, fmt.Errorf("record assessment failure: %w", recordErr))
	}
	return err
}

func assessmentSweepFailure(failed int, firstErr error) error {
	if failed == 0 {
		return nil
	}
	return fmt.Errorf("%d submitted return version(s) failed assessment: %w", failed, firstErr)
}

func (a *AssessmentService) submittedPage(ctx context.Context, afterReturn string,
	afterVersion int, cutoff time.Time,
) ([]assessmentSweepItem, error) {
	rows, err := a.store.Query(ctx,
		`SELECT "return", version_no FROM return_version
		 WHERE state = $1 AND filed_at <= $5
		   AND ("return" > $2 OR ("return" = $2 AND version_no > $3))
		 ORDER BY "return", version_no LIMIT $4`,
		ReturnStateSubmitted, afterReturn, afterVersion, assessmentSweepPageSize, cutoff)
	if err != nil {
		return nil, fmt.Errorf("page submitted return versions for assessment: %w", err)
	}
	defer rows.Close()
	items := make([]assessmentSweepItem, 0)
	for rows.Next() {
		var item assessmentSweepItem
		if err := rows.Scan(&item.returnRef, &item.versionNo); err != nil {
			return nil, fmt.Errorf("scan submitted return version: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate submitted return versions: %w", err)
	}
	return items, nil
}

func assessmentItemID(returnRef string, versionNo int) int64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(returnRef))
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write([]byte(strconv.Itoa(versionNo)))
	return int64(hash.Sum64() & 0x7fffffffffffffff)
}

func (a *AssessmentService) assessIfSubmitted(ctx context.Context, returnRef string,
	versionNo int, lease *jobs.Lease,
) error {
	return a.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := a.assessVersionTx(ctx, tx, returnRef, versionNo); err != nil {
			return err
		}
		if lease != nil {
			return lease.Advance(ctx, tx)
		}
		return nil
	})
}

//nolint:unparam // callers need only the failure; false reports that the version was not submitted
func (a *AssessmentService) assessVersionTx(ctx context.Context, tx pgx.Tx,
	returnRef string, versionNo int,
) (bool, error) {
	for {
		record, found, err := lockAssessmentVersion(ctx, tx, returnRef, versionNo)
		if err != nil || !found || record.state != ReturnStateSubmitted {
			return false, err
		}
		nextVersion, err := a.assessLockedVersionTx(ctx, tx, record)
		if err != nil {
			return false, err
		}
		if nextVersion == 0 {
			return true, nil
		}
		versionNo = nextVersion
	}
}

func (a *AssessmentService) assessLockedVersionTx(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord,
) (int, error) {
	definition, ok := returnDefinitionVersion(a.pack, record.definitionCode, record.definitionVersion)
	if !ok {
		return 0, fmt.Errorf("assessment %s/v%d pins missing definition %s version %d",
			record.returnRef, record.versionNo, record.definitionCode, record.definitionVersion)
	}
	lateness, err := a.computeLateness(ctx, tx, record)
	if err != nil {
		return 0, err
	}
	record.lateness = lateness
	now := a.clock.Now().UTC()
	input, err := a.computeAssessment(definition, record, now)
	if err != nil {
		return 0, err
	}
	if err := archivePackEdition(ctx, tx, a.pack); err != nil {
		return 0, err
	}
	if err := insertAssessment(ctx, tx, input); err != nil {
		return 0, err
	}
	if input.view.Outcome == AssessmentOutcomeFailed {
		return 0, openRejectionReview(ctx, tx, a.pack, record, input)
	}
	if input.view.Outcome == AssessmentOutcomeCorrected {
		return replaceWithAutoCorrection(ctx, tx, record, input, now)
	}
	if err := moveVersionToAssessed(ctx, tx, record, now); err != nil {
		return 0, err
	}
	if err := publishReturnAssessed(ctx, tx, record, input); err != nil {
		return 0, err
	}
	if err := a.handoffAssessedVersion(ctx, tx, record, input); err != nil {
		return 0, err
	}
	if err := a.publishChronicNilDetected(ctx, tx, record, now); err != nil {
		return 0, err
	}
	return 0, nil
}

// Both assessment and acknowledgement can advance the waiting version.
// Take the parent first in a separate statement so the join plan cannot
// acquire a version lock while waiting for the return.
func lockReturnBeforeVersion(ctx context.Context, tx pgx.Tx, ref string) error {
	return tx.QueryRow(ctx, `SELECT reference FROM tax_return WHERE reference=$1 FOR UPDATE`, ref).Scan(&ref)
}

func lockAssessmentVersion(ctx context.Context, tx pgx.Tx, returnRef string,
	versionNo int,
) (assessmentVersionRecord, bool, error) {
	var record assessmentVersionRecord
	if err := lockReturnBeforeVersion(ctx, tx, returnRef); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return record, false, nil
		}
		return record, false, fmt.Errorf("lock return %s for assessment: %w", returnRef, err)
	}
	err := tx.QueryRow(ctx,
		`SELECT v."return", v.version_no, v.kind, v.state, v.channel,
		        v.definition_code, v.definition_version, v.content, v.nil,
		        v.acknowledged_warnings, v.submitted_by, v.on_behalf_of,
		        v.filed_on, v.filed_at,
		        tr.return_type, tr.standing_version, COALESCE(sv.kind, ''),
		        tr.latest_version_no, tr.obligation, tr.registration_reference,
		        tr.review_flag, tr.linked_return,
		        o.period_start, o.period_end, o.effective_due_date,
		        o.statutory_due_date, o.first_filed_on, o.review_flag,
		        COALESCE(rv.taxpayer_reference, ''), COALESCE(rv.tax_type, ''),
		        COALESCE(rv.revision, 1)
		 FROM return_version v
		 JOIN tax_return tr ON tr.reference = v."return"
		 LEFT JOIN return_version sv
		   ON sv."return" = tr.reference AND sv.version_no = tr.standing_version
		 JOIN obligation o ON o.reference = tr.obligation
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE v."return" = $1 AND v.version_no = $2
		 FOR UPDATE OF v`, returnRef, versionNo).
		Scan(&record.returnRef, &record.versionNo, &record.kind, &record.state,
			&record.channel, &record.definitionCode, &record.definitionVersion,
			&record.content, &record.nil, &record.acknowledgedWarnings,
			&record.submittedBy, &record.onBehalfOf, &record.filedOn, &record.filedAt,
			&record.returnType, &record.standingVersion, &record.standingKind,
			&record.latestVersionNo, &record.obligationRef,
			&record.registrationReference,
			&record.returnReviewFlag, &record.returnLinkedReturn,
			&record.periodStart, &record.periodEnd, &record.effectiveDueDate,
			&record.statutoryDueDate, &record.firstFiledOn,
			&record.obligationReviewFlag,
			&record.taxpayerReference, &record.taxType, &record.subjectRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return assessmentVersionRecord{}, false, nil
	}
	if err != nil {
		return assessmentVersionRecord{}, false,
			fmt.Errorf("lock return version %s/v%d for assessment: %w", returnRef, versionNo, err)
	}
	if record.subjectRevision < 1 {
		record.subjectRevision = 1
	}
	return record, true, nil
}

func (a *AssessmentService) computeAssessment(definition countrypack.ReturnDefinition,
	record assessmentVersionRecord, now time.Time,
) (assessmentInput, error) {
	return computeAssessmentWithPack(a.pack, definition, record, now)
}

func computeAssessmentWithPack(pack *countrypack.Pack,
	definition countrypack.ReturnDefinition, record assessmentVersionRecord, now time.Time,
) (assessmentInput, error) {
	content, err := decodeSubmittedContent(record.content, definition, pack)
	if err != nil {
		return assessmentInput{}, fmt.Errorf("decode return version %s/v%d content for assessment: %w",
			record.returnRef, record.versionNo, err)
	}
	inputs, issues, err := draftInputs(definition, pack, content.Fields)
	if err != nil {
		return assessmentInput{}, fmt.Errorf("decode return version %s/v%d inputs for assessment: %w",
			record.returnRef, record.versionNo, err)
	}
	computed, rules, failures, err := assessmentValues(pack, definition, record, content, inputs, issues)
	if err != nil {
		return assessmentInput{}, fmt.Errorf("assess return version %s/v%d: %w", record.returnRef, record.versionNo, err)
	}
	storedComputed, err := canonicalComputedValues(definition, computed)
	if err != nil {
		return assessmentInput{}, fmt.Errorf("canonicalise assessment %s/v%d computed values: %w",
			record.returnRef, record.versionNo, err)
	}
	digest, err := assessmentInputsDigest(definition, inputs, record.nil, record.periodStart)
	if err != nil {
		return assessmentInput{}, fmt.Errorf("digest assessment %s/v%d inputs: %w",
			record.returnRef, record.versionNo, err)
	}
	if rules == nil {
		rules = []formula.RuleRow{}
	}
	view := AssessmentView{
		Return:            record.returnRef,
		Version:           record.versionNo,
		Issues:            failures,
		DefinitionCode:    record.definitionCode,
		DefinitionVersion: record.definitionVersion,
		PackEdition:       pack.Edition,
		PackChecksum:      pack.Checksum(),
		EngineVersion:     formula.EngineVersion,
		RuleRows:          rules,
		InputsDigest:      digest,
		Computed:          wireComputedValues(definition, computed),
		Currency:          pack.Currency,
		DueDate:           record.effectiveDueDate,
		FiledOn:           record.filedOn,
		DaysLate:          record.lateness.DaysLate,
		Lateness:          record.lateness,
	}
	in := assessmentInput{view: view, storedComputed: storedComputed, now: now}
	if len(failures) > 0 {
		in.view.Outcome = AssessmentOutcomeFailed
		if declared, ok := inputs[definition.TaxDueField].(domain.Money); ok {
			in.declaredMinor = declared.MinorUnits()
			in.view.DeclaredTaxDue = declared.String()
		}
		return in, nil
	}
	return completeAssessment(pack, definition, record, content, inputs, computed, in)
}

func completeAssessment(pack *countrypack.Pack, definition countrypack.ReturnDefinition,
	record assessmentVersionRecord, content ReturnVersionContent, inputs, computed map[string]any, in assessmentInput,
) (assessmentInput, error) {
	corrections, err := formula.AutoCorrections(FormulaDefinition(definition), inputs, computed)
	if err != nil {
		return assessmentInput{}, fmt.Errorf("assess return version %s/v%d auto corrections: %w",
			record.returnRef, record.versionNo, err)
	}
	declared, err := assessmentDeclaredTaxDue(definition, inputs, record)
	if err != nil {
		return assessmentInput{}, err
	}
	assessed, err := assessmentComputedTaxDue(definition, computed, declared, record)
	if err != nil {
		return assessmentInput{}, err
	}
	refundHold, err := pack.FlagsRefundClaim(assessed.MinorUnits())
	if err != nil {
		return assessmentInput{}, fmt.Errorf("assess return version %s/v%d refund hold: %w",
			record.returnRef, record.versionNo, err)
	}
	corrected, err := assessmentCorrectionContent(definition, pack, content,
		corrections, record)
	if err != nil {
		return assessmentInput{}, err
	}
	outcome := AssessmentOutcomePassed
	if len(corrections) > 0 {
		outcome = AssessmentOutcomeCorrected
	}
	in.view.Outcome = outcome
	in.view.DeclaredTaxDue = declared.String()
	in.view.AssessedTaxDue = assessed.String()
	in.payload = ReturnAssessedPayload{
		Return: record.returnRef, Version: record.versionNo, Outcome: outcome, TaxDue: assessed.String(), PackEdition: pack.Edition,
	}
	in.declaredMinor = declared.MinorUnits()
	in.assessedMinor = assessed.MinorUnits()
	in.refundHold = refundHold
	in.corrections = corrections
	in.corrected = corrected
	return in, nil
}

func (a *AssessmentService) computeLateness(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord,
) (LiabilityHandoffLateness, error) {
	lookbackMonths := a.pack.Filing.Lateness.LookbackMonths
	if lookbackMonths <= 0 {
		return LiabilityHandoffLateness{}, fmt.Errorf(
			"filing lateness lookback is not configured")
	}
	earlier, err := countEarlierLateFilings(ctx, tx, record, lookbackMonths)
	if err != nil {
		return LiabilityHandoffLateness{}, err
	}
	return latenessFacts(record, earlier)
}

func latenessFacts(record assessmentVersionRecord,
	earlierLateFilings int,
) (LiabilityHandoffLateness, error) {
	filingDay := record.firstFiledOn
	if filingDay == "" {
		filingDay = record.filedOn
	}
	daysLate, err := latenessDays(filingDay, record.effectiveDueDate)
	if err != nil {
		return LiabilityHandoffLateness{}, err
	}
	return LiabilityHandoffLateness{
		DaysLate:              daysLate,
		Nil:                   record.nil,
		Deemed:                record.kind == ReturnKindDeemed,
		LateFilingsInLookback: earlierLateFilings,
	}, nil
}

func latenessDays(filingDay, dueDate string) (int, error) {
	filed, err := time.Parse(time.DateOnly, filingDay)
	if err != nil {
		return 0, fmt.Errorf("lateness filing day %q: %w", filingDay, err)
	}
	due, err := time.Parse(time.DateOnly, dueDate)
	if err != nil {
		return 0, fmt.Errorf("lateness due date %q: %w", dueDate, err)
	}
	if filed.Before(due) {
		return 0, nil
	}
	return int(filed.Sub(due) / (24 * time.Hour)), nil
}

func countEarlierLateFilings(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, lookbackMonths int,
) (int, error) {
	filingDay := record.firstFiledOn
	if filingDay == "" {
		filingDay = record.filedOn
	}
	var count int
	if err := tx.QueryRow(ctx,
		`SELECT count(*)
		 FROM obligation
		 WHERE registration_reference = $1
		   AND reference <> $2
		   AND first_filed_on <> ''
		   AND first_filed_on::date > effective_due_date::date
		   AND first_filed_on::date BETWEEN
		       ($3::date - make_interval(months => $4))::date AND $3::date`,
		record.registrationReference, record.obligationRef, filingDay,
		lookbackMonths).Scan(&count); err != nil {
		return 0, fmt.Errorf(
			"count earlier late filings for %s: %w", record.registrationReference, err)
	}
	return count, nil
}

func assessmentDeclaredTaxDue(definition countrypack.ReturnDefinition,
	inputs map[string]any, record assessmentVersionRecord,
) (domain.Money, error) {
	if definition.TaxDueField == "" {
		return domain.Money{}, fmt.Errorf("return definition for %s/v%d has no tax due field",
			record.returnRef, record.versionNo)
	}
	value, ok := inputs[definition.TaxDueField]
	if !ok {
		return domain.Money{}, fmt.Errorf("declared tax due field %s is missing on %s/v%d",
			definition.TaxDueField, record.returnRef, record.versionNo)
	}
	money, ok := value.(domain.Money)
	if !ok {
		return domain.Money{}, fmt.Errorf("declared tax due field %s on %s/v%d is %T, not money",
			definition.TaxDueField, record.returnRef, record.versionNo, value)
	}
	return money, nil
}

func assessmentComputedTaxDue(definition countrypack.ReturnDefinition,
	computed map[string]any, declared domain.Money, record assessmentVersionRecord,
) (domain.Money, error) {
	value, ok := computed[definition.TaxDueField]
	if !ok {
		return declared, nil
	}
	money, ok := value.(domain.Money)
	if !ok {
		return domain.Money{}, fmt.Errorf("computed tax due field %s on %s/v%d is %T, not money",
			definition.TaxDueField, record.returnRef, record.versionNo, value)
	}
	return money, nil
}

func canonicalComputedValues(definition countrypack.ReturnDefinition,
	computed map[string]any,
) (map[string]any, error) {
	types := fieldTypes(definition)
	out := make(map[string]any, len(computed))
	for id, value := range computed {
		canonical, err := canonicalTypedValue(id, types[id], value)
		if err != nil {
			return nil, err
		}
		out[id] = canonical
	}
	return out, nil
}

func wireComputedValues(definition countrypack.ReturnDefinition,
	computed map[string]any,
) map[string]any {
	types := fieldTypes(definition)
	out := make(map[string]any, len(computed))
	for id, value := range computed {
		out[id] = wireComputedValue(id, types[id], value)
	}
	return out
}

func wireComputedValue(_, fieldType string, value any) any {
	switch fieldType {
	case countrypack.FieldTypeMoney:
		if money, ok := value.(domain.Money); ok {
			return money.String()
		}
	case countrypack.FieldTypeRate:
		if rate, ok := value.(domain.Decimal); ok {
			return rate.String()
		}
	case countrypack.FieldTypeWholeNumber:
		if whole, ok := value.(int64); ok {
			return whole
		}
	case countrypack.FieldTypeBoolean:
		if flag, ok := value.(bool); ok {
			return flag
		}
	case countrypack.FieldTypeDate, countrypack.FieldTypeText, countrypack.FieldTypeChoice:
		if text, ok := value.(string); ok {
			return text
		}
	}
	return value
}

func assessmentInputsDigest(definition countrypack.ReturnDefinition, inputs map[string]any,
	nilReturn bool, periodStart string,
) (string, error) {
	canonicalInputs := make(map[string]any, len(inputs))
	types := fieldTypes(definition)
	for id, value := range inputs {
		canonical, err := canonicalTypedValue(id, types[id], value)
		if err != nil {
			return "", err
		}
		canonicalInputs[id] = canonical
	}
	return canon.Digest(map[string]any{
		"evaluation_day":    periodStart,
		assessmentFieldsKey: canonicalInputs,
		assessmentNilKey:    nilReturn,
	})
}

func fieldTypes(definition countrypack.ReturnDefinition) map[string]string {
	types := make(map[string]string, len(definition.Fields))
	for _, field := range definition.Fields {
		types[field.ID] = field.Type
	}
	return types
}

func canonicalTypedValue(id, fieldType string, value any) (any, error) {
	switch fieldType {
	case countrypack.FieldTypeMoney:
		money, ok := value.(domain.Money)
		if !ok {
			return nil, fmt.Errorf("field %s is %T, not money", id, value)
		}
		return money.MinorUnits(), nil
	case countrypack.FieldTypeRate:
		rate, ok := value.(domain.Decimal)
		if !ok {
			return nil, fmt.Errorf("field %s is %T, not a rate", id, value)
		}
		return rate.String(), nil
	case countrypack.FieldTypeWholeNumber:
		whole, ok := value.(int64)
		if !ok {
			return nil, fmt.Errorf("field %s is %T, not a whole number", id, value)
		}
		return whole, nil
	case countrypack.FieldTypeDate, countrypack.FieldTypeText, countrypack.FieldTypeChoice:
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("field %s is %T, not a string", id, value)
		}
		return text, nil
	case countrypack.FieldTypeBoolean:
		flag, ok := value.(bool)
		if !ok {
			return nil, fmt.Errorf("field %s is %T, not a boolean", id, value)
		}
		return flag, nil
	default:
		return nil, fmt.Errorf("field %s has unsupported type %q", id, fieldType)
	}
}

func archivePackEdition(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack) error {
	data, err := json.Marshal(pack)
	if err != nil {
		return fmt.Errorf("archive pack edition %s: %w", pack.Edition, err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO pack_archive (checksum, edition) VALUES ($1, $2)
		 ON CONFLICT DO NOTHING`, pack.Checksum(), data); err != nil {
		return fmt.Errorf("archive pack edition %s: %w", pack.Edition, err)
	}
	return nil
}

func insertAssessment(ctx context.Context, tx pgx.Tx, input assessmentInput) error {
	ruleRows, err := json.Marshal(input.view.RuleRows)
	if err != nil {
		return fmt.Errorf("encode assessment rule rows: %w", err)
	}
	computed, err := json.Marshal(input.storedComputed)
	if err != nil {
		return fmt.Errorf("encode assessment computed values: %w", err)
	}
	lateness, err := json.Marshal(input.view.Lateness)
	if err != nil {
		return fmt.Errorf("encode assessment lateness: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO assessment
		 ("return", version_no, outcome, definition_code, definition_version,
		  pack_edition, pack_checksum, engine_version, rule_rows, inputs_digest,
		  computed, declared_tax_due, assessed_tax_due, currency, due_date, filed_on,
		  days_late, lateness, refund_flag)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16,
		         $17, $18, $19)`,
		input.view.Return, input.view.Version, input.view.Outcome,
		input.view.DefinitionCode, input.view.DefinitionVersion,
		input.view.PackEdition, input.view.PackChecksum, input.view.EngineVersion,
		ruleRows, input.view.InputsDigest, computed, input.declaredMinor,
		input.assessedMinor, input.view.Currency, input.view.DueDate,
		input.view.FiledOn, input.view.DaysLate, lateness, input.refundHold); err != nil {
		return fmt.Errorf("insert assessment %s/v%d: %w",
			input.view.Return, input.view.Version, err)
	}
	return nil
}

func moveVersionToAssessed(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, now time.Time,
) error {
	tag, err := tx.Exec(ctx,
		`UPDATE return_version SET state = $3, revision = revision + 1
		 WHERE "return" = $1 AND version_no = $2 AND state = $4`,
		record.returnRef, record.versionNo, ReturnStateAssessed, ReturnStateSubmitted)
	if err != nil {
		return fmt.Errorf("assess return version %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("assess return version %s/v%d: state changed concurrently",
			record.returnRef, record.versionNo)
	}
	return appendReturnVersionHistoryRow(ctx, tx, versionHistoryRow{
		returnRef: record.returnRef, versionNo: record.versionNo,
		fromState: ReturnStateSubmitted, toState: ReturnStateAssessed,
		cause: returnVersionCauseAssessed, actor: assessmentActor, now: now,
	})
}

func publishReturnAssessed(ctx context.Context, tx pgx.Tx,
	record assessmentVersionRecord, input assessmentInput,
) error {
	sequence, err := nextObligationEventSequence(ctx, tx,
		record.registrationReference, record.subjectRevision)
	if err != nil {
		return err
	}
	event, err := NewEvent(
		fmt.Sprintf("return-assessed:%s:v%d", record.returnRef, record.versionNo),
		ActionReturnAssessed, record.registrationReference, record.subjectRevision,
		sequence, input.now, input.payload)
	if err != nil {
		return fmt.Errorf("build return_assessed event for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append return_assessed event for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	return nil
}

// GetAssessment returns the stored assessment of one version under the
// return service's access checks.
func (s *ReturnService) GetAssessment(ctx context.Context, actor auth.Principal,
	ref string, version int,
) (AssessmentView, error) {
	if err := s.requireAvailable(); err != nil {
		return AssessmentView{}, err
	}
	if s.assessment == nil {
		return AssessmentView{}, errors.New("filing assessment service unavailable")
	}
	return s.assessment.Get(ctx, actor, ref, version)
}

// Get returns the stored assessment of one version after the same access
// rules as reading the return version. Before serving the pins it replays the
// assessment from the archived edition named by those pins and checks that the
// recomputed result equals the stored one.
func (a *AssessmentService) Get(ctx context.Context, actor auth.Principal,
	returnRef string, versionNo int,
) (AssessmentView, error) {
	if a == nil || a.store == nil || a.pack == nil {
		return AssessmentView{}, errors.New("filing assessment service unavailable")
	}
	record, err := loadReturnAccessRecord(ctx, a.store, returnRef)
	if err != nil {
		return AssessmentView{}, err
	}
	checker := accessChecker{q: a.store, pack: a.pack, clock: a.clock}
	if err := checker.authorizeReturnRead(ctx, actor, record); err != nil {
		return AssessmentView{}, err
	}
	if record.viewState == ViewBootstrapping {
		return AssessmentView{}, registrationViewNotReady()
	}
	return a.replayAssessment(ctx, returnRef, versionNo)
}

type storedAssessmentRow struct {
	view          AssessmentView
	ruleRows      []byte
	computed      []byte
	lateness      []byte
	declaredMinor int64
	assessedMinor int64
}

func (a *AssessmentService) replayAssessment(ctx context.Context, returnRef string,
	versionNo int,
) (AssessmentView, error) {
	row, err := loadStoredAssessmentRow(ctx, a.store, returnRef, versionNo)
	if err != nil {
		return AssessmentView{}, err
	}
	pack, err := loadArchivedPack(ctx, a.store, row.view.PackChecksum, row.view.PackEdition)
	if err != nil {
		return AssessmentView{}, err
	}
	stored, err := loadAssessmentView(ctx, a.store, pack, returnRef, versionNo)
	if err != nil {
		return AssessmentView{}, replayUnavailable(replayPointerAssessment,
			"the stored assessment could not be decoded from its pinned edition")
	}
	record, found, err := loadReplayVersionRecord(ctx, a.store, returnRef, versionNo)
	if err != nil {
		return AssessmentView{}, err
	}
	if !found {
		return AssessmentView{}, replayUnavailable(replayPointerAssessment,
			"the assessed return version could not be loaded for replay")
	}
	if record.definitionCode != stored.DefinitionCode ||
		record.definitionVersion != stored.DefinitionVersion {
		return AssessmentView{}, replayUnavailable(replayPointerAssessment,
			"the stored assessment definition does not match its return version")
	}
	record.definitionCode = stored.DefinitionCode
	record.definitionVersion = stored.DefinitionVersion
	record.effectiveDueDate = stored.DueDate
	record.lateness, err = latenessFacts(record, stored.Lateness.LateFilingsInLookback)
	if err != nil {
		return AssessmentView{}, replayUnavailable(replayPointerAssessment,
			"the pinned lateness facts could not be recomputed")
	}
	definition, ok := returnDefinitionVersion(pack, stored.DefinitionCode, stored.DefinitionVersion)
	if !ok {
		return AssessmentView{}, replayUnavailable(replayPointerAssessment,
			"the pinned return definition is missing from the archived pack edition")
	}
	if record.channel == ReturnChannelCounter && pack.RestoreReturnValidations(&definition) != nil {
		return AssessmentView{}, replayUnavailable(replayPointerAssessment, "the archived validation rules could not be restored")
	}
	input, err := computeAssessmentWithPack(pack, definition, record, time.Time{})
	if err != nil {
		return AssessmentView{}, replayUnavailable(replayPointerAssessment,
			"the assessment could not be recomputed from its pinned inputs")
	}
	if !reflect.DeepEqual(stored, input.view) {
		return AssessmentView{}, replayUnavailable(replayPointerAssessment,
			"the recomputed assessment does not match the stored result")
	}
	return stored, nil
}

func loadStoredAssessmentRow(ctx context.Context, q ViewQueryer, returnRef string,
	versionNo int,
) (storedAssessmentRow, error) {
	var row storedAssessmentRow
	view := &row.view
	err := q.QueryRow(ctx,
		`SELECT "return", version_no, outcome, definition_code, definition_version,
		        pack_edition, pack_checksum, engine_version, rule_rows, inputs_digest,
		        computed, declared_tax_due, assessed_tax_due, currency, due_date, filed_on,
		        COALESCE(days_late, 0), COALESCE(lateness, '{}'::jsonb)
		 FROM assessment WHERE "return" = $1 AND version_no = $2`,
		returnRef, versionNo).
		Scan(&view.Return, &view.Version, &view.Outcome, &view.DefinitionCode,
			&view.DefinitionVersion, &view.PackEdition, &view.PackChecksum,
			&view.EngineVersion, &row.ruleRows, &view.InputsDigest, &row.computed,
			&row.declaredMinor, &row.assessedMinor, &view.Currency, &view.DueDate,
			&view.FiledOn, &view.DaysLate, &row.lateness)
	if errors.Is(err, pgx.ErrNoRows) {
		return storedAssessmentRow{}, domain.ErrNotFound
	}
	if err != nil {
		return storedAssessmentRow{}, fmt.Errorf("load assessment %s/v%d: %w",
			returnRef, versionNo, err)
	}
	return row, nil
}

func decodeStoredAssessment(row storedAssessmentRow, pack *countrypack.Pack) (AssessmentView, error) {
	view := row.view
	if err := json.Unmarshal(row.ruleRows, &view.RuleRows); err != nil {
		return AssessmentView{}, fmt.Errorf("decode assessment %s/v%d rule rows: %w",
			view.Return, view.Version, err)
	}
	if view.RuleRows == nil {
		view.RuleRows = []formula.RuleRow{}
	}
	definition, ok := returnDefinitionVersion(pack, view.DefinitionCode, view.DefinitionVersion)
	if !ok {
		return AssessmentView{}, fmt.Errorf("assessment %s/v%d pins missing definition %s version %d",
			view.Return, view.Version, view.DefinitionCode, view.DefinitionVersion)
	}
	computed, err := storedAssessmentComputed(definition, pack, row.computed)
	if err != nil {
		return AssessmentView{}, fmt.Errorf("decode assessment %s/v%d computed values: %w",
			view.Return, view.Version, err)
	}
	view.Computed = computed
	declared, err := assessmentMoney(row.declaredMinor, view.Currency, pack)
	if err != nil {
		return AssessmentView{}, fmt.Errorf("decode assessment %s/v%d declared tax due: %w",
			view.Return, view.Version, err)
	}
	assessed, err := assessmentMoney(row.assessedMinor, view.Currency, pack)
	if err != nil {
		return AssessmentView{}, fmt.Errorf("decode assessment %s/v%d assessed tax due: %w",
			view.Return, view.Version, err)
	}
	view.DeclaredTaxDue = declared
	view.AssessedTaxDue = assessed
	if view.Outcome == AssessmentOutcomeFailed {
		view.AssessedTaxDue = ""
		for _, issue := range view.Issues {
			if issue.Pointer == fieldPointer(definition.TaxDueField) && issue.Reason == reasonFieldRequired {
				view.DeclaredTaxDue = ""
			}
		}
	}
	lateness, err := decodeAssessmentLateness(row.lateness)
	if err != nil {
		return AssessmentView{}, fmt.Errorf("decode assessment %s/v%d lateness: %w",
			view.Return, view.Version, err)
	}
	view.Lateness = lateness
	return view, nil
}

func decodeAssessmentLateness(raw []byte) (LiabilityHandoffLateness, error) {
	var lateness LiabilityHandoffLateness
	text := bytes.TrimSpace(raw)
	if len(text) == 0 || bytes.Equal(text, []byte("null")) {
		return lateness, nil
	}
	decoder := json.NewDecoder(bytes.NewReader(text))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&lateness); err != nil {
		return LiabilityHandoffLateness{}, err
	}
	if lateness.DaysLate < 0 || lateness.LateFilingsInLookback < 0 {
		return LiabilityHandoffLateness{}, errors.New("lateness facts must not be negative")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return LiabilityHandoffLateness{}, errors.New("lateness facts have trailing content")
	}
	return lateness, nil
}

func loadAssessmentView(ctx context.Context, q ViewQueryer, pack *countrypack.Pack,
	returnRef string, versionNo int,
) (AssessmentView, error) {
	row, err := loadStoredAssessmentRow(ctx, q, returnRef, versionNo)
	if err != nil {
		return AssessmentView{}, err
	}
	if row.view.Outcome == AssessmentOutcomeFailed {
		row.view.Issues, err = loadAssessmentIssues(ctx, q, returnRef, versionNo)
		if err != nil {
			return AssessmentView{}, err
		}
	}
	return decodeStoredAssessment(row, pack)
}

func loadArchivedPack(ctx context.Context, q ViewQueryer, checksum, edition string) (
	*countrypack.Pack, error,
) {
	if q == nil {
		return nil, errors.New("filing assessment query unavailable")
	}
	var data []byte
	err := q.QueryRow(ctx,
		`SELECT edition FROM core.pack_archive WHERE checksum = $1`, checksum).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, replayUnavailable(replayPointerEdition,
			"the archived pack edition for this assessment is missing")
	}
	if err != nil {
		return nil, fmt.Errorf("load archived pack edition %s: %w", checksum, err)
	}
	var pack countrypack.Pack
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&pack); err != nil {
		return nil, replayUnavailable(replayPointerChecksum,
			"the archived pack edition cannot be decoded")
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return nil, replayUnavailable(replayPointerChecksum,
			"the archived pack edition has trailing content")
	}
	if pack.Edition != edition {
		return nil, replayUnavailable(replayPointerEdition,
			"the archived pack edition does not match the assessment pin")
	}
	if pack.Checksum() != checksum {
		return nil, replayUnavailable(replayPointerChecksum,
			"the archived pack edition checksum does not match the assessment pin")
	}
	return &pack, nil
}

func loadReplayVersionRecord(ctx context.Context, q ViewQueryer, returnRef string,
	versionNo int,
) (assessmentVersionRecord, bool, error) {
	if q == nil {
		return assessmentVersionRecord{}, false, errors.New("filing assessment query unavailable")
	}
	var record assessmentVersionRecord
	err := q.QueryRow(ctx,
		`SELECT v."return", v.version_no, v.kind, v.definition_code, v.definition_version,
		        v.content, v.nil, v.filed_on, o.period_start, o.first_filed_on, v.channel
		 FROM return_version v
		 JOIN tax_return tr ON tr.reference = v."return"
		 JOIN obligation o ON o.reference = tr.obligation
		 WHERE v."return" = $1 AND v.version_no = $2`,
		returnRef, versionNo).
		Scan(&record.returnRef, &record.versionNo, &record.kind, &record.definitionCode,
			&record.definitionVersion, &record.content, &record.nil,
			&record.filedOn, &record.periodStart, &record.firstFiledOn, &record.channel)
	if errors.Is(err, pgx.ErrNoRows) {
		return assessmentVersionRecord{}, false, nil
	}
	if err != nil {
		return assessmentVersionRecord{}, false,
			fmt.Errorf("load return version %s/v%d for replay: %w", returnRef, versionNo, err)
	}
	return record, true, nil
}

func replayUnavailable(pointer, detail string) error {
	return domain.NewConflict(domain.ReasonReplayUnavailable, pointer, detail)
}

func storedAssessmentComputed(definition countrypack.ReturnDefinition,
	pack *countrypack.Pack, raw []byte,
) (map[string]any, error) {
	var stored map[string]any
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&stored); err != nil {
		return nil, err
	}
	if stored == nil {
		stored = map[string]any{}
	}
	types := fieldTypes(definition)
	out := make(map[string]any, len(stored))
	for id, value := range stored {
		fieldType, ok := types[id]
		if !ok {
			return nil, fmt.Errorf("computed value names unknown field %q", id)
		}
		wire, err := storedComputedWireValue(id, fieldType, value, pack)
		if err != nil {
			return nil, err
		}
		out[id] = wire
	}
	return out, nil
}

func storedComputedWireValue(id, fieldType string, value any, pack *countrypack.Pack) (any, error) {
	switch fieldType {
	case countrypack.FieldTypeMoney:
		number, ok := value.(json.Number)
		if !ok {
			return nil, fmt.Errorf("computed %s is %T, not a minor-unit number", id, value)
		}
		minor, err := number.Int64()
		if err != nil {
			return nil, fmt.Errorf("computed %s minor units: %w", id, err)
		}
		money, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, minor)
		if err != nil {
			return nil, fmt.Errorf("computed %s money: %w", id, err)
		}
		return money.String(), nil
	case countrypack.FieldTypeRate, countrypack.FieldTypeDate,
		countrypack.FieldTypeText, countrypack.FieldTypeChoice:
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("computed %s is %T, not a string", id, value)
		}
		return text, nil
	case countrypack.FieldTypeWholeNumber:
		number, ok := value.(json.Number)
		if !ok {
			return nil, fmt.Errorf("computed %s is %T, not a whole number", id, value)
		}
		whole, err := number.Int64()
		if err != nil {
			return nil, fmt.Errorf("computed %s whole number: %w", id, err)
		}
		return whole, nil
	case countrypack.FieldTypeBoolean:
		flag, ok := value.(bool)
		if !ok {
			return nil, fmt.Errorf("computed %s is %T, not a boolean", id, value)
		}
		return flag, nil
	default:
		return nil, fmt.Errorf("computed %s has unsupported field type %q", id, fieldType)
	}
}

func assessmentMoney(minor int64, currency string, pack *countrypack.Pack) (string, error) {
	money, err := domain.NewMoney(currency, pack.FractionalDigits, minor)
	if err != nil {
		return "", err
	}
	return money.String(), nil
}
