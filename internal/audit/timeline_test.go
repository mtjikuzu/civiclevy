package audit

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func timelineBaseTime() time.Time {
	return time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
}

func auditorA() auth.Principal {
	return auth.Principal{
		ID:      domain.PrincipalID("principal-auditor-a"),
		Roles:   []auth.Role{auth.RoleAuditor},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
}

func applicantOwner() auth.Principal {
	return auth.Principal{
		ID:    domain.PrincipalID("principal-owner"),
		Roles: []auth.Role{auth.RoleApplicant},
	}
}

func makerA() auth.Principal {
	return auth.Principal{
		ID:      domain.PrincipalID("principal-maker-a"),
		Roles:   []auth.Role{auth.RoleMaker},
		Office:  auth.Office("A"),
		Offices: []auth.Office{"A"},
	}
}

func newTimelineStore(t *testing.T) *store.Store {
	t.Helper()
	return storetest.New(t)
}

func writeTimelineHistory(t *testing.T, s *store.Store, at time.Time, r HistoryRecord) {
	t.Helper()
	if r.Outcome == "" {
		r.Outcome = OutcomeSuccess
	}
	if r.Channel == "" {
		r.Channel = ChannelService
	}
	if r.Actor == "" {
		r.Actor = domain.PrincipalID("principal-service")
	}
	if r.Office == "" {
		r.Office = "A"
	}
	if err := NewWriter(clock.NewFixedClock(at)).WriteHistory(t.Context(), s, r); err != nil {
		t.Fatalf("WriteHistory(%s): %v", r.Action, err)
	}
}

func insertTimelineApplication(t *testing.T, s *store.Store, reference, owner, office string, at time.Time) {
	t.Helper()
	_, err := s.Exec(t.Context(),
		`INSERT INTO party_application
		 (reference, kind, purpose, state, owner, source, maker, office,
		  pack_version, revision, lineage, created_at, updated_at)
		 VALUES ($1, 'individual', 'full', 'draft', $2, 'self_service', 'principal-maker-a', $3,
		         'EXAMPLE-1', 1, $1, $4, $4)`,
		reference, owner, office, at)
	if err != nil {
		t.Fatalf("insert party_application %s: %v", reference, err)
	}
}

func timelinePage(t *testing.T, svc *TimelineService, filter TimelineFilter) TimelinePage {
	t.Helper()
	page, err := svc.Timeline(t.Context(), auditorA(), "req-timeline", filter)
	if err != nil {
		t.Fatalf("Timeline(%+v): %v", filter, err)
	}
	return page
}

func entryActions(entries []TimelineEntry) []string {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Action)
	}
	return out
}

func assertActions(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("actions = %v, want %v", got, want)
	}
}

func TestTimelinePaginationOrderingAndFilters(t *testing.T) {
	t.Parallel()
	base := timelineBaseTime()
	s := newTimelineStore(t)
	svc := NewTimelineService(s, NewWriter(clock.NewFixedClock(base)), clock.NewFixedClock(base))
	writeTimelinePageFixtures(t, s, base)
	assertTimelinePaging(t, svc, s, base)
	assertTimelineFilters(t, svc)
	assertTimelineEmptyFilters(t, svc, base)
}

func writeTimelinePageFixtures(t *testing.T, s *store.Store, base time.Time) {
	t.Helper()
	writeTimelinePageFirst(t, s, base)
	writeTimelinePageSecond(t, s, base)
}

func writeTimelinePageFirst(t *testing.T, s *store.Store, base time.Time) {
	t.Helper()
	// Deliberately equal timestamps prove the (recorded_at, id) tie-break.
	writeTimelineHistory(t, s, base, HistoryRecord{
		Target: "draft-a1", TargetRevision: 1, Action: "draft_created",
		Actor: "principal-owner", Office: "A", Purpose: "party_draft", CorrelationReference: "req-1",
	})
	writeTimelineHistory(t, s, base, HistoryRecord{
		Target: "draft-a1", TargetRevision: 2, Action: "draft_revised",
		Actor: "principal-owner", Office: "A", Purpose: "party_draft", CorrelationReference: "req-2",
	})
	writeTimelineHistory(t, s, base, HistoryRecord{
		Target: "draft-a1", TargetRevision: 2, Action: "application_submitted",
		Actor: "principal-owner", Office: "A", Purpose: "registration_decision", CorrelationReference: "req-3",
	})
}

func writeTimelinePageSecond(t *testing.T, s *store.Store, base time.Time) {
	t.Helper()
	writeTimelineHistory(t, s, base.Add(time.Second), HistoryRecord{
		Target: "party-a1", TargetRevision: 1, Action: "tIN_assigned",
		Actor: "principal-service", Office: "A", Purpose: "permanent_tin", CorrelationReference: "req-4",
	})
	writeTimelineHistory(t, s, base.Add(2*time.Second), HistoryRecord{
		Target: "draft-b1", TargetRevision: 1, Action: "draft_created",
		Actor: "principal-owner", Office: "B", Purpose: "party_draft", CorrelationReference: "req-5",
	})
}

