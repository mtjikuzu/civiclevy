package registration

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/audit"
)

func r13bTimelinePath(params url.Values) string {
	if len(params) == 0 {
		return "/api/v1/audit/timeline"
	}
	return "/api/v1/audit/timeline?" + params.Encode()
}

func r13bProgressPath(target, targetType string) string {
	values := url.Values{}
	values.Set("target", target)
	if targetType != "" {
		values.Set("target_type", targetType)
	}
	return "/api/v1/audit/progress?" + values.Encode()
}

func r13bDecodeTimeline(t *testing.T, body []byte) audit.TimelinePage {
	t.Helper()
	var page audit.TimelinePage
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatalf("decode timeline body %q: %v", string(body), err)
	}
	return page
}

func r13bDecodeProgress(t *testing.T, body []byte) audit.ProgressView {
	t.Helper()
	var view audit.ProgressView
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatalf("decode progress body %q: %v", string(body), err)
	}
	return view
}

func r13bActions(entries []audit.TimelineEntry) []string {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Action)
	}
	return out
}

func r13bActionCount(entries []audit.TimelineEntry, action string) int {
	count := 0
	for _, entry := range entries {
		if entry.Action == action {
			count++
		}
	}
	return count
}

func r13bFetchAll(t *testing.T, s *testServer, token string, params url.Values, limit int) []audit.TimelineEntry {
	t.Helper()
	params.Set("limit", stringIntValue(limit))
	var all []audit.TimelineEntry
	cursor := ""
	for i := 0; i < 100; i++ {
		if cursor != "" {
			params.Set("cursor", cursor)
		}
		rec := r13aRequest(t, s, token, http.MethodGet, r13bTimelinePath(params), "", "r13b-page")
		assertStatus(t, rec, http.StatusOK)
		page := r13bDecodeTimeline(t, rec.Body.Bytes())
		all = append(all, page.Entries...)
		if !page.HasMore {
			return all
		}
		if page.NextCursor == "" || page.NextCursor == cursor {
			t.Fatalf("page %d has_more=true with cursor %q (previous %q)", i, page.NextCursor, cursor)
		}
		cursor = page.NextCursor
	}
	t.Fatal("timeline pagination did not terminate")
	return nil
}

func stringIntValue(v int) string {
	return strconv.Itoa(v)
}

func r13bRevisedProfile(number, given, family string) map[string]any {
	profile := individualWith(number, given, family)
	profile["contact"] = map[string]any{
		"email": "ada.updated@example.test", "phone": "+12345678",
	}
	return profile
}

func TestR13bCase1PagingTimeline(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.addCivilRecord("000000002", "Ada Lovelace")
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000002", "Ada", "Lovelace"))
	ref := draft.Reference

	r13bReviseSubmitApproveWithRetries(t, s, ref)
	dbCount := r13bAssertRetriedHistoryCounts(t, s, ref)
	entries := r13bFetchAll(t, s, tokenAuditorA,
		url.Values{"target_type": {"registration-application"}, "target": {ref}}, 2)
	r13bAssertPagedEntries(t, s, ref, dbCount, entries)
	r13bAssertRepeatedPageStable(t, s, ref)
	r13bAssertInsertionBetweenPages(t, s)
	r13bAssertTimelineFilters(t, s, ref, dbCount)
	r13bAssertEmptyTimelineFilters(t, s)
}

