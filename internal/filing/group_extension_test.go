package filing_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f5kPath        = "/api/v1/group-extension-requests"
	f5kPeriodStart = "2026-12-15"
	f5kNewDueDate  = "2027-02-19"
	f5kDueDate     = "2027-01-20"
)

type f5kFixture struct {
	*f2fFixture
}

func newF5kFixture(t *testing.T) *f5kFixture {
	t.Helper()
	return &f5kFixture{f2fFixture: newF2fFixture(t)}
}

func f5kMakerA() auth.Principal {
	return auth.Principal{
		ID: "principal-maker-a", Roles: []auth.Role{auth.RoleMaker},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func f5kMakerB() auth.Principal {
	return auth.Principal{
		ID: "principal-maker-b", Roles: []auth.Role{auth.RoleMaker},
		Office: "B", Offices: []auth.Office{"B"}, Segments: []string{"small"},
	}
}

func f5kUnassignedMaker() auth.Principal {
	return auth.Principal{
		ID: "principal-maker-unassigned", Roles: []auth.Role{auth.RoleMaker},
		Office: "C", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func f5kTIN(t *testing.T, f *f2fFixture, serial int64) string {
	t.Helper()
	for serial < 99999999 {
		tin, skipped, err := f.pack.TINRule().Issue(serial)
		if err != nil {
			t.Fatalf("issue TIN for serial %d: %v", serial, err)
		}
		if !skipped && tin != "" {
			return tin
		}
		serial++
	}
	t.Fatalf("no issuable TIN after serial %d", serial)
	return ""
}

func f5kBody(returnType, periodStart, newDue, reason string, tins ...string) string {
	members := make([]map[string]string, 0, len(tins))
	for _, tin := range tins {
		members = append(members, map[string]string{"tin": tin})
	}
	body, err := json.Marshal(map[string]any{
		"return_type": returnType, "period_start": periodStart, "new_due_date": newDue,
		"reason": reason, "members": members,
	})
	if err != nil {
		panic(err)
	}
	return string(body)
}

func f5kPropose(t *testing.T, f *f2fFixture, actor auth.Principal, body string) *httptest.ResponseRecorder {
	t.Helper()
	return f2fCall(t, f.handler, actor, http.MethodPost, f5kPath, body)
}

func f5kReadMembers(t *testing.T, f *f2fFixture, actor auth.Principal, ref string) *httptest.ResponseRecorder {
	t.Helper()
	return f2fCall(t, f.handler, actor, http.MethodGet,
		"/api/v1/filing-requests/"+ref+"/members", "")
}

func f5kDecodeMembers(t *testing.T, rec *httptest.ResponseRecorder, want int) []filing.GroupExtensionMemberView {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, want, rec.Body.String())
	}
	var members []filing.GroupExtensionMemberView
	if err := json.Unmarshal(rec.Body.Bytes(), &members); err != nil {
		t.Fatalf("decode group extension members: %v; body=%s", err, rec.Body.String())
	}
	return members
}

func f5kSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		             FROM request r), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.request, h.sequence)
		             FROM request_history h), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(m)::text, ',' ORDER BY m.id)
		             FROM group_extension_member m), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		             FROM obligation o), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.obligation, h.sequence)
		             FROM obligation_history h), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(e)::text, ',' ORDER BY e.request)
		             FROM obligation_extension e), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(ob)::text, ',' ORDER BY ob.event_id)
		             FROM outbox ob), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("snapshot group extension state: %v", err)
	}
	return snapshot
}

func f5kObligationsSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		             FROM obligation o), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(h)::text, ',' ORDER BY h.obligation, h.sequence)
		             FROM obligation_history h), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(e)::text, ',' ORDER BY e.request)
		             FROM obligation_extension e), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(ob)::text, ',' ORDER BY ob.event_id)
		             FROM outbox ob), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("snapshot obligations for group extension: %v", err)
	}
	return snapshot
}

func f5kAssertUnchanged(t *testing.T, st *store.Store, before string) {
	t.Helper()
	if after := f5kSnapshot(t, st); after != before {
		t.Fatalf("refusal changed group extension state:\nbefore=%s\nafter=%s", before, after)
	}
}