func assertTimelinePaging(t *testing.T, svc *TimelineService, s *store.Store, base time.Time) {
	t.Helper()
	// Repeated reads of the same page return identical ordering.
	first := timelinePage(t, svc, TimelineFilter{TargetType: TargetKindApplication, Target: "draft-a1", Limit: 2})
	again := timelinePage(t, svc, TimelineFilter{TargetType: TargetKindApplication, Target: "draft-a1", Limit: 2})
	assertActions(t, entryActions(first.Entries), "draft_created", "draft_revised")
	assertActions(t, entryActions(again.Entries), "draft_created", "draft_revised")
	if !first.HasMore || first.NextCursor == "" || first.NextCursor != again.NextCursor {
		t.Fatalf("first page cursor/more = %q/%v, repeat = %q/%v", first.NextCursor, first.HasMore, again.NextCursor, again.HasMore)
	}
	for _, entry := range first.Entries {
		if entry.Actor == "" || entry.Office == "" || entry.RecordedAt.IsZero() || entry.Version == 0 {
			t.Fatalf("timeline entry missing actor/office/time/version: %+v", entry)
		}
	}

	// Appending a new event between page fetches does not duplicate or skip
	// events already visible to the previous page.
	writeTimelineHistory(t, s, base, HistoryRecord{
		Target: "draft-a1", TargetRevision: 3, Action: "draft_revised_again",
		Actor: "principal-owner", Office: "A", Purpose: "party_draft", CorrelationReference: "req-6",
	})
	seen := append([]string{}, entryActions(first.Entries)...)
	page := first
	for page.HasMore {
		page = timelinePage(t, svc, TimelineFilter{
			TargetType: TargetKindApplication, Target: "draft-a1", Limit: 2, Cursor: page.NextCursor,
		})
		seen = append(seen, entryActions(page.Entries)...)
	}
	assertActions(t, seen, "draft_created", "draft_revised", "application_submitted", "draft_revised_again")
	counts := map[string]int{}
	for _, action := range seen {
		counts[action]++
	}
	for action, count := range counts {
		if count != 1 {
			t.Fatalf("action %q appeared %d times, want once", action, count)
		}
	}
}

func assertTimelineFilters(t *testing.T, svc *TimelineService) {
	t.Helper()
	// Filters work individually and combined.
	byTargetType := timelinePage(t, svc, TimelineFilter{TargetType: TargetKindApplication})
	assertActions(t, entryActions(byTargetType.Entries), "draft_created", "draft_revised", "application_submitted", "draft_revised_again")
	byTarget := timelinePage(t, svc, TimelineFilter{Target: "party-a1"})
	assertActions(t, entryActions(byTarget.Entries), "tIN_assigned")
	byActor := timelinePage(t, svc, TimelineFilter{Actor: "principal-service"})
	assertActions(t, entryActions(byActor.Entries), "tIN_assigned")
	from := timelineBaseTime().Add(-time.Second)
	to := timelineBaseTime().Add(time.Second)
	byTime := timelinePage(t, svc, TimelineFilter{From: &from, To: &to})
	assertActions(t, entryActions(byTime.Entries), "draft_created", "draft_revised", "application_submitted", "draft_revised_again")
	combined := timelinePage(t, svc, TimelineFilter{
		TargetType: TargetKindApplication, Target: "draft-a1", Actor: "principal-owner", From: &from, To: &to,
	})
	assertActions(t, entryActions(combined.Entries), "draft_created", "draft_revised", "application_submitted", "draft_revised_again")
}

func assertTimelineEmptyFilters(t *testing.T, svc *TimelineService, base time.Time) {
	t.Helper()
	// Unmatched or out-of-range filters return an empty page, not an error.
	farFuture := base.Add(time.Hour)
	from := base.Add(-time.Second)
	emptyCases := []TimelineFilter{
		{TargetType: "unknown-type"},
		{Target: "missing-target"},
		{Actor: "principal-nobody"},
		{From: &farFuture},
		{To: &from},
		{From: &farFuture, To: &farFuture},
		{TargetType: "not-a-kind"},
	}
	for _, filter := range emptyCases {
		got := timelinePage(t, svc, filter)
		if len(got.Entries) != 0 || got.HasMore || got.NextCursor != "" {
			t.Fatalf("empty filter %+v returned %+v", filter, got)
		}
		if got.Entries == nil {
			t.Fatalf("empty filter %+v returned nil entries", filter)
		}
	}

	// To is exclusive.
	exclusive := timelinePage(t, svc, TimelineFilter{From: &base, To: &base})
	if len(exclusive.Entries) != 0 {
		t.Fatalf("exclusive To at recorded instant returned %d entries", len(exclusive.Entries))
	}

	// Limit above the maximum is capped rather than failing.
	capped := timelinePage(t, svc, TimelineFilter{Limit: MaxTimelineLimit + 100})
	if len(capped.Entries) != 5 || capped.HasMore {
		t.Fatalf("capped page = %d entries, has_more=%v", len(capped.Entries), capped.HasMore)
	}
}

func TestTimelineInvalidCursorAndLimit(t *testing.T) {
	t.Parallel()
	base := timelineBaseTime()
	s := newTimelineStore(t)
	svc := NewTimelineService(s, NewWriter(clock.NewFixedClock(base)), clock.NewFixedClock(base))

	if _, err := svc.Timeline(t.Context(), auditorA(), "req", TimelineFilter{Limit: -1}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("negative limit error = %v, want invalid", err)
	}
	if _, err := svc.Timeline(t.Context(), auditorA(), "req", TimelineFilter{Cursor: "not-a-cursor"}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("invalid cursor error = %v, want invalid", err)
	}
	if _, err := svc.Timeline(t.Context(), auditorA(), "req", TimelineFilter{Cursor: "e30"}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("empty cursor payload error = %v, want invalid", err)
	}
}

