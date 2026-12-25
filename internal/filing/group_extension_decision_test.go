package filing_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func f5lSupervisorA2() auth.Principal {
	return auth.Principal{
		ID: "principal-supervisor-a2", Roles: []auth.Role{auth.RoleSupervisor},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func f5lSupervisorB() auth.Principal {
	return auth.Principal{
		ID: "principal-supervisor-b", Roles: []auth.Role{auth.RoleSupervisor},
		Office: "B", Offices: []auth.Office{"B"}, Segments: []string{"small"},
	}
}

func newF5lFixtureWithBase(t *testing.T) (*f5kFixture, string) {
	t.Helper()
	base := storetest.MigratedURL(t)
	registry, err := store.New(t.Context(), base)
	if err != nil {
		t.Fatalf("open registry store: %v", err)
	}
	t.Cleanup(registry.Close)
	if err := registry.Init(t.Context()); err != nil {
		t.Fatalf("apply registry migrations: %v", err)
	}
	st, err := store.New(t.Context(), base,
		store.WithSchema(filing.Schema),
		store.WithRuntimeRole(filing.RuntimeRole),
		store.WithVersionTable(filing.VersionTable),
		store.WithMigrations(filing.Migrations()),
		store.WithFilingSchemaBootstrap(),
	)
	if err != nil {
		t.Fatalf("open filing store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(t.Context()); err != nil {
		t.Fatalf("apply filing migrations: %v", err)
	}
	c := newDailyTestClock(f2fStart)
	pack, err := countrypack.Default(clock.NewFixedClock(f2fStart))
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	return &f5kFixture{f2fFixture: &f2fFixture{
		t: t, handler: filing.NewRequestHandler(st, pack, c),
		st: st, clock: c, pack: pack,
	}}, base
}

func f5lSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		             FROM request r), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.request, h.sequence)
		             FROM request_history h), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(v)::text, ',' ORDER BY v.request, v.voter)
		             FROM request_vote v), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(c)::text, ',' ORDER BY c.request, c.principal)
		             FROM request_contributor c), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(m)::text, ',' ORDER BY m.id)
		             FROM group_extension_member m), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		             FROM obligation o), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.obligation, h.sequence)
		             FROM obligation_history h), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(e)::text, ',' ORDER BY e.request, e.obligation)
		             FROM obligation_extension e), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(ob)::text, ',' ORDER BY ob.event_id)
		             FROM outbox ob), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("snapshot group extension decision state: %v", err)
	}
	return snapshot
}

func f5lAssertUnchanged(t *testing.T, st *store.Store, before string) {
	t.Helper()
	if after := f5lSnapshot(t, st); after != before {
		t.Fatalf("refusal changed group extension decision state:\nbefore=%s\nafter=%s",
			before, after)
	}
}

func f5lSeedMembers(t *testing.T, f *f5kFixture, count int) ([]string, []string) {
	t.Helper()
	tins := make([]string, 0, count)
	obligations := make([]string, 0, count)
	for i := range count {
		ref := fmt.Sprintf("ob-f5k-%d", i)
		tins = append(tins, f5kSeedMember(t, f, i, int64(70001+i*100),
			"A", "small", f5kOpenObligation(ref)))
		obligations = append(obligations, ref)
	}
	return tins, obligations
}

func f5lPropose(t *testing.T, f *f5kFixture, tins ...string) filing.RequestView {
	t.Helper()
	rec := f5kPropose(t, f.f2fFixture, f5kMakerA(), f5kBody("vat_monthly",
		f5kPeriodStart, f5kNewDueDate, "Regional flood delayed records", tins...))
	return decodeF2fView(t, rec, http.StatusCreated)
}

func f5lApprove(t *testing.T, f *f5kFixture, ref string) filing.RequestView {
	t.Helper()
	rec := f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
		"/api/v1/filing-requests/"+ref+"/decision",
		`{"decision":"approve","revision":1}`)
	return decodeF2fView(t, rec, http.StatusOK)
}

