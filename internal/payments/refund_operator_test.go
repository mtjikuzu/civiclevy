package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	refundOpTestActorID = "principal-payments-officer"
	refundOpTestDay     = "2026-12-15"
)

func refundOpIsolated(t *testing.T) (*Store, *countrypack.Pack, clock.Clock) {
	t.Helper()
	st, err := OpenStore(t.Context(), storetest.MigratedURL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	return st, pack, c
}

func refundOpOfficer() auth.Principal {
	return auth.Principal{ID: refundOpTestActorID, Roles: []auth.Role{RolePaymentsOfficer}}
}

func refundOpService(st *Store, pack *countrypack.Pack, c clock.Clock,
	timing RefundOperatorTimingSource,
) *RefundOperatorService {
	return NewRefundOperatorService(RefundOperatorDeps{
		Store: st, Pack: pack, Clock: c, Timing: timing,
	})
}

func refundOpValidRequest() CreateRefundOperatorRequest {
	return CreateRefundOperatorRequest{
		Principal:         refundOpTestPrincipal,
		LicenceNumber:     refundOpTestLicence,
		LicenceValidUntil: refundOpTestValidDay,
		BondAmount:        refundOpTestBond,
		BondExpiresOn:     refundOpTestValidDay,
		Commission:        refundOpTestCommission,
	}
}

func createRefundOp(t *testing.T, svc *RefundOperatorService, req CreateRefundOperatorRequest) RefundOperator {
	t.Helper()
	created, err := svc.Create(t.Context(), refundOpOfficer(), "req-create", req)
	if err != nil {
		t.Fatal(err)
	}
	return created
}

func TestRefundOperatorRegisterReadAndTiming(t *testing.T) {
	t.Parallel()
	st, pack, c := refundOpIsolated(t)
	svc := refundOpService(st, pack, c, nil)
	created := createRefundOp(t, svc, refundOpValidRequest())
	assertCreatedRefundOp(t, created)
	assertStoredRefundOp(t, st, created.Reference)
	assertRefundOpHistory(t, st, 1)

	read, err := svc.Get(t.Context(), refundOpOfficer(), "req-read", created.Reference)
	if err != nil || read.Reference != created.Reference || read.Principal != refundOpTestPrincipal ||
		read.PackExitWindowDays != 90 || read.ExitStampToPayoutDays != nil {
		t.Fatalf("read = %+v, %v", read, err)
	}
	timed := refundOpService(st, pack, c, refundOpTimingStub{days: 90, observed: true})
	read, err = timed.Get(t.Context(), refundOpOfficer(), "req-read", created.Reference)
	if err != nil || read.ExitStampToPayoutDays == nil || *read.ExitStampToPayoutDays != 90 ||
		read.WithinPackWindow == nil || !*read.WithinPackWindow {
		t.Fatalf("timed read = %+v, %v", read, err)
	}
}

func assertCreatedRefundOp(t *testing.T, created RefundOperator) {
	t.Helper()
	if !strings.HasPrefix(created.Reference, refundOperatorReferenceTag) ||
		created.Principal != refundOpTestPrincipal || created.LicenceNumber != refundOpTestLicence ||
		created.LicenceValidUntil != refundOpTestValidDay || created.BondAmount != refundOpTestBond ||
		created.BondExpiresOn != refundOpTestValidDay || created.Commission != refundOpTestCommission ||
		created.CommissionCap != "0.10" || created.PackExitWindowDays != 90 ||
		created.ExitStampToPayoutDays != nil || created.WithinPackWindow != nil || created.Revision != 1 {
		t.Fatalf("created operator = %+v", created)
	}
}

func assertStoredRefundOp(t *testing.T, st *Store, reference string) {
	t.Helper()
	var principal, licence, commission, packVersion string
	var minor int64
	var licenceUntil, bondExpires time.Time
	err := st.QueryRow(t.Context(), `SELECT principal, licence_number, licence_valid_until,
		bond_amount_minor, bond_expires_on, commission, pack_version
		FROM payments.refund_operator WHERE reference = $1`, reference).
		Scan(&principal, &licence, &licenceUntil, &minor, &bondExpires, &commission, &packVersion)
	if err != nil {
		t.Fatal(err)
	}
	if principal != refundOpTestPrincipal || licence != refundOpTestLicence ||
		licenceUntil.UTC().Format(time.DateOnly) != refundOpTestValidDay || minor != 100000 ||
		bondExpires.UTC().Format(time.DateOnly) != refundOpTestValidDay ||
		commission != refundOpTestCommission || packVersion != "EXAMPLE-1" {
		t.Fatalf("stored row = %s %s %s %d %s %s %s", principal, licence, licenceUntil,
			minor, bondExpires, commission, packVersion)
	}
}

func assertRefundOpHistory(t *testing.T, st *Store, want int) {
	t.Helper()
	var count int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM core.history_record
		WHERE target_kind = 'refund_operator' AND action = 'refund_operator_registered'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("history count = %d, want %d", count, want)
	}
}

