package audit

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Canonical target kinds used for timeline filters and access evidence.
const (
	TargetKindApplication      = "registration-application"
	TargetKindParty            = "party"
	TargetKindTaxpayer         = "taxpayer"
	TargetKindTypeRegistration = "type-registration"
	TargetKindTradingPass      = "trading-pass"
	TargetKindIdentity         = "identity"
	TargetKindExchange         = "exchange"
	TargetKindOther            = "other"

	TimelineAccessTargetKind = "audit-timeline"
	ProgressAccessTargetKind = "applicant-progress"

	// DefaultTimelineLimit is used when a timeline request omits limit.
	DefaultTimelineLimit = 50
	// MaxTimelineLimit is the largest page a timeline request may return.
	MaxTimelineLimit = 200

	unassignedOffice = "unassigned"
)

// TimelineFilter selects business changes for an auditor timeline page.
// From is inclusive and To is exclusive. A zero Limit uses the default.
type TimelineFilter struct {
	TargetType string
	Target     string
	Actor      string
	From       *time.Time
	To         *time.Time
	Limit      int
	Cursor     string
}

// TimelineEntry is one business change in the auditor timeline. Access and
// refusal evidence is excluded so reads never join the change trail.
type TimelineEntry struct {
	ID                   int64     `json:"-"`
	Target               string    `json:"target"`
	TargetType           string    `json:"target_type"`
	Version              int       `json:"version"`
	Action               string    `json:"action"`
	Actor                string    `json:"actor"`
	Office               string    `json:"office"`
	RecordedAt           time.Time `json:"recorded_at"`
	Outcome              string    `json:"outcome"`
	PreviousState        string    `json:"previous_state,omitempty"`
	NextState            string    `json:"next_state,omitempty"`
	ChangedFields        []string  `json:"changed_fields"`
	Reason               string    `json:"reason,omitempty"`
	Purpose              string    `json:"purpose,omitempty"`
	Channel              string    `json:"channel"`
	CorrelationReference string    `json:"correlation_reference"`
}

// TimelinePage is one keyset-paginated page of business changes.
type TimelinePage struct {
	Entries    []TimelineEntry `json:"entries"`
	NextCursor string          `json:"next_cursor,omitempty"`
	HasMore    bool            `json:"has_more"`
}

// ProgressEntry is the applicant-safe projection of one business change. It
// carries no actor, office, correlation, access evidence or internal detail.
type ProgressEntry struct {
	Version       int       `json:"version"`
	Action        string    `json:"action"`
	PreviousState string    `json:"previous_state,omitempty"`
	NextState     string    `json:"next_state,omitempty"`
	RecordedAt    time.Time `json:"recorded_at"`
}

// ProgressView is the applicant-safe progress contract for one target.
type ProgressView struct {
	Target     string          `json:"target"`
	TargetType string          `json:"target_type"`
	Progress   []ProgressEntry `json:"progress"`
}

type timelineCursor struct {
	At time.Time `json:"t"`
	ID int64     `json:"i"`
}

type targetInfo struct {
	Office string
	Owner  string
}

// TimelineService reads the audit trail and applicant-safe progress through
// R13a's append-only writer. It exposes no mutation of trail records.
type TimelineService struct {
	store         *store.Store
	writer        *Writer
	clock         clock.Clock
	queryTimeline func(context.Context, store.DBTX, TimelineFilter, string, *timelineCursor) ([]TimelineEntry, error)
	queryProgress func(context.Context, store.DBTX, string, string) ([]ProgressEntry, error)
	resolveTarget func(context.Context, store.DBTX, string, string) (targetInfo, bool, error)
	recordRead    func(context.Context, store.DBTX, Event) error
	recordDenied  func(context.Context, store.DBTX, Event) error
}

// NewTimelineService builds the timeline reader over st, reusing writer for
// access evidence and c for recorded instants.
func NewTimelineService(st *store.Store, writer *Writer, c clock.Clock) *TimelineService {
	if writer == nil {
		writer = NewWriter(c)
	}
	return &TimelineService{
		store:         st,
		writer:        writer,
		clock:         c,
		queryTimeline: queryTimelineRows,
		queryProgress: queryProgressRows,
		resolveTarget: resolveTargetInfo,
		recordRead:    writer.RecordRead,
		recordDenied:  writer.RecordReadDenied,
	}
}