func TestTimelineAccessRecordingIsBoundedAndNonRecursive(t *testing.T) {
	t.Parallel()
	base := timelineBaseTime()
	s := newTimelineStore(t)
	writer := NewWriter(clock.NewFixedClock(base))
	svc := NewTimelineService(s, writer, clock.NewFixedClock(base))
	writeTimelineHistory(t, s, base, HistoryRecord{
		Target: "draft-access", TargetRevision: 1, Action: "draft_created",
		Actor: "principal-owner", Office: "A", Purpose: "party_draft", CorrelationReference: "req-biz",
	})
	businessBefore := scalarIntAudit(t, s, `SELECT count(*) FROM history_record WHERE action NOT IN ('protected_read', 'refusal')`)

	queryCalls := 0
	recordCalls := 0
	installTimelineCounters(t, svc, &queryCalls, &recordCalls)

	page := timelinePage(t, svc, TimelineFilter{TargetType: TargetKindApplication, Target: "draft-access"})
	if queryCalls != 1 || recordCalls != 1 {
		t.Fatalf("read calls = %d, record calls = %d, want 1/1", queryCalls, recordCalls)
	}
	assertActions(t, entryActions(page.Entries), "draft_created")
	assertTimelineAccessAuditRows(t, s, base)
	if got := scalarIntAudit(t, s, `SELECT count(*) FROM history_record WHERE action = 'protected_read' AND correlation_reference = 'req-timeline'`); got != 1 {
		t.Fatalf("history access events = %d, want 1", got)
	}
	if got := scalarIntAudit(t, s, `SELECT count(*) FROM history_record WHERE target = 'draft-access' AND action NOT IN ('protected_read', 'refusal')`); got != businessBefore {
		t.Fatalf("business history changed after timeline read: %d -> %d", businessBefore, got)
	}
	// The access event is not a business change and does not recursively appear.
	second := timelinePage(t, svc, TimelineFilter{TargetType: TargetKindApplication, Target: "draft-access"})
	assertActions(t, entryActions(second.Entries), "draft_created")
	if queryCalls != 2 || recordCalls != 2 {
		t.Fatalf("second read calls = %d, record calls = %d, want 2/2", queryCalls, recordCalls)
	}
	if got := scalarIntAudit(t, s, `SELECT count(*) FROM history_record WHERE action = 'protected_read'`); got != 2 {
		t.Fatalf("access history rows after two reads = %d, want 2", got)
	}
}

func installTimelineCounters(t *testing.T, svc *TimelineService, queryCalls, recordCalls *int) {
	t.Helper()
	realQuery := svc.queryTimeline
	realRecord := svc.recordRead
	svc.queryTimeline = func(ctx context.Context, db store.DBTX, filter TimelineFilter, office string, cursor *timelineCursor) ([]TimelineEntry, error) {
		*queryCalls++
		return realQuery(ctx, db, filter, office, cursor)
	}
	svc.recordRead = func(ctx context.Context, db store.DBTX, e Event) error {
		*recordCalls++
		if *queryCalls != *recordCalls {
			t.Fatalf("access recording observed %d timeline reads for %d records, want bounded one-to-one", *queryCalls, *recordCalls)
		}
		return realRecord(ctx, db, e)
	}
}

