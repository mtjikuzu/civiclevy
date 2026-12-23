package migration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	targetKindLead  = "operator-lead"
	actionLead      = "operator_lead_recorded"
	purposeDiscover = "operator_discovery"

	defaultOperatorSource = "vendor"
	fieldIdentity         = "identity"
)

// Row statuses reported by operator discovery screening.
const (
	StatusMatched  = "matched"
	StatusLead     = "lead"
	StatusScreened = "screened"
)

// OperatorScreenResult is the outcome of screening a synthetic vendor or
// importer batch against the active register.
type OperatorScreenResult struct {
	Batch       string              `json:"batch"`
	CheckedAt   time.Time           `json:"checked_at"`
	Threshold   string              `json:"threshold"`
	Total       int                 `json:"total"`
	Matched     int                 `json:"matched"`
	Quarantined int                 `json:"quarantined"`
	Screened    int                 `json:"screened"`
	Rows        []OperatorScreenRow `json:"rows"`
	Leads       []OperatorLead      `json:"leads"`
}

// OperatorScreenRow is one row outcome in an operator screening run.
type OperatorScreenRow struct {
	Row                 int             `json:"row"`
	Status              string          `json:"status"`
	Materiality         *domain.Decimal `json:"materiality,omitempty"`
	LeadReference       string          `json:"lead_reference,omitempty"`
	QuarantineReference string          `json:"quarantine_reference,omitempty"`
	DraftReference      string          `json:"draft_reference,omitempty"`
}

// OperatorLead is one ranked unmatched registration lead.
type OperatorLead struct {
	Reference      string         `json:"reference"`
	Batch          string         `json:"batch"`
	Row            int            `json:"row"`
	Source         string         `json:"source"`
	Identity       string         `json:"identity"`
	Kind           string         `json:"kind"`
	Issuer         string         `json:"issuer"`
	DocumentKind   string         `json:"document_kind"`
	DocumentNumber string         `json:"document_number"`
	OfficialName   string         `json:"official_name,omitempty"`
	Materiality    domain.Decimal `json:"materiality"`
}

// ScreenOperators screens a synthetic vendor and importer batch against the
// persisted register. Rows matching a registered operator are reported as
// matched; rows with invalid migrated identity evidence are routed to an
// idempotent quarantine record; unmatched valid rows at or above threshold
// become leads ranked by materiality descending with identity as tie breaker.
func (s *Service) ScreenOperators(ctx context.Context, actor auth.Principal, requestID, batchReference,
	threshold string, rows []RowInput,
) (OperatorScreenResult, error) {
	return s.screenOperators(ctx, actor, requestID, batchReference, rows, func() (int64, error) {
		minor, err := s.pack.MoneyMinor(strings.TrimSpace(threshold))
		if err != nil {
			return 0, fmt.Errorf("%w: parse operator materiality threshold: %w", domain.ErrInvalid, err)
		}
		return minor, nil
	})
}

// ScreenOperatorsMinor is ScreenOperators with the threshold supplied in minor
// currency units.
func (s *Service) ScreenOperatorsMinor(ctx context.Context, actor auth.Principal, requestID, batchReference string,
	thresholdMinor int64, rows []RowInput,
) (OperatorScreenResult, error) {
	return s.screenOperators(ctx, actor, requestID, batchReference, rows, func() (int64, error) {
		return thresholdMinor, nil
	})
}

// screenOperators authorizes the actor before reading the threshold, so a
// refused caller is audited and told forbidden whatever else it sent.
func (s *Service) screenOperators(ctx context.Context, actor auth.Principal, requestID, batchReference string,
	rows []RowInput, threshold func() (int64, error),
) (OperatorScreenResult, error) {
	var out OperatorScreenResult
	var outcomeErr error
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if authErr := s.authorize(actor); authErr != nil {
			if auditErr := s.recordRefusalFor(ctx, tx, actor, requestID, targetKindScreening, purposeDiscover, "forbidden"); auditErr != nil {
				return auditErr
			}
			outcomeErr = authErr
			return nil
		}
		thresholdMinor, thresholdErr := threshold()
		if refused := refusedBy(thresholdErr); refused != nil {
			outcomeErr = refused.cause
			return nil
		}
		result, screenErr := s.screenOperatorsTx(ctx, tx, actor, requestID, batchReference, thresholdMinor, rows)
		if screenErr != nil {
			return screenErr
		}
		if auditErr := s.audit.RecordRead(ctx, tx, audit.Event{
			Actor:       actor.ID,
			Office:      refusalOffice(actor),
			Channel:     channelForActor(actor),
			Purpose:     purposeDiscover,
			Correlation: requestID,
			Target:      targetKindScreening,
			TargetKind:  targetKindScreening,
			Reason:      purposeDiscover,
		}); auditErr != nil {
			return auditErr
		}
		out = result
		return nil
	})
	if err != nil {
		return OperatorScreenResult{}, err
	}
	if outcomeErr != nil {
		return OperatorScreenResult{}, outcomeErr
	}
	return out, nil
}

