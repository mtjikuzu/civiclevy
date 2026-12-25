package filing_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/canon"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f1yNilReturnPath(obligation string) string {
	return "/api/v1/obligations/" + obligation + "/nil-return"
}

func f1yRequest(t *testing.T, handler http.Handler, actor auth.Principal,
	obligation, body, key string,
) *httptest.ResponseRecorder {
	t.Helper()
	return f1lRequest(t, handler, actor, http.MethodPost,
		f1yNilReturnPath(obligation), body, key)
}

func f1yScenario(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, st := f1iHandler(t)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	return handler, st
}

func f1ySnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	return f1lSnapshot(t, st) + "|" + f1sSnapshot(t, st)
}

func f1yExpectedDigest(t *testing.T) string {
	t.Helper()
	zero := f1lMustMoney(t, 0)
	digest, err := canon.Digest(map[string]any{
		"fields": map[string]any{
			"box_01_std_sales":   zero,
			"box_02_output_vat":  zero,
			"box_03_input_vat":   zero,
			"box_04_import_vat":  zero,
			"box_05_net_tax_due": zero,
		},
		"nil": true,
	})
	if err != nil {
		t.Fatalf("digest nil return content: %v", err)
	}
	return digest
}

func f1yPackWithoutNil(t *testing.T) *countrypack.Pack {
	t.Helper()
	base := f1iPack(t)
	copied := *base
	copied.Filing.ReturnTypes = append([]countrypack.ReturnType(nil), base.Filing.ReturnTypes...)
	for i := range copied.Filing.ReturnTypes {
		if copied.Filing.ReturnTypes[i].Code == "vat_monthly" {
			copied.Filing.ReturnTypes[i].Nil.Allowed = false
		}
	}
	return &copied
}

func TestF1yNilReturnFilesVersionReceiptAssessmentAndZeroHandoff(t *testing.T) {
	t.Parallel()
	handler, st := f1yScenario(t)
	rec := f1yRequest(t, handler, f1eOwner1(), "ob-1", "", "f1y-key-one")
	view := f1lDecodeVersion(t, rec, http.StatusCreated)
	wantDigest := f1yExpectedDigest(t)
	f1yAssertNilVersion(t, view, wantDigest)
	f1yAssertNilStoredRows(t, st, view.Return)
	f1yAssertNilObligation(t, st, view.Return)
	f1yAssertNilSubmittedEvent(t, st, view.Return, wantDigest)
	f1yAssertNilHandoffAcknowledged(t, handler, st, view, wantDigest)
}

func f1yAssertNilVersion(t *testing.T, view filing.ReturnVersionView, wantDigest string) {
	t.Helper()
	if view.Return == "" || view.Version != 1 || view.Kind != filing.ReturnKindOriginal ||
		view.State != filing.ReturnStateSubmitted || view.Channel != filing.ReturnChannelAPI ||
		view.DefinitionCode != "vat_monthly" || view.DefinitionVersion != 1 ||
		!view.Nil || !view.Content.Nil || view.Digest != wantDigest ||
		view.SubmittedBy != "principal-owner" || view.FiledAt != f1iInstant.UTC() ||
		view.FiledOn != "2027-01-05" || view.Revision != 1 || view.Receipt == nil {
		t.Fatalf("nil version = %+v, want submitted nil version with digest %s", view, wantDigest)
	}
	if len(view.Content.Fields) != 5 {
		t.Fatalf("nil content fields = %+v, want all five zero boxes", view.Content.Fields)
	}
	for id, raw := range view.Content.Fields {
		if string(raw) != `"0.00"` {
			t.Fatalf("nil content field %s = %s, want \"0.00\"", id, raw)
		}
	}
	f1oAssertReceiptMatchesVersion(t, *view.Receipt, view)
}