func f5lReadMembers(t *testing.T, f *f5kFixture, ref string) []filing.GroupExtensionMemberView {
	t.Helper()
	return f5kDecodeMembers(t, f5kReadMembers(t, f.f2fFixture, f5kMakerA(), ref))
}

func f5lEventPayloads[T any](t *testing.T, st *store.Store, action string) []T {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1 ORDER BY event_id`,
		filing.EventType(action))
	if err != nil {
		t.Fatalf("read %s events: %v", action, err)
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan %s event: %v", action, err)
		}
		var payload T
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode %s event: %v", action, err)
		}
		out = append(out, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate %s events: %v", action, err)
	}
	return out
}

func f5lObligationState(t *testing.T, st *store.Store, ref string) (due, extended, state string, revision int) {
	t.Helper()
	if err := st.QueryRow(t.Context(),
		`SELECT effective_due_date, extended_due_date, state, revision
		 FROM obligation WHERE reference = $1`, ref).
		Scan(&due, &extended, &state, &revision); err != nil {
		t.Fatalf("read obligation %s: %v", ref, err)
	}
	return due, extended, state, revision
}

func TestF5lApprovesEightEligibleMembersTogetherWithDecisionNotices(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	tins, obligations := f5lSeedMembers(t, f, 8)
	view := f5lPropose(t, f, tins...)

	approved := f5lApprove(t, f, view.Reference)
	assertF5lApprovedRequest(t, approved)
	f5lAssertAllEligibleMembers(t, f5lReadMembers(t, f, view.Reference), tins, obligations)
	f5lAssertAllObligationsMoved(t, f.st, obligations, f5kNewDueDate, 2)
	assertF5lExtensionHistory(t, f.st, obligations, view.Reference)
	assertF5lExtensionRows(t, f.st, view.Reference, obligations)
	if got := readCount(t, f.st, `SELECT count(*) FROM request_vote`); got != 1 {
		t.Fatalf("votes = %d, want 1", got)
	}
	assertF5lApprovalEvents(t, f, view.Reference, obligations, tins)
}

func assertF5lApprovedRequest(t *testing.T, approved filing.RequestView) {
	t.Helper()
	if approved.State != filing.RequestStateApproved || approved.Revision != 2 ||
		len(approved.History) != 2 {
		t.Fatalf("approved group request = %+v", approved)
	}
	assertF2fHistoryRow(t, approved.History[1], 2, "proposed", "approved",
		"approved", "principal-supervisor-a")
}

func f5lAssertAllEligibleMembers(t *testing.T, members []filing.GroupExtensionMemberView,
	tins, obligations []string,
) {
	t.Helper()
	if len(members) != len(tins) {
		t.Fatalf("members = %d, want %d", len(members), len(tins))
	}
	for i, member := range members {
		want := filing.GroupExtensionMemberView{
			Tin: tins[i], Obligation: obligations[i],
			Eligibility:     filing.GroupEligibilityEligible,
			PreviousDueDate: f5kDueDate, NewDueDate: f5kNewDueDate,
		}
		f5kAssertMemberEquals(t, i, member, want)
	}
}

func f5lAssertAllObligationsMoved(t *testing.T, st *store.Store,
	obligations []string, due string, revision int,
) {
	t.Helper()
	for _, ref := range obligations {
		gotDue, extended, state, gotRevision := f5lObligationState(t, st, ref)
		if gotDue != due || extended != due || state != "open" || gotRevision != revision {
			t.Fatalf("obligation %s = due %s extended %s state %s rev %d",
				ref, gotDue, extended, state, gotRevision)
		}
	}
}

func assertF5lExtensionHistory(t *testing.T, st *store.Store,
	obligations []string, requestRef string,
) {
	t.Helper()
	if got := readCount(t, st, `SELECT count(*) FROM obligation_history`); got != len(obligations) {
		t.Fatalf("obligation history rows = %d, want %d", got, len(obligations))
	}
	for _, ref := range obligations {
		var from, to, cause, source, actor string
		if err := st.QueryRow(t.Context(),
			`SELECT from_state, to_state, cause, source_event, actor
			 FROM obligation_history WHERE obligation = $1`, ref).
			Scan(&from, &to, &cause, &source, &actor); err != nil {
			t.Fatalf("read history for %s: %v", ref, err)
		}
		if from != "open" || to != "open" || cause != "extension" ||
			source != requestRef || actor != "principal-supervisor-a" {
			t.Fatalf("history %s = %s->%s %s %s %s", ref, from, to, cause, source, actor)
		}
	}
}

func assertF5lExtensionRows(t *testing.T, st *store.Store,
	requestRef string, obligations []string,
) {
	t.Helper()
	if got := readCount(t, st, `SELECT count(*) FROM obligation_extension`); got != len(obligations) {
		t.Fatalf("extension rows = %d, want %d", got, len(obligations))
	}
	for _, ref := range obligations {
		var previous, next, category string
		var override bool
		if err := st.QueryRow(t.Context(),
			`SELECT previous_due_date, new_due_date, override, reason_category
			 FROM obligation_extension WHERE request = $1 AND obligation = $2`,
			requestRef, ref).Scan(&previous, &next, &override, &category); err != nil {
			t.Fatalf("read extension row for %s: %v", ref, err)
		}
		if previous != f5kDueDate || next != f5kNewDueDate || override || category != "extension" {
			t.Fatalf("extension row %s = %s->%s override=%v category=%s",
				ref, previous, next, override, category)
		}
	}
}

func assertF5lApprovalEvents(t *testing.T, f *f5kFixture, requestRef string,
	obligations, tins []string,
) {
	t.Helper()
	if got := readCount(t, f.st, `SELECT count(*) FROM outbox`); got != 16 {
		t.Fatalf("outbox events = %d, want 16", got)
	}
	dueEvents := f5lEventPayloads[filing.ObligationDueDateChangedPayload](t, f.st,
		filing.ActionObligationDueDateChanged)
	if len(dueEvents) != 8 {
		t.Fatalf("due date events = %d, want 8", len(dueEvents))
	}
	dueByObligation := make(map[string]filing.ObligationDueDateChangedPayload, 8)
	for _, event := range dueEvents {
		dueByObligation[event.Obligation] = event
	}
	decisionEvents := f5lEventPayloads[filing.ExtensionDecisionPayload](t, f.st,
		filing.ActionFilingExtensionDecision)
	if len(decisionEvents) != 8 {
		t.Fatalf("decision events = %d, want 8", len(decisionEvents))
	}
	decisionByObligation := make(map[string]filing.ExtensionDecisionPayload, 8)
	for _, event := range decisionEvents {
		decisionByObligation[event.Obligation] = event
	}
	for i, obligation := range obligations {
		due := dueByObligation[obligation]
		if due.PreviousDueDate != f5kDueDate || due.NewDueDate != f5kNewDueDate ||
			due.Cause != filing.ObligationDueDateCauseExtension {
			t.Fatalf("due event %s = %+v", obligation, due)
		}
		decision := decisionByObligation[obligation]
		if decision.Request != requestRef || decision.Obligation != obligation ||
			decision.RegistrationReference != fmt.Sprintf("typereg-f5k-%d", i) ||
			decision.TaxpayerReference != "taxpayer-"+tins[i] ||
			decision.ReturnType != "vat_monthly" ||
			decision.PeriodStart != f5kPeriodStart || decision.PeriodEnd != "2027-01-15" ||
			decision.Decision != filing.RequestStateApproved ||
			decision.PreviousDueDate != f5kDueDate || decision.NewDueDate != f5kNewDueDate {
			t.Fatalf("decision event %s = %+v", obligation, decision)
		}
	}
}

func TestF5lSkipsMemberThatFiledBetweenProposalAndApproval(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	tins, obligations := f5lSeedMembers(t, f, 8)
	view := f5lPropose(t, f, tins...)

	skipped := obligations[4]
	if _, err := f.st.Exec(t.Context(),
		`UPDATE obligation
		 SET state = 'filed', filed_return = 'return-before-approval', revision = revision + 1
		 WHERE reference = $1`, skipped); err != nil {
		t.Fatalf("mark member filed: %v", err)
	}
	approved := f5lApprove(t, f, view.Reference)
	if approved.State != filing.RequestStateApproved || approved.Revision != 2 {
		t.Fatalf("approved group request = %+v", approved)
	}
	f5lAssertOneSkippedMember(t, f5lReadMembers(t, f, view.Reference), tins, obligations)
	f5lAssertSevenMovedOneSkipped(t, f.st, obligations)
	if got := readCount(t, f.st, `SELECT count(*) FROM obligation_extension`); got != 7 {
		t.Fatalf("extension rows = %d, want 7", got)
	}
	if got := readCount(t, f.st,
		`SELECT count(*) FROM obligation_history WHERE obligation = $1`, skipped); got != 0 {
		t.Fatalf("skipped obligation history rows = %d, want 0", got)
	}
	f5lAssertSkippedMemberEvents(t, f, skipped)
}

func f5lAssertOneSkippedMember(t *testing.T, members []filing.GroupExtensionMemberView,
	tins, obligations []string,
) {
	t.Helper()
	if len(members) != len(tins) {
		t.Fatalf("members = %d, want %d", len(members), len(tins))
	}
	for i, member := range members {
		if i == 4 {
			want := filing.GroupExtensionMemberView{
				Tin: tins[i], Obligation: obligations[i],
				Eligibility:     filing.GroupEligibilityIneligible,
				Reason:          filing.GroupReasonAlreadyFiled,
				PreviousDueDate: f5kDueDate,
			}
			f5kAssertMemberEquals(t, i, member, want)
			continue
		}
		want := filing.GroupExtensionMemberView{
			Tin: tins[i], Obligation: obligations[i],
			Eligibility:     filing.GroupEligibilityEligible,
			PreviousDueDate: f5kDueDate, NewDueDate: f5kNewDueDate,
		}
		f5kAssertMemberEquals(t, i, member, want)
	}
}

func f5lAssertSevenMovedOneSkipped(t *testing.T, st *store.Store, obligations []string) {
	t.Helper()
	for i, ref := range obligations {
		due, extended, state, revision := f5lObligationState(t, st, ref)
		if i == 4 {
			if due != f5kDueDate || extended != "" || state != "filed" || revision != 2 {
				t.Fatalf("skipped obligation %s = due %s extended %s state %s rev %d",
					ref, due, extended, state, revision)
			}
			continue
		}
		if due != f5kNewDueDate || extended != f5kNewDueDate || state != "open" || revision != 2 {
			t.Fatalf("moved obligation %s = due %s extended %s state %s rev %d",
				ref, due, extended, state, revision)
		}
	}
}

func f5lAssertSkippedMemberEvents(t *testing.T, f *f5kFixture, skipped string) {
	t.Helper()
	if got := readCount(t, f.st, `SELECT count(*) FROM outbox`); got != 14 {
		t.Fatalf("outbox events = %d, want 14", got)
	}
	dueEvents := f5lEventPayloads[filing.ObligationDueDateChangedPayload](t, f.st,
		filing.ActionObligationDueDateChanged)
	if len(dueEvents) != 7 {
		t.Fatalf("due date events = %d, want 7", len(dueEvents))
	}
	decisionEvents := f5lEventPayloads[filing.ExtensionDecisionPayload](t, f.st,
		filing.ActionFilingExtensionDecision)
	if len(decisionEvents) != 7 {
		t.Fatalf("decision events = %d, want 7", len(decisionEvents))
	}
	for _, event := range decisionEvents {
		if event.Obligation == skipped {
			t.Fatalf("skipped obligation received decision event: %+v", event)
		}
	}
}

func TestF5lSkipsMembersThatBecameIneligibleForEachRecordedReason(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	tins, obligations := f5lSeedMembers(t, f, 4)
	view := f5lPropose(t, f, tins...)

	if _, err := f.st.Exec(t.Context(),
		`UPDATE obligation SET state = 'cancelled', cancel_reason = 'suspension'
		 WHERE reference = $1`, obligations[0]); err != nil {
		t.Fatalf("cancel member obligation: %v", err)
	}
	if _, err := f.st.Exec(t.Context(),
		`UPDATE obligation SET extended_due_date = $2 WHERE reference = $1`,
		obligations[1], f5kNewDueDate); err != nil {
		t.Fatalf("mark member at extension limit: %v", err)
	}
	if _, err := f.st.Exec(t.Context(),
		`UPDATE registration_view SET office = 'B' WHERE registration_reference = 'typereg-f5k-2'`); err != nil {
		t.Fatalf("move member out of scope: %v", err)
	}
	if _, err := f.st.Exec(t.Context(),
		`UPDATE group_extension_member SET obligation = 'ob-missing'
		 WHERE request = $1 AND tin = $2`, view.Reference, tins[3]); err != nil {
		t.Fatalf("clear member obligation: %v", err)
	}
	approved := f5lApprove(t, f, view.Reference)
	if approved.State != filing.RequestStateApproved {
		t.Fatalf("approved group request = %+v", approved)
	}
	members := f5lReadMembers(t, f, view.Reference)
	if len(members) != 4 {
		t.Fatalf("members = %d, want 4", len(members))
	}
	wantReasons := []string{
		filing.GroupReasonCancelled,
		filing.GroupReasonExtensionLimit,
		filing.GroupReasonOutsideScope,
		filing.GroupReasonNoObligation,
	}
	for i, member := range members {
		if member.Eligibility != filing.GroupEligibilityIneligible ||
			member.Reason != wantReasons[i] || member.NewDueDate != "" {
			t.Fatalf("member %d = %+v, want ineligible %s", i, member, wantReasons[i])
		}
	}
	if got := readCount(t, f.st, `SELECT count(*) FROM obligation_extension`); got != 0 {
		t.Fatalf("extension rows = %d, want 0", got)
	}
	if got := readCount(t, f.st, `SELECT count(*) FROM outbox`); got != 0 {
		t.Fatalf("outbox events = %d, want 0", got)
	}
	for i, ref := range obligations[:3] {
		due, extended, _, _ := f5lObligationState(t, f.st, ref)
		wantExtended := ""
		if i == 1 {
			wantExtended = f5kNewDueDate
		}
		if due != f5kDueDate || extended != wantExtended {
			t.Fatalf("unchanged obligation %s = due %s extended %s, want extended %q",
				ref, due, extended, wantExtended)
		}
	}
}

func TestF5lRollsBackAllMembersWhenTheFifthUpdateFails(t *testing.T) {
	t.Parallel()
	f, base := newF5lFixtureWithBase(t)
	tins, obligations := f5lSeedMembers(t, f, 8)
	view := f5lPropose(t, f, tins...)
	installF5lMemberFailure(t, base, obligations[4])

	before := f5lSnapshot(t, f.st)
	rec := f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
		"/api/v1/filing-requests/"+view.Reference+"/decision",
		`{"decision":"approve"}`)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("failed group approval status = %d body=%s", rec.Code, rec.Body.String())
	}
	f5lAssertUnchanged(t, f.st, before)
	if got := readCount(t, f.st,
		`SELECT count(*) FROM request WHERE reference = $1 AND state = 'proposed'`,
		view.Reference); got != 1 {
		t.Fatalf("request no longer proposed after rollback: count = %d", got)
	}
}

func installF5lMemberFailure(t *testing.T, baseURL, obligation string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), baseURL)
	if err != nil {
		t.Fatalf("connect admin for failure trigger: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(t.Context()) })
	if _, err := conn.Exec(t.Context(),
		`CREATE FUNCTION filing.filing_test_fail_group_member() RETURNS trigger
		 LANGUAGE plpgsql AS $$
		 BEGIN
		     IF NEW.reference = `+quoteLiteral(obligation)+` THEN
		         RAISE EXCEPTION 'injected group member failure';
		     END IF;
		     RETURN NEW;
		 END
		 $$`); err != nil {
		t.Fatalf("create failure function: %v", err)
	}
	if _, err := conn.Exec(t.Context(),
		`CREATE TRIGGER filing_test_fail_group_member_trigger
		 BEFORE UPDATE ON filing.obligation FOR EACH ROW
		 EXECUTE FUNCTION filing.filing_test_fail_group_member()`); err != nil {
		t.Fatalf("create failure trigger: %v", err)
	}
}

func quoteLiteral(value string) string {
	return "'" + value + "'"
}

type f5lEndDecisionCase struct {
	name      string
	decision  string
	reason    string
	wantState string
}

func TestF5lRejectAndSendBackPublishPerTaxpayerDecisionsWithoutMovingDates(t *testing.T) {
	t.Parallel()
	for _, tc := range []f5lEndDecisionCase{
		{"reject", filing.RequestDecisionReject, "Not justified", filing.RequestStateRejected},
		{"send_back", filing.RequestDecisionSendBack, "Please clarify", filing.RequestStateSentBack},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f5lAssertEndDecision(t, tc)
		})
	}
}

func f5lAssertEndDecision(t *testing.T, tc f5lEndDecisionCase) {
	t.Helper()
	f := newF5kFixture(t)
	tins, obligations := f5lSeedMembers(t, f, 2)
	view := f5lPropose(t, f, tins...)
	body := fmt.Sprintf(`{"decision":%q,"reason":%q}`, tc.decision, tc.reason)
	rec := f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
		"/api/v1/filing-requests/"+view.Reference+"/decision", body)
	decided := decodeF2fView(t, rec, http.StatusOK)
	if decided.State != tc.wantState || decided.Revision != 2 || len(decided.History) != 2 {
		t.Fatalf("decided group request = %+v", decided)
	}
	for _, ref := range obligations {
		due, extended, _, _ := f5lObligationState(t, f.st, ref)
		if due != f5kDueDate || extended != "" {
			t.Fatalf("obligation %s moved on %s: due %s extended %s",
				ref, tc.decision, due, extended)
		}
	}
	if got := readCount(t, f.st, `SELECT count(*) FROM obligation_extension`); got != 0 {
		t.Fatalf("extension rows = %d, want 0", got)
	}
	if got := readCount(t, f.st,
		`SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionObligationDueDateChanged)); got != 0 {
		t.Fatalf("due date events = %d, want 0", got)
	}
	events := f5lEventPayloads[filing.ExtensionDecisionPayload](t, f.st,
		filing.ActionFilingExtensionDecision)
	if len(events) != 2 {
		t.Fatalf("decision events = %d, want 2", len(events))
	}
	for i, event := range events {
		if event.Obligation != obligations[i] || event.Decision != tc.wantState ||
			event.Request != view.Reference {
			t.Fatalf("decision event %d = %+v", i, event)
		}
	}
}