func r13bReviseSubmitApproveWithRetries(t *testing.T, s *testServer, ref string) {
	t.Helper()
	reviseBodyText := mustJSON(t, map[string]any{
		"revision": 1, "reason": "r13b edit", "profile": r13bRevisedProfile("000000002", "Ada", "Lovelace"),
	})
	revise := s.request(t, tokenOwner, http.MethodPost, revisePath(ref), reviseBodyText, "r13b-revise")
	assertStatus(t, revise, http.StatusOK)
	if got := decodeApp(t, revise).Revision; got != 2 {
		t.Fatalf("revised revision = %d, want 2", got)
	}
	retry := s.request(t, tokenOwner, http.MethodPost, revisePath(ref), reviseBodyText, "r13b-revise")
	assertStatus(t, retry, http.StatusOK)
	if got := decodeApp(t, retry).Revision; got != 2 {
		t.Fatalf("retried revise revision = %d, want 2", got)
	}

	submit := s.request(t, tokenOwner, http.MethodPost, submitPath(ref),
		mustJSON(t, map[string]any{"revision": 2}), "r13b-submit")
	assertStatus(t, submit, http.StatusOK)
	if got := decodeApp(t, submit).State; got != StateSubmitted {
		t.Fatalf("submitted state = %q, want submitted", got)
	}
	submitRetry := s.request(t, tokenOwner, http.MethodPost, submitPath(ref),
		mustJSON(t, map[string]any{"revision": 2}), "r13b-submit")
	assertStatus(t, submitRetry, http.StatusOK)
	if got := decodeApp(t, submitRetry).State; got != StateSubmitted {
		t.Fatalf("retried submit state = %q, want submitted", got)
	}

	approve := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref),
		approveBody(t, 2), "r13b-approve")
	assertStatus(t, approve, http.StatusOK)
	if got := decodeApp(t, approve).State; got != StateCompleted {
		t.Fatalf("approved state = %q, want completed", got)
	}
	approveRetry := s.request(t, tokenCheckerA, http.MethodPost, approvePath(ref),
		approveBody(t, 2), "r13b-approve")
	assertStatus(t, approveRetry, http.StatusOK)
}

