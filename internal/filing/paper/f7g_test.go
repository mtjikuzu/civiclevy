package paper

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	f7gBatchCount      = 20
	f7gDispatchA       = "principal-dispatch-a"
	f7gDispatchB       = "principal-dispatch-b"
	f7gActionDispatch  = "dispatch"
	f7gActionReceipt   = "receipt"
	f7gMissingBatchRef = "paper-batch-missing"
)

type f7gFixture struct {
	env   *f7bEnv
	batch BatchView
}

func f7gPreparedBatch(t *testing.T) *f7gFixture {
	t.Helper()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7fSeedVATReceipts(t, env, "typereg-f7g", tin, f7gBatchCount)
	assembly := f7fDecodeAssembly(t, f7fRequest(t, env.handler, f7fDispatch("A"),
		http.MethodPost, PaperBatchesPath, ""))
	if len(assembly.Batches) != 1 || assembly.Batches[0].SystemCount != f7gBatchCount ||
		len(assembly.Batches[0].Documents) != f7gBatchCount {
		t.Fatalf("assembly = %+v, want one batch of %d", assembly, f7gBatchCount)
	}
	batch := assembly.Batches[0]
	prepared := f7fDecodeBatch(t, f7fRequest(t, env.handler, f7fDispatch("A"),
		http.MethodPost, f7fConfirmationPath(batch.Reference), ""))
	if prepared.State != BatchStatePrepared || prepared.SystemCount != f7gBatchCount ||
		prepared.Revision != 2 || prepared.SentCount != 0 ||
		prepared.SentBy != "" || prepared.ReceivedCount != 0 || prepared.ReceivedBy != "" {
		t.Fatalf("prepared batch = %+v", prepared)
	}
	return &f7gFixture{env: env, batch: prepared}
}

func f7gSecondDispatchOfficer() auth.Principal {
	return auth.Principal{
		ID:       domain.PrincipalID(f7gDispatchB),
		Roles:    []auth.Role{auth.Role(RoleDispatchOfficer)},
		Office:   "A",
		Offices:  []auth.Office{"A"},
		Segments: []string{"small"},
	}
}

func f7gActionPath(batch, action string) string {
	return f7fBatchPath(batch) + "/" + action
}

func f7gCountBody(count int) string {
	return fmt.Sprintf(`{"physical_count":%d}`, count)
}

func f7gMove(t *testing.T, f *f7gFixture, actor auth.Principal, action, body string,
) *httptest.ResponseRecorder {
	t.Helper()
	return f7fRequest(t, f.env.handler, actor, http.MethodPost,
		f7gActionPath(f.batch.Reference, action), body)
}

func f7gAssertCustody(t *testing.T, view BatchView, state string,
	receivedCount int, receivedBy string, revision int,
) {
	t.Helper()
	if view.State != state || view.SystemCount != f7gBatchCount ||
		view.SentCount != f7gBatchCount || view.SentBy != f7gDispatchA ||
		view.ReceivedCount != receivedCount || view.ReceivedBy != receivedBy ||
		view.Revision != revision || view.Office != "A" ||
		view.ReturnType != "vat_monthly" || len(view.Documents) != f7gBatchCount {
		t.Fatalf("batch custody = %+v, want state %s sent %d/%s received %d/%s revision %d",
			view, state, f7gBatchCount, f7gDispatchA,
			receivedCount, receivedBy, revision)
	}
}

func f7gAssertStored(t *testing.T, env *f7bEnv, ref string, want BatchView) {
	t.Helper()
	var state, sentBy, receivedBy string
	var system, sent, received, revision int
	if err := env.st.QueryRow(t.Context(),
		`SELECT state, system_count, sent_count, sent_by, received_count, received_by, revision
		 FROM paper_batch WHERE reference = $1`, ref).
		Scan(&state, &system, &sent, &sentBy, &received, &receivedBy, &revision); err != nil {
		t.Fatalf("read stored batch %s: %v", ref, err)
	}
	if state != want.State || system != want.SystemCount || sent != want.SentCount ||
		sentBy != want.SentBy || received != want.ReceivedCount ||
		receivedBy != want.ReceivedBy || revision != want.Revision {
		t.Fatalf("stored batch = %s/%d/%d/%s/%d/%s/%d, want %s/%d/%d/%s/%d/%s/%d",
			state, system, sent, sentBy, received, receivedBy, revision,
			want.State, want.SystemCount, want.SentCount, want.SentBy,
			want.ReceivedCount, want.ReceivedBy, want.Revision)
	}
}

func f7gAssertReadBack(t *testing.T, f *f7gFixture, want BatchView) {
	t.Helper()
	got := f7fDecodeBatch(t, f7fRequest(t, f.env.handler, f7fCaptureReader(),
		http.MethodGet, f7fBatchPath(want.Reference), ""))
	f7fAssertBatchView(t, got, want)
}

