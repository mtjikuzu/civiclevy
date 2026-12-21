package registration

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

func stringPtr(value string) *string {
	return &value
}

func TestModelAndServicePureHelpers(t *testing.T) {
	t.Parallel()
	assertModelTransitions(t)
	assertReasonParsing(t)
	assertHoldHelpers(t)
	assertProfileHelpers(t)
	assertGateAndRefusalHelpers(t)
	assertAuthorizationRules(t)
	assertServiceHelpers(t)
}

func assertModelTransitions(t *testing.T) {
	t.Helper()
	if event, ok := Transition(StateDraft, StateSubmitted); !ok || event.Action != ActionSubmitted ||
		event.PreviousState != StateDraft || event.NextState != StateSubmitted {
		t.Fatalf("draft to submitted transition = %+v/%v", event, ok)
	}
	if _, ok := Transition(StateDraft, StateApproved); ok {
		t.Fatal("draft to approved unexpectedly allowed")
	}
	if _, ok := Transition("unknown", StateDraft); ok {
		t.Fatal("unknown source unexpectedly allowed")
	}
}

func assertReasonParsing(t *testing.T) {
	t.Helper()
	issues := issueList{}
	if rev := parseRevisionValue(nil, &issues); rev != 0 || len(issues) != 1 || issues[0].Reason != "missing" {
		t.Fatalf("missing revision parse = %d/%+v", rev, issues)
	}
	issues = issueList{}
	zero := 0
	if rev := parseRevisionValue(&zero, &issues); rev != 0 || len(issues) != 1 || issues[0].Reason != "invalid" {
		t.Fatalf("zero revision parse = %d/%+v", rev, issues)
	}
	one := 1
	issues = issueList{}
	if rev := parseRevisionValue(&one, &issues); rev != 1 || len(issues) != 0 {
		t.Fatalf("valid revision parse = %d/%+v", rev, issues)
	}

	r4uAssertRequiredReasonParsing(t)
	r4uAssertOptionalReasonParsing(t)
}

func r4uAssertRequiredReasonParsing(t *testing.T) {
	t.Helper()
	issues := issueList{}
	if got := parseRequiredReason(nil, &issues); got != "" || len(issues) != 1 || issues[0].Reason != "missing" {
		t.Fatalf("missing reason parse = %q/%+v", got, issues)
	}
	blank := "  "
	issues = issueList{}
	if got := parseRequiredReason(&blank, &issues); got != "" || issues[0].Reason != "blank" {
		t.Fatalf("blank reason parse = %q/%+v", got, issues)
	}
	long := strings.Repeat("a", 501)
	issues = issueList{}
	if got := parseRequiredReason(&long, &issues); got != "" || issues[0].Reason != "too_long" {
		t.Fatalf("long reason parse = %q/%+v", got, issues)
	}
}

func r4uAssertOptionalReasonParsing(t *testing.T) {
	t.Helper()
	issues := issueList{}
	long := strings.Repeat("a", 501)
	if got := parseOptionalReason(nil, &issues); got != "" || len(issues) != 0 {
		t.Fatalf("nil optional reason = %q/%+v", got, issues)
	}
	usable := "usable"
	if got := parseOptionalReason(&usable, &issues); got != usable || len(issues) != 0 {
		t.Fatalf("optional reason = %q/%+v", got, issues)
	}
	issues = issueList{}
	if got := parseOptionalReason(&long, &issues); got != "" || issues[0].Reason != "too_long" {
		t.Fatalf("long optional reason = %q/%+v", got, issues)
	}
}

func assertHoldHelpers(t *testing.T) {
	t.Helper()
	if holds := holdList(1, 1, CheckResult{Clear: false}); len(holds) != 3 ||
		holds[0] != HoldPossibleMatch || holds[1] != HoldPossibleMatchConfirmed || holds[2] != HoldChecksPending {
		t.Fatalf("hold list without gate reasons = %+v", holds)
	}
	if holds := holdList(0, 0, CheckResult{Clear: false, Reasons: []string{"x", " ", "x"}}); len(holds) != 1 || holds[0] != "x" {
		t.Fatalf("hold list dedupe = %+v", holds)
	}
	if holds := holdList(0, 0, CheckResult{Clear: true}); len(holds) != 0 {
		t.Fatalf("clear hold list = %+v", holds)
	}
	candidates := []duplicate.Candidate{
		{Resolution: duplicate.ResolutionOpen},
		{Resolution: duplicate.ResolutionConfirmed},
		{Resolution: duplicate.ResolutionDistinct},
	}
	if holds := holdsFromCandidates(candidates, CheckResult{Clear: true}); len(holds) != 2 {
		t.Fatalf("candidate holds = %+v", holds)
	}
	if open, confirmed := candidateCounts(candidates); open != 1 || confirmed != 1 {
		t.Fatalf("candidate counts = %d/%d", open, confirmed)
	}
	if got := dedupeStrings([]string{" a ", "", "a", "b", "b"}); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("dedupeStrings = %+v", got)
	}
}

