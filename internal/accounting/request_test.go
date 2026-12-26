package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type examplePayload struct {
	Note string `json:"note"`
}

type requestFixture struct {
	service *Requests
	drafts  *Drafts[examplePayload]
	handler http.Handler
	maker   auth.Principal
	other   auth.Principal
	key     string
}

func requestSetup(t *testing.T) requestFixture {
	t.Helper()
	return requestSetupWithPost(t, func(context.Context, pgx.Tx, examplePayload) error {
		t.Error("a draft must never post")
		return nil
	})
}

func requestSetupWithPost(t *testing.T, post func(context.Context, pgx.Tx, examplePayload) error) requestFixture {
	t.Helper()
	st := accountStore(t)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	f := acctest.New(t)
	s := NewRequests(st, f.Pack, f.Clock)
	return exampleRequests(t, s, post)
}

func exampleRequests(t *testing.T, s *Requests, post func(context.Context, pgx.Tx, examplePayload) error) requestFixture {
	t.Helper()
	kind := RequestKind[examplePayload]{
		Name: exampleKind, Permission: makeRequest,
		Validate: func(_ context.Context, _ pgx.Tx, p examplePayload) error {
			if p.Note == "" {
				return domain.NewConflict(domain.ReasonInvalidState, "/note", "A note is required.")
			}
			return nil
		},
		Post: func(ctx context.Context, tx pgx.Tx, _ RequestPosting, payload examplePayload) error {
			return post(ctx, tx, payload)
		},
	}
	drafts, err := RegisterRequestKind(s, kind)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := RegisterRequestKind(s, kind); err == nil {
		t.Fatal("duplicate kind accepted")
	}
	maker := auth.Principal{ID: "maker-a", Roles: []auth.Role{officer}, Office: "A", Offices: []auth.Office{"A"}}
	other := maker
	other.ID = "maker-b"
	return requestFixture{service: s, drafts: drafts, handler: s.Handler(), maker: maker, other: other}
}

func (f requestFixture) serve(t *testing.T, p auth.Principal, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), "test-request"), p)
	r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	if f.key != "" {
		r.Header.Set("Idempotency-Key", f.key)
	}
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	return w
}

func (f requestFixture) call(t *testing.T, p auth.Principal, path, body string, status int, reason string) string {
	t.Helper()
	w := f.serve(t, p, path, body)
	if w.Code != status || (status >= 400 && w.Header().Get("Content-Type") != api.ProblemMediaType) {
		t.Fatalf("%s = %d %s, want %d", path, w.Code, w.Body, status)
	}
	if reason != "" {
		var problem api.Problem
		if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil || len(problem.Errors) != 1 || problem.Errors[0].Reason != reason {
			t.Fatalf("want %q, got %s", reason, w.Body)
		}
	}
	return w.Body.String()
}

func (f requestFixture) create(t *testing.T) Request {
	t.Helper()
	draft, err := f.drafts.Create(t.Context(), f.maker, "create", Draft[examplePayload]{AmountMinor: 100})
	if err != nil || draft.Revision != 1 || draft.State != "draft" {
		t.Fatalf("draft = %+v, %v", draft, err)
	}
	return draft
}

const (
	revOne     = `{"revision":1}`
	revTwo     = `{"revision":2}`
	submitPath = "/submission"
	cancelPath = "/cancellation"
)

func TestRequestPrivateDraftAndCancellation(t *testing.T) {
	t.Parallel()
	f := requestSetup(t)
	d := f.create(t)
	path := RequestsPath + d.Reference
	f.call(t, f.other, path, "", 404, "")
	f.call(t, f.other, path+submitPath, revOne, 404, "")
	f.call(t, f.other, path+cancelPath, revOne, 404, "")
	if _, err := f.drafts.Edit(t.Context(), f.other, "edit", d.Reference, 1, Draft[examplePayload]{}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("other edit = %v", err)
	}
	f.queue(t, f.other)
	f.queue(t, f.maker, d.Reference)
	f.call(t, f.maker, path+submitPath, revOne, 409, "invalid_state")
	f.call(t, f.maker, path+cancelPath, revOne, 200, "")
	f.queue(t, f.maker)
	f.call(t, f.other, path, "", 404, "")
	f.assertRequest(t, f.maker, path, "cancelled", 2, "1.00")
}

func TestRequestSubmissionChecksRevisionAndRejectsCancellation(t *testing.T) {
	t.Parallel()
	f := requestSetup(t)
	d := f.create(t)
	path := RequestsPath + d.Reference
	edit := Draft[examplePayload]{AmountMinor: 201, Payload: examplePayload{Note: "updated"}}
	if _, err := f.drafts.Edit(t.Context(), f.maker, "edit", d.Reference, 1, edit); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.maker, path+submitPath, revOne, 409, "revision_conflict")
	f.assertRequest(t, f.maker, path, "draft", 2, "2.01")
	f.call(t, f.maker, path+submitPath, revTwo, 200, "")
	f.call(t, f.maker, path+cancelPath, `{"revision":3}`, 409, "invalid_state")
	f.assertRequest(t, f.other, path, "pending_approval", 3, "2.01")
	f.queue(t, f.other, d.Reference)
	history, err := audit.ReadHistory(t.Context(), f.service.store, d.Reference)
	if err != nil || len(history) != 3 || history[2].PreviousState != "draft" || history[2].NextState != "pending_approval" {
		t.Fatalf("history = %+v, %v", history, err)
	}
	if got := history[2].Metadata["voucher_number"]; got != firstVoucher {
		t.Fatalf("submission history voucher = %v", got)
	}
}