func TestF5lDecisionRefusalsLeaveStateUnchanged(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	tins, _ := f5lSeedMembers(t, f, 2)
	view := f5lPropose(t, f, tins...)
	before := f5lSnapshot(t, f.st)
	ref := view.Reference
	cases := []struct {
		name    string
		actor   auth.Principal
		target  string
		body    string
		status  int
		pointer string
		reason  string
	}{
		{"checker lacks supervisor role", f1eCheckerA(), ref,
			`{"decision":"approve"}`, http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"supervisor other office", f5lSupervisorB(), ref,
			`{"decision":"approve"}`, http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"proposer separation", f5kMakerA(), ref,
			`{"decision":"approve"}`, http.StatusForbidden, "/decider",
			string(domain.ReasonSeparationOfDuties)},
		{"stale revision", f2gSupervisorA(), ref,
			`{"decision":"approve","revision":2}`, http.StatusConflict, "/revision",
			string(domain.ReasonStaleRevision)},
		{"reject without reason", f2gSupervisorA(), ref,
			`{"decision":"reject"}`, http.StatusUnprocessableEntity, "/reason",
			"reason_required"},
		{"malformed body", f2gSupervisorA(), ref, `{`, http.StatusBadRequest, "", ""},
		{"missing principal", auth.Principal{}, ref,
			`{"decision":"approve"}`, http.StatusUnauthorized, "", ""},
		{"unknown request", f2gSupervisorA(), "request-missing",
			`{"decision":"approve"}`, http.StatusNotFound, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f2fCall(t, f.handler, tc.actor, http.MethodPost,
				"/api/v1/filing-requests/"+tc.target+"/decision", tc.body)
			decodeF2fProblem(t, rec, tc.status, tc.pointer, tc.reason)
			f5lAssertUnchanged(t, f.st, before)
		})
	}
}