func r13bAssertRetriedHistoryCounts(t *testing.T, s *testServer, ref string) int64 {
	t.Helper()
	// Retried writes leave exactly one history row and one version per change.
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'draft_revised' AND target_revision = 2`, ref); got != 1 {
		t.Fatalf("retried revise history rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_submitted' AND target_revision = 2`, ref); got != 1 {
		t.Fatalf("retried submit history rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'application_approved' AND target_revision = 2`, ref); got != 1 {
		t.Fatalf("retried approve history rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'registration_completed' AND target_revision = 2 AND channel = 'service'`, ref); got != 1 {
		t.Fatalf("automated completion rows = %d, want 1", got)
	}

	dbCount := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action NOT IN ('protected_read', 'refusal')`, ref)
	if dbCount < 5 {
		t.Fatalf("business history rows = %d, want at least 5", dbCount)
	}
	return dbCount
}

func r13bAssertPagedEntries(t *testing.T, s *testServer, ref string, dbCount int64, entries []audit.TimelineEntry) {
	t.Helper()
	if int64(len(entries)) != dbCount {
		t.Fatalf("paged entries = %d, want %d (actions %v)", len(entries), dbCount, r13bActions(entries))
	}
	for _, entry := range entries {
		if entry.Actor == "" || entry.Office != "A" || entry.RecordedAt.IsZero() || entry.Version == 0 {
			t.Fatalf("entry missing actor/office/time/version: %+v", entry)
		}
		if entry.RecordedAt.UTC() != fixedInstant {
			t.Fatalf("entry time = %v, want %v", entry.RecordedAt, fixedInstant)
		}
	}
	r13bAssertEntryActions(t, s, ref, entries)
}

func r13bAssertEntryActions(t *testing.T, s *testServer, ref string, entries []audit.TimelineEntry) {
	t.Helper()
	if r13bActionCount(entries, "draft_created") != 1 || r13bActionCount(entries, "draft_revised") != 1 ||
		r13bActionCount(entries, "application_submitted") != 1 || r13bActionCount(entries, "application_approved") != 1 ||
		r13bActionCount(entries, "registration_completed") != 1 {
		t.Fatalf("expected single entries missing: %v", r13bActions(entries))
	}
	for _, action := range []string{"registration_verification", "segmentation_recorded", "risk_assessed"} {
		want := scalarInt(t, s.store,
			`SELECT count(*) FROM history_record WHERE target = $1 AND action = $2`, ref, action)
		if int64(r13bActionCount(entries, action)) != want {
			t.Fatalf("legitimate distinct %s entries = %d, want %d", action, r13bActionCount(entries, action), want)
		}
	}
}

func r13bAssertRepeatedPageStable(t *testing.T, s *testServer, ref string) {
	t.Helper()
	// Repeating the same page returns identical ordering and cursor.
	firstRec := r13aRequest(t, s, tokenAuditorA, http.MethodGet,
		r13bTimelinePath(url.Values{"target_type": {"registration-application"}, "target": {ref}, "limit": {"2"}}), "", "r13b-repeat")
	repeatRec := r13aRequest(t, s, tokenAuditorA, http.MethodGet,
		r13bTimelinePath(url.Values{"target_type": {"registration-application"}, "target": {ref}, "limit": {"2"}}), "", "r13b-repeat")
	assertStatus(t, firstRec, http.StatusOK)
	assertStatus(t, repeatRec, http.StatusOK)
	if firstRec.Body.String() != repeatRec.Body.String() {
		t.Fatalf("repeated page differs:\nfirst=%s\nsecond=%s", firstRec.Body.String(), repeatRec.Body.String())
	}
}

func r13bAssertInsertionBetweenPages(t *testing.T, s *testServer) {
	t.Helper()
	// Appending a new event between page fetches does not duplicate or skip
	// events already seen, including equal-timestamp entries.
	second := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000011", "Grace", "Hopper"))
	secondRef := second.Reference
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(secondRef), mustJSON(t, map[string]any{
		"revision": 1, "reason": "first edit", "profile": r13bRevisedProfile("000000011", "Grace", "Hopper"),
	}), "r13b-edit-2"), http.StatusOK)
	pageOneRec := r13aRequest(t, s, tokenAuditorA, http.MethodGet,
		r13bTimelinePath(url.Values{"target_type": {"registration-application"}, "target": {secondRef}, "limit": {"1"}}), "", "r13b-insert-page1")
	assertStatus(t, pageOneRec, http.StatusOK)
	pageOne := r13bDecodeTimeline(t, pageOneRec.Body.Bytes())
	if len(pageOne.Entries) != 1 || pageOne.Entries[0].Action != "draft_created" || !pageOne.HasMore {
		t.Fatalf("page one = %+v", pageOne)
	}
	// Insert a new business change after page one was read.
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, revisePath(secondRef), mustJSON(t, map[string]any{
		"revision": 2, "reason": "second edit", "profile": r13bRevisedProfile("000000011", "Grace", "Hopper"),
	}), "r13b-edit-3"), http.StatusOK)
	pageTwoRec := r13aRequest(t, s, tokenAuditorA, http.MethodGet,
		r13bTimelinePath(url.Values{
			"target_type": {"registration-application"}, "target": {secondRef},
			"limit": {"10"}, "cursor": {pageOne.NextCursor},
		}), "", "r13b-insert-page2")
	assertStatus(t, pageTwoRec, http.StatusOK)
	pageTwo := r13bDecodeTimeline(t, pageTwoRec.Body.Bytes())
	if r13bActionCount(pageTwo.Entries, "draft_created") != 0 {
		t.Fatalf("already seen draft_created repeated: %+v", pageTwo.Entries)
	}
	if len(pageTwo.Entries) != 2 {
		t.Fatalf("page two after insertion = %+v, want both revised entries", pageTwo.Entries)
	}
	all := append(append([]audit.TimelineEntry{}, pageOne.Entries...), pageTwo.Entries...)
	if len(all) != 3 || r13bActionCount(all, "draft_revised") != 2 {
		t.Fatalf("combined pages after insertion = %v", r13bActions(all))
	}
}

func r13bCheckTargetTypeFilter(t *testing.T, got []audit.TimelineEntry) {
	t.Helper()
	if len(got) < 5 {
		t.Fatalf("target_type entries = %d, want shared changes", len(got))
	}
}

func r13bCheckTargetFilter(t *testing.T, got []audit.TimelineEntry, dbCount int64) {
	t.Helper()
	if int64(len(got)) != dbCount {
		t.Fatalf("target entries = %d, want %d", len(got), dbCount)
	}
}

func r13bCheckActorFilter(t *testing.T, got []audit.TimelineEntry) {
	t.Helper()
	for _, entry := range got {
		if entry.Actor != "principal-owner" {
			t.Fatalf("actor filter leaked %+v", entry)
		}
	}
	if r13bActionCount(got, "draft_created") == 0 {
		t.Fatalf("actor filter missing draft_created: %v", r13bActions(got))
	}
}

func r13bCheckTimeFilter(t *testing.T, got []audit.TimelineEntry) {
	t.Helper()
	if len(got) < 5 {
		t.Fatalf("time filter entries = %d, want shared changes", len(got))
	}
}

func r13bCheckCombinedFilter(t *testing.T, s *testServer, ref string, got []audit.TimelineEntry) {
	t.Helper()
	want := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND actor = 'principal-owner' AND action NOT IN ('protected_read', 'refusal')`, ref)
	if int64(len(got)) != want {
		t.Fatalf("combined entries = %d, want %d", len(got), want)
	}
	for _, entry := range got {
		if entry.Target != ref || entry.Actor != "principal-owner" || entry.TargetType != "registration-application" {
			t.Fatalf("combined filter leaked %+v", entry)
		}
	}
	if r13bActionCount(got, "application_approved") != 0 {
		t.Fatalf("combined actor filter included checker approval: %v", r13bActions(got))
	}
}