func assertTimelineAccessAuditRows(t *testing.T, s *store.Store, base time.Time) {
	t.Helper()
	rows, err := s.Query(t.Context(),
		`SELECT actor, office, action, outcome, target, target_kind, purpose, reason, scope, recorded_at
		 FROM audit_record WHERE request_id = 'req-timeline'`)
	if err != nil {
		t.Fatalf("query access record: %v", err)
	}
	defer rows.Close()
	var auditEvents int
	for rows.Next() {
		var actor, office, action, outcome, target, kind, purpose, reason, scope string
		var recordedAt time.Time
		if err := rows.Scan(&actor, &office, &action, &outcome, &target, &kind, &purpose, &reason, &scope, &recordedAt); err != nil {
			t.Fatalf("scan access record: %v", err)
		}
		auditEvents++
		if actor != "principal-auditor-a" || office != "A" ||
			action != ActionProtectedRead || outcome != OutcomeSuccess ||
			target != "draft-access" || kind != TimelineAccessTargetKind ||
			purpose != PurposeReadTimeline || reason != "timeline_read" ||
			!recordedAt.Equal(base) {
			t.Fatalf("access record = actor %q office %q action %q outcome %q target %q kind %q purpose %q reason %q at %v",
				actor, office, action, outcome, target, kind, purpose, reason, recordedAt)
		}
		for _, want := range []string{"target_type=registration-application", "target=draft-access", "limit=50"} {
			if !strings.Contains(scope, want) {
				t.Fatalf("access scope %q missing %q", scope, want)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate access record: %v", err)
	}
	if auditEvents != 1 {
		t.Fatalf("audit access events = %d, want 1", auditEvents)
	}
}

func TestTimelineDenialHasNoTimelineQuery(t *testing.T) {
	t.Parallel()
	base := timelineBaseTime()
	s := newTimelineStore(t)
	svc := NewTimelineService(s, NewWriter(clock.NewFixedClock(base)), clock.NewFixedClock(base))
	queryCalls := 0
	deniedCalls := 0
	realDenied := svc.recordDenied
	svc.queryTimeline = func(context.Context, store.DBTX, TimelineFilter, string, *timelineCursor) ([]TimelineEntry, error) {
		queryCalls++
		return nil, nil
	}
	svc.recordDenied = func(ctx context.Context, db store.DBTX, e Event) error {
		deniedCalls++
		return realDenied(ctx, db, e)
	}
	_, err := svc.Timeline(t.Context(), applicantOwner(), "req-denied", TimelineFilter{
		TargetType: TargetKindApplication, Target: "draft-secret",
	})
	if !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("applicant timeline error = %v, want forbidden", err)
	}
	if queryCalls != 0 || deniedCalls != 1 {
		t.Fatalf("denied read query/record calls = %d/%d, want 0/1", queryCalls, deniedCalls)
	}
	rows, err := s.Query(t.Context(),
		`SELECT actor, action, outcome, target, target_kind, purpose, reason, scope
		 FROM audit_record WHERE request_id = 'req-denied'`)
	if err != nil {
		t.Fatalf("query denied record: %v", err)
	}
	defer rows.Close()
	found := false
	for rows.Next() {
		var actor, action, outcome, target, kind, purpose, reason, scope string
		if err := rows.Scan(&actor, &action, &outcome, &target, &kind, &purpose, &reason, &scope); err != nil {
			t.Fatalf("scan denied record: %v", err)
		}
		found = true
		if actor != "principal-owner" || action != ActionRefusal || outcome != OutcomeDenied ||
			target != TimelineAccessTargetKind || kind != TimelineAccessTargetKind ||
			purpose != PurposeReadTimeline || reason != "forbidden" {
			t.Fatalf("denied audit row = %+v", []string{actor, action, outcome, target, kind, purpose, reason})
		}
		if strings.Contains(scope, "draft-secret") {
			t.Fatalf("denied scope leaked target identity: %q", scope)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate denied record: %v", err)
	}
	if !found {
		t.Fatal("missing denial audit record")
	}
}

func TestTimelineAuditorScopeAndInvalidPrincipal(t *testing.T) {
	t.Parallel()
	base := timelineBaseTime()
	s := newTimelineStore(t)
	svc := NewTimelineService(s, NewWriter(clock.NewFixedClock(base)), clock.NewFixedClock(base))
	insertTimelineApplication(t, s, "draft-office-a", "principal-owner", "A", base)
	insertTimelineApplication(t, s, "draft-office-b", "principal-other", "B", base)
	writeTimelineHistory(t, s, base, HistoryRecord{
		Target: "draft-office-b", TargetRevision: 1, Action: "draft_created",
		Actor: "principal-other", Office: "B", Purpose: "party_draft",
	})

	// In-scope auditor can read office A targets.
	allowed := timelinePage(t, svc, TimelineFilter{TargetType: TargetKindApplication, Target: "draft-office-a"})
	if len(allowed.Entries) != 0 {
		t.Fatalf("office A page unexpectedly returned %d entries", len(allowed.Entries))
	}
	// Out-of-scope auditor targeting office B is denied and does not receive entries.
	_, err := svc.Timeline(t.Context(), auditorA(), "req-out-of-scope", TimelineFilter{
		TargetType: TargetKindApplication, Target: "draft-office-b",
	})
	if !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("out-of-scope auditor error = %v, want forbidden", err)
	}
	if got := scalarIntAudit(t, s, `SELECT count(*) FROM audit_record WHERE request_id = 'req-out-of-scope' AND outcome = 'denied' AND target = 'audit-timeline'`); got != 1 {
		t.Fatalf("out-of-scope denial rows = %d, want 1", got)
	}
	// An auditor whose active office is outside its allowed offices is refused.
	badAuditor := auth.Principal{
		ID: "principal-auditor-bad", Roles: []auth.Role{auth.RoleAuditor},
		Office: "C", Offices: []auth.Office{"A"},
	}
	if _, err := svc.Timeline(t.Context(), badAuditor, "req-bad-office", TimelineFilter{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("invalid auditor office error = %v, want forbidden", err)
	}
	// Unfiltered queries remain scoped to the auditor's active office only.
	unfiltered := timelinePage(t, svc, TimelineFilter{})
	if len(unfiltered.Entries) != 0 {
		t.Fatalf("office A unfiltered page leaked rows: %+v", unfiltered.Entries)
	}
}

func TestProgressProjectionIsApplicantSafe(t *testing.T) {
	t.Parallel()
	base := timelineBaseTime()
	s := newTimelineStore(t)
	svc := NewTimelineService(s, NewWriter(clock.NewFixedClock(base)), clock.NewFixedClock(base))
	insertTimelineApplication(t, s, "draft-progress", "principal-owner", "A", base)
	writeTimelineHistory(t, s, base, HistoryRecord{
		Target: "draft-progress", TargetRevision: 1, Action: "draft_created",
		Actor: "principal-owner", Office: "A", Purpose: "party_draft", CorrelationReference: "req-p1",
		Reason: "initial save",
	})
	writeTimelineHistory(t, s, base, HistoryRecord{
		Target: "draft-progress", TargetRevision: 2, Action: "draft_revised",
		Actor: "principal-owner", Office: "A", Purpose: "party_draft", CorrelationReference: "req-p2",
	})
	// A stray read event stored against the target identity must never surface.
	writeTimelineHistory(t, s, base, HistoryRecord{
		Target: "draft-progress", TargetRevision: 2, Action: ActionProtectedRead,
		Actor: "principal-auditor-a", Office: "A", Purpose: PurposeReadDetail,
		CorrelationReference: "req-read",
	})

	view, err := svc.Progress(t.Context(), applicantOwner(), "req-progress", "", "draft-progress")
	if err != nil {
		t.Fatalf("Progress owner: %v", err)
	}
	if view.Target != "draft-progress" || view.TargetType != TargetKindApplication || len(view.Progress) != 2 {
		t.Fatalf("progress view = %+v", view)
	}
	if view.Progress[0].Action != "draft_created" || view.Progress[1].Action != "draft_revised" ||
		view.Progress[0].Version != 1 || view.Progress[1].Version != 2 ||
		!view.Progress[0].RecordedAt.Equal(base) {
		t.Fatalf("progress entries = %+v", view.Progress)
	}
	body, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("marshal progress: %v", err)
	}
	encoded := string(body)
	for _, forbidden := range []string{
		"actor", "office", "channel", "reason", "purpose", "correlation_reference",
		"target_kind", "changed_fields", "principal-owner", "principal-auditor-a",
		"protected_read", "refusal",
	} {
		if strings.Contains(encoded, forbidden) {
			t.Fatalf("applicant-safe progress leaked %q: %s", forbidden, encoded)
		}
	}
	// Progress read records access evidence separately and does not add a
	// business entry to the progress projection.
	if got := scalarIntAudit(t, s, `SELECT count(*) FROM audit_record WHERE request_id = 'req-progress' AND action = 'protected_read' AND purpose = 'read_progress' AND target = 'draft-progress' AND target_kind = 'applicant-progress'`); got != 1 {
		t.Fatalf("progress access records = %d, want 1", got)
	}
	after, err := svc.Progress(t.Context(), applicantOwner(), "req-progress-2", "", "draft-progress")
	if err != nil {
		t.Fatalf("Progress after access: %v", err)
	}
	if len(after.Progress) != 2 {
		t.Fatalf("progress after access = %d entries, want 2", len(after.Progress))
	}
	// Other applicants and out-of-office staff cannot read the progress.
	other := auth.Principal{ID: "principal-other", Roles: []auth.Role{auth.RoleApplicant}}
	if _, err := svc.Progress(t.Context(), other, "req-progress-other", "", "draft-progress"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other applicant progress error = %v, want not found", err)
	}
	makerB := auth.Principal{ID: "principal-maker-b", Roles: []auth.Role{auth.RoleMaker}, Office: "B", Offices: []auth.Office{"B"}}
	if _, err := svc.Progress(t.Context(), makerB, "req-progress-maker-b", "", "draft-progress"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("out-of-office staff progress error = %v, want not found", err)
	}
	if _, err := svc.Progress(t.Context(), makerA(), "req-progress-maker-a", "", "draft-progress"); err != nil {
		t.Fatalf("in-office maker progress: %v", err)
	}
	if _, err := svc.Progress(t.Context(), applicantOwner(), "req-progress-missing", "", "draft-missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing target progress error = %v, want not found", err)
	}
	if _, err := svc.Progress(t.Context(), applicantOwner(), "req-progress-blank", "", " "); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("blank target progress error = %v, want invalid", err)
	}
	unknown := auth.Principal{ID: "principal-nobody", Roles: []auth.Role{"admin"}}
	if _, err := svc.Progress(t.Context(), unknown, "req-progress-unknown", "", "draft-progress"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("unknown role progress error = %v, want forbidden", err)
	}
	emptyActor := auth.Principal{}
	if _, err := svc.Progress(t.Context(), emptyActor, "req-progress-empty", "", "draft-progress"); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor progress error = %v, want forbidden", err)
	}
}