func f1yAssertNilStoredRows(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	var nilFlag bool
	var state, digest string
	if err := st.QueryRow(t.Context(),
		`SELECT state, nil, content_digest FROM return_version
		 WHERE "return" = $1 AND version_no = 1`, ref).
		Scan(&state, &nilFlag, &digest); err != nil {
		t.Fatalf("read nil return version: %v", err)
	}
	if state != filing.ReturnStateHandedOver || !nilFlag || digest != f1yExpectedDigest(t) {
		t.Fatalf("stored nil version = state %s nil %v digest %s", state, nilFlag, digest)
	}
	var drafts, receipts, versions, assessments int64
	if err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM return_draft WHERE "return" = $1),
		(SELECT count(*) FROM filing_receipt WHERE "return" = $1),
		(SELECT count(*) FROM return_version WHERE "return" = $1),
		(SELECT count(*) FROM assessment WHERE "return" = $1)`, ref).
		Scan(&drafts, &receipts, &versions, &assessments); err != nil {
		t.Fatalf("read nil return row counts: %v", err)
	}
	if drafts != 0 || receipts != 1 || versions != 1 || assessments != 1 {
		t.Fatalf("nil row counts = draft %d receipt %d version %d assessment %d, want 0/1/1/1",
			drafts, receipts, versions, assessments)
	}
	var outcome string
	var declared, assessed int64
	if err := st.QueryRow(t.Context(),
		`SELECT outcome, declared_tax_due, assessed_tax_due FROM assessment
		 WHERE "return" = $1 AND version_no = 1`, ref).
		Scan(&outcome, &declared, &assessed); err != nil {
		t.Fatalf("read nil assessment: %v", err)
	}
	if outcome != filing.AssessmentOutcomePassed || declared != 0 || assessed != 0 {
		t.Fatalf("nil assessment = %s declared %d assessed %d, want passed zero amount",
			outcome, declared, assessed)
	}
	var handoffs, entries int64
	var amount int64
	var businessRef string
	if err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM liability_handoff WHERE "return" = $1),
		(SELECT count(*) FROM liability_handoff_entry e
		 JOIN liability_handoff h ON h.reference = e.handoff WHERE h."return" = $1),
		COALESCE((SELECT e.amount FROM liability_handoff_entry e
		 JOIN liability_handoff h ON h.reference = e.handoff WHERE h."return" = $1 LIMIT 1), -1),
		COALESCE((SELECT e.business_reference FROM liability_handoff_entry e
		 JOIN liability_handoff h ON h.reference = e.handoff WHERE h."return" = $1 LIMIT 1), '')`,
		ref).Scan(&handoffs, &entries, &amount, &businessRef); err != nil {
		t.Fatalf("read nil handoff: %v", err)
	}
	if handoffs != 1 || entries != 1 || amount != 0 || businessRef != ref+"/v1/post/1" {
		t.Fatalf("nil handoff = handoffs %d entries %d amount %d business %s, want one zero post",
			handoffs, entries, amount, businessRef)
	}
}

func f1yAssertNilObligation(t *testing.T, st *store.Store, ref string) {
	t.Helper()
	var state, filedReturn, firstFiledOn string
	if err := st.QueryRow(t.Context(),
		`SELECT state, filed_return, first_filed_on FROM obligation WHERE reference = 'ob-1'`).
		Scan(&state, &filedReturn, &firstFiledOn); err != nil {
		t.Fatalf("read nil obligation: %v", err)
	}
	if state != "filed" || filedReturn != ref || firstFiledOn != "2027-01-05" {
		t.Fatalf("nil obligation = %s/%s/%s, want filed with return and day",
			state, filedReturn, firstFiledOn)
	}
}