// Timeline returns a stable, filtered page of business changes for a scoped
// auditor and appends exactly one access event for the read.
func (s *TimelineService) Timeline(ctx context.Context, actor auth.Principal, requestID string, filter TimelineFilter) (TimelinePage, error) {
	filter, cursor, err := normalizeTimelineFilter(filter)
	if err != nil {
		return TimelinePage{}, err
	}
	if err := s.authorizeTimeline(ctx, actor, requestID, filter); err != nil {
		return TimelinePage{}, err
	}
	var out TimelinePage
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		entries, err := s.queryTimeline(ctx, tx, filter, string(actor.Office), cursor)
		if err != nil {
			return err
		}
		hasMore := len(entries) > filter.Limit
		if hasMore {
			entries = entries[:filter.Limit]
		}
		if err := s.recordTimelineRead(ctx, tx, actor, requestID, filter); err != nil {
			return err
		}
		out = TimelinePage{Entries: entries, HasMore: hasMore}
		if hasMore && len(entries) > 0 {
			last := entries[len(entries)-1]
			out.NextCursor = encodeTimelineCursor(last.RecordedAt, last.ID)
		}
		return nil
	})
	if err != nil {
		return TimelinePage{}, err
	}
	return out, nil
}

// Progress returns the applicant-safe change projection for one target. It
// omits actor/office internals and never returns access evidence.
func (s *TimelineService) Progress(ctx context.Context, actor auth.Principal, requestID, targetType, target string) (ProgressView, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return ProgressView{}, domain.NewError(domain.CodeInvalid, "target is required")
	}
	if targetType == "" {
		targetType = classifyTarget(target)
	}
	info, found, err := s.resolveTarget(ctx, s.store, targetType, target)
	if err != nil {
		return ProgressView{}, err
	}
	if !found {
		if err := s.recordProgressDenied(ctx, actor, requestID, targetType, "not_found"); err != nil {
			return ProgressView{}, err
		}
		return ProgressView{}, domain.ErrNotFound
	}
	if err := authorizeProgress(actor, info); err != nil {
		if err := s.recordProgressDenied(ctx, actor, requestID, targetType, denialReason(err)); err != nil {
			return ProgressView{}, err
		}
		return ProgressView{}, err
	}
	var out ProgressView
	err = s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		entries, err := s.queryProgress(ctx, tx, targetType, target)
		if err != nil {
			return err
		}
		if err := s.recordProgressRead(ctx, tx, actor, requestID, targetType, target); err != nil {
			return err
		}
		out = ProgressView{Target: target, TargetType: targetType, Progress: entries}
		return nil
	})
	if err != nil {
		return ProgressView{}, err
	}
	return out, nil
}

func (s *TimelineService) authorizeTimeline(ctx context.Context, actor auth.Principal, requestID string, filter TimelineFilter) error {
	if !validAuditor(actor) {
		if err := s.recordTimelineDenied(ctx, actor, requestID, filter, "forbidden"); err != nil {
			return err
		}
		return domain.ErrForbidden
	}
	if filter.Target == "" {
		return nil
	}
	targetType := filter.TargetType
	if targetType == "" {
		targetType = classifyTarget(filter.Target)
	}
	info, found, err := s.resolveTarget(ctx, s.store, targetType, filter.Target)
	if err != nil {
		return err
	}
	if found && info.Office != string(actor.Office) {
		if err := s.recordTimelineDenied(ctx, actor, requestID, filter, "forbidden"); err != nil {
			return err
		}
		return domain.ErrForbidden
	}
	return nil
}

func validAuditor(actor auth.Principal) bool {
	return actor.ID != "" &&
		actor.HasRole(auth.RoleAuditor) &&
		actor.Office != "" &&
		actor.OfficeScoped(actor.Office)
}

func authorizeProgress(actor auth.Principal, info targetInfo) error {
	if actor.ID == "" {
		return domain.ErrForbidden
	}
	if info.Owner != "" && actor.ID == domain.PrincipalID(info.Owner) {
		return nil
	}
	if actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor) {
		if actor.Office != "" && string(actor.Office) == info.Office && actor.OfficeScoped(actor.Office) {
			return nil
		}
		return domain.ErrNotFound
	}
	if actor.HasRole(auth.RoleApplicant) {
		return domain.ErrNotFound
	}
	return domain.ErrForbidden
}

func denialReason(err error) string {
	if errors.Is(err, domain.ErrNotFound) {
		return "not_found"
	}
	return "forbidden"
}