func TestTimelineResolveTargetKindsAndProgressFilters(t *testing.T) {
	t.Parallel()
	base := timelineBaseTime()
	s := newTimelineStore(t)
	svc := NewTimelineService(s, NewWriter(clock.NewFixedClock(base)), clock.NewFixedClock(base))
	insertTimelineApplication(t, s, "draft-kind", "principal-owner", "A", base)
	writeTimelineHistory(t, s, base, HistoryRecord{
		Target: "draft-kind", TargetRevision: 1, Action: "draft_created",
		Actor: "principal-owner", Office: "A", Purpose: "party_draft",
	})
	// Filtering by target type plus identity that disagree yields an empty page.
	if page := timelinePage(t, svc, TimelineFilter{TargetType: TargetKindParty, Target: "draft-kind"}); len(page.Entries) != 0 {
		t.Fatalf("mismatched type/identity returned %+v", page.Entries)
	}
	// Progress with the explicit canonical type returns the same projection.
	view, err := svc.Progress(t.Context(), applicantOwner(), "req-progress-type", TargetKindApplication, "draft-kind")
	if err != nil {
		t.Fatalf("Progress with explicit type: %v", err)
	}
	if len(view.Progress) != 1 || view.TargetType != TargetKindApplication {
		t.Fatalf("typed progress = %+v", view)
	}
	if _, err := svc.Progress(t.Context(), applicantOwner(), "req-progress-wrong-type", TargetKindParty, "draft-kind"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("Progress with mismatched type = %v, want not found", err)
	}
	// Date-only / RFC3339 parsing is exercised through the handler tests.
	if got := classifyTarget("identity-abc"); got != TargetKindIdentity {
		t.Fatalf("identity classification = %q", got)
	}
	if got := classifyTarget("exchange:risk"); got != TargetKindExchange {
		t.Fatalf("exchange classification = %q", got)
	}
	if got := classifyTarget("TEMP1"); got != TargetKindTradingPass {
		t.Fatalf("pass classification = %q", got)
	}
	if got := classifyTarget("anything-else"); got != TargetKindOther {
		t.Fatalf("other classification = %q", got)
	}
}

func TestTimelineResolveTargetKindQueries(t *testing.T) {
	t.Parallel()
	base := timelineBaseTime()
	s := newTimelineStore(t)
	svc := NewTimelineService(s, NewWriter(clock.NewFixedClock(base)), clock.NewFixedClock(base))
	insertTimelineApplication(t, s, "draft-q", "principal-owner", "A", base)
	seedResolveTargetTables(t, s, base)
	assertResolveTargets(t, svc, s)
}

func seedResolveTargetTables(t *testing.T, s *store.Store, base time.Time) {
	t.Helper()
	inTx := func(fn func(pgx.Tx) error) error {
		return s.WithTx(t.Context(), func(_ context.Context, tx pgx.Tx) error { return fn(tx) })
	}
	if err := inTx(func(tx pgx.Tx) error {
		if err := seedResolveTargetPartyAndTaxpayer(t, tx, base); err != nil {
			return err
		}
		if err := seedResolveTargetApplicationAndPass(t, tx, base); err != nil {
			return err
		}
		return seedResolveTargetIdentity(t, tx, base)
	}); err != nil {
		t.Fatalf("seed target tables: %v", err)
	}
}