func TestF5lSecondDecisionOnApprovedGroupRequestConflicts(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	tins, _ := f5lSeedMembers(t, f, 1)
	view := f5lPropose(t, f, tins...)
	approved := f5lApprove(t, f, view.Reference)
	if approved.State != filing.RequestStateApproved {
		t.Fatalf("approved request = %+v", approved)
	}
	before := f5lSnapshot(t, f.st)
	again := f2fCall(t, f.handler, f5lSupervisorA2(), http.MethodPost,
		"/api/v1/filing-requests/"+view.Reference+"/decision", `{"decision":"approve"}`)
	decodeF2fProblem(t, again, http.StatusConflict, "/request",
		string(domain.ReasonInvalidState))
	f5lAssertUnchanged(t, f.st, before)
}

func TestF5lRejectAndSecondDecisionOnDecidedGroupRequestConflict(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	tins, _ := f5lSeedMembers(t, f, 1)
	view := f5lPropose(t, f, tins...)
	rec := f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
		"/api/v1/filing-requests/"+view.Reference+"/decision",
		`{"decision":"reject","reason":"No supporting reason"}`)
	rejected := decodeF2fView(t, rec, http.StatusOK)
	if rejected.State != filing.RequestStateRejected {
		t.Fatalf("rejected request = %+v", rejected)
	}
	before := f5lSnapshot(t, f.st)
	again := f2fCall(t, f.handler, f5lSupervisorA2(), http.MethodPost,
		"/api/v1/filing-requests/"+view.Reference+"/decision",
		`{"decision":"approve"}`)
	decodeF2fProblem(t, again, http.StatusConflict, "/request",
		string(domain.ReasonInvalidState))
	f5lAssertUnchanged(t, f.st, before)
}