func assertProfileHelpers(t *testing.T) {
	t.Helper()
	individual := party.Profile{
		GivenNames: stringPtr("Ada"), FamilyName: stringPtr("Lovelace"), BirthDate: stringPtr("1990-01-01"),
		Identity: &party.Identity{
			DocumentKind: stringPtr("card"), IssuingCountry: stringPtr("HOME"), DocumentNumber: stringPtr("000000001"),
		},
		Addresses: []party.Address{{Use: stringPtr("postal"), Locality: stringPtr("Post")}, {Use: stringPtr("physical"), Locality: stringPtr("Town")}},
	}
	subject, err := subjectFromProfile(duplicate.KindIndividual, individual)
	if err != nil || subject.DocumentKind != "card" || subject.Number != "000000001" ||
		subject.OfficialName != "Ada Lovelace" || subject.Locality != "Town" {
		t.Fatalf("individual subject = %+v/%v", subject, err)
	}
	organisation := party.Profile{
		RegisteredName: stringPtr("Example Ltd"), TradingName: stringPtr("Exco"),
		IncorporationCountry: stringPtr("HOME"), CompanyNumber: stringPtr("00001234"),
	}
	orgSubject, err := subjectFromProfile(duplicate.KindOrganisation, organisation)
	if err != nil || orgSubject.Issuer != "HOME" || orgSubject.Number != "00001234" ||
		orgSubject.OfficialName != "Example Ltd" || orgSubject.TradingName != "Exco" {
		t.Fatalf("organisation subject = %+v/%v", orgSubject, err)
	}
	if _, err := subjectFromProfile(duplicate.KindIndividual, party.Profile{}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("missing individual identity error = %v", err)
	}
	if _, err := subjectFromProfile(duplicate.KindOrganisation, party.Profile{}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("missing organisation identity error = %v", err)
	}
	if _, err := subjectFromProfile("trust", individual); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("unknown kind error = %v", err)
	}
	if got := physicalLocality(individual); got != "Town" {
		t.Fatalf("physical locality = %q", got)
	}
	if got := physicalLocality(party.Profile{Addresses: []party.Address{{Use: stringPtr("postal")}}}); got != "" {
		t.Fatalf("no physical locality = %q", got)
	}
	if got := stringValue(nil); got != "" {
		t.Fatalf("nil string value = %q", got)
	}
	if got := displayName(duplicate.KindOrganisation, organisation); got != "Example Ltd" {
		t.Fatalf("organisation display name = %q", got)
	}
	orgNoRegistered := party.Profile{TradingName: stringPtr("Alias")}
	if got := displayName(duplicate.KindOrganisation, orgNoRegistered); got != "Alias" {
		t.Fatalf("fallback display name = %q", got)
	}
	if got := displayName(duplicate.KindIndividual, individual); got != "Ada Lovelace" {
		t.Fatalf("individual display name = %q", got)
	}
	changed := changedProfileFields(individual, party.Profile{GivenNames: stringPtr("Grace")})
	if len(changed) == 0 {
		t.Fatal("changedProfileFields found no changes")
	}
}

