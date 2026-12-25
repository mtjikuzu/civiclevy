package filing

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
	"github.com/mtjikuzu/civiclevy/internal/jobs"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Post-filing check values fixed by F4k.
const (
	// ActionReturnFindingRecorded is the Filing event published when a
	// post-filing check records a finding.
	ActionReturnFindingRecorded = "return_finding_recorded"
	// PostFilingChecksJob is the claimed job that runs tier 3 rules on
	// accepted versions.
	PostFilingChecksJob = "filing_post_filing_checks"

	// PostFilingFindingVisibilityTaxpayer marks a finding both the taxpayer and
	// officers may read.
	PostFilingFindingVisibilityTaxpayer = "taxpayer"
	// PostFilingFindingVisibilityOfficer marks a finding only officers may read.
	PostFilingFindingVisibilityOfficer = "officer"

	postFilingScope       = "all"
	postFilingPageSize    = 100
	postFilingActor       = "filing_post_filing"
	postFilingAcceptedSQL = "('submitted', 'assessed', 'handed_over', 'posted', 'replaced')"
	defaultHistoryPeriods = 3

	reasonTINUnknown = "tin_unknown"
)

// KnownTINsPort answers only whether each TIN is known to the registry. It
// never returns names, parties or other registry facts.
type KnownTINsPort interface {
	KnownTINs(ctx context.Context, tins []string) (map[string]bool, error)
}

// ReturnFindingRecordedPayload is the typed payload of a
// return_finding_recorded event.
type ReturnFindingRecordedPayload struct {
	Return     string `json:"return"`
	Version    int    `json:"version"`
	Rule       string `json:"rule"`
	Visibility string `json:"visibility"`
}

// Schema names the version 1 return_finding_recorded payload.
func (ReturnFindingRecordedPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("ReturnFindingRecorded")
}

// PostFilingFindingView is one finding served with a return version. Findings
// marked officer are omitted for the taxpayer.
type PostFilingFindingView struct {
	Rule       string `json:"rule"`
	Reason     string `json:"reason"`
	Visibility string `json:"visibility"`
	Detail     string `json:"detail"`
}

// PostFilingService runs the claimed post-filing check job over accepted
// versions and serves findings filtered by the reader's visibility.
type PostFilingService struct {
	store     *store.Store
	pack      *countrypack.Pack
	clock     clock.Clock
	knownTINs KnownTINsPort
}

// PostFilingOption configures a PostFilingService.
type PostFilingOption func(*PostFilingService)

// WithKnownTINs supplies the registry port that checks employee TINs after
// filing. Without it a form with a TIN format rule fails its check and
// retries later instead of recording a finding.
func WithKnownTINs(port KnownTINsPort) PostFilingOption {
	return func(p *PostFilingService) { p.knownTINs = port }
}

// NewPostFilingService builds a post-filing service over a Filing store.
func NewPostFilingService(st *store.Store, pack *countrypack.Pack, c clock.Clock,
	opts ...PostFilingOption,
) *PostFilingService {
	if c == nil {
		c = clock.RealClock{}
	}
	p := &PostFilingService{store: st, pack: pack, clock: c}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// Sweep claims the continuous post-filing check job and runs tier 3 rules on
// accepted versions filed at or before its cutoff. A finding never blocks or
// changes a return, and a repeated run over the same versions duplicates
// neither a finding nor its event.
func (p *PostFilingService) Sweep(ctx context.Context) error {
	if p == nil || p.store == nil || p.pack == nil {
		return errors.New("filing post-filing service unavailable")
	}
	now := p.clock.Now().UTC()
	key := jobs.Key{
		Job: PostFilingChecksJob, Scope: postFilingScope,
		Window: now.Truncate(time.Microsecond),
	}
	lease, err := jobs.Claim(ctx, p.store, p.clock, key, now)
	if err != nil {
		return fmt.Errorf("claim %s: %w", PostFilingChecksJob, err)
	}
	if lease == nil {
		return nil
	}
	return lease.Run(ctx, func(ctx context.Context) error {
		return p.sweepAccepted(ctx, lease)
	})
}

type postFilingItem struct {
	returnRef string
	versionNo int
}

type postFilingSweepState struct {
	failed   int
	firstErr error
}

func (p *PostFilingService) sweepAccepted(ctx context.Context, lease *jobs.Lease) error {
	afterReturn := emptyCursorBase
	afterVersion := 0
	state := postFilingSweepState{}
	for {
		items, err := p.acceptedPage(ctx, afterReturn, afterVersion, lease.Cutoff())
		if err != nil {
			return err
		}
		if len(items) == 0 {
			return postFilingSweepFailure(state.failed, state.firstErr)
		}
		for _, item := range items {
			if err := p.checkItem(ctx, lease, item); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				state.catch(err)
			}
			afterReturn = item.returnRef
			afterVersion = item.versionNo
		}
	}
}