func TestF5lTwoSupervisorsDecidingAtOnceApplyOnce(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	tins, obligations := f5lSeedMembers(t, f, 2)
	view := f5lPropose(t, f, tins...)
	actors := []auth.Principal{f2gSupervisorA(), f5lSupervisorA2()}
	results := make([]int, len(actors))
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range actors {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			<-start
			results[index] = f2fCall(t, f.handler, actors[index], http.MethodPost,
				"/api/v1/filing-requests/"+view.Reference+"/decision",
				`{"decision":"approve"}`).Code
		}(i)
	}
	close(start)
	wg.Wait()
	succeeded, conflicted := 0, 0
	for _, status := range results {
		switch status {
		case http.StatusOK:
			succeeded++
		case http.StatusConflict:
			conflicted++
		default:
			t.Fatalf("race decision status = %d, want 200 or 409", status)
		}
	}
	if succeeded != 1 || conflicted != 1 {
		t.Fatalf("race results = %d succeeded, %d conflicted, want one each",
			succeeded, conflicted)
	}
	if got := readCount(t, f.st, `SELECT count(*) FROM request_vote`); got != 1 {
		t.Fatalf("race votes = %d, want 1", got)
	}
	if got := readCount(t, f.st, `SELECT count(*) FROM obligation_extension`); got != 2 {
		t.Fatalf("race extension rows = %d, want 2", got)
	}
	if got := readCount(t, f.st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionObligationDueDateChanged)); got != 2 {
		t.Fatalf("race due date events = %d, want 2", got)
	}
	if got := readCount(t, f.st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingExtensionDecision)); got != 2 {
		t.Fatalf("race decision events = %d, want 2", got)
	}
	for _, ref := range obligations {
		due, extended, state, revision := f5lObligationState(t, f.st, ref)
		if due != f5kNewDueDate || extended != f5kNewDueDate || state != "open" || revision != 2 {
			t.Fatalf("race obligation %s = due %s extended %s state %s rev %d",
				ref, due, extended, state, revision)
		}
	}
}