func r13bAssertTimelineFilters(t *testing.T, s *testServer, ref string, dbCount int64) {
	t.Helper()
	// Filters individually and combined.
	type filterCase struct {
		name   string
		params url.Values
		check  func([]audit.TimelineEntry)
	}
	from := fixedInstant.Add(-1 * time.Second).Format(time.RFC3339Nano)
	to := fixedInstant.Add(1 * time.Second).Format(time.RFC3339Nano)
	cases := []filterCase{
		{name: "target_type", params: url.Values{"target_type": {"registration-application"}, "limit": {"50"}}, check: func(got []audit.TimelineEntry) {
			r13bCheckTargetTypeFilter(t, got)
		}},
		{name: "target", params: url.Values{"target": {ref}, "limit": {"50"}}, check: func(got []audit.TimelineEntry) {
			r13bCheckTargetFilter(t, got, dbCount)
		}},
		{name: "actor", params: url.Values{"actor": {"principal-owner"}, "limit": {"50"}}, check: func(got []audit.TimelineEntry) {
			r13bCheckActorFilter(t, got)
		}},
		{name: "time", params: url.Values{"from": {from}, "to": {to}, "limit": {"50"}}, check: func(got []audit.TimelineEntry) {
			r13bCheckTimeFilter(t, got)
		}},
		{name: "combined", params: url.Values{
			"target_type": {"registration-application"}, "target": {ref},
			"actor": {"principal-owner"}, "from": {from}, "to": {to}, "limit": {"50"},
		}, check: func(got []audit.TimelineEntry) {
			r13bCheckCombinedFilter(t, s, ref, got)
		}},
	}
	for _, tc := range cases {
		rec := r13aRequest(t, s, tokenAuditorA, http.MethodGet, r13bTimelinePath(tc.params), "", "r13b-filter-"+tc.name)
		assertStatus(t, rec, http.StatusOK)
		page := r13bDecodeTimeline(t, rec.Body.Bytes())
		tc.check(page.Entries)
	}
}

func r13bAssertEmptyTimelineFilters(t *testing.T, s *testServer) {
	t.Helper()
	from := fixedInstant.Add(-1 * time.Second).Format(time.RFC3339Nano)
	to := fixedInstant.Add(1 * time.Second).Format(time.RFC3339Nano)
	emptyFilters := []url.Values{
		{"actor": {"principal-missing"}},
		{"target": {"draft-missing"}},
		{"from": {fixedInstant.Add(time.Hour).Format(time.RFC3339Nano)}},
		{"to": {fixedInstant.Add(-time.Hour).Format(time.RFC3339Nano)}},
		{"target_type": {"unknown-type"}},
		{"from": {to}, "to": {from}},
	}
	for _, params := range emptyFilters {
		rec := r13aRequest(t, s, tokenAuditorA, http.MethodGet, r13bTimelinePath(params), "", "r13b-empty")
		assertStatus(t, rec, http.StatusOK)
		page := r13bDecodeTimeline(t, rec.Body.Bytes())
		if len(page.Entries) != 0 || page.HasMore || page.NextCursor != "" {
			t.Fatalf("unmatched filter %v returned %+v", params, page)
		}
		if !strings.Contains(rec.Body.String(), `"entries":[]`) {
			t.Fatalf("empty page body = %s", rec.Body.String())
		}
	}
}