// operatorCandidate tracks one unmatched valid row while identities are
// grouped and their best materiality is selected.
type operatorCandidate struct {
	row        batchRow
	source     string
	key        duplicate.Key
	identity   string
	materialty int64
	decimal    domain.Decimal
}

func (s *Service) screenOperatorsTx(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, batchReference string, thresholdMinor int64, rows []RowInput,
) (OperatorScreenResult, error) {
	if strings.TrimSpace(batchReference) == "" {
		batchReference = "operator-batch"
	}
	batchRows := make([]batchRow, 0, len(rows))
	for i, input := range rows {
		batchRows = append(batchRows, batchRow{Row: i + 1, RowInput: input})
	}
	result := OperatorScreenResult{
		Batch:     batchReference,
		CheckedAt: s.clock.Now().UTC(),
		Threshold: s.formatMinor(thresholdMinor),
		Total:     len(batchRows),
		Rows:      make([]OperatorScreenRow, 0, len(batchRows)),
		Leads:     []OperatorLead{},
	}
	screen := &operatorScreen{
		tx: tx, actor: actor, requestID: requestID, batchReference: batchReference,
		result: &result, thresholdMinor: thresholdMinor,
		groups: map[string][]operatorCandidate{}, order: []string{},
	}
	if err := s.screenOperatorRows(ctx, screen, batchRows); err != nil {
		return OperatorScreenResult{}, err
	}
	return result, nil
}

type operatorScreen struct {
	tx             pgx.Tx
	actor          auth.Principal
	requestID      string
	batchReference string
	result         *OperatorScreenResult
	thresholdMinor int64
	groups         map[string][]operatorCandidate
	order          []string
}

func (s *Service) screenOperatorRows(ctx context.Context, sc *operatorScreen, batchRows []batchRow) error {
	for _, row := range batchRows {
		outcome, err := s.screenOperatorRow(ctx, sc, row)
		if err != nil {
			return err
		}
		sc.result.Rows = append(sc.result.Rows, outcome)
	}
	leads := buildOperatorLeads(sc.batchReference, sc.groups, sc.order, sc.thresholdMinor)
	s.sortOperatorLeads(leads)
	if err := s.persistOperatorLeads(ctx, sc.tx, sc.actor, sc.requestID, leads); err != nil {
		return err
	}
	s.assignOperatorLeads(sc.result, leads, sc.thresholdMinor)
	return nil
}

func (s *Service) sortOperatorLeads(leads []OperatorLead) {
	sort.SliceStable(leads, func(i, j int) bool {
		left, errLeft := s.pack.MoneyMinor(leads[i].Materiality.String())
		right, errRight := s.pack.MoneyMinor(leads[j].Materiality.String())
		if errLeft == nil && errRight == nil && left != right {
			return left > right
		}
		return leads[i].Identity < leads[j].Identity
	})
}

func (s *Service) assignOperatorLeads(result *OperatorScreenResult, leads []OperatorLead, thresholdMinor int64) {
	leadsByRef := make(map[string]OperatorLead, len(leads))
	for _, lead := range leads {
		leadsByRef[lead.Reference] = lead
	}
	result.Leads = leads
	for i := range result.Rows {
		row := &result.Rows[i]
		if row.LeadReference == "" {
			continue
		}
		lead, ok := leadsByRef[row.LeadReference]
		ownMinor, parseErr := s.pack.MoneyMinor(row.Materiality.String())
		if !ok || parseErr != nil || ownMinor < thresholdMinor {
			row.Status = StatusScreened
			row.LeadReference = ""
			result.Screened++
			continue
		}
		row.Materiality = decimalPointer(lead.Materiality.String())
	}
}