func seedResolveTargetPartyAndTaxpayer(t *testing.T, tx pgx.Tx, base time.Time) error {
	t.Helper()
	_, err := tx.Exec(t.Context(),
		`INSERT INTO party
		 (reference, application, kind, owner, office, pack_version, revision, display_name, created_at, updated_at)
		 VALUES ('party-q', 'draft-q', 'individual', 'principal-owner', 'A', 'EXAMPLE-1', 1, 'Ada', $1, $1)`, base)
	if err != nil {
		return err
	}
	_, err = tx.Exec(t.Context(),
		`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		 VALUES ('taxpayer-q', 'party-q', '000000012', '2026-12-15', 'active', $1)`, base)
	if err != nil {
		return err
	}
	_, err = tx.Exec(t.Context(),
		`INSERT INTO type_registration
		 (reference, taxpayer, type, state, requested_start, requester, requested_at,
		  pack_version, revision, created_at, updated_at)
		 VALUES ('typereg-q', 'taxpayer-q', 'vat', 'pending', '2026-12-15', 'principal-owner', $1,
		         'EXAMPLE-1', 1, $1, $1)`, base)
	return err
}

func seedResolveTargetApplicationAndPass(t *testing.T, tx pgx.Tx, base time.Time) error {
	t.Helper()
	_, err := tx.Exec(t.Context(),
		`INSERT INTO party_application
		 (reference, kind, purpose, state, owner, source, maker, office,
		  pack_version, revision, lineage, pass_reason, created_at, updated_at)
		 VALUES ('draft-pass', 'individual', 'light', 'draft', 'principal-owner', 'self_service',
		         'principal-maker-a', 'A', 'EXAMPLE-1', 1, 'draft-pass', 'non_resident', $1, $1)`, base)
	if err != nil {
		return err
	}
	_, err = tx.Exec(t.Context(),
		`INSERT INTO party
		 (reference, application, kind, owner, office, pack_version, revision, display_name, created_at, updated_at)
		 VALUES ('party-pass', 'draft-pass', 'individual', 'principal-owner', 'A', 'EXAMPLE-1', 1, 'Ada', $1, $1)`, base)
	if err != nil {
		return err
	}
	_, err = tx.Exec(t.Context(),
		`INSERT INTO trading_pass
		 (party, identifier, reason, starts, ends, state, revision, decided_by, created_at)
		 VALUES ('party-pass', 'TEMP9', 'non_resident', '2026-12-15', '2027-01-15', 'live', 1, 'principal-checker-a', $1)`, base)
	return err
}

func seedResolveTargetIdentity(t *testing.T, tx pgx.Tx, base time.Time) error {
	t.Helper()
	_, err := tx.Exec(t.Context(),
		`INSERT INTO identity_record
		 (reference, kind, issuer, document_kind, number, application, revision, lineage, office,
		  state, pack_version, created_at, updated_at)
		 VALUES ('identity-q', 'individual', 'HOME', 'card', '000000012', 'draft-q', 1, 'identity-q', 'A',
		         'pending', 'EXAMPLE-1', $1, $1)`, base)
	return err
}

func assertResolveTargets(t *testing.T, svc *TimelineService, s *store.Store) {
	t.Helper()
	targets := map[string]string{
		TargetKindParty:            "party-q",
		TargetKindTaxpayer:         "taxpayer-q",
		TargetKindTypeRegistration: "typereg-q",
		TargetKindTradingPass:      "TEMP9",
		TargetKindIdentity:         "identity-q",
	}
	for kind, target := range targets {
		info, found, err := svc.resolveTarget(t.Context(), s, kind, target)
		if err != nil {
			t.Fatalf("resolve %s/%s: %v", kind, target, err)
		}
		if !found || info.Owner != "principal-owner" || info.Office != "A" {
			t.Fatalf("resolve %s/%s = %+v found=%v", kind, target, info, found)
		}
	}
	if _, found, err := svc.resolveTarget(t.Context(), s, TargetKindParty, "missing"); err != nil || found {
		t.Fatalf("missing target resolve = found %v err %v", found, err)
	}
	if _, found, err := svc.resolveTarget(t.Context(), s, TargetKindExchange, "exchange:risk"); err != nil || found {
		t.Fatalf("exchange resolve = found %v err %v", found, err)
	}
}