func TestR13bCase2AccessRecordingWithoutRecursion(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000002", "Ada", "Lovelace"))
	ref := draft.Reference
	dbBefore := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action NOT IN ('protected_read', 'refusal')`, ref)
	accessBefore := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE action = 'protected_read' AND target = 'audit-timeline'`)

	rec := r13aRequest(t, s, tokenAuditorA, http.MethodGet,
		r13bTimelinePath(url.Values{"target_type": {"registration-application"}, "target": {ref}}),
		"", "r13b-access-1")
	assertStatus(t, rec, http.StatusOK)
	page := r13bDecodeTimeline(t, rec.Body.Bytes())
	r13bAssertFirstTimelineReadRecorded(t, s, ref, page, dbBefore, accessBefore)
	r13bAssertSecondTimelineReadRecorded(t, s, ref, dbBefore, accessBefore)
}

func r13bAssertFirstTimelineReadRecorded(t *testing.T, s *testServer, ref string, page audit.TimelinePage, dbBefore, accessBefore int64) {
	t.Helper()
	if int64(len(page.Entries)) != dbBefore || r13bActionCount(page.Entries, "draft_created") != 1 {
		t.Fatalf("timeline page = %+v", page.Entries)
	}
	for _, entry := range page.Entries {
		if entry.Action == audit.ActionProtectedRead || entry.Action == audit.ActionRefusal {
			t.Fatalf("access evidence appeared in business timeline: %+v", entry)
		}
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE request_id = 'r13b-access-1' AND action = 'protected_read' AND purpose = 'read_timeline'`); got != 1 {
		t.Fatalf("timeline access audit rows = %d, want 1", got)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE request_id = 'r13b-access-1' AND actor = 'principal-auditor-a' AND office = 'A' AND target = $1 AND target_kind = 'audit-timeline' AND recorded_at = $2`,
		ref, fixedInstant); got != 1 {
		t.Fatalf("timeline access identity rows = %d, want 1", got)
	}
	scope := scalarString(t, s.store,
		`SELECT scope FROM audit_record WHERE request_id = 'r13b-access-1' AND purpose = 'read_timeline'`)
	for _, want := range []string{"target_type=registration-application", "target=" + ref, "limit=50"} {
		if !strings.Contains(scope, want) {
			t.Fatalf("timeline access scope %q missing %q", scope, want)
		}
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE correlation_reference = 'r13b-access-1' AND action = 'protected_read' AND target = 'audit-timeline'`); got != 1 {
		t.Fatalf("timeline access history rows = %d, want 1", got)
	}
	// One read produces exactly one access event, with no recursive reads.
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE action = 'protected_read' AND target = 'audit-timeline'`); got != accessBefore+1 {
		t.Fatalf("timeline access rows after one read = %d, want %d", got, accessBefore+1)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action NOT IN ('protected_read', 'refusal')`, ref); got != dbBefore {
		t.Fatalf("business rows changed after timeline read: %d -> %d", dbBefore, got)
	}
}

func r13bAssertSecondTimelineReadRecorded(t *testing.T, s *testServer, ref string, dbBefore, accessBefore int64) {
	t.Helper()
	// A second read records its own single access event and still no recursion.
	rec2 := r13aRequest(t, s, tokenAuditorA, http.MethodGet,
		r13bTimelinePath(url.Values{"target_type": {"registration-application"}, "target": {ref}}),
		"", "r13b-access-2")
	assertStatus(t, rec2, http.StatusOK)
	page2 := r13bDecodeTimeline(t, rec2.Body.Bytes())
	if int64(len(page2.Entries)) != dbBefore {
		t.Fatalf("second page entries = %d, want %d", len(page2.Entries), dbBefore)
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM history_record WHERE action = 'protected_read' AND target = 'audit-timeline'`); got != accessBefore+2 {
		t.Fatalf("timeline access rows after two reads = %d, want %d", got, accessBefore+2)
	}
}