func (s *Service) screenOperatorRow(ctx context.Context, sc *operatorScreen, row batchRow) (OperatorScreenRow, error) {
	issues := operatorIdentityIssues(row.RowInput, s.pack)
	if len(issues) > 0 {
		return s.quarantineScreenRow(ctx, sc, row, issues)
	}
	key, full, err := duplicate.NormalizeKey(subjectFromRow(row.RowInput), s.pack)
	if err != nil || !full {
		issues = append(issues, PreviewIssue{Field: FieldDocumentNumber, Reason: ReasonInvalidIdentifier,
			Detail: "identifier does not satisfy the configured format and issuers"})
		return s.quarantineScreenRow(ctx, sc, row, issues)
	}
	matched, err := operatorRegistered(ctx, sc.tx, derefTrim(row.TIN), key)
	if err != nil {
		return OperatorScreenRow{}, err
	}
	if matched {
		sc.result.Matched++
		return OperatorScreenRow{Row: row.Row, Status: StatusMatched}, nil
	}
	materiality, minor, err := s.parseOperatorWorth(row.RowInput)
	if err != nil {
		return OperatorScreenRow{}, fmt.Errorf("screen operator row %d worth: %w", row.Row, err)
	}
	identity := identityKeyString(key)
	source := derefTrim(row.Source)
	if source == "" {
		source = s.defaultOperatorSource()
	}
	candidate := operatorCandidate{
		row: row, source: source, key: key, identity: identity,
		materialty: minor, decimal: materiality,
	}
	if _, seen := sc.groups[identity]; !seen {
		sc.order = append(sc.order, identity)
	}
	sc.groups[identity] = append(sc.groups[identity], candidate)
	ref := leadReference(sc.batchReference, identity)
	return OperatorScreenRow{
		Row: row.Row, Status: StatusLead, Materiality: &materiality, LeadReference: ref,
	}, nil
}

func (s *Service) quarantineScreenRow(ctx context.Context, sc *operatorScreen, row batchRow, issues []PreviewIssue) (OperatorScreenRow, error) {
	record, err := s.ensureOperatorQuarantine(ctx, sc.tx, sc.actor, sc.requestID, sc.batchReference, row, issues)
	if err != nil {
		return OperatorScreenRow{}, err
	}
	sc.result.Quarantined++
	return OperatorScreenRow{
		Row: row.Row, Status: StatusQuarantined,
		QuarantineReference: record.Reference, DraftReference: record.DraftReference,
	}, nil
}

func (s *Service) ensureOperatorQuarantine(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID, batchReference string, row batchRow, issues []PreviewIssue,
) (QuarantineRecord, error) {
	reference := quarantineReference(batchReference, row)
	existing, found, err := loadQuarantineRecordForUpdate(ctx, tx, reference)
	if err != nil {
		return QuarantineRecord{}, err
	}
	if found {
		return existing, nil
	}
	return s.persistQuarantineRow(ctx, tx, actor, quarantineInput{
		requestID: requestID, reference: reference, source: batchReference, sourceRow: row.Row, row: row, issues: issues,
	})
}

func operatorIdentityIssues(input RowInput, pack *countrypack.Pack) []PreviewIssue {
	var issues []PreviewIssue
	if _, tinOK := validateRowTIN(input, pack, &issues); !tinOK {
		return issues
	}
	if _, keyOK := validateRowKey(input, pack, &issues); !keyOK {
		return issues
	}
	return issues
}

func operatorRegistered(ctx context.Context, db store.DBTX, tin string, key duplicate.Key) (bool, error) {
	status, err := store.TINStatus(ctx, db, tin)
	if err != nil || status != "" {
		return status != "", err
	}
	return identityRegistered(ctx, db, key)
}

func (s *Service) parseOperatorWorth(input RowInput) (domain.Decimal, int64, error) {
	value := strings.TrimSpace(derefTrim(input.Worth))
	if value == "" {
		return domain.Decimal{}, 0, domain.ErrInvalid
	}
	frac := 2
	if s.pack != nil {
		frac = s.pack.FractionalDigits
	}
	decimal, err := domain.ParseDecimal(value, frac)
	if err != nil {
		return domain.Decimal{}, 0, fmt.Errorf("%w: %w", domain.ErrInvalid, err)
	}
	minor, err := s.pack.MoneyMinor(value)
	if err != nil {
		return domain.Decimal{}, 0, fmt.Errorf("%w: %w", domain.ErrInvalid, err)
	}
	return decimal, minor, nil
}

func buildOperatorLeads(batchReference string, groups map[string][]operatorCandidate,
	order []string, thresholdMinor int64,
) []OperatorLead {
	leads := make([]OperatorLead, 0, len(order))
	for _, identity := range order {
		candidates := groups[identity]
		best := candidates[0]
		for _, candidate := range candidates[1:] {
			if candidateWins(candidate, best) {
				best = candidate
			}
		}
		if best.materialty < thresholdMinor {
			continue
		}
		leads = append(leads, OperatorLead{
			Reference:      leadReference(batchReference, identity),
			Batch:          batchReference,
			Row:            best.row.Row,
			Source:         best.source,
			Identity:       identity,
			Kind:           best.key.Kind,
			Issuer:         best.key.Issuer,
			DocumentKind:   best.key.DocumentKind,
			DocumentNumber: best.key.Number,
			OfficialName:   derefTrim(best.row.OfficialName),
			Materiality:    best.decimal,
		})
	}
	return leads
}