func f1yAssertNilSubmittedEvent(t *testing.T, st *store.Store, ref, wantDigest string) {
	t.Helper()
	var raw []byte
	if err := st.QueryRow(t.Context(),
		`SELECT data FROM outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnSubmitted)).Scan(&raw); err != nil {
		t.Fatalf("read nil return_submitted event: %v", err)
	}
	var payload filing.ReturnSubmittedPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode nil return_submitted payload: %v", err)
	}
	if payload.Return != ref || payload.Version != 1 || !payload.Nil ||
		payload.Digest != wantDigest || payload.Channel != filing.ReturnChannelAPI {
		t.Fatalf("nil return_submitted payload = %+v, want nil digest %s", payload, wantDigest)
	}
}

func f1yAssertNilHandoffAcknowledged(t *testing.T, handler http.Handler, st *store.Store,
	version filing.ReturnVersionView, wantDigest string,
) {
	t.Helper()
	assessment := f1pDecodeAssessment(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(version.Return, 1)+"/assessment", "", ""))
	if assessment.Outcome != filing.AssessmentOutcomePassed ||
		assessment.DeclaredTaxDue != "0.00" || assessment.AssessedTaxDue != "0.00" {
		t.Fatalf("nil assessment view = %+v, want passed 0.00", assessment)
	}
	handoffRef, businessRef := f1uHandoff(t, st)
	ackAt := f1iInstant.Add(5 * time.Second)
	ack := f1uAcknowledgement(t, handoffRef, []string{businessRef}, f1uJournalReference, ackAt)
	event := f1uAcknowledgementEvent(t, f1uAckEventID, ack, ackAt)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(f1iPack(t)).Apply))
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive nil handoff acknowledgement: %v", err)
	}
	f1uAssertHandoffRow(t, st, handoffRef, filing.HandoffStateAcknowledged,
		f1uJournalReference, 2)
	f1uAssertVersionRow(t, st, version.Return, filing.ReturnStatePosted, 4, 4)
	posted := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(version.Return, 1), "", ""), http.StatusOK)
	if posted.State != filing.ReturnStatePosted || !posted.Nil || posted.Digest != wantDigest {
		t.Fatalf("posted nil version = %+v, want posted nil digest %s", posted, wantDigest)
	}
}

func TestF1yNilReturnIdempotencyAndAlreadyFiledRefusal(t *testing.T) {
	t.Parallel()
	handler, st := f1yScenario(t)
	first := f1yRequest(t, handler, f1eOwner1(), "ob-1", "", "f1y-idem")
	view := f1lDecodeVersion(t, first, http.StatusCreated)
	before := f1ySnapshot(t, st)
	replay := f1yRequest(t, handler, f1eOwner1(), "ob-1", "", "f1y-idem")
	replayed := f1lDecodeVersion(t, replay, http.StatusCreated)
	if strings.TrimSpace(replay.Body.String()) != strings.TrimSpace(first.Body.String()) ||
		replayed.Return != view.Return || replayed.Digest != view.Digest {
		t.Fatalf("idempotent nil replay differs: first=%s replay=%s", first.Body, replay.Body)
	}
	if got := f1ySnapshot(t, st); got != before {
		t.Fatalf("idempotent replay changed state: before=%s after=%s", before, got)
	}

	conflict := f1yRequest(t, handler, f1eOwner1(), "ob-1", "", "f1y-other-key")
	f1mAssertReturnAlreadyFiled(t, conflict, view.Return)
	if got := f1ySnapshot(t, st); got != before {
		t.Fatalf("refused nil after filing changed state: before=%s after=%s", before, got)
	}
	reused := f1yRequest(t, handler, f1eOwner1(), "ob-1", "{}", "f1y-idem")
	f1iAssertProblem(t, reused, http.StatusConflict, "/idempotency_key", "idempotency_key_conflict")
	if got := f1ySnapshot(t, st); got != before {
		t.Fatalf("key reuse conflict changed state: before=%s after=%s", before, got)
	}
}

func TestF1yNilNotAllowedStoresNothing(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandlerWithPack(t, f1yPackWithoutNil(t))
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	before := f1ySnapshot(t, st)
	rec := f1yRequest(t, handler, f1eOwner1(), "ob-1", "", "f1y-not-allowed")
	f1iAssertProblem(t, rec, http.StatusUnprocessableEntity, "/nil", "nil_not_allowed")
	if got := f1ySnapshot(t, st); got != before {
		t.Fatalf("nil_not_allowed changed state: before=%s after=%s", before, got)
	}
}

func TestF1yNilReturnRefusalsLeaveStateUnchanged(t *testing.T) {
	t.Parallel()
	handler, st := f1yScenario(t)
	f1iSeedObligation(t, st, "typereg-1", "ob-scheduled", "2027-02-01", "2027-02-01", "scheduled")
	f1iSeedObligation(t, st, "typereg-1", "ob-filed", "2026-11-01", "2026-12-01", "filed")
	before := f1ySnapshot(t, st)
	cases := []struct {
		name   string
		status int
		call   func() *httptest.ResponseRecorder
	}{
		{"missing key", http.StatusBadRequest, func() *httptest.ResponseRecorder {
			return f1yRequest(t, handler, f1eOwner1(), "ob-1", "", "")
		}},
		{"malformed body", http.StatusBadRequest, func() *httptest.ResponseRecorder {
			return f1yRequest(t, handler, f1eOwner1(), "ob-1", "{", "f1y-malformed")
		}},
		{"wrong method", http.StatusMethodNotAllowed, func() *httptest.ResponseRecorder {
			return f1iRequest(t, handler, f1eOwner1(), http.MethodGet,
				f1yNilReturnPath("ob-1"), "")
		}},
		{"other applicant", http.StatusNotFound, func() *httptest.ResponseRecorder {
			return f1yRequest(t, handler, f1eOwner2(), "ob-1", "", "f1y-other")
		}},
		{"no principal", http.StatusUnauthorized, func() *httptest.ResponseRecorder {
			return f1iRequestNoPrincipal(t, handler, http.MethodPost,
				f1yNilReturnPath("ob-1"), "")
		}},
		{"missing obligation", http.StatusNotFound, func() *httptest.ResponseRecorder {
			return f1yRequest(t, handler, f1eOwner1(), "ob-missing", "", "f1y-missing")
		}},
		{"window not open", http.StatusConflict, func() *httptest.ResponseRecorder {
			return f1yRequest(t, handler, f1eOwner1(), "ob-scheduled", "", "f1y-scheduled")
		}},
		{"filed without return", http.StatusConflict, func() *httptest.ResponseRecorder {
			return f1yRequest(t, handler, f1eOwner1(), "ob-filed", "", "f1y-filed")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := tc.call()
			switch tc.name {
			case "missing key":
				f1iAssertProblem(t, rec, tc.status, "/idempotency_key", "idempotency_key_required")
			case "window not open":
				f1iAssertProblem(t, rec, tc.status, "/obligation", "obligation_not_open")
			case "filed without return":
				f1mAssertReturnAlreadyFiled(t, rec, "ob-filed")
			default:
				f1iAssertProblem(t, rec, tc.status, "", "")
			}
			if got := f1ySnapshot(t, st); got != before {
				t.Fatalf("%s changed state: before=%s after=%s", tc.name, before, got)
			}
		})
	}

}

func TestF1yNilReturnRefusesBootstrappingView(t *testing.T) {
	t.Parallel()
	handler, st := f1yScenario(t)
	if _, err := st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = $1 WHERE registration_reference = $2`,
		filing.ViewBootstrapping, "typereg-1"); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	broken := f1ySnapshot(t, st)
	f1iAssertProblem(t, f1yRequest(t, handler, f1eOwner1(), "ob-1", "", "f1y-boot"),
		http.StatusConflict, "/registration_reference", "registration_view_not_ready")
	if got := f1ySnapshot(t, st); got != broken {
		t.Fatalf("bootstrapping refusal changed state: before=%s after=%s", broken, got)
	}
}