func f5kSeedMember(t *testing.T, f *f5kFixture, index int, serial int64,
	office, segment string, ob *f1eObligation,
) string {
	t.Helper()
	tin := f5kTIN(t, f.f2fFixture, serial)
	ref := fmt.Sprintf("typereg-f5k-%d", index)
	owner := fmt.Sprintf("principal-owner-%d", index)
	insertFilingView(t, f.st, ref, tin, owner, office, "vat")
	if segment != "small" {
		if _, err := f.st.Exec(t.Context(),
			`UPDATE registration_view SET segment = $2 WHERE registration_reference = $1`,
			ref, segment); err != nil {
			t.Fatalf("set segment for %s: %v", ref, err)
		}
	}
	if ob != nil {
		o := *ob
		o.registration = ref
		if o.returnType == "" {
			o.returnType = "vat_monthly"
		}
		if o.periodStart == "" {
			o.periodStart = f5kPeriodStart
		}
		if o.opensOn == "" {
			o.opensOn = "2027-01-01"
		}
		if o.statutory == "" {
			o.statutory = f5kDueDate
		}
		if o.effective == "" {
			o.effective = f5kDueDate
		}
		if o.state == "" {
			o.state = "open"
		}
		insertFilingObligation(t, f.st, o)
	}
	return tin
}

func f5kOpenObligation(ref string) *f1eObligation {
	return &f1eObligation{
		ref: ref, returnType: "vat_monthly", periodStart: f5kPeriodStart,
		opensOn: "2027-01-01", statutory: f5kDueDate, effective: f5kDueDate, state: "open",
	}
}

func TestF5kProposesGroupExtensionWithTenMembersAndExactEligibility(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	tins := make([]string, 0, 10)
	for i := range 10 {
		var ob *f1eObligation
		switch i {
		case 8:
			filed := f5kOpenObligation(fmt.Sprintf("ob-f5k-%d", i))
			filed.state = "filed"
			filed.filedReturn = "return-filed"
			ob = filed
		case 9:
			ob = nil
		default:
			ob = f5kOpenObligation(fmt.Sprintf("ob-f5k-%d", i))
		}
		tins = append(tins, f5kSeedMember(t, f, i, int64(10001+i*100), "A", "small", ob))
	}
	beforeObligations := f5kObligationsSnapshot(t, f.st)

	rec := f5kPropose(t, f.f2fFixture, f5kMakerA(), f5kBody("vat_monthly",
		f5kPeriodStart, f5kNewDueDate, "  Regional flood delayed records  ", tins...))
	view := decodeF2fView(t, rec, http.StatusCreated)
	f5kAssertCreatedGroupView(t, rec, view)
	members := f5kDecodeMembers(t, f5kReadMembers(t, f.f2fFixture, f5kMakerA(), view.Reference),
		http.StatusOK)
	eligible, ineligible := f5kAssertTenMembers(t, members, tins)
	if eligible != 8 || ineligible != 2 {
		t.Fatalf("eligible=%d ineligible=%d, want 8 and 2", eligible, ineligible)
	}
	f5kAssertStoredGroupRequest(t, f, view.Reference, beforeObligations)
}

func f5kAssertCreatedGroupView(t *testing.T, rec *httptest.ResponseRecorder, view filing.RequestView) {
	t.Helper()
	if rec.Header().Get("Location") != "/api/v1/filing-requests/"+view.Reference {
		t.Fatalf("Location = %q", rec.Header().Get("Location"))
	}
	checks := []struct{ name, got, want string }{
		{"kind", view.Kind, filing.RequestKindGroupExtension},
		{"subject_kind", view.SubjectKind, filing.RequestSubjectGroupExtension},
		{"subject_reference", view.SubjectReference, view.Reference},
		{"state", view.State, filing.RequestStateProposed},
		{"proposed_by", view.ProposedBy, "principal-maker-a"},
		{"office", view.Office, "A"},
		{"reason", view.Reason, "Regional flood delayed records"},
		{"return_type", view.ReturnType, "vat_monthly"},
		{"period_start", view.PeriodStart, f5kPeriodStart},
		{"new_due_date", view.NewDueDate, f5kNewDueDate},
	}
	for _, check := range checks {
		if check.got != check.want {
			t.Fatalf("%s = %q, want %q; request = %+v", check.name, check.got, check.want, view)
		}
	}
	if view.SubjectRevision != 1 || view.Revision != 1 || len(view.History) != 1 {
		t.Fatalf("group extension request = %+v", view)
	}
	assertF2fHistoryRow(t, view.History[0], 1, "", "proposed", "proposed", "principal-maker-a")
}