func f7gAssertCountRefusals(t *testing.T, f *f7gFixture, actor auth.Principal,
	action string, counts []int, before string,
) {
	t.Helper()
	for _, count := range counts {
		rec := f7gMove(t, f, actor, action, f7gCountBody(count))
		f7fAssertRefusal(t, f.env, before, rec, http.StatusConflict,
			pointerPhysicalCount, string(domain.ReasonCountMismatch))
	}
}

func f7gAssertCountInputRefusals(t *testing.T, f *f7gFixture,
	actor auth.Principal, action, before string,
) {
	t.Helper()
	for _, tc := range []struct{ body, reason string }{
		{"", reasonCountRequired},
		{"{}", reasonCountRequired},
		{`{"physical_count":-1}`, reasonInvalidFormat},
	} {
		rec := f7gMove(t, f, actor, action, tc.body)
		f7fAssertRefusal(t, f.env, before, rec,
			http.StatusUnprocessableEntity, pointerPhysicalCount, tc.reason)
	}
}

func TestF7gDispatchesAndReceivesWithCountsAndOfficers(t *testing.T) {
	t.Parallel()
	f := f7gPreparedBatch(t)

	sent := f7fDecodeBatch(t, f7gMove(t, f, f7fDispatch("A"), f7gActionDispatch,
		f7gCountBody(f7gBatchCount)))
	f7gAssertCustody(t, sent, BatchStateSent, 0, "", 3)
	f7gAssertReadBack(t, f, sent)
	f7gAssertStored(t, f.env, sent.Reference, sent)
	f7fAssertStoredMembership(t, f.env, 1)

	received := f7fDecodeBatch(t, f7gMove(t, f, f7gSecondDispatchOfficer(),
		f7gActionReceipt, f7gCountBody(f7gBatchCount)))
	f7gAssertCustody(t, received, BatchStateReceived, f7gBatchCount, f7gDispatchB, 4)
	f7gAssertReadBack(t, f, received)
	f7gAssertStored(t, f.env, received.Reference, received)
}

func TestF7gRefusesCountMismatchAndKeepsBatchState(t *testing.T) {
	t.Parallel()
	f := f7gPreparedBatch(t)
	prepared := f7fSnapshot(t, f.env.st)
	f7gAssertCountRefusals(t, f, f7fDispatch("A"), f7gActionDispatch,
		[]int{0, 19, 21}, prepared)
	f7gAssertStored(t, f.env, f.batch.Reference, f.batch)

	sent := f7fDecodeBatch(t, f7gMove(t, f, f7fDispatch("A"), f7gActionDispatch,
		f7gCountBody(f7gBatchCount)))
	sentSnapshot := f7fSnapshot(t, f.env.st)
	f7gAssertCountRefusals(t, f, f7gSecondDispatchOfficer(), f7gActionReceipt,
		[]int{0, 19, 21}, sentSnapshot)
	f7gAssertStored(t, f.env, sent.Reference, sent)

	received := f7fDecodeBatch(t, f7gMove(t, f, f7gSecondDispatchOfficer(),
		f7gActionReceipt, f7gCountBody(f7gBatchCount)))
	f7gAssertCustody(t, received, BatchStateReceived, f7gBatchCount, f7gDispatchB, 4)
}

func TestF7gRefusesAbsentOrNegativeCount(t *testing.T) {
	t.Parallel()
	f := f7gPreparedBatch(t)
	prepared := f7fSnapshot(t, f.env.st)
	f7gAssertCountInputRefusals(t, f, f7fDispatch("A"), f7gActionDispatch, prepared)
	f7fAssertRefusal(t, f.env, prepared,
		f7gMove(t, f, f7fDispatch("A"), f7gActionDispatch,
			`{"physical_count":20,"extra":1}`),
		http.StatusBadRequest, "", "")
	f7fAssertRefusal(t, f.env, prepared,
		f7gMove(t, f, f7fDispatch("A"), f7gActionDispatch, "{"),
		http.StatusBadRequest, "", "")
	f7gAssertStored(t, f.env, f.batch.Reference, f.batch)

	sent := f7fDecodeBatch(t, f7gMove(t, f, f7fDispatch("A"), f7gActionDispatch,
		f7gCountBody(f7gBatchCount)))
	sentSnapshot := f7fSnapshot(t, f.env.st)
	f7gAssertCountInputRefusals(t, f, f7gSecondDispatchOfficer(),
		f7gActionReceipt, sentSnapshot)
	f7gAssertStored(t, f.env, sent.Reference, sent)

	received := f7fDecodeBatch(t, f7gMove(t, f, f7gSecondDispatchOfficer(),
		f7gActionReceipt, f7gCountBody(f7gBatchCount)))
	f7gAssertCustody(t, received, BatchStateReceived, f7gBatchCount, f7gDispatchB, 4)
}

func TestF7gDispatchingOfficerCannotReceive(t *testing.T) {
	t.Parallel()
	f := f7gPreparedBatch(t)
	sent := f7fDecodeBatch(t, f7gMove(t, f, f7fDispatch("A"), f7gActionDispatch,
		f7gCountBody(f7gBatchCount)))
	before := f7fSnapshot(t, f.env.st)

	rec := f7gMove(t, f, f7fDispatch("A"), f7gActionReceipt,
		f7gCountBody(f7gBatchCount))
	f7fAssertRefusal(t, f.env, before, rec, http.StatusForbidden,
		pointerReceivedBy, string(domain.ReasonSeparationOfDuties))
	f7gAssertStored(t, f.env, sent.Reference, sent)
}