func TestR13bCase3AuthorizationAndProgress(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000002", "Ada", "Lovelace"))
	ref := draft.Reference

	r13bAssertApplicantTimelineDenied(t, s, ref)
	r13bAssertInScopeAuditorAllowed(t, s, ref)
	r13bAssertOutOfScopeAuditorDenied(t, s)
	r13bAssertApplicantProgressAllowed(t, s, ref)
}

func r13bAssertApplicantTimelineDenied(t *testing.T, s *testServer, ref string) {
	t.Helper()
	// Applicant requesting internal timeline detail is denied without disclosure.
	deniedRec := r13aRequest(t, s, tokenOwner, http.MethodGet,
		r13bTimelinePath(url.Values{"target": {ref}}), "", "r13b-denied-applicant")
	assertStatus(t, deniedRec, http.StatusForbidden)
	problem := decodeProblem(t, deniedRec)
	if problem.Status != http.StatusForbidden || problem.Detail != "forbidden" {
		t.Fatalf("applicant timeline problem = %+v", problem)
	}
	deniedBody := deniedRec.Body.String()
	for _, forbidden := range []string{ref, "draft_created", "principal-owner", "principal-auditor-a"} {
		if strings.Contains(deniedBody, forbidden) {
			t.Fatalf("denied timeline response leaked %q: %s", forbidden, deniedBody)
		}
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE request_id = 'r13b-denied-applicant' AND action = 'refusal' AND outcome = 'denied' AND purpose = 'read_timeline' AND actor = 'principal-owner' AND target = 'audit-timeline'`); got != 1 {
		t.Fatalf("applicant denial audit rows = %d, want 1", got)
	}
}

func r13bAssertInScopeAuditorAllowed(t *testing.T, s *testServer, ref string) {
	t.Helper()
	// In-scope auditor is allowed.
	inScope := r13aRequest(t, s, tokenAuditorA, http.MethodGet,
		r13bTimelinePath(url.Values{"target_type": {"registration-application"}, "target": {ref}}), "", "r13b-in-scope")
	assertStatus(t, inScope, http.StatusOK)
	if page := r13bDecodeTimeline(t, inScope.Body.Bytes()); r13bActionCount(page.Entries, "draft_created") != 1 {
		t.Fatalf("in-scope timeline = %+v", page.Entries)
	}
}

func r13bAssertOutOfScopeAuditorDenied(t *testing.T, s *testServer) {
	t.Helper()
	// Out-of-scope auditor targeting office B is denied.
	south := individualWith("000000021", "South", "Person")
	south["addresses"] = []any{map[string]any{
		"use": "physical", "first_line": "1 South St", "locality": "Town",
		"region": "SOUTH", "postal_code": "54321", "country": "HOME",
	}}
	officeB := createDraft(t, s, tokenOwner, "individual", "full", south)
	if officeB.Office != "B" {
		t.Fatalf("south draft office = %q, want B", officeB.Office)
	}
	outOfScope := r13aRequest(t, s, tokenAuditorA, http.MethodGet,
		r13bTimelinePath(url.Values{"target": {officeB.Reference}}), "", "r13b-out-of-scope")
	assertStatus(t, outOfScope, http.StatusForbidden)
	if strings.Contains(outOfScope.Body.String(), officeB.Reference) || strings.Contains(outOfScope.Body.String(), "draft_created") {
		t.Fatalf("out-of-scope denial leaked content: %s", outOfScope.Body.String())
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE request_id = 'r13b-out-of-scope' AND action = 'refusal' AND outcome = 'denied' AND purpose = 'read_timeline' AND actor = 'principal-auditor-a'`); got != 1 {
		t.Fatalf("out-of-scope denial audit rows = %d, want 1", got)
	}
}