func f5kAssertTenMembers(t *testing.T, members []filing.GroupExtensionMemberView,
	tins []string,
) (int, int) {
	t.Helper()
	if len(members) != 10 {
		t.Fatalf("members = %d, want 10", len(members))
	}
	eligible, ineligible := 0, 0
	for i, member := range members {
		if member.Tin != tins[i] {
			t.Fatalf("member %d tin = %s, want %s", i, member.Tin, tins[i])
		}
		want := f5kExpectedTenMember(i)
		f5kAssertMemberEquals(t, i, member, want)
		if want.Eligibility == filing.GroupEligibilityEligible {
			eligible++
		} else {
			ineligible++
		}
	}
	return eligible, ineligible
}

func f5kExpectedTenMember(index int) filing.GroupExtensionMemberView {
	eligible := filing.GroupExtensionMemberView{
		Obligation: fmt.Sprintf("ob-f5k-%d", index), Eligibility: filing.GroupEligibilityEligible,
		PreviousDueDate: f5kDueDate, NewDueDate: f5kNewDueDate,
	}
	if index == 8 {
		return filing.GroupExtensionMemberView{
			Obligation: "ob-f5k-8", Eligibility: filing.GroupEligibilityIneligible,
			Reason: filing.GroupReasonAlreadyFiled, PreviousDueDate: f5kDueDate,
		}
	}
	if index == 9 {
		return filing.GroupExtensionMemberView{
			Eligibility: filing.GroupEligibilityIneligible,
			Reason:      filing.GroupReasonNoObligation,
		}
	}
	return eligible
}

func f5kAssertMemberEquals(t *testing.T, index int, got, want filing.GroupExtensionMemberView) {
	t.Helper()
	tin := got.Tin
	checks := []struct{ name, got, want string }{
		{"eligibility", got.Eligibility, want.Eligibility},
		{"reason", got.Reason, want.Reason},
		{"obligation", got.Obligation, want.Obligation},
		{"previous_due_date", got.PreviousDueDate, want.PreviousDueDate},
		{"new_due_date", got.NewDueDate, want.NewDueDate},
	}
	for _, check := range checks {
		if check.got != check.want {
			t.Fatalf("member %d (%s) %s = %q, want %q", index, tin,
				check.name, check.got, check.want)
		}
	}
}

func f5kAssertStoredGroupRequest(t *testing.T, f *f5kFixture, ref, beforeObligations string) {
	t.Helper()
	if got := readCount(t, f.st, `SELECT count(*) FROM group_extension_member`); got != 10 {
		t.Fatalf("stored members = %d, want 10", got)
	}
	if got := readCount(t, f.st, `SELECT count(*) FROM request_history`); got != 1 {
		t.Fatalf("stored history rows = %d, want 1", got)
	}
	var schedule string
	if err := f.st.QueryRow(t.Context(),
		`SELECT schedule::text FROM request WHERE reference = $1`, ref).Scan(&schedule); err != nil {
		t.Fatalf("read pinned schedule: %v", err)
	}
	if !strings.Contains(schedule, `"role": "supervisor"`) {
		t.Fatalf("pinned schedule = %s, want supervisor approval chain", schedule)
	}
	if after := f5kObligationsSnapshot(t, f.st); after != beforeObligations {
		t.Fatalf("proposal changed obligations or events:\nbefore=%s\nafter=%s",
			beforeObligations, after)
	}
}