func assertGateAndRefusalHelpers(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	res, err := NoChecks{}.Evaluate(ctx, nil, CheckRequest{})
	if err != nil || !res.Clear {
		t.Fatalf("NoChecks Evaluate = %+v/%v", res, err)
	}
	called := false
	gate := CheckGateFunc(func(context.Context, pgx.Tx, CheckRequest) (CheckResult, error) {
		called = true
		return CheckResult{Clear: true}, nil
	})
	if _, err := gate.Evaluate(ctx, nil, CheckRequest{}); err != nil || !called {
		t.Fatalf("CheckGateFunc Evaluate = %v called=%v", err, called)
	}

	validation := validationError(issueList{{Pointer: "/x", Reason: "missing", Detail: "required"}})
	reasonCases := []struct {
		name string
		err  error
		want string
	}{
		{name: "validation", err: validation, want: "validation_failed"},
		{name: "forbidden", err: domain.ErrForbidden, want: "forbidden"},
		{name: "not found", err: domain.ErrNotFound, want: "not_found"},
		{name: "conflict", err: domain.ErrConflict, want: "conflict"},
		{name: "invalid", err: domain.ErrInvalid, want: "validation_failed"},
		{name: "other", err: errors.New("boom"), want: "refused"},
	}
	for _, tc := range reasonCases {
		if got := refusalReason(tc.err); got != tc.want {
			t.Fatalf("refusalReason(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}
	if !isRefusal(validation) || !isRefusal(domain.ErrConflict) || isRefusal(errors.New("boom")) {
		t.Fatal("isRefusal mismatch")
	}
	if officeOr("", fallbackOffice) != fallbackOffice || officeOr("A", fallbackOffice) != "A" {
		t.Fatal("officeOr mismatch")
	}
	if refusalOffice(auth.Principal{}) != fallbackOffice || refusalOffice(auth.Principal{Office: "A"}) != "A" {
		t.Fatal("refusalOffice mismatch")
	}
}

func assertAuthorizationRules(t *testing.T) {
	t.Helper()
	c := clock.NewFixedClock(fixedInstant)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	if (&Service{}).hasOffice("A") {
		t.Fatal("nil pack hasOffice = true")
	}
	svcPack := &Service{pack: pack}
	if !svcPack.hasOffice("A") || svcPack.hasOffice("Z") {
		t.Fatal("hasOffice mismatch")
	}

	app := Application{Owner: "principal-owner", Office: "A"}
	owner := auth.Principal{ID: "principal-owner", Roles: []auth.Role{auth.RoleApplicant}}
	other := auth.Principal{ID: "principal-other", Roles: []auth.Role{auth.RoleApplicant}}
	makerA := auth.Principal{ID: "principal-maker-a", Roles: []auth.Role{auth.RoleMaker}, Office: "A", Offices: []auth.Office{"A"}}
	makerB := auth.Principal{ID: "principal-maker-b", Roles: []auth.Role{auth.RoleMaker}, Office: "B", Offices: []auth.Office{"B"}}
	checkerA := auth.Principal{ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker}, Office: "A", Offices: []auth.Office{"A"}}
	checkerB := auth.Principal{ID: "principal-checker-b", Roles: []auth.Role{auth.RoleChecker}, Office: "B", Offices: []auth.Office{"B"}}
	stranger := auth.Principal{ID: "stranger"}
	readCases := []struct {
		name  string
		actor auth.Principal
		want  error
	}{
		{name: "owner", actor: owner, want: nil},
		{name: "other applicant", actor: other, want: domain.ErrNotFound},
		{name: "maker same office", actor: makerA, want: nil},
		{name: "maker other office", actor: makerB, want: domain.ErrNotFound},
		{name: "stranger", actor: stranger, want: domain.ErrForbidden},
	}
	for _, tc := range readCases {
		assertAccessError(t, "authorizeRead", tc.name, svcPack.authorizeRead(tc.actor, app), tc.want)
	}
	for _, tc := range readCases {
		assertAccessError(t, "authorizeWrite", tc.name, svcPack.authorizeWrite(tc.actor, app), tc.want)
	}
	assertCheckerRules(t, svcPack, app, makerA, checkerA, checkerB)
}

func assertAccessError(t *testing.T, op, name string, err, want error) {
	t.Helper()
	if (want == nil && err != nil) || (want != nil && !errors.Is(err, want)) {
		t.Fatalf("%s %s = %v, want %v", op, name, err, want)
	}
}

func assertCheckerRules(t *testing.T, svcPack *Service, app Application,
	makerA, checkerA, checkerB auth.Principal) {
	t.Helper()
	if err := svcPack.authorizeChecker(auth.Principal{}, app, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty checker error = %v", err)
	}
	if err := svcPack.authorizeChecker(makerA, app, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("non-checker error = %v", err)
	}
	unassignedChecker := auth.Principal{ID: "checker-u", Roles: []auth.Role{auth.RoleChecker}, Office: "C", Offices: []auth.Office{"A"}}
	if err := svcPack.authorizeChecker(unassignedChecker, app, nil); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("unassigned checker error = %v", err)
	}
	if err := svcPack.authorizeChecker(checkerA, app, []domain.PrincipalID{"principal-checker-a"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("contributor checker error = %v", err)
	}
	if err := svcPack.authorizeChecker(checkerB, app, nil); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other office checker error = %v", err)
	}
	if err := svcPack.authorizeChecker(checkerA, app, []domain.PrincipalID{"principal-maker-a"}); err != nil {
		t.Fatalf("valid checker error = %v", err)
	}
}

func assertServiceHelpers(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	c := clock.NewFixedClock(fixedInstant)
	pack, err := countrypack.Default(c)
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	evalSvc := &Service{pack: pack}
	if res, err := evalSvc.evaluateChecks(ctx, nil, Application{Reference: "a", Revision: 1}, "principal", "req"); err == nil || res.Clear {
		t.Fatalf("evaluateChecks nil transaction = %+v/%v", res, err)
	}
	if res, err := (&Service{}).evaluateChecks(ctx, nil, Application{Reference: "a", Revision: 1}, "principal", "req"); err == nil || res.Clear {
		t.Fatalf("evaluateChecks nil pack = %+v/%v", res, err)
	}

	built := NewService(nil, pack, nil, nil, nil, c, WithCheckGate(nil))
	if built.audit == nil || built.gate == nil {
		t.Fatalf("NewService defaults = %+v", built)
	}

	statuses := map[int]string{
		http.StatusBadRequest:            "invalid request body",
		http.StatusUnauthorized:          "authentication required",
		http.StatusForbidden:             "forbidden",
		http.StatusNotFound:              "not found",
		http.StatusConflict:              "conflict",
		http.StatusRequestEntityTooLarge: "request body too large",
		http.StatusUnprocessableEntity:   "invalid input",
		http.StatusTeapot:                "internal server error",
	}
	for status, want := range statuses {
		if got := safeDetail(status); got != want {
			t.Fatalf("safeDetail(%d) = %q, want %q", status, got, want)
		}
	}
	validation := validationError(issueList{{Pointer: "/x", Reason: "missing", Detail: "required"}})
	for _, cause := range []error{api.ErrBodyTooLarge, domain.ErrForbidden, validation, errors.New("boom")} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/test", nil)
		writeError(rec, req, cause)
		if rec.Code == http.StatusOK {
			t.Fatalf("writeError(%v) wrote 200", cause)
		}
	}
}