func r13bAssertApplicantProgressAllowed(t *testing.T, s *testServer, ref string) {
	t.Helper()
	// Applicant-safe progress is allowed for the owner and contains no internal
	// fields, actor/office internals or access evidence.
	progressRec := r13aRequest(t, s, tokenOwner, http.MethodGet,
		r13bProgressPath(ref, "registration-application"), "", "r13b-progress-owner")
	assertStatus(t, progressRec, http.StatusOK)
	progress := r13bDecodeProgress(t, progressRec.Body.Bytes())
	if progress.Target != ref || len(progress.Progress) == 0 || progress.Progress[0].Action != "draft_created" {
		t.Fatalf("progress = %+v", progress)
	}
	progressBody := progressRec.Body.String()
	for _, forbidden := range []string{
		"actor", "office", "channel", "reason", "purpose", "correlation_reference",
		"target_kind", "changed_fields", "principal-owner", "principal-auditor-a",
		"protected_read", "refusal", "audit-timeline", "applicant-progress",
	} {
		if strings.Contains(progressBody, forbidden) {
			t.Fatalf("applicant-safe progress leaked %q: %s", forbidden, progressBody)
		}
	}
	if got := scalarInt(t, s.store,
		`SELECT count(*) FROM audit_record WHERE request_id = 'r13b-progress-owner' AND action = 'protected_read' AND purpose = 'read_progress' AND target = $1 AND target_kind = 'applicant-progress'`,
		ref); got != 1 {
		t.Fatalf("progress access rows = %d, want 1", got)
	}
	// Another applicant cannot read the target's progress.
	otherRec := r13aRequest(t, s, tokenOther, http.MethodGet,
		r13bProgressPath(ref, ""), "", "r13b-progress-other")
	assertStatus(t, otherRec, http.StatusNotFound)
	if strings.Contains(otherRec.Body.String(), ref) || strings.Contains(otherRec.Body.String(), "draft_created") {
		t.Fatalf("other applicant progress leaked content: %s", otherRec.Body.String())
	}
}

func r13bAssertMutationMethodsRefused(t *testing.T, s *testServer, ref string) {
	t.Helper()
	for _, token := range []string{tokenOwner, tokenMakerA, tokenCheckerA, tokenAuditorA, tokenService} {
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
			for _, path := range []string{
				"/api/v1/audit/timeline",
				r13bProgressPath(ref, "registration-application"),
			} {
				rec := r13aRequest(t, s, token, method, path, `{}`, "r13b-mutate")
				assertStatus(t, rec, http.StatusMethodNotAllowed)
				if allow := rec.Header().Get("Allow"); allow != http.MethodGet {
					t.Fatalf("%s %s Allow = %q, want GET", method, path, allow)
				}
			}
		}
	}
}

func TestR13bCase4NoTrailMutationPath(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", individualWith("000000002", "Ada", "Lovelace"))
	ref := draft.Reference
	assertStatus(t, r13aRequest(t, s, tokenAuditorA, http.MethodGet,
		r13bTimelinePath(url.Values{"target": {ref}}), "", "r13b-seed-read"), http.StatusOK)

	historyBefore := scalarString(t, s.store,
		`SELECT COALESCE(jsonb_agg(to_jsonb(r) ORDER BY r.id), '[]'::jsonb)::text FROM history_record r`)
	auditBefore := scalarString(t, s.store,
		`SELECT COALESCE(jsonb_agg(to_jsonb(r) ORDER BY r.id), '[]'::jsonb)::text FROM audit_record r`)
	r13bAssertMutationMethodsRefused(t, s, ref)
	if scalarString(t, s.store,
		`SELECT COALESCE(jsonb_agg(to_jsonb(r) ORDER BY r.id), '[]'::jsonb)::text FROM history_record r`) != historyBefore {
		t.Fatal("history_record changed across rejected transport mutations")
	}
	if scalarString(t, s.store,
		`SELECT COALESCE(jsonb_agg(to_jsonb(r) ORDER BY r.id), '[]'::jsonb)::text FROM audit_record r`) != auditBefore {
		t.Fatal("audit_record changed across rejected transport mutations")
	}
	if _, err := s.store.Exec(t.Context(), `UPDATE history_record SET action = 'tampered'`); err == nil {
		t.Fatal("history_record update succeeded")
	}
	if _, err := s.store.Exec(t.Context(), `DELETE FROM audit_record`); err == nil {
		t.Fatal("audit_record delete succeeded")
	}
	if ref == "" || draft.Reference != ref {
		t.Fatal("draft reference missing")
	}
}