func TestF5kRecordsCancelledLimitAndScopeIneligibilityReasons(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	eligible := f5kSeedMember(t, f, 0, 20001, "A", "small", f5kOpenObligation("ob-f5k-eligible"))
	cancelledOb := f5kOpenObligation("ob-f5k-cancelled")
	cancelledOb.state = "cancelled"
	cancelled := f5kSeedMember(t, f, 1, 20102, "A", "small", cancelledOb)
	limitOb := f5kOpenObligation("ob-f5k-limit")
	limitOb.extended = f5kNewDueDate
	limit := f5kSeedMember(t, f, 2, 20203, "A", "small", limitOb)
	outside := f5kSeedMember(t, f, 3, 20304, "B", "small",
		f5kOpenObligation("ob-f5k-outside-office"))
	segment := f5kSeedMember(t, f, 4, 20405, "A", "large",
		f5kOpenObligation("ob-f5k-outside-segment"))
	noObligation := f5kSeedMember(t, f, 5, 20506, "A", "small", nil)

	rec := f5kPropose(t, f.f2fFixture, f5kMakerA(), f5kBody("vat_monthly",
		f5kPeriodStart, f5kNewDueDate, "Disaster relief",
		eligible, cancelled, limit, outside, segment, noObligation))
	view := decodeF2fView(t, rec, http.StatusCreated)
	members := f5kDecodeMembers(t, f5kReadMembers(t, f.f2fFixture, f5kMakerA(), view.Reference),
		http.StatusOK)
	if len(members) != 6 {
		t.Fatalf("members = %d, want 6", len(members))
	}
	want := []struct {
		tin, eligibility, reason, obligation string
	}{
		{eligible, "eligible", "", "ob-f5k-eligible"},
		{cancelled, "ineligible", filing.GroupReasonCancelled, "ob-f5k-cancelled"},
		{limit, "ineligible", filing.GroupReasonExtensionLimit, "ob-f5k-limit"},
		{outside, "ineligible", filing.GroupReasonOutsideScope, ""},
		{segment, "ineligible", filing.GroupReasonOutsideScope, ""},
		{noObligation, "ineligible", filing.GroupReasonNoObligation, ""},
	}
	for i, item := range want {
		got := members[i]
		if got.Tin != item.tin || got.Eligibility != item.eligibility ||
			got.Reason != item.reason || got.Obligation != item.obligation {
			t.Fatalf("member %d = %+v, want %+v", i, got, item)
		}
	}
	if members[0].NewDueDate != f5kNewDueDate || members[2].NewDueDate != "" ||
		members[3].NewDueDate != "" {
		t.Fatalf("member due dates = %+v", members)
	}
}