func TestF7gRequiresRoleOfficeAndState(t *testing.T) {
	t.Parallel()
	f := f7gPreparedBatch(t)
	before := f7fSnapshot(t, f.env.st)
	dispatchPath := f7gActionPath(f.batch.Reference, f7gActionDispatch)
	receiptPath := f7gActionPath(f.batch.Reference, f7gActionReceipt)
	body := f7gCountBody(f7gBatchCount)
	for _, tc := range []struct {
		actor           auth.Principal
		method, path    string
		body            string
		status          int
		pointer, reason string
	}{
		{f7bApplicant(), http.MethodPost, dispatchPath, body,
			http.StatusForbidden, "/roles", "role_missing"},
		{f7bApplicant(), http.MethodPost, receiptPath, body,
			http.StatusForbidden, "/roles", "role_missing"},
		{f7fDispatch("B"), http.MethodPost, dispatchPath, body,
			http.StatusForbidden, "/office", "office_scope"},
		{f7fDispatch("B"), http.MethodPost, receiptPath, body,
			http.StatusForbidden, "/office", "office_scope"},
		{f7fDispatchUnassigned(), http.MethodPost, dispatchPath, body,
			http.StatusForbidden, "/office", "office_scope"},
		{f7fDispatch("A"), http.MethodGet, dispatchPath, "",
			http.StatusMethodNotAllowed, "", ""},
		{f7fDispatch("A"), http.MethodGet, receiptPath, "",
			http.StatusMethodNotAllowed, "", ""},
		{f7fDispatch("A"), http.MethodPost,
			f7gActionPath(f7gMissingBatchRef, f7gActionDispatch), body,
			http.StatusNotFound, "", ""},
		{f7fDispatch("A"), http.MethodPost,
			f7gActionPath(f7gMissingBatchRef, f7gActionReceipt), body,
			http.StatusNotFound, "", ""},
		{f7fDispatch("A"), http.MethodPost, receiptPath, body,
			http.StatusConflict, pointerBatchState, string(domain.ReasonInvalidState)},
	} {
		rec := f7fRequest(t, f.env.handler, tc.actor, tc.method, tc.path, tc.body)
		f7fAssertRefusal(t, f.env, before, rec, tc.status, tc.pointer, tc.reason)
	}
	f7fAssertRefusal(t, f.env, before,
		f7fRequestNoPrincipal(t, f.env.handler, http.MethodPost, dispatchPath),
		http.StatusUnauthorized, "", "")

	sent := f7fDecodeBatch(t, f7gMove(t, f, f7fDispatch("A"), f7gActionDispatch, body))
	sentSnapshot := f7fSnapshot(t, f.env.st)
	f7fAssertRefusal(t, f.env, sentSnapshot,
		f7gMove(t, f, f7fDispatch("A"), f7gActionDispatch, body),
		http.StatusConflict, pointerBatchState, string(domain.ReasonInvalidState))
	f7gAssertStored(t, f.env, sent.Reference, sent)

	received := f7fDecodeBatch(t, f7gMove(t, f, f7gSecondDispatchOfficer(),
		f7gActionReceipt, body))
	receivedSnapshot := f7fSnapshot(t, f.env.st)
	f7fAssertRefusal(t, f.env, receivedSnapshot,
		f7gMove(t, f, f7gSecondDispatchOfficer(), f7gActionReceipt, body),
		http.StatusConflict, pointerBatchState, string(domain.ReasonInvalidState))
	f7gAssertStored(t, f.env, received.Reference, received)
}

func TestF7gServiceUnavailableRefuses(t *testing.T) {
	t.Parallel()
	count := f7gBatchCount
	in := BatchCountInput{PhysicalCount: &count}
	receiptIn := BatchReceiptInput{PhysicalCount: &count}
	var nilService *Service
	if _, err := nilService.DispatchBatch(t.Context(), f7fDispatch("A"),
		"paper-batch-1", in); err == nil {
		t.Fatal("nil service DispatchBatch succeeded, want error")
	}
	if _, err := nilService.ReceiptBatch(t.Context(), f7fDispatch("A"),
		"paper-batch-1", receiptIn); err == nil {
		t.Fatal("nil service ReceiptBatch succeeded, want error")
	}
	svc := NewService(nil, f7bPack(t), nil)
	if _, err := svc.DispatchBatch(t.Context(), f7fDispatch("A"),
		"paper-batch-1", in); err == nil {
		t.Fatal("unavailable store DispatchBatch succeeded, want error")
	}
	if _, err := svc.ReceiptBatch(t.Context(), f7fDispatch("A"),
		"paper-batch-1", receiptIn); err == nil {
		t.Fatal("unavailable store ReceiptBatch succeeded, want error")
	}
}