func (s *postFilingSweepState) catch(err error) {
	s.failed++
	if s.firstErr == nil {
		s.firstErr = err
	}
}

func (p *PostFilingService) checkItem(ctx context.Context, lease *jobs.Lease,
	item postFilingItem,
) error {
	err := p.checkVersion(ctx, item, lease)
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if recordErr := lease.RecordFailure(ctx,
		postFilingItemID(item.returnRef, item.versionNo)); recordErr != nil {
		return errors.Join(err, fmt.Errorf("record post-filing failure: %w", recordErr))
	}
	return err
}

func postFilingSweepFailure(failed int, firstErr error) error {
	if failed == 0 {
		return nil
	}
	return fmt.Errorf("%d accepted return version(s) failed post-filing checks: %w", failed, firstErr)
}

func (p *PostFilingService) acceptedPage(ctx context.Context, afterReturn string,
	afterVersion int, cutoff time.Time,
) ([]postFilingItem, error) {
	rows, err := p.store.Query(ctx,
		`SELECT v."return", v.version_no
		 FROM return_version v
		 WHERE v.state IN `+postFilingAcceptedSQL+`
		   AND v.filed_at <= $1
		   AND (v."return" > $2 OR (v."return" = $2 AND v.version_no > $3))
		 ORDER BY v."return", v.version_no LIMIT $4`,
		cutoff, afterReturn, afterVersion, postFilingPageSize)
	if err != nil {
		return nil, fmt.Errorf("page accepted return versions for post-filing checks: %w", err)
	}
	defer rows.Close()
	items := make([]postFilingItem, 0)
	for rows.Next() {
		var item postFilingItem
		if err := rows.Scan(&item.returnRef, &item.versionNo); err != nil {
			return nil, fmt.Errorf("scan accepted return version: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate accepted return versions: %w", err)
	}
	return items, nil
}

func postFilingItemID(returnRef string, versionNo int) int64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(returnRef))
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write([]byte(strconv.Itoa(versionNo)))
	return int64(hash.Sum64() & 0x7fffffffffffffff)
}

type postFilingVersionRecord struct {
	returnRef             string
	versionNo             int
	state                 string
	definitionCode        string
	definitionVersion     int
	content               json.RawMessage
	filedAt               time.Time
	periodStart           string
	periodEnd             string
	returnType            string
	registrationReference string
	subjectRevision       int
}

func acceptedPostFilingState(state string) bool {
	switch state {
	case ReturnStateSubmitted, ReturnStateAssessed, "handed_over", "posted", "replaced":
		return true
	default:
		return false
	}
}

func (p *PostFilingService) checkVersion(ctx context.Context, item postFilingItem,
	lease *jobs.Lease,
) error {
	return p.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := p.checkVersionTx(ctx, tx, item, lease.Cutoff()); err != nil {
			return err
		}
		return lease.Advance(ctx, tx)
	})
}