func (s *TimelineService) recordTimelineRead(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID string, filter TimelineFilter) error {
	target := filter.Target
	if target == "" {
		target = TimelineAccessTargetKind
	}
	return s.recordRead(ctx, tx, Event{
		Actor:       actor.ID,
		Office:      officeOf(actor),
		Channel:     channelForActor(actor),
		Purpose:     PurposeReadTimeline,
		Correlation: requestID,
		Target:      target,
		TargetKind:  TimelineAccessTargetKind,
		Reason:      "timeline_read",
		Scope:       timelineScope(filter),
	})
}

func (s *TimelineService) recordTimelineDenied(ctx context.Context, actor auth.Principal, requestID string, filter TimelineFilter, reason string) error {
	return s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.recordDenied(ctx, tx, Event{
			Actor:       actor.ID,
			Office:      officeOf(actor),
			Channel:     channelForActor(actor),
			Purpose:     PurposeReadTimeline,
			Correlation: requestID,
			Target:      TimelineAccessTargetKind,
			TargetKind:  TimelineAccessTargetKind,
			Reason:      reason,
			Scope:       timelineDeniedScope(filter),
		})
	})
}

func (s *TimelineService) recordProgressRead(ctx context.Context, tx pgx.Tx, actor auth.Principal, requestID, targetType, target string) error {
	return s.recordRead(ctx, tx, Event{
		Actor:       actor.ID,
		Office:      officeOf(actor),
		Channel:     channelForActor(actor),
		Purpose:     PurposeReadProgress,
		Correlation: requestID,
		Target:      target,
		TargetKind:  ProgressAccessTargetKind,
		Reason:      "progress_read",
		Scope:       progressScope(targetType, target),
	})
}

func (s *TimelineService) recordProgressDenied(ctx context.Context, actor auth.Principal, requestID, targetType, reason string) error {
	return s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return s.recordDenied(ctx, tx, Event{
			Actor:       actor.ID,
			Office:      officeOf(actor),
			Channel:     channelForActor(actor),
			Purpose:     PurposeReadProgress,
			Correlation: requestID,
			Target:      targetType,
			TargetKind:  targetType,
			Reason:      reason,
			Scope:       progressDeniedScope(targetType),
		})
	})
}

func officeOf(actor auth.Principal) string {
	if actor.Office != "" {
		return string(actor.Office)
	}
	return unassignedOffice
}

func channelForActor(actor auth.Principal) string {
	switch {
	case actor.ID == "":
		return ChannelNone
	case actor.HasRole(auth.RoleService):
		return ChannelService
	case actor.HasAnyRole(auth.RoleMaker, auth.RoleChecker, auth.RoleAuditor):
		return ChannelStaff
	case actor.HasRole(auth.RoleApplicant):
		return ChannelSelfService
	default:
		return ChannelService
	}
}

func normalizeTimelineFilter(f TimelineFilter) (TimelineFilter, *timelineCursor, error) {
	if f.Limit == 0 {
		f.Limit = DefaultTimelineLimit
	}
	if f.Limit < 0 {
		return TimelineFilter{}, nil, domain.NewError(domain.CodeInvalid, "invalid limit")
	}
	if f.Limit > MaxTimelineLimit {
		f.Limit = MaxTimelineLimit
	}
	cursor, err := decodeTimelineCursor(f.Cursor)
	if err != nil {
		return TimelineFilter{}, nil, err
	}
	return f, cursor, nil
}

func encodeTimelineCursor(at time.Time, id int64) string {
	data, err := json.Marshal(timelineCursor{At: at.UTC(), ID: id})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(data)
}

func decodeTimelineCursor(raw string) (*timelineCursor, error) {
	if raw == "" {
		return nil, nil
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return nil, domain.NewError(domain.CodeInvalid, "invalid cursor")
	}
	var cursor timelineCursor
	if err := json.Unmarshal(data, &cursor); err != nil || cursor.At.IsZero() || cursor.ID < 1 {
		return nil, domain.NewError(domain.CodeInvalid, "invalid cursor")
	}
	return &cursor, nil
}