func TestTimelineHandlerReadOnlyAndSafeErrors(t *testing.T) {
	t.Parallel()
	base := timelineBaseTime()
	s := newTimelineStore(t)
	writer := NewWriter(clock.NewFixedClock(base))
	svc := NewTimelineService(s, writer, clock.NewFixedClock(base))
	handler := NewTimelineHandler(svc)
	insertTimelineApplication(t, s, "draft-handler", "principal-owner", "A", base)
	writeTimelineHistory(t, s, base, HistoryRecord{
		Target: "draft-handler", TargetRevision: 1, Action: "draft_created",
		Actor: "principal-owner", Office: "A", Purpose: "party_draft",
	})

	do := func(principal auth.Principal, withAuth bool, method, target string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), method, target, http.NoBody)
		ctx := api.WithRequestID(req.Context(), "req-handler")
		if withAuth {
			ctx = auth.WithPrincipal(ctx, principal)
		}
		req = req.WithContext(ctx)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// Happy path timeline and progress.
	rec := do(auditorA(), true, http.MethodGet,
		"/api/v1/audit/timeline?target_type=registration-application&target=draft-handler&limit=10")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET timeline = %d: %s", rec.Code, rec.Body.String())
	}
	var page TimelinePage
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode timeline: %v", err)
	}
	if len(page.Entries) != 1 || page.Entries[0].Actor != "principal-owner" ||
		page.Entries[0].Office != "A" || page.Entries[0].Version != 1 ||
		page.Entries[0].RecordedAt.IsZero() {
		t.Fatalf("timeline response = %+v", page)
	}
	progressRec := do(applicantOwner(), true, http.MethodGet,
		"/api/v1/audit/progress?target_kind=registration-application&target=draft-handler")
	if progressRec.Code != http.StatusOK {
		t.Fatalf("GET progress = %d: %s", progressRec.Code, progressRec.Body.String())
	}
	var progress ProgressView
	if err := json.Unmarshal(progressRec.Body.Bytes(), &progress); err != nil {
		t.Fatalf("decode progress: %v", err)
	}
	if len(progress.Progress) != 1 || progress.Target != "draft-handler" {
		t.Fatalf("progress response = %+v", progress)
	}
	assertTimelineHandlerSafeErrors(t, do)
	historyBefore := snapshotTable(t, s, "history_record")
	auditBefore := snapshotTable(t, s, "audit_record")
	assertTimelineHandlerTransportMutations(t, do)
	if got := snapshotTable(t, s, "history_record"); got != historyBefore {
		t.Fatalf("history_record changed across transport mutations")
	}
	if got := snapshotTable(t, s, "audit_record"); got != auditBefore {
		t.Fatalf("audit_record changed across transport mutations")
	}
	assertTimelineHandlerDatabaseMutations(t, s, historyBefore, auditBefore)
	assertTimelineServiceMethods(t)
}

func assertTimelineHandlerSafeErrors(t *testing.T, do func(auth.Principal, bool, string, string) *httptest.ResponseRecorder) {
	t.Helper()
	// Unauthenticated and unknown route paths use the problem shape.
	unauth := do(auth.Principal{}, false, http.MethodGet, "/api/v1/audit/timeline")
	if unauth.Code != http.StatusUnauthorized || unauth.Header().Get("Content-Type") != api.ProblemMediaType {
		t.Fatalf("unauthenticated response = %d %s", unauth.Code, unauth.Header().Get("Content-Type"))
	}
	missing := do(auditorA(), true, http.MethodGet, "/api/v1/audit/unknown")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("unknown route = %d", missing.Code)
	}
	// Invalid query parameters return safe 422 problems.
	for _, target := range []string{
		"/api/v1/audit/timeline?from=bad",
		"/api/v1/audit/timeline?to=bad",
		"/api/v1/audit/timeline?limit=0",
		"/api/v1/audit/timeline?limit=abc",
		"/api/v1/audit/timeline?cursor=bad",
		"/api/v1/audit/progress",
	} {
		bad := do(auditorA(), true, http.MethodGet, target)
		if bad.Code != http.StatusUnprocessableEntity || bad.Header().Get("Content-Type") != api.ProblemMediaType {
			t.Fatalf("GET %s = %d %s, want 422 problem", target, bad.Code, bad.Body.String())
		}
		if !strings.Contains(bad.Body.String(), "invalid input") {
			t.Fatalf("GET %s body = %s", target, bad.Body.String())
		}
	}
	// Date-only time filters are accepted.
	dateOnly := do(auditorA(), true, http.MethodGet,
		"/api/v1/audit/timeline?from=2026-12-15&to=2026-12-16")
	if dateOnly.Code != http.StatusOK {
		t.Fatalf("date-only filter = %d: %s", dateOnly.Code, dateOnly.Body.String())
	}
	// Denied internal detail has the established problem shape and leaks nothing.
	denied := do(applicantOwner(), true, http.MethodGet,
		"/api/v1/audit/timeline?target=draft-handler")
	if denied.Code != http.StatusForbidden || denied.Header().Get("Content-Type") != api.ProblemMediaType {
		t.Fatalf("applicant timeline = %d %s", denied.Code, denied.Body.String())
	}
	if strings.Contains(denied.Body.String(), "draft-handler") || strings.Contains(denied.Body.String(), "draft_created") {
		t.Fatalf("denied response leaked internal content: %s", denied.Body.String())
	}
}

func assertTimelineHandlerTransportMutations(t *testing.T, do func(auth.Principal, bool, string, string) *httptest.ResponseRecorder) {
	t.Helper()
	// Transport-level update/delete attempts are rejected for every role and
	// leave both append-only tables byte-for-byte unchanged.
	roles := []auth.Principal{
		applicantOwner(),
		makerA(),
		auditorA(),
		{ID: "principal-admin", Roles: []auth.Role{"admin"}, Office: "A", Offices: []auth.Office{"A"}},
		{ID: "principal-service", Roles: []auth.Role{auth.RoleService}, Office: "A", Offices: []auth.Office{"A"}},
	}
	for _, principal := range roles {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			for _, path := range []string{"/api/v1/audit/timeline", "/api/v1/audit/progress?target=draft-handler"} {
				rec := do(principal, true, method, path)
				if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodGet {
					t.Fatalf("%s %s as %s = %d Allow=%q", method, path, principal.ID, rec.Code, rec.Header().Get("Allow"))
				}
			}
		}
	}
}