func (p *PostFilingService) checkVersionTx(ctx context.Context, tx pgx.Tx,
	item postFilingItem, cutoff time.Time,
) error {
	record, found, err := lockPostFilingVersion(ctx, tx, item)
	if err != nil || !found || !acceptedPostFilingState(record.state) {
		return err
	}
	definition, ok := returnDefinitionVersion(p.pack, record.definitionCode,
		record.definitionVersion)
	if !ok {
		return fmt.Errorf("post-filing check %s/v%d pins missing definition %s version %d",
			record.returnRef, record.versionNo, record.definitionCode, record.definitionVersion)
	}
	content, err := decodeSubmittedContent(record.content, definition, p.pack)
	if err != nil {
		return fmt.Errorf("decode return version %s/v%d content for post-filing checks: %w",
			record.returnRef, record.versionNo, err)
	}
	inputs, issues, err := draftInputs(definition, p.pack, content.Fields)
	if err != nil {
		return fmt.Errorf("decode return version %s/v%d inputs for post-filing checks: %w",
			record.returnRef, record.versionNo, err)
	}
	if len(issues) > 0 {
		return fmt.Errorf("return version %s/v%d stored content has %d invalid field(s)",
			record.returnRef, record.versionNo, len(issues))
	}
	formulaDef := FormulaDefinition(definition)
	computed, err := formula.Evaluate(formulaDef, inputs, record.periodStart, formulaPolicy(p.pack))
	if err != nil {
		return fmt.Errorf("evaluate post-filing checks for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	ruleIssues, err := p.validatePostFiling(ctx, tx, record, definition,
		inputs, computed, cutoff)
	if err != nil {
		return err
	}
	tinFindings, err := p.unknownTINFindings(ctx, definition, content)
	if err != nil {
		return fmt.Errorf("check employee TINs for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	if err := p.recordFindings(ctx, tx, record, ruleIssues); err != nil {
		return err
	}
	return p.recordUnknownTINFindings(ctx, tx, record, tinFindings)
}

func (p *PostFilingService) validatePostFiling(ctx context.Context, tx pgx.Tx,
	record postFilingVersionRecord, definition countrypack.ReturnDefinition,
	inputs, computed map[string]any, cutoff time.Time,
) ([]formula.Issue, error) {
	history, err := p.loadHistory(ctx, tx, record, definition, cutoff)
	if err != nil {
		return nil, err
	}
	standing, err := p.loadStandingMonths(ctx, tx, record, definition, cutoff)
	if err != nil {
		return nil, err
	}
	periods := make([]formula.StandingPeriods, 0, len(standing))
	sourceTypes := make([]string, 0, len(standing))
	for returnType := range standing {
		sourceTypes = append(sourceTypes, returnType)
	}
	sort.Strings(sourceTypes)
	for _, returnType := range sourceTypes {
		periods = append(periods, standing[returnType])
	}
	issues, err := formula.ValidatePostFiling(FormulaDefinition(definition),
		inputs, computed, history, formulaPolicy(p.pack), periods...)
	if err != nil {
		return nil, fmt.Errorf("validate post-filing rules for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	return issues, nil
}

func lockPostFilingVersion(ctx context.Context, tx pgx.Tx,
	item postFilingItem,
) (postFilingVersionRecord, bool, error) {
	var record postFilingVersionRecord
	err := tx.QueryRow(ctx,
		`SELECT v."return", v.version_no, v.state, v.definition_code,
		        v.definition_version, v.content, v.filed_at, o.period_start,
		        o.period_end, tr.return_type, tr.registration_reference,
		        COALESCE(rv.revision, 1)
		 FROM return_version v
		 JOIN tax_return tr ON tr.reference = v."return"
		 JOIN obligation o ON o.reference = tr.obligation
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE v."return" = $1 AND v.version_no = $2
		 FOR UPDATE OF v`, item.returnRef, item.versionNo).
		Scan(&record.returnRef, &record.versionNo, &record.state,
			&record.definitionCode, &record.definitionVersion, &record.content,
			&record.filedAt, &record.periodStart, &record.periodEnd, &record.returnType,
			&record.registrationReference, &record.subjectRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return postFilingVersionRecord{}, false, nil
	}
	if err != nil {
		return postFilingVersionRecord{}, false,
			fmt.Errorf("lock return version %s/v%d for post-filing checks: %w",
				item.returnRef, item.versionNo, err)
	}
	if record.subjectRevision < 1 {
		record.subjectRevision = 1
	}
	return record, true, nil
}

func (p *PostFilingService) loadHistory(ctx context.Context, tx pgx.Tx,
	record postFilingVersionRecord, definition countrypack.ReturnDefinition,
	cutoff time.Time,
) (map[string][]any, error) {
	fieldsNeeded, maxPeriods := historyAverageFields(definition)
	if maxPeriods == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx,
		`SELECT prior.definition_code, prior.definition_version, prior.content
		 FROM (
		   SELECT DISTINCT ON (tr.reference)
		          tr.reference, v.version_no, v.definition_code,
		          v.definition_version, v.content, o.period_start
		   FROM return_version v
		   JOIN tax_return tr ON tr.reference = v."return"
		   JOIN obligation o ON o.reference = tr.obligation
		   WHERE tr.registration_reference = $1
		     AND tr.return_type = $2
		     AND o.period_start < $3
		     AND tr.reference <> $4
		     AND v.state IN `+postFilingAcceptedSQL+`
		     AND v.filed_at <= $5
		   ORDER BY tr.reference, v.version_no DESC
		 ) prior
		 ORDER BY prior.period_start DESC
		 LIMIT $6`,
		record.registrationReference, record.returnType, record.periodStart,
		record.returnRef, cutoff, maxPeriods)
	if err != nil {
		return nil, fmt.Errorf("load post-filing history for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	defer rows.Close()
	history := make(map[string][]any, len(fieldsNeeded))
	for rows.Next() {
		if err := p.appendHistoryRow(rows, history, fieldsNeeded, record); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate post-filing history for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	return history, nil
}

func (p *PostFilingService) loadStandingMonths(ctx context.Context, tx pgx.Tx,
	record postFilingVersionRecord, definition countrypack.ReturnDefinition,
	cutoff time.Time,
) (map[string]formula.StandingPeriods, error) {
	groups := make(map[string]map[string]bool)
	for _, rule := range definition.Validations {
		if rule.Kind != countrypack.ValidationKindMonthlyReconciliation {
			continue
		}
		if groups[rule.SourceReturnType] == nil {
			groups[rule.SourceReturnType] = make(map[string]bool)
		}
		groups[rule.SourceReturnType][rule.SourceField] = true
	}
	if len(groups) == 0 {
		return nil, nil
	}
	expected, err := expectedMonths(record.periodStart, record.periodEnd)
	if err != nil {
		return nil, fmt.Errorf("standing months for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	out := make(map[string]formula.StandingPeriods, len(groups))
	for returnType, fields := range groups {
		standing, err := p.standingMonthsFor(ctx, tx, record, returnType, fields,
			expected, cutoff)
		if err != nil {
			return nil, err
		}
		out[returnType] = standing
	}
	return out, nil
}

func expectedMonths(periodStart, periodEnd string) ([]string, error) {
	start, err := time.Parse(time.DateOnly, periodStart)
	if err != nil {
		return nil, fmt.Errorf("invalid period start %q: %w", periodStart, err)
	}
	end, err := time.Parse(time.DateOnly, periodEnd)
	if err != nil {
		return nil, fmt.Errorf("invalid period end %q: %w", periodEnd, err)
	}
	if !start.Before(end) {
		return nil, fmt.Errorf("period start %s is not before end %s", periodStart, periodEnd)
	}
	months := make([]string, 0, 12)
	month := time.Date(start.Year(), start.Month(), 1, 0, 0, 0, 0, time.UTC)
	for month.Before(end) {
		months = append(months, month.Format("2006-01"))
		month = month.AddDate(0, 1, 0)
	}
	return months, nil
}

func (p *PostFilingService) standingMonthsFor(ctx context.Context, tx pgx.Tx,
	record postFilingVersionRecord, returnType string, fields map[string]bool,
	expected []string, cutoff time.Time,
) (formula.StandingPeriods, error) {
	zero, err := domain.NewMoney(p.pack.Currency, p.pack.FractionalDigits, 0)
	if err != nil {
		return formula.StandingPeriods{}, fmt.Errorf("standing months zero for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	sums := make(map[string]any, len(fields))
	for field := range fields {
		sums[field] = zero
	}
	present := make(map[string]bool, len(expected))
	rows, err := tx.Query(ctx,
		`SELECT o.period_start, v.definition_code, v.definition_version, v.content
		 FROM tax_return tr
		 JOIN obligation o ON o.reference = tr.obligation
		 JOIN return_version v
		   ON v."return" = tr.reference AND v.version_no = tr.standing_version
		 WHERE tr.registration_reference = $1
		   AND tr.return_type = $2
		   AND o.period_start >= $3
		   AND o.period_start < $4
		   AND tr.standing_version > 0
		   AND v.state IN `+postFilingAcceptedSQL+`
		   AND v.filed_at <= $5`,
		record.registrationReference, returnType, record.periodStart, record.periodEnd, cutoff)
	if err != nil {
		return formula.StandingPeriods{}, fmt.Errorf(
			"load standing %s returns for %s/v%d: %w",
			returnType, record.returnRef, record.versionNo, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := p.addStandingMonth(rows, sums, present, fields, record); err != nil {
			return formula.StandingPeriods{}, err
		}
	}
	if err := rows.Err(); err != nil {
		return formula.StandingPeriods{}, fmt.Errorf(
			"iterate standing %s returns for %s/v%d: %w",
			returnType, record.returnRef, record.versionNo, err)
	}
	missing := make([]string, 0)
	for _, month := range expected {
		if !present[month] {
			missing = append(missing, month)
		}
	}
	return formula.StandingPeriods{
		ReturnType: returnType, Sums: sums, MissingMonths: missing,
	}, nil
}

func (p *PostFilingService) addStandingMonth(rows pgx.Rows, sums map[string]any,
	present, fields map[string]bool, record postFilingVersionRecord,
) error {
	var periodStart, definitionCode string
	var definitionVersion int
	var raw []byte
	if err := rows.Scan(&periodStart, &definitionCode, &definitionVersion, &raw); err != nil {
		return fmt.Errorf("scan standing month for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	month, err := monthKey(periodStart)
	if err != nil {
		return fmt.Errorf("standing month for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	inputs, err := p.historyInputs(definitionCode, definitionVersion, raw)
	if err != nil {
		return fmt.Errorf("standing month %s for %s/v%d: %w",
			month, record.returnRef, record.versionNo, err)
	}
	for field := range fields {
		value, ok := inputs[field]
		if !ok {
			continue
		}
		money, ok := value.(domain.Money)
		if !ok {
			return fmt.Errorf("standing month %s field %s is not money",
				month, field)
		}
		current, ok := sums[field].(domain.Money)
		if !ok {
			return fmt.Errorf("standing sum for %s is not money", field)
		}
		next, err := current.Add(money)
		if err != nil {
			return fmt.Errorf("sum standing month %s field %s: %w", month, field, err)
		}
		sums[field] = next
	}
	present[month] = true
	return nil
}

func monthKey(periodStart string) (string, error) {
	day, err := time.Parse(time.DateOnly, periodStart)
	if err != nil {
		return "", fmt.Errorf("invalid standing period start %q: %w", periodStart, err)
	}
	return day.Format("2006-01"), nil
}

func historyAverageFields(definition countrypack.ReturnDefinition) (map[string]bool, int) {
	fieldsNeeded := map[string]bool{}
	maxPeriods := 0
	for _, rule := range definition.Validations {
		if rule.Kind != countrypack.ValidationKindHistoryAverage {
			continue
		}
		periods := rule.Periods
		if periods == 0 {
			periods = defaultHistoryPeriods
		}
		if periods > maxPeriods {
			maxPeriods = periods
		}
		fieldsNeeded[rule.Left] = true
	}
	return fieldsNeeded, maxPeriods
}

func (p *PostFilingService) appendHistoryRow(rows pgx.Rows, history map[string][]any,
	fieldsNeeded map[string]bool, record postFilingVersionRecord,
) error {
	var definitionCode string
	var definitionVersion int
	var raw []byte
	if err := rows.Scan(&definitionCode, &definitionVersion, &raw); err != nil {
		return fmt.Errorf("scan post-filing history for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	priorInputs, err := p.historyInputs(definitionCode, definitionVersion, raw)
	if err != nil {
		return fmt.Errorf("post-filing history for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	for fieldID := range fieldsNeeded {
		if value, ok := priorInputs[fieldID]; ok {
			history[fieldID] = append(history[fieldID], value)
		}
	}
	return nil
}

func (p *PostFilingService) historyInputs(definitionCode string,
	definitionVersion int, raw []byte,
) (map[string]any, error) {
	priorDefinition, ok := returnDefinitionVersion(p.pack, definitionCode,
		definitionVersion)
	if !ok {
		return nil, fmt.Errorf("pins missing definition %s version %d",
			definitionCode, definitionVersion)
	}
	priorContent, err := decodeSubmittedContent(raw, priorDefinition, p.pack)
	if err != nil {
		return nil, fmt.Errorf("decode post-filing history content: %w", err)
	}
	priorInputs, _, err := draftInputs(priorDefinition, p.pack, priorContent.Fields)
	if err != nil {
		return nil, fmt.Errorf("decode post-filing history inputs: %w", err)
	}
	return priorInputs, nil
}

func (p *PostFilingService) recordFindings(ctx context.Context, tx pgx.Tx,
	record postFilingVersionRecord, issues []formula.Issue,
) error {
	now := p.clock.Now().UTC()
	for _, issue := range issues {
		if err := p.recordFinding(ctx, tx, record, issue, now); err != nil {
			return err
		}
	}
	return nil
}

type postFilingFindingInput struct {
	rule       string
	reason     string
	visibility string
	detail     string
}

func (p *PostFilingService) recordFinding(ctx context.Context, tx pgx.Tx,
	record postFilingVersionRecord, issue formula.Issue, now time.Time,
) error {
	return p.recordFindingValues(ctx, tx, record, postFilingFindingInput{
		rule: issue.Reason, reason: issue.Reason,
		visibility: issue.Visibility, detail: findingDetail(issue),
	}, now)
}

func (p *PostFilingService) recordFindingValues(ctx context.Context, tx pgx.Tx,
	record postFilingVersionRecord, finding postFilingFindingInput, now time.Time,
) error {
	if finding.visibility != PostFilingFindingVisibilityTaxpayer &&
		finding.visibility != PostFilingFindingVisibilityOfficer {
		return fmt.Errorf("post-filing finding %s for %s/v%d has invalid visibility %q",
			finding.reason, record.returnRef, record.versionNo, finding.visibility)
	}
	var inserted bool
	err := tx.QueryRow(ctx,
		`INSERT INTO post_filing_finding
		 ("return", version_no, rule, reason, visibility, detail)
		 VALUES ($1, $2, $3, $4, $5, $6)
		 ON CONFLICT ("return", version_no, rule) DO UPDATE
		 SET detail = EXCLUDED.detail
		 WHERE post_filing_finding.reason = EXCLUDED.reason
		   AND post_filing_finding.visibility = EXCLUDED.visibility
		   AND post_filing_finding.detail IS DISTINCT FROM EXCLUDED.detail
		 RETURNING (xmax = 0)`,
		record.returnRef, record.versionNo, finding.rule, finding.reason,
		finding.visibility, finding.detail).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("record post-filing finding %s for %s/v%d: %w",
			finding.rule, record.returnRef, record.versionNo, err)
	}
	if !inserted {
		return nil
	}
	return p.publishFinding(ctx, tx, record, finding.rule, finding.visibility, now)
}

type scheduleTINEntry struct {
	schedule string
	row      int
	column   string
	tin      string
}

type tinFinding struct {
	rule   string
	detail string
}

func (p *PostFilingService) unknownTINFindings(ctx context.Context,
	definition countrypack.ReturnDefinition, content ReturnVersionContent,
) ([]tinFinding, error) {
	entries, err := scheduleTINEntries(definition, content)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return nil, nil
	}
	if p.knownTINs == nil {
		return nil, errors.New("known TINs registry port is unavailable")
	}
	tins := make([]string, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if seen[entry.tin] {
			continue
		}
		seen[entry.tin] = true
		tins = append(tins, entry.tin)
	}
	known, err := p.knownTINs.KnownTINs(ctx, tins)
	if err != nil {
		return nil, fmt.Errorf("ask registry about known TINs: %w", err)
	}
	findings := make([]tinFinding, 0)
	for _, entry := range entries {
		if known[entry.tin] {
			continue
		}
		pointer := scheduleRowPointer(entry.schedule, entry.row, entry.column)
		findings = append(findings, tinFinding{
			rule: fmt.Sprintf("%s:%s:%d:%s", reasonTINUnknown, entry.schedule,
				entry.row, entry.column),
			detail: fmt.Sprintf("employee TIN at row %d (%s) is not known to the registry",
				entry.row, pointer),
		})
	}
	return findings, nil
}

func scheduleTINEntries(definition countrypack.ReturnDefinition,
	content ReturnVersionContent,
) ([]scheduleTINEntry, error) {
	entries := make([]scheduleTINEntry, 0)
	seenPointers := make(map[string]bool)
	for _, rule := range definition.Validations {
		if rule.Kind != countrypack.ValidationKindTINFormat {
			continue
		}
		if err := appendScheduleTINEntries(&entries, seenPointers, rule,
			content.Schedules[rule.Schedule]); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func appendScheduleTINEntries(entries *[]scheduleTINEntry, seenPointers map[string]bool,
	rule countrypack.ValidationRule, rows []map[string]json.RawMessage,
) error {
	for i, row := range rows {
		pointer := scheduleRowPointer(rule.Schedule, i+1, rule.Column)
		if seenPointers[pointer] {
			continue
		}
		raw, ok := row[rule.Column]
		if !ok || isJSONNull(raw) {
			return fmt.Errorf("schedule %s row %d is missing TIN column %s",
				rule.Schedule, i+1, rule.Column)
		}
		var tin string
		if err := json.Unmarshal(raw, &tin); err != nil || tin == "" {
			return fmt.Errorf("schedule %s row %d TIN column %s is not text",
				rule.Schedule, i+1, rule.Column)
		}
		seenPointers[pointer] = true
		*entries = append(*entries, scheduleTINEntry{
			schedule: rule.Schedule, row: i + 1, column: rule.Column, tin: tin,
		})
	}
	return nil
}

func (p *PostFilingService) recordUnknownTINFindings(ctx context.Context, tx pgx.Tx,
	record postFilingVersionRecord, findings []tinFinding,
) error {
	if len(findings) == 0 {
		return nil
	}
	now := p.clock.Now().UTC()
	for _, finding := range findings {
		err := p.recordFindingValues(ctx, tx, record, postFilingFindingInput{
			rule: finding.rule, reason: reasonTINUnknown,
			visibility: PostFilingFindingVisibilityTaxpayer, detail: finding.detail,
		}, now)
		if err != nil {
			return err
		}
	}
	return nil
}

func findingDetail(issue formula.Issue) string {
	detail := issue.Detail
	if detail == "" {
		detail = issue.Reason
	}
	if issue.Pointer != "" && !strings.Contains(detail, issue.Pointer) {
		detail += " at " + issue.Pointer
	}
	return detail
}

func (p *PostFilingService) publishFinding(ctx context.Context, tx pgx.Tx,
	record postFilingVersionRecord, rule, visibility string, now time.Time,
) error {
	sequence, err := nextObligationEventSequence(ctx, tx,
		record.registrationReference, record.subjectRevision)
	if err != nil {
		return err
	}
	event, err := NewEvent(
		fmt.Sprintf("return-finding:%s:v%d:%s", record.returnRef,
			record.versionNo, rule),
		ActionReturnFindingRecorded, record.registrationReference,
		record.subjectRevision, sequence, now, ReturnFindingRecordedPayload{
			Return: record.returnRef, Version: record.versionNo,
			Rule: rule, Visibility: visibility,
		})
	if err != nil {
		return fmt.Errorf("build return_finding_recorded event for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append return_finding_recorded event for %s/v%d: %w",
			record.returnRef, record.versionNo, err)
	}
	return nil
}

func loadPostFilingFindings(ctx context.Context, q returnVersionQueryer, ref string,
	version int, includeOfficer bool,
) ([]PostFilingFindingView, error) {
	query := `SELECT rule, reason, visibility, detail
		 FROM post_filing_finding
		 WHERE "return" = $1 AND version_no = $2`
	args := []any{ref, version}
	if !includeOfficer {
		query += ` AND visibility = $3`
		args = append(args, PostFilingFindingVisibilityTaxpayer)
	}
	query += ` ORDER BY rule`
	rows, err := q.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("load post-filing findings for %s/v%d: %w", ref, version, err)
	}
	defer rows.Close()
	findings := make([]PostFilingFindingView, 0)
	for rows.Next() {
		var finding PostFilingFindingView
		if err := rows.Scan(&finding.Rule, &finding.Reason, &finding.Visibility,
			&finding.Detail); err != nil {
			return nil, fmt.Errorf("scan post-filing finding for %s/v%d: %w", ref, version, err)
		}
		findings = append(findings, finding)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate post-filing findings for %s/v%d: %w", ref, version, err)
	}
	if len(findings) == 0 {
		return nil, nil
	}
	return findings, nil
}

func readsAsOfficer(actor auth.Principal, record returnRecord,
	pack *countrypack.Pack,
) bool {
	if !actor.HasAnyRole(obligationStaffRoles...) {
		return false
	}
	return StaffScopeAllows(actor, Assignment{
		Office: record.office, Segment: record.segment,
	}, pack)
}