func timelineScope(f TimelineFilter) string {
	values := url.Values{}
	if f.TargetType != "" {
		values.Set("target_type", f.TargetType)
	}
	if f.Target != "" {
		values.Set("target", f.Target)
	}
	if f.Actor != "" {
		values.Set("actor", f.Actor)
	}
	if f.From != nil {
		values.Set("from", f.From.UTC().Format(time.RFC3339Nano))
	}
	if f.To != nil {
		values.Set("to", f.To.UTC().Format(time.RFC3339Nano))
	}
	values.Set("limit", strconv.Itoa(f.Limit))
	if f.Cursor != "" {
		values.Set("cursor", f.Cursor)
	}
	return values.Encode()
}

func timelineDeniedScope(f TimelineFilter) string {
	values := url.Values{}
	if f.TargetType != "" {
		values.Set("target_type", f.TargetType)
	}
	if f.Actor != "" {
		values.Set("actor", f.Actor)
	}
	if f.From != nil {
		values.Set("from", f.From.UTC().Format(time.RFC3339Nano))
	}
	if f.To != nil {
		values.Set("to", f.To.UTC().Format(time.RFC3339Nano))
	}
	values.Set("limit", strconv.Itoa(f.Limit))
	return values.Encode()
}

func progressScope(targetType, target string) string {
	values := url.Values{}
	values.Set("target_type", targetType)
	values.Set("target", target)
	return values.Encode()
}

func progressDeniedScope(targetType string) string {
	values := url.Values{}
	values.Set("target_type", targetType)
	return values.Encode()
}

const targetTypeExpr = `CASE
    WHEN target_kind <> '' THEN target_kind
    WHEN target LIKE 'draft-%' THEN 'registration-application'
    WHEN target LIKE 'party-%' THEN 'party'
    WHEN target LIKE 'taxpayerstat-%' THEN 'taxpayer-status'
    WHEN target LIKE 'taxpayer-%' THEN 'taxpayer'
    WHEN target LIKE 'typereg-%' THEN 'type-registration'
    WHEN target LIKE 'identity-%' THEN 'identity'
    WHEN target LIKE 'exchange:%' THEN 'exchange'
    WHEN target LIKE 'TEMP%' THEN 'trading-pass'
    ELSE 'other'
END`

func classifyTarget(target string) string {
	switch {
	case strings.HasPrefix(target, "draft-"):
		return TargetKindApplication
	case strings.HasPrefix(target, "party-"):
		return TargetKindParty
	case strings.HasPrefix(target, "taxpayerstat-"):
		return "taxpayer-status"
	case strings.HasPrefix(target, "taxpayer-"):
		return TargetKindTaxpayer
	case strings.HasPrefix(target, "typereg-"):
		return TargetKindTypeRegistration
	case strings.HasPrefix(target, "identity-"):
		return TargetKindIdentity
	case strings.HasPrefix(target, "exchange:"):
		return TargetKindExchange
	case strings.HasPrefix(target, "TEMP"):
		return TargetKindTradingPass
	default:
		return TargetKindOther
	}
}

func queryTimelineRows(ctx context.Context, db store.DBTX, filter TimelineFilter, office string, cursor *timelineCursor) ([]TimelineEntry, error) {
	query := `SELECT id, target, target_type, target_revision, action, actor, office, recorded_at,
	                 outcome, previous_state, next_state, changed_fields, reason, purpose,
	                 channel, correlation_reference
	          FROM (
	              SELECT id, target, COALESCE(target_revision, 0) AS target_revision, action,
	                     actor, office, recorded_at, outcome, previous_state, next_state,
	                     changed_fields, reason, purpose, channel, correlation_reference,
	                     ` + targetTypeExpr + ` AS target_type
	              FROM history_record
	              WHERE action NOT IN ('protected_read', 'refusal') AND office = $1
	          ) h
	          WHERE true`
	args := []any{office}
	query, args = appendTimelineFilters(query, args, filter)
	if cursor != nil {
		query += fmt.Sprintf(" AND (h.recorded_at, h.id) > ($%d, $%d)", len(args)+1, len(args)+2)
		args = append(args, cursor.At, cursor.ID)
	}
	query += fmt.Sprintf(" ORDER BY h.recorded_at ASC, h.id ASC LIMIT $%d", len(args)+1)
	args = append(args, filter.Limit+1)

	rows, err := db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query audit timeline: %w", err)
	}
	defer rows.Close()

	entries := make([]TimelineEntry, 0)
	for rows.Next() {
		var e TimelineEntry
		if err := rows.Scan(
			&e.ID, &e.Target, &e.TargetType, &e.Version, &e.Action, &e.Actor, &e.Office,
			&e.RecordedAt, &e.Outcome, &e.PreviousState, &e.NextState, &e.ChangedFields,
			&e.Reason, &e.Purpose, &e.Channel, &e.CorrelationReference,
		); err != nil {
			return nil, fmt.Errorf("scan audit timeline: %w", err)
		}
		if e.ChangedFields == nil {
			e.ChangedFields = []string{}
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate audit timeline: %w", err)
	}
	return entries, nil
}