func (f requestFixture) assertRequest(t *testing.T, p auth.Principal, path, state string, revision int, amount string) {
	t.Helper()
	var got Request
	body := f.call(t, p, path, "", 200, "")
	if err := json.Unmarshal([]byte(body), &got); err != nil || got.State != state || got.Revision != revision || got.Amount != amount || got.Maker != f.maker.ID {
		t.Fatalf("read = %s, %v", body, err)
	}
}

func (f requestFixture) queue(t *testing.T, p auth.Principal, refs ...string) {
	t.Helper()
	body := f.call(t, p, WorkPath, "", 200, "")
	var got []Request
	if err := json.Unmarshal([]byte(body), &got); err != nil || got == nil || len(got) != len(refs) {
		t.Fatalf("queue = %s, %v", body, err)
	}
	for i, ref := range refs {
		if got[i].Reference != ref || got[i].Payload != nil {
			t.Fatalf("unexpected item = %+v", got[i])
		}
	}
}

func TestRequestAccessValidationAndAudit(t *testing.T) {
	t.Parallel()
	f := requestSetup(t)
	path := RequestsPath + f.create(t).Reference
	revoked := f.maker
	revoked.Roles = []auth.Role{auth.RoleApplicant}
	f.call(t, revoked, WorkPath, "", 403, "role_missing")
	f.call(t, revoked, path+submitPath, revOne, 403, "role_missing")
	f.call(t, auth.Principal{}, path, "", 401, "")
	f.call(t, f.maker, WorkPath+"?before=-1", "", 422, "invalid")
	if page := f.call(t, f.maker, WorkPath+"?before=1", "", 200, ""); strings.TrimSpace(page) != "[]" {
		t.Fatalf("end of queue = %s", page)
	}
	f.call(t, f.maker, path+cancelPath, "{}", 422, "invalid")
	f.call(t, f.maker, path+submitPath, `{"extra":1}`, 400, "")
	f.call(t, f.maker, path+submitPath, "", 405, "")
	f.call(t, f.maker, path+"/other", "", 404, "")
	unassigned := f.maker
	unassigned.Offices = nil
	f.call(t, unassigned, path, "", 404, "")
	var denied, failed, read int
	err := f.service.store.QueryRow(t.Context(), `SELECT count(*) FILTER (WHERE outcome='denied'),
		count(*) FILTER (WHERE outcome='failed'), count(*) FILTER (WHERE outcome='success')
		FROM core.audit_record WHERE target_kind='accounting_request' AND request_id='test-request'`).Scan(&denied, &failed, &read)
	if err != nil || denied != 2 || failed != 1 || read != 1 {
		t.Fatalf("denied=%d failed=%d read=%d: %v", denied, failed, read, err)
	}
}

func TestRequestWorkFollowsTaxpayerOffice(t *testing.T) {
	t.Parallel()
	f := requestSetup(t)
	ctx := t.Context()
	draft := Draft[examplePayload]{Taxpayer: "tp", AmountMinor: 300, Payload: examplePayload{Note: "ready"}}
	if _, err := f.drafts.Create(ctx, f.maker, "absent", draft); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unscoped taxpayer = %v", err)
	}
	st := f.service.store
	if _, err := st.Exec(ctx, `INSERT INTO registration_view VALUES ('reg', 'vat', 'tp', 'A', 'active', 'active', 1)`); err != nil {
		t.Fatal(err)
	}
	d, err := f.drafts.Create(ctx, f.maker, "taxpayer", draft)
	if err != nil {
		t.Fatal(err)
	}
	path := RequestsPath + d.Reference
	f.key = "submit-example"
	first := f.call(t, f.maker, path+submitPath, revOne, 200, "")
	if first != f.call(t, f.maker, path+submitPath, revOne, 200, "") {
		t.Fatal("retry returned different work")
	}
	f.call(t, f.maker, path+submitPath, revTwo, 409, "idempotency_key_conflict")
	other := f.other
	other.Office = "B"
	other.Offices = []auth.Office{"B"}
	f.call(t, other, path, "", 404, "")
	if _, err := st.Exec(ctx, `UPDATE registration_view SET office='B', registry_revision=2 WHERE taxpayer_reference='tp'`); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.maker, path, "", 404, "")
	f.call(t, f.maker, path+submitPath, revOne, 404, "")
	f.queue(t, f.maker)
	f.queue(t, other, d.Reference)
	f.assertRequest(t, other, path, "pending_approval", 2, "3.00")
}