func assertTimelineHandlerDatabaseMutations(t *testing.T, s *store.Store, historyBefore, auditBefore string) {
	t.Helper()
	// Database-level mutations are also rejected and leave rows unchanged.
	_, err := s.Exec(t.Context(), `UPDATE history_record SET action = 'tampered'`)
	if err == nil {
		t.Fatal("history_record update succeeded")
	}
	_, err = s.Exec(t.Context(), `DELETE FROM history_record`)
	if err == nil {
		t.Fatal("history_record delete succeeded")
	}
	_, err = s.Exec(t.Context(), `UPDATE audit_record SET target = 'tampered'`)
	if err == nil {
		t.Fatal("audit_record update succeeded")
	}
	_, err = s.Exec(t.Context(), `DELETE FROM audit_record`)
	if err == nil {
		t.Fatal("audit_record delete succeeded")
	}
	if got := snapshotTable(t, s, "history_record"); got != historyBefore {
		t.Fatalf("history_record changed across database mutations")
	}
	if got := snapshotTable(t, s, "audit_record"); got != auditBefore {
		t.Fatalf("audit_record changed across database mutations")
	}
}

func assertTimelineServiceMethods(t *testing.T) {
	t.Helper()
	// The service exposes only read operations.
	methods := map[string]bool{}
	typ := reflect.TypeOf(&TimelineService{})
	for i := 0; i < typ.NumMethod(); i++ {
		methods[typ.Method(i).Name] = true
	}
	if len(methods) != 2 || !methods["Timeline"] || !methods["Progress"] {
		t.Fatalf("TimelineService exported methods = %v, want only Timeline and Progress", methods)
	}
}

func TestTimelineErrorPaths(t *testing.T) {
	t.Parallel()
	base := timelineBaseTime()
	s := newTimelineStore(t)
	svc := NewTimelineService(s, NewWriter(clock.NewFixedClock(base)), clock.NewFixedClock(base))
	// Recording failure rolls back the read and surfaces an error.
	svc.recordRead = func(context.Context, store.DBTX, Event) error { return errors.New("audit unavailable") }
	if _, err := svc.Timeline(t.Context(), auditorA(), "req-write-fail", TimelineFilter{}); err == nil {
		t.Fatal("Timeline with failing access write = nil, want error")
	}
	// Query failure surfaces as an error and records no access event.
	svc2 := NewTimelineService(s, NewWriter(clock.NewFixedClock(base)), clock.NewFixedClock(base))
	svc2.queryTimeline = func(context.Context, store.DBTX, TimelineFilter, string, *timelineCursor) ([]TimelineEntry, error) {
		return nil, errors.New("query failed")
	}
	if _, err := svc2.Timeline(t.Context(), auditorA(), "req-query-fail", TimelineFilter{}); err == nil {
		t.Fatal("Timeline with failing query = nil, want error")
	}
	if got := scalarIntAudit(t, s, `SELECT count(*) FROM audit_record WHERE request_id = 'req-query-fail'`); got != 0 {
		t.Fatalf("query failure recorded %d access rows", got)
	}
	// Denied write failure and progress read/query failures surface errors.
	svc3 := NewTimelineService(s, NewWriter(clock.NewFixedClock(base)), clock.NewFixedClock(base))
	svc3.recordDenied = func(context.Context, store.DBTX, Event) error { return errors.New("denial write failed") }
	if _, err := svc3.Timeline(t.Context(), applicantOwner(), "req-denial-fail", TimelineFilter{}); err == nil {
		t.Fatal("denied Timeline with failing audit = nil, want error")
	}
	insertTimelineApplication(t, s, "draft-error", "principal-owner", "A", base)
	svc4 := NewTimelineService(s, NewWriter(clock.NewFixedClock(base)), clock.NewFixedClock(base))
	svc4.recordRead = func(context.Context, store.DBTX, Event) error { return errors.New("audit unavailable") }
	if _, err := svc4.Progress(t.Context(), applicantOwner(), "req-progress-fail", "", "draft-error"); err == nil {
		t.Fatal("Progress with failing access write = nil, want error")
	}
	svc5 := NewTimelineService(s, NewWriter(clock.NewFixedClock(base)), clock.NewFixedClock(base))
	svc5.queryProgress = func(context.Context, store.DBTX, string, string) ([]ProgressEntry, error) {
		return nil, errors.New("progress query failed")
	}
	if _, err := svc5.Progress(t.Context(), applicantOwner(), "req-progress-query-fail", "", "draft-error"); err == nil {
		t.Fatal("Progress with failing query = nil, want error")
	}
	svc6 := NewTimelineService(s, NewWriter(clock.NewFixedClock(base)), clock.NewFixedClock(base))
	svc6.resolveTarget = func(context.Context, store.DBTX, string, string) (targetInfo, bool, error) {
		return targetInfo{}, false, errors.New("resolve failed")
	}
	if _, err := svc6.Progress(t.Context(), applicantOwner(), "req-resolve-fail", "", "draft-error"); err == nil {
		t.Fatal("Progress with failing resolve = nil, want error")
	}
	if _, err := svc6.Timeline(t.Context(), auditorA(), "req-resolve-fail", TimelineFilter{Target: "draft-error"}); err == nil {
		t.Fatal("Timeline with failing resolve = nil, want error")
	}
	// Closed store errors propagate.
	s.Close()
	if _, err := svc4.Progress(t.Context(), applicantOwner(), "req-closed", "", "draft-error"); err == nil {
		t.Fatal("Progress on closed store = nil, want error")
	}
}

func scalarIntAudit(t *testing.T, s *store.Store, query string) int64 {
	t.Helper()
	var n int64
	if err := s.QueryRow(t.Context(), query).Scan(&n); err != nil {
		t.Fatalf("scalarIntAudit %q: %v", query, err)
	}
	return n
}

func snapshotTable(t *testing.T, s *store.Store, table string) string {
	t.Helper()
	var value string
	if err := s.QueryRow(t.Context(),
		`SELECT COALESCE(jsonb_agg(to_jsonb(r) ORDER BY r.id), '[]'::jsonb)::text FROM `+table+` r`,
	).Scan(&value); err != nil {
		t.Fatalf("snapshot %s: %v", table, err)
	}
	return value
}