func appendTimelineFilters(query string, args []any, filter TimelineFilter) (string, []any) {
	if filter.TargetType != "" {
		args = append(args, filter.TargetType)
		query += fmt.Sprintf(" AND h.target_type = $%d", len(args))
	}
	if filter.Target != "" {
		args = append(args, filter.Target)
		query += fmt.Sprintf(" AND h.target = $%d", len(args))
	}
	if filter.Actor != "" {
		args = append(args, filter.Actor)
		query += fmt.Sprintf(" AND h.actor = $%d", len(args))
	}
	if filter.From != nil {
		args = append(args, *filter.From)
		query += fmt.Sprintf(" AND h.recorded_at >= $%d", len(args))
	}
	if filter.To != nil {
		args = append(args, *filter.To)
		query += fmt.Sprintf(" AND h.recorded_at < $%d", len(args))
	}
	return query, args
}

func queryProgressRows(ctx context.Context, db store.DBTX, targetType, target string) ([]ProgressEntry, error) {
	query := `SELECT version, action, previous_state, next_state, recorded_at
	          FROM (
	              SELECT id, COALESCE(target_revision, 0) AS version, action, previous_state,
	                     next_state, recorded_at,
	                     ` + targetTypeExpr + ` AS target_type
	              FROM history_record
	              WHERE target = $1 AND action NOT IN ('protected_read', 'refusal')
	          ) h
	          WHERE h.target_type = $2
	          ORDER BY h.recorded_at ASC, h.id ASC`
	rows, err := db.Query(ctx, query, target, targetType)
	if err != nil {
		return nil, fmt.Errorf("query applicant progress: %w", err)
	}
	defer rows.Close()

	entries := make([]ProgressEntry, 0)
	for rows.Next() {
		var e ProgressEntry
		if err := rows.Scan(&e.Version, &e.Action, &e.PreviousState, &e.NextState, &e.RecordedAt); err != nil {
			return nil, fmt.Errorf("scan applicant progress: %w", err)
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate applicant progress: %w", err)
	}
	return entries, nil
}

func resolveTargetInfo(ctx context.Context, db store.DBTX, targetType, target string) (targetInfo, bool, error) {
	var query string
	switch targetType {
	case TargetKindApplication:
		query = `SELECT owner, office FROM party_application WHERE reference = $1`
	case TargetKindParty:
		query = `SELECT owner, office FROM party WHERE reference = $1`
	case TargetKindTaxpayer:
		query = `SELECT p.owner, p.office FROM taxpayer t
		         JOIN party p ON p.reference = t.party WHERE t.reference = $1`
	case TargetKindTypeRegistration:
		query = `SELECT p.owner, p.office FROM type_registration r
		         JOIN taxpayer t ON t.reference = r.taxpayer
		         JOIN party p ON p.reference = t.party WHERE r.reference = $1`
	case TargetKindTradingPass:
		query = `SELECT p.owner, p.office FROM trading_pass tp
		         JOIN party p ON p.reference = tp.party WHERE tp.identifier = $1`
	case TargetKindIdentity:
		query = `SELECT a.owner, a.office FROM identity_record i
		         JOIN party_application a ON a.reference = i.application WHERE i.reference = $1`
	case "taxpayer-status":
		query = `SELECT p.owner, p.office FROM taxpayer_status_request r
		         JOIN taxpayer t ON t.reference = r.taxpayer
		         JOIN party p ON p.reference = t.party WHERE r.reference = $1`
	default:
		return targetInfo{}, false, nil
	}
	var info targetInfo
	err := db.QueryRow(ctx, query, target).Scan(&info.Owner, &info.Office)
	if errors.Is(err, pgx.ErrNoRows) {
		return targetInfo{}, false, nil
	}
	if err != nil {
		return targetInfo{}, false, fmt.Errorf("resolve audit target: %w", err)
	}
	return info, true, nil
}