func TestHandlerUnauthenticatedMethodDecodeAndNotFoundPaths(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	direct := NewHandler(s.svc)

	unauthCases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/api/v1/registrations/review-queue"},
		{http.MethodGet, "/api/v1/registrations/draft-x"},
		{http.MethodPost, "/api/v1/registrations/draft-x/submit"},
		{http.MethodPost, "/api/v1/registrations/draft-x/withdraw"},
		{http.MethodPost, "/api/v1/registrations/draft-x/return"},
		{http.MethodPost, "/api/v1/registrations/draft-x/reject"},
		{http.MethodPost, "/api/v1/registrations/draft-x/revise"},
		{http.MethodPost, "/api/v1/registrations/draft-x/approve"},
		{http.MethodPost, "/api/v1/registrations/draft-x/candidates/identity-x/resolve"},
		{http.MethodGet, "/api/v1/taxpayers/000000012"},
		{http.MethodGet, "/api/v1/profile"},
	}
	for _, tc := range unauthCases {
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, strings.NewReader("{}"))
		rec := httptest.NewRecorder()
		direct.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s unauthenticated status = %d, want 401; body=%s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	methodCases := []struct {
		method string
		path   string
		allow  string
	}{
		{http.MethodGet, submitPath("draft-x"), http.MethodPost},
		{http.MethodPost, "/api/v1/registrations/draft-x", http.MethodGet},
		{http.MethodPost, "/api/v1/registrations/review-queue", http.MethodGet},
		{http.MethodPost, "/api/v1/taxpayers/000000012", http.MethodGet},
		{http.MethodPost, "/api/v1/profile", http.MethodGet},
	}
	for _, tc := range methodCases {
		rec := s.request(t, tokenOwner, tc.method, tc.path, "{}", "")
		assertStatus(t, rec, http.StatusMethodNotAllowed)
		if got := rec.Header().Get("Allow"); got != tc.allow {
			t.Fatalf("%s %s Allow = %q, want %q", tc.method, tc.path, got, tc.allow)
		}
	}

	badBodies := []string{"{", `{"revision":1,"extra":true}`, `{"revision":1}{}`}
	for _, body := range badBodies {
		rec := s.request(t, tokenOwner, http.MethodPost, submitPath("draft-x"), body, "")
		assertStatus(t, rec, http.StatusBadRequest)
		if got := decodeProblem(t, rec).Detail; got != "invalid request body" {
			t.Fatalf("bad body %q detail = %q", body, got)
		}
	}

	notFound := s.request(t, tokenOwner, http.MethodGet, "/api/v1/registrations/x/y/z", "", "")
	assertStatus(t, notFound, http.StatusNotFound)
	contentType := notFound.Header().Get("Content-Type")
	if contentType != api.ProblemMediaType {
		t.Fatalf("not found content type = %q", contentType)
	}
}