func TestRefundOperatorExpiryAndCommissionRefusals(t *testing.T) {
	t.Parallel()
	st, pack, c := refundOpIsolated(t)
	svc := refundOpService(st, pack, c, nil)
	assertRefundOpExpiredClaimRefusals(t, st, pack, svc)
	assertRefundOpCommissionRefusal(t, st, pack, c)
	assertRefundOpFieldRefusals(t, svc)
}

func assertRefundOpExpiredClaimRefusals(t *testing.T, st *Store, pack *countrypack.Pack,
	svc *RefundOperatorService,
) {
	t.Helper()
	licenceReq := refundOpValidRequest()
	licenceReq.LicenceValidUntil = refundOpTestDay
	created := createRefundOp(t, svc, licenceReq)
	bondReq := refundOpValidRequest()
	bondReq.Principal = "principal-operator-2"
	bondReq.BondExpiresOn = refundOpTestDay
	bondCreated := createRefundOp(t, svc, bondReq)

	next := clock.NewFixedClock(time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC))
	later := refundOpService(st, pack, next, nil)
	_, err := later.CheckClaimSubmission(t.Context(), created.Reference)
	if conflictReason(err) != domain.ReasonOperatorLicenceExpired || api.Status(err) != http.StatusConflict {
		t.Fatalf("expired licence submission = %v, status %d", err, api.Status(err))
	}
	_, err = later.CheckClaimSubmission(t.Context(), bondCreated.Reference)
	if conflictReason(err) != domain.ReasonOperatorBondExpired || api.Status(err) != http.StatusConflict {
		t.Fatalf("expired bond submission = %v, status %d", err, api.Status(err))
	}
	claimHandler := NewTouristClaimHandler(st, pack, next, claimRegistry{})
	licenceActor := claimOperator(domain.PrincipalID(refundOpTestPrincipal))
	rec := payoutHTTP(t, claimHandler, licenceActor, http.MethodPost, TouristClaimsPath, claimBody)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "operator_licence_expired") {
		t.Fatalf("expired licence claim = %d %s", rec.Code, rec.Body.String())
	}
	bondActor := claimOperator("principal-operator-2")
	rec = payoutHTTP(t, claimHandler, bondActor, http.MethodPost, TouristClaimsPath, claimBody)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "operator_bond_expired") {
		t.Fatalf("expired bond claim = %d %s", rec.Code, rec.Body.String())
	}

	expiredReq := refundOpValidRequest()
	expiredReq.LicenceValidUntil = "2026-12-14"
	_, err = svc.Create(t.Context(), refundOpOfficer(), "req-expired", expiredReq)
	if conflictReason(err) != domain.ReasonOperatorLicenceExpired || api.Status(err) != http.StatusConflict {
		t.Fatalf("expired registration = %v, status %d", err, api.Status(err))
	}
	h := NewRefundOperatorHandler(svc)
	body := `{"principal":"principal-operator-1","licence_number":"OP-123456",` +
		`"licence_valid_until":"2026-12-14","bond_amount":"1000.00",` +
		`"bond_expires_on":"2027-01-01","commission":"0.10"}`
	rec = payoutHTTP(t, h, refundOpOfficer(), http.MethodPost, RefundOperatorsPath, body)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "operator_licence_expired") {
		t.Fatalf("expired HTTP = %d %s", rec.Code, rec.Body.String())
	}
}

func assertRefundOpCommissionRefusal(t *testing.T, st *Store, pack *countrypack.Pack,
	c clock.Clock,
) {
	t.Helper()
	capValue, err := domain.ParseDecimal("0.25", 9)
	if err != nil {
		t.Fatal(err)
	}
	pack.Payments.TouristRefunds.MaximumOperatorCommission = capValue
	svc := refundOpService(st, pack, c, nil)
	req := refundOpValidRequest()
	req.Commission = "0.30"
	_, err = svc.Create(t.Context(), refundOpOfficer(), "req-cap", req)
	assertRefundOpCommissionIssue(t, err)
	h := NewRefundOperatorHandler(svc)
	body := `{"principal":"principal-operator-1","licence_number":"OP-123456",` +
		`"licence_valid_until":"2027-01-01","bond_amount":"1000.00",` +
		`"bond_expires_on":"2027-01-01","commission":"0.30"}`
	rec := payoutHTTP(t, h, refundOpOfficer(), http.MethodPost, RefundOperatorsPath, body)
	if rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), `"pointer":"/commission"`) ||
		!strings.Contains(rec.Body.String(), `"reason":"commission_above_cap"`) {
		t.Fatalf("commission cap HTTP = %d %s", rec.Code, rec.Body.String())
	}
}