func TestF5kValidationRefusesBadProposalsAndListsEveryIssue(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	known := f5kSeedMember(t, f, 0, 3001, "A", "small", f5kOpenObligation("ob-f5k-known"))
	unknown := f5kTIN(t, f.f2fFixture, 3999)
	before := f5kSnapshot(t, f.st)

	cases := []struct {
		name    string
		actor   auth.Principal
		body    string
		status  int
		pointer string
		reason  string
	}{
		{"empty list", f5kMakerA(), f5kBody("vat_monthly", f5kPeriodStart, f5kNewDueDate, "Reason"),
			http.StatusUnprocessableEntity, "/members", "member_list_empty"},
		{"missing reason", f5kMakerA(), f5kBody("vat_monthly", f5kPeriodStart, f5kNewDueDate, " ", known),
			http.StatusUnprocessableEntity, "/reason", "reason_required"},
		{"long reason", f5kMakerA(), f5kBody("vat_monthly", f5kPeriodStart, f5kNewDueDate,
			strings.Repeat("x", 501), known),
			http.StatusUnprocessableEntity, "/reason", "too_long"},
		{"missing return type", f5kMakerA(), f5kBody("", f5kPeriodStart, f5kNewDueDate, "Reason", known),
			http.StatusUnprocessableEntity, "/return_type", "required"},
		{"unknown return type", f5kMakerA(), f5kBody("vat_weekly", f5kPeriodStart, f5kNewDueDate, "Reason", known),
			http.StatusUnprocessableEntity, "/return_type", "unknown_code"},
		{"missing period", f5kMakerA(), f5kBody("vat_monthly", "", f5kNewDueDate, "Reason", known),
			http.StatusUnprocessableEntity, "/period_start", "required"},
		{"bad period", f5kMakerA(), f5kBody("vat_monthly", "15-12-2026", f5kNewDueDate, "Reason", known),
			http.StatusUnprocessableEntity, "/period_start", "invalid_format"},
		{"missing new due", f5kMakerA(), f5kBody("vat_monthly", f5kPeriodStart, "", "Reason", known),
			http.StatusUnprocessableEntity, "/new_due_date", "required"},
		{"bad new due", f5kMakerA(), f5kBody("vat_monthly", f5kPeriodStart, "not-a-day", "Reason", known),
			http.StatusUnprocessableEntity, "/new_due_date", "invalid_format"},
		{"malformed tin", f5kMakerA(), f5kBody("vat_monthly", f5kPeriodStart, f5kNewDueDate, "Reason", "abc"),
			http.StatusUnprocessableEntity, "/members/0/tin", "invalid_tin"},
		{"unknown tin", f5kMakerA(), f5kBody("vat_monthly", f5kPeriodStart, f5kNewDueDate, "Reason", known, unknown),
			http.StatusUnprocessableEntity, "/members/1/tin", "invalid_tin"},
		{"duplicate tin", f5kMakerA(), f5kBody("vat_monthly", f5kPeriodStart, f5kNewDueDate, "Reason", known, known),
			http.StatusUnprocessableEntity, "/members/1/tin", "mismatch"},
		{"applicant forbidden", f1eOwner1(), f5kBody("vat_monthly", f5kPeriodStart, f5kNewDueDate, "Reason", known),
			http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"unassigned office", f5kUnassignedMaker(), f5kBody("vat_monthly", f5kPeriodStart, f5kNewDueDate, "Reason", known),
			http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"missing principal", auth.Principal{}, f5kBody("vat_monthly", f5kPeriodStart, f5kNewDueDate, "Reason", known),
			http.StatusUnauthorized, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f5kPropose(t, f.f2fFixture, tc.actor, tc.body)
			decodeF2fProblem(t, rec, tc.status, tc.pointer, tc.reason)
			f5kAssertUnchanged(t, f.st, before)
		})
	}

	t.Run("multiple issues answered together", func(t *testing.T) {
		t.Parallel()
		body := `{"return_type":"","period_start":"bad","new_due_date":"bad","reason":"","members":[]}`
		rec := f5kPropose(t, f.f2fFixture, f5kMakerA(), body)
		problem := decodeF2fProblem(t, rec, http.StatusUnprocessableEntity, "", "")
		seen := map[string]bool{}
		for _, issue := range problem.Errors {
			seen[issue.Pointer+" "+issue.Reason] = true
		}
		for _, want := range []string{
			"/reason reason_required", "/return_type required", "/period_start invalid_format",
			"/new_due_date invalid_format", "/members member_list_empty",
		} {
			if !seen[want] {
				t.Fatalf("problem errors = %+v, missing %s", problem.Errors, want)
			}
		}
		f5kAssertUnchanged(t, f.st, before)
	})
}

func TestF5kRejectsGroupListAbovePackLimit(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	f.pack.Filing.Extensions.GroupMaxMembers = 2
	before := f5kSnapshot(t, f.st)
	body := f5kBody("vat_monthly", f5kPeriodStart, f5kNewDueDate, "Reason",
		f5kTIN(t, f.f2fFixture, 3002), f5kTIN(t, f.f2fFixture, 3003), f5kTIN(t, f.f2fFixture, 3004))
	rec := f5kPropose(t, f.f2fFixture, f5kMakerA(), body)
	decodeF2fProblem(t, rec, http.StatusUnprocessableEntity, "/members", "member_list_too_large")
	f5kAssertUnchanged(t, f.st, before)
}