type f1yResponse struct {
	rec *httptest.ResponseRecorder
}

func TestF1yConcurrentNilReturnsStoreOneVersion(t *testing.T) {
	t.Parallel()
	handler, st := f1yScenario(t)
	created, conflicts := f1yConcurrentOutcomes(t, f1yRunConcurrentNilReturns(t, handler))
	if created != 1 || conflicts != 1 {
		t.Fatalf("concurrent nil outcomes = created %d conflicts %d, want 1/1",
			created, conflicts)
	}
	f1yAssertConcurrentNilRows(t, st)
}

func f1yRunConcurrentNilReturns(t *testing.T, handler http.Handler) []f1yResponse {
	t.Helper()
	start := make(chan struct{})
	results := make(chan f1yResponse, 2)
	var wg sync.WaitGroup
	for _, key := range []string{"f1y-race-one", "f1y-race-two"} {
		wg.Add(1)
		go func(key string) {
			defer wg.Done()
			<-start
			req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), f1eOwner1()),
				http.MethodPost, f1yNilReturnPath("ob-1"), http.NoBody)
			req.Header.Set(idempotency.HeaderKey, key)
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			results <- f1yResponse{rec: rec}
		}(key)
	}
	close(start)
	wg.Wait()
	close(results)
	out := make([]f1yResponse, 0, 2)
	for result := range results {
		out = append(out, result)
	}
	return out
}