func assertRefundOpCommissionIssue(t *testing.T, err error) {
	t.Helper()
	var validation *fieldValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 1 ||
		validation.Issues[0].Pointer != "/commission" ||
		validation.Issues[0].Reason != "commission_above_cap" {
		t.Fatalf("commission validation = %#v, %v", validation, err)
	}
}

func assertRefundOpFieldRefusals(t *testing.T, svc *RefundOperatorService) {
	t.Helper()
	req := refundOpValidRequest()
	req.BondExpiresOn = "not-a-date"
	req.Commission = "abc"
	_, err := svc.Create(t.Context(), refundOpOfficer(), "req-bad", req)
	var validation *fieldValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 2 ||
		validation.Issues[0].Pointer != "/bond_expires_on" ||
		validation.Issues[1].Pointer != "/commission" {
		t.Fatalf("bad fields = %#v, %v", validation, err)
	}
}

func TestRefundOperatorHTTPAndErrors(t *testing.T) {
	t.Parallel()
	st, pack, c := refundOpIsolated(t)
	svc := refundOpService(st, pack, c, nil)
	h := NewRefundOperatorHandler(svc)
	created := createRefundOp(t, svc, refundOpValidRequest())
	rec := payoutHTTP(t, h, refundOpOfficer(), http.MethodGet,
		"/api/v1/refund-operators/"+created.Reference, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("HTTP read = %d %s", rec.Code, rec.Body.String())
	}
	var read RefundOperator
	if err := json.Unmarshal(rec.Body.Bytes(), &read); err != nil || read.Reference != created.Reference {
		t.Fatalf("decode read = %+v, %v", read, err)
	}
	body := `{"principal":"principal-operator-1","licence_number":"OP-123456",` +
		`"licence_valid_until":"2027-01-01","bond_amount":"1000.00",` +
		`"bond_expires_on":"2027-01-01","commission":"0.10"}`
	if createdRec := payoutHTTP(t, h, refundOpOfficer(), http.MethodPost, RefundOperatorsPath, body); createdRec.Code != http.StatusCreated {
		t.Fatalf("HTTP create = %d %s", createdRec.Code, createdRec.Body.String())
	}
	assertRefundOpHTTPProblems(t, h, svc, created.Reference)
	timed := refundOpService(st, pack, c, refundOpTimingStub{days: 120, observed: true})
	rec = payoutHTTP(t, NewRefundOperatorHandler(timed), refundOpOfficer(),
		http.MethodGet, "/api/v1/refund-operators/"+created.Reference, "")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"exit_stamp_to_payout_days":120`) ||
		!strings.Contains(rec.Body.String(), `"within_pack_window":false`) {
		t.Fatalf("timed read = %d %s", rec.Code, rec.Body.String())
	}
}

func assertRefundOpHTTPProblems(t *testing.T, h http.Handler, svc *RefundOperatorService,
	reference string,
) {
	t.Helper()
	cases := []struct {
		method, path, body string
		actor              bool
		want               int
	}{
		{http.MethodGet, RefundOperatorsPath, "", true, http.StatusMethodNotAllowed},
		{http.MethodPost, "/api/v1/refund-operators/missing", "{}", true, http.StatusMethodNotAllowed},
		{http.MethodPost, RefundOperatorsPath, "{}", false, http.StatusUnauthorized},
		{http.MethodGet, "/api/v1/refund-operators/missing", "", false, http.StatusUnauthorized},
		{http.MethodPost, RefundOperatorsPath, "{", true, http.StatusBadRequest},
		{http.MethodGet, "/api/v1/refund-operators/missing", "", true, http.StatusNotFound},
	}
	for _, tc := range cases {
		var rec *httptest.ResponseRecorder
		if tc.actor {
			rec = payoutHTTP(t, h, refundOpOfficer(), tc.method, tc.path, tc.body)
		} else {
			rec = refundOpRawHTTP(t, h, tc.method, tc.path, tc.body)
		}
		if rec.Code != tc.want {
			t.Fatalf("%s %s = %d, want %d; body=%s", tc.method, tc.path, rec.Code, tc.want, rec.Body.String())
		}
	}
	if rec := payoutHTTP(t, h, refundOpOfficer(), http.MethodGet, "/api/v1/not-here", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown route = %d", rec.Code)
	}
	empty := NewRefundOperatorHandler(nil)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodPost, RefundOperatorsPath, "{}"},
		{http.MethodGet, "/api/v1/refund-operators/missing", ""},
	} {
		if rec := payoutHTTP(t, empty, refundOpOfficer(), tc.method, tc.path, tc.body); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil service %s = %d", tc.method, rec.Code)
		}
	}
	assertRefundOpServiceErrors(t, svc, reference)
}

func assertRefundOpServiceErrors(t *testing.T, svc *RefundOperatorService, reference string) {
	t.Helper()
	if _, err := svc.Get(t.Context(), auth.Principal{}, "req", reference); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous Get = %v", err)
	}
	if _, err := svc.Create(t.Context(), auth.Principal{}, "req", refundOpValidRequest()); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("anonymous Create = %v", err)
	}
	if _, err := svc.Get(t.Context(), refundOpOfficer(), "req", " "); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank reference Get = %v", err)
	}
	if _, err := svc.CheckClaimSubmission(t.Context(), "missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing CheckClaimSubmission = %v", err)
	}
	if _, err := svc.CheckClaimSubmission(t.Context(), reference); err != nil {
		t.Fatalf("current CheckClaimSubmission = %v", err)
	}
	boom := errors.New("timing unavailable")
	failing := refundOpService(svc.store, svc.pack, svc.clock, refundOpTimingStub{err: boom})
	if _, err := failing.Get(t.Context(), refundOpOfficer(), "req", reference); !errors.Is(err, boom) {
		t.Fatalf("timing error = %v", err)
	}
	if _, err := failing.CheckClaimSubmission(t.Context(), reference); !errors.Is(err, boom) {
		t.Fatalf("timing claim error = %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := svc.Create(cancelled, refundOpOfficer(), "req", refundOpValidRequest()); err == nil {
		t.Fatal("cancelled create succeeded")
	}
	if _, err := svc.Get(cancelled, refundOpOfficer(), "req", reference); err == nil {
		t.Fatal("cancelled get succeeded")
	}
	if _, err := svc.CheckClaimSubmission(cancelled, reference); err == nil {
		t.Fatal("cancelled claim check succeeded")
	}
	var nilService *RefundOperatorService
	if err := nilService.available(); err == nil {
		t.Fatal("nil service available")
	}
	if _, err := nilService.Create(context.Background(), refundOpOfficer(), "req", refundOpValidRequest()); err == nil {
		t.Fatal("nil service create")
	}
	if _, err := nilService.Get(context.Background(), refundOpOfficer(), "req", "operator-1"); err == nil {
		t.Fatal("nil service get")
	}
	if _, err := nilService.CheckClaimSubmission(context.Background(), "operator-1"); err == nil {
		t.Fatal("nil service claim check")
	}
}

func refundOpRawHTTP(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRefundOperatorRoleAccess(t *testing.T) {
	t.Parallel()
	st, pack, c := refundOpIsolated(t)
	svc := refundOpService(st, pack, c, nil)
	h := NewRefundOperatorHandler(svc)
	created := createRefundOp(t, svc, refundOpValidRequest())
	for _, tc := range []struct {
		role         auth.Role
		create, read int
	}{
		{RolePaymentsOfficer, 201, 200},
		{RoleRefundOfficer, 201, 200},
		{RoleRefundApprover, 403, 200},
		{RoleCashier, 403, 200},
		{RoleTillSupervisor, 403, 200},
		{RoleCustomsOfficer, 403, 200},
		{RoleRefundOperator, 403, 200},
		{auth.RoleMaker, 403, 403},
		{auth.RoleApplicant, 403, 403},
	} {
		actor := auth.Principal{ID: domain.PrincipalID(tc.role), Roles: []auth.Role{tc.role}}
		req := refundOpValidRequest()
		req.Principal = "operator-" + string(tc.role)
		req.LicenceNumber = "LIC-" + strings.ToUpper(string(tc.role))
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		post := payoutHTTP(t, h, actor, http.MethodPost, RefundOperatorsPath, string(body))
		get := payoutHTTP(t, h, actor, http.MethodGet, RefundOperatorsPath+"/"+created.Reference, "")
		if post.Code != tc.create || get.Code != tc.read {
			t.Errorf("%s: create %d, read %d, want %d and %d", tc.role, post.Code, get.Code, tc.create, tc.read)
		}
	}
	if got := planRowCount(t, st, "payments.refund_operator"); got != 3 {
		t.Errorf("registered operators = %d, want 3", got)
	}
	assertRefundOpHistory(t, st, 3)
}