func candidateWins(candidate, current operatorCandidate) bool {
	if candidate.materialty != current.materialty {
		return candidate.materialty > current.materialty
	}
	return candidate.row.Row < current.row.Row
}

func (s *Service) persistOperatorLeads(ctx context.Context, tx pgx.Tx, actor auth.Principal,
	requestID string, leads []OperatorLead,
) error {
	office := s.officeFor(actor)
	for _, lead := range leads {
		recorded, err := leadRecorded(ctx, tx, lead.Reference)
		if err != nil {
			return err
		}
		if recorded {
			continue
		}
		if err := s.audit.WriteHistory(ctx, tx, audit.HistoryRecord{
			Target: lead.Reference, TargetKind: targetKindLead, TargetRevision: 1,
			Action: actionLead, Actor: actor.ID, Office: office, Outcome: outcomeSuccess,
			NextState: StatusLead, ChangedFields: []string{"batch", fieldIdentity, "materiality"},
			Reason: "materiality_meets_threshold", Purpose: purposeDiscover,
			Channel: channelForActor(actor), CorrelationReference: requestID,
			Metadata: map[string]any{
				"batch": lead.Batch, fieldIdentity: lead.Identity,
				"materiality": lead.Materiality.String(), "row": lead.Row, "source": lead.Source,
			},
		}); err != nil {
			return err
		}
	}
	return nil
}

func leadRecorded(ctx context.Context, db store.DBTX, reference string) (bool, error) {
	var exists bool
	if err := db.QueryRow(ctx,
		`SELECT EXISTS (SELECT 1 FROM history_record WHERE target = $1 AND action = $2)`,
		reference, actionLead,
	).Scan(&exists); err != nil {
		return false, fmt.Errorf("check recorded operator lead: %w", err)
	}
	return exists, nil
}

func (s *Service) formatMinor(minor int64) string {
	if s.pack == nil {
		return strconv.FormatInt(minor, 10)
	}
	digits := s.pack.FractionalDigits
	if digits <= 0 {
		return strconv.FormatInt(minor, 10)
	}
	divisor := int64(1)
	for i := 0; i < digits; i++ {
		divisor *= 10
	}
	whole := minor / divisor
	frac := minor % divisor
	return fmt.Sprintf("%d.%0*d", whole, digits, frac)
}

func identityKeyString(key duplicate.Key) string {
	return key.Kind + "|" + key.Issuer + "|" + key.DocumentKind + "|" + key.Number
}

func (s *Service) defaultOperatorSource() string {
	if s.pack != nil && s.pack.Discovery.DefaultSource != "" {
		return s.pack.Discovery.DefaultSource
	}
	return defaultOperatorSource
}

func leadReference(_, identity string) string {
	return "lead-" + shortHash(identity)
}

func quarantineReference(batchReference string, row batchRow) string {
	payload := strings.Join([]string{
		batchReference, derefTrim(row.TIN), derefTrim(row.Kind),
		derefTrim(row.Issuer), derefTrim(row.DocumentKind), derefTrim(row.DocumentNumber),
		derefTrim(row.OfficialName),
	}, "|")
	return "quarantine-" + shortHash(payload)
}

func shortHash(payload string) string {
	sum := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(sum[:8])
}

func decimalPointer(value string) *domain.Decimal {
	var frac int
	if _, after, found := strings.Cut(value, "."); found {
		frac = len(after)
	}
	if frac > 9 {
		frac = 9
	}
	parsed, err := domain.ParseDecimal(value, frac)
	if err != nil {
		return nil
	}
	return &parsed
}

// screenOperatorBatch serves the operator screening route.
func (s *Service) screenOperatorBatch(ctx context.Context, actor auth.Principal, requestID string,
	in OperatorScreenRequest,
) (OperatorScreenResult, error) {
	return s.ScreenOperators(ctx, actor, requestID, in.Batch, in.Threshold, in.Rows)
}

// refusedBy reports a request error as an outcome returned after the
// transaction commits, or nil when there is none.
func refusedBy(err error) *txOutcome {
	if err == nil {
		return nil
	}
	return &txOutcome{cause: err}
}