func TestF5kAcceptsPeriodAliasAndRefusesMismatch(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	tin := f5kSeedMember(t, f, 0, 4001, "A", "small", f5kOpenObligation("ob-f5k-alias"))
	body := fmt.Sprintf(`{"return_type":"vat_monthly","period":"%s","new_due_date":"%s",`+
		`"reason":"Alias","members":[{"tin":"%s"}]}`, f5kPeriodStart, f5kNewDueDate, tin)
	rec := f5kPropose(t, f.f2fFixture, f5kMakerA(), body)
	view := decodeF2fView(t, rec, http.StatusCreated)
	if view.PeriodStart != f5kPeriodStart || view.NewDueDate != f5kNewDueDate {
		t.Fatalf("alias view = %+v", view)
	}

	before := f5kSnapshot(t, f.st)
	mismatch := fmt.Sprintf(`{"return_type":"vat_monthly","period_start":"%s","period":"2026-11-15",`+
		`"new_due_date":"%s","reason":"Alias","members":[{"tin":"%s"}]}`,
		f5kPeriodStart, f5kNewDueDate, tin)
	rec = f5kPropose(t, f.f2fFixture, f5kMakerA(), mismatch)
	decodeF2fProblem(t, rec, http.StatusUnprocessableEntity, "/period", "mismatch")
	f5kAssertUnchanged(t, f.st, before)
}

func TestF5kMemberReadScopeAndUnknownRequest(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	tin := f5kSeedMember(t, f, 0, 5001, "A", "small", f5kOpenObligation("ob-f5k-read"))
	rec := f5kPropose(t, f.f2fFixture, f5kMakerA(),
		f5kBody("vat_monthly", f5kPeriodStart, f5kNewDueDate, "Reason", tin))
	view := decodeF2fView(t, rec, http.StatusCreated)

	sameOffice := f1eCheckerA()
	if got := f5kDecodeMembers(t, f5kReadMembers(t, f.f2fFixture, sameOffice, view.Reference),
		http.StatusOK); len(got) != 1 || got[0].Tin != tin {
		t.Fatalf("same office members = %+v", got)
	}
	before := f5kSnapshot(t, f.st)
	for _, tc := range []struct {
		name    string
		actor   auth.Principal
		ref     string
		status  int
		pointer string
		reason  string
	}{
		{"applicant", f1eOwner1(), view.Reference, http.StatusForbidden, "/roles", string(domain.ReasonRoleMissing)},
		{"other office", f5kMakerB(), view.Reference, http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"unassigned office", f5kUnassignedMaker(), view.Reference, http.StatusForbidden, "/office", string(domain.ReasonOfficeScope)},
		{"unknown request", f5kMakerA(), "request-missing", http.StatusNotFound, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := f5kReadMembers(t, f.f2fFixture, tc.actor, tc.ref)
			decodeF2fProblem(t, rec, tc.status, tc.pointer, tc.reason)
			f5kAssertUnchanged(t, f.st, before)
		})
	}
}

func TestF5kMemberReadRefusesNonGroupRequest(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	f2fSeedRequest(t, f.st, "request-extension-kind", "extension", "proposed")
	before := f5kSnapshot(t, f.st)
	rec := f5kReadMembers(t, f.f2fFixture, f5kMakerA(), "request-extension-kind")
	decodeF2fProblem(t, rec, http.StatusNotFound, "", "")
	f5kAssertUnchanged(t, f.st, before)
}

func TestF5kMemberRowIsUniquePerRequestAndTin(t *testing.T) {
	t.Parallel()
	f := newF5kFixture(t)
	tin := f5kSeedMember(t, f, 0, 6001, "A", "small", f5kOpenObligation("ob-f5k-unique"))
	rec := f5kPropose(t, f.f2fFixture, f5kMakerA(),
		f5kBody("vat_monthly", f5kPeriodStart, f5kNewDueDate, "Reason", tin))
	view := decodeF2fView(t, rec, http.StatusCreated)
	_, err := f.st.Exec(t.Context(),
		`INSERT INTO group_extension_member (request, tin, eligibility) VALUES ($1, $2, 'eligible')`,
		view.Reference, tin)
	if err == nil {
		t.Fatal("duplicate member insert accepted; want unique constraint refusal")
	}
}

func readCount(t *testing.T, st *store.Store, query string, args ...any) int {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	return count
}