func f1yConcurrentOutcomes(t *testing.T, results []f1yResponse) (int, int) {
	t.Helper()
	created, conflicts := 0, 0
	for _, result := range results {
		switch result.rec.Code {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			var problem api.Problem
			if err := json.Unmarshal(result.rec.Body.Bytes(), &problem); err != nil {
				t.Fatalf("decode conflict: %v", err)
			}
			for _, issue := range problem.Errors {
				if issue.Pointer == "/return" && issue.Reason == "return_already_filed" {
					conflicts++
				}
			}
		default:
			t.Fatalf("concurrent nil return status = %d; body=%s",
				result.rec.Code, result.rec.Body.String())
		}
	}
	return created, conflicts
}

func f1yAssertConcurrentNilRows(t *testing.T, st *store.Store) {
	t.Helper()
	var returns, versions, receipts, handoffs int64
	if err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM tax_return),
		(SELECT count(*) FROM return_version),
		(SELECT count(*) FROM filing_receipt),
		(SELECT count(*) FROM liability_handoff)`).Scan(
		&returns, &versions, &receipts, &handoffs); err != nil {
		t.Fatalf("count concurrent nil rows: %v", err)
	}
	if returns != 1 || versions != 1 || receipts != 1 || handoffs != 1 {
		t.Fatalf("concurrent nil rows = return %d version %d receipt %d handoff %d, want all 1",
			returns, versions, receipts, handoffs)
	}
}

func TestF1yNilReturnReplacesExistingDraftAndRefusesOtherOwner(t *testing.T) {
	t.Parallel()
	handler, st := f1yScenario(t)
	opened := f1iOpenReturn(t, handler, "ob-1")
	f1sSaveDraft(t, handler, opened.Reference, f1sCleanDraft42500)
	before := f1ySnapshot(t, st)
	f1iAssertProblem(t, f1yRequest(t, handler, f1eOwner2(), "ob-1", "", "f1y-draft-other"),
		http.StatusNotFound, "", "")
	if got := f1ySnapshot(t, st); got != before {
		t.Fatalf("other owner nil return changed state: before=%s after=%s", before, got)
	}
	rec := f1yRequest(t, handler, f1eOwner1(), "ob-1", "", "f1y-draft-owner")
	view := f1lDecodeVersion(t, rec, http.StatusCreated)
	if view.Return != opened.Reference || !view.Nil || view.Digest != f1yExpectedDigest(t) {
		t.Fatalf("nil return on draft = %+v, want nil version for %s", view, opened.Reference)
	}
	if got := f1yCount(t, st, `SELECT count(*) FROM return_draft WHERE "return" = $1`,
		opened.Reference); got != 0 {
		t.Fatalf("draft rows after nil return = %d, want 0", got)
	}
}

func f1yCount(t *testing.T, st *store.Store, query string, args ...any) int64 {
	t.Helper()
	var count int64
	if err := st.QueryRow(t.Context(), query, args...).Scan(&count); err != nil {
		t.Fatalf("count query %q: %v", query, err)
	}
	return count
}

func f1yPackWithBrokenNilTemplate(t *testing.T) *countrypack.Pack {
	t.Helper()
	base := f1iPack(t)
	copied := *base
	copied.Filing.Definitions = append([]countrypack.ReturnDefinition(nil), base.Filing.Definitions...)
	for i := range copied.Filing.Definitions {
		if copied.Filing.Definitions[i].ReturnType != "vat_monthly" {
			continue
		}
		def := copied.Filing.Definitions[i]
		template := make(map[string]json.RawMessage, len(def.NilTemplate))
		for id, value := range def.NilTemplate {
			if id == "box_05_net_tax_due" {
				continue
			}
			template[id] = value
		}
		def.NilTemplate = template
		copied.Filing.Definitions[i] = def
	}
	return &copied
}

func TestF1yNilReturnBrokenTemplateRefusedAndRolledBack(t *testing.T) {
	t.Parallel()
	handler, st := f1iHandlerWithPack(t, f1yPackWithBrokenNilTemplate(t))
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	before := f1ySnapshot(t, st)
	rec := f1yRequest(t, handler, f1eOwner1(), "ob-1", "", "f1y-broken-template")
	f1iAssertProblem(t, rec, http.StatusUnprocessableEntity,
		"/fields/box_05_net_tax_due", "required")
	if got := f1ySnapshot(t, st); got != before {
		t.Fatalf("broken nil template changed state: before=%s after=%s", before, got)
	}
}

func TestF1yNilReturnMissingDefinitionAndOpenWithVersion(t *testing.T) {
	t.Parallel()
	handler, st := f1yScenario(t)
	insertFilingObligation(t, st, f1eObligation{
		ref: "ob-unknown", registration: "typereg-1", returnType: "unknown_type",
		periodStart: "2026-12-01", opensOn: "2027-01-01",
		statutory: "2027-01-20", effective: "2027-02-20", state: "open",
	})
	before := f1ySnapshot(t, st)
	f1iAssertProblem(t, f1yRequest(t, handler, f1eOwner1(), "ob-unknown", "", "f1y-no-def"),
		http.StatusUnprocessableEntity, "/return_type", "definition_not_found")
	if got := f1ySnapshot(t, st); got != before {
		t.Fatalf("missing definition refusal changed state: before=%s after=%s", before, got)
	}

	first := f1lDecodeVersion(t, f1yRequest(t, handler, f1eOwner1(), "ob-1", "", "f1y-open-version"),
		http.StatusCreated)
	if _, err := st.Exec(t.Context(),
		`UPDATE obligation SET state = 'open', filed_return = '', first_filed_on = ''
		 WHERE reference = 'ob-1'`); err != nil {
		t.Fatalf("reopen obligation behind existing version: %v", err)
	}
	before = f1ySnapshot(t, st)
	conflict := f1yRequest(t, handler, f1eOwner1(), "ob-1", "", "f1y-open-version-two")
	f1mAssertReturnAlreadyFiled(t, conflict, first.Return)
	if got := f1ySnapshot(t, st); got != before {
		t.Fatalf("open obligation with version changed state: before=%s after=%s", before, got)
	}
}

func TestF1yNilReturnUnavailableServiceAndInvalidTimezone(t *testing.T) {
	t.Parallel()
	var unavailable *filing.ReturnService
	if _, err := unavailable.FileNilReturn(t.Context(), f1eOwner1(), "ob-1"); err == nil {
		t.Fatal("unavailable nil return service succeeded")
	}
	st := openFilingTestStore(t)
	pack := f1iPack(t)
	bad := *pack
	bad.Timezone = "Bad/Zone"
	service := filing.NewReturnService(st, &bad, f1iClock())
	if _, err := service.FileNilReturn(t.Context(), f1eOwner1(), "ob-1"); err == nil ||
		!strings.Contains(err.Error(), "nil return local day") {
		t.Fatalf("nil return with invalid timezone error = %v, want local day failure", err)
	}
}