func TestF5lApprovesPackLimitGroupInOneTransaction(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	const count = 450
	tins, obligations := f5lSeedMembers(t, f, count)
	view := f5lPropose(t, f, tins...)
	approved := f5lApprove(t, f, view.Reference)
	if approved.State != filing.RequestStateApproved || approved.Revision != 2 {
		t.Fatalf("approved pack-limit group request = %+v", approved)
	}
	if got := readCount(t, f.st, `SELECT count(*) FROM group_extension_member
		WHERE request = $1 AND eligibility = 'eligible'`, view.Reference); got != count {
		t.Fatalf("eligible members = %d, want %d", got, count)
	}
	if got := readCount(t, f.st, `SELECT count(*) FROM obligation_extension
		WHERE request = $1`, view.Reference); got != count {
		t.Fatalf("extension rows = %d, want %d", got, count)
	}
	if got := readCount(t, f.st, `SELECT count(*) FROM obligation_history
		WHERE cause = 'extension' AND source_event = $1`, view.Reference); got != count {
		t.Fatalf("extension history rows = %d, want %d", got, count)
	}
	if got := readCount(t, f.st, `SELECT count(*) FROM obligation
		WHERE effective_due_date = $1 AND extended_due_date = $1 AND revision = 2`,
		f5kNewDueDate); got != count {
		t.Fatalf("moved obligations = %d, want %d", got, count)
	}
	if got := readCount(t, f.st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionObligationDueDateChanged)); got != count {
		t.Fatalf("due date events = %d, want %d", got, count)
	}
	if got := readCount(t, f.st, `SELECT count(*) FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionFilingExtensionDecision)); got != count {
		t.Fatalf("decision events = %d, want %d", got, count)
	}
	for _, ref := range obligations {
		due, extended, state, revision := f5lObligationState(t, f.st, ref)
		if due != f5kNewDueDate || extended != f5kNewDueDate || state != "open" || revision != 2 {
			t.Fatalf("pack-limit obligation %s = due %s extended %s state %s rev %d",
				ref, due, extended, state, revision)
		}
	}
}

func TestF5lMalformedStoredGroupPayloadFailsCleanly(t *testing.T) {
	t.Parallel()
	for name, payload := range map[string]string{
		"malformed":   `{"new_due_date":123}`,
		"invalid due": `{"return_type":"vat_monthly","period_start":"2026-12-15","new_due_date":"not-a-day"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newF5kFixture(t)
			tins, _ := f5lSeedMembers(t, f, 1)
			view := f5lPropose(t, f, tins...)
			if _, err := f.st.Exec(t.Context(),
				`UPDATE request SET payload = $2::jsonb WHERE reference = $1`,
				view.Reference, payload); err != nil {
				t.Fatalf("set group payload: %v", err)
			}
			before := f5lSnapshot(t, f.st)
			rec := f2fCall(t, f.handler, f2gSupervisorA(), http.MethodPost,
				"/api/v1/filing-requests/"+view.Reference+"/decision",
				`{"decision":"approve"}`)
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("malformed group payload status = %d body=%s",
					rec.Code, rec.Body.String())
			}
			f5lAssertUnchanged(t, f.st, before)
		})
	}
}
