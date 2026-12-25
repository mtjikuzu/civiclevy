package paper

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f7dPath(receipt string) string {
	return "/api/v1/filing-receipts/" + receipt + "/prints"
}

func f7dPostPrint(t *testing.T, handler http.Handler, actor auth.Principal,
	receipt string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, f7dPath(receipt), http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7dPostPrintNoPrincipal(t *testing.T, handler http.Handler,
	receipt string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		f7dPath(receipt), http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7dDecodePrint(t *testing.T, rec *httptest.ResponseRecorder) PrintView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var view PrintView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode print view: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f7dReprintOfficer() auth.Principal {
	return auth.Principal{
		ID:       "principal-intake-reprint",
		Roles:    []auth.Role{auth.Role(RoleIntakeOfficer)},
		Office:   "A",
		Offices:  []auth.Office{"A"},
		Segments: []string{"small"},
	}
}

func f7dState(t *testing.T, st *store.Store) (immutable, prints string) {
	t.Helper()
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(d)::text, ',' ORDER BY d.reference)
		             FROM paper_document d), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(r)::text, ',' ORDER BY r.reference)
		             FROM filing_receipt r), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		             FROM obligation o), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(oh)::text, ',' ORDER BY oh.id)
		             FROM obligation_history oh), '') || '|' ||
		   COALESCE((SELECT string_agg(event_id || ':' || event_type, ',' ORDER BY event_id)
		             FROM outbox), '') || '|' ||
		   COALESCE((SELECT last_value::text || ':' || is_called::text
		             FROM filing_receipt_reference_seq), ''),
		   COALESCE((SELECT string_agg(to_jsonb(p)::text, ',' ORDER BY p.subject, p.print_no)
		             FROM print_event p), '')`).Scan(&immutable, &prints); err != nil {
		t.Fatalf("read F7d state: %v", err)
	}
	return immutable, prints
}

func f7dSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	immutable, prints := f7dState(t, st)
	return immutable + "|" + prints
}

type f7dPrintWant struct {
	count      int
	copyFlag   bool
	copyNumber int
	printedBy  string
	at         time.Time
}

func f7dAssertPrint(t *testing.T, view PrintView, original DocumentView,
	want f7dPrintWant,
) {
	t.Helper()
	expected := original
	expected.Receipt.PrintCount = want.count
	if !reflect.DeepEqual(view.DocumentView, expected) {
		t.Fatalf("printed document = %+v, want %+v", view.DocumentView, expected)
	}
	if view.PrintNumber != want.count || view.Copy != want.copyFlag ||
		view.CopyNumber != want.copyNumber || view.PrintedBy != want.printedBy ||
		!view.PrintedAt.Equal(want.at) {
		t.Fatalf("print metadata = number %d copy %v copy_number %d by %q at %s",
			view.PrintNumber, view.Copy, view.CopyNumber, view.PrintedBy, view.PrintedAt)
	}
}

type f7dPrintRow struct {
	subject   string
	printNo   int
	printedBy string
	printedAt time.Time
}

func f7dAssertPrintRows(t *testing.T, st *store.Store, want []f7dPrintRow) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT subject, print_no, printed_by, printed_at
		 FROM print_event ORDER BY print_no`)
	if err != nil {
		t.Fatalf("read print rows: %v", err)
	}
	defer rows.Close()
	var got []f7dPrintRow
	for rows.Next() {
		var row f7dPrintRow
		if err := rows.Scan(&row.subject, &row.printNo, &row.printedBy, &row.printedAt); err != nil {
			t.Fatalf("scan print row: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate print rows: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("print rows = %+v, want %d", got, len(want))
	}
	for i := range want {
		if got[i].subject != want[i].subject ||
			got[i].printNo != want[i].printNo ||
			got[i].printedBy != want[i].printedBy ||
			!got[i].printedAt.Equal(want[i].printedAt) {
			t.Fatalf("print row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestF7dPrintsAuditReprintAndKeepReceiptUnchanged(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	created := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(),
		f7bValidBody(t, tin), "f7d-create"), http.StatusCreated)
	immutableBefore, printsBefore := f7dState(t, env.st)
	if printsBefore != "" {
		t.Fatalf("print rows before printing = %q, want none", printsBefore)
	}

	t1 := f7bInstant.Add(10 * time.Minute)
	env.clock.at = t1
	first := f7dDecodePrint(t, f7dPostPrint(t, env.handler, f7bIntake(),
		created.Receipt.Reference))
	f7dAssertPrint(t, first, created, f7dPrintWant{
		count: 1, printedBy: "principal-intake-a", at: t1,
	})
	if first.Receipt.Digest != created.Receipt.Digest {
		t.Fatalf("first print digest = %q, want unchanged %q",
			first.Receipt.Digest, created.Receipt.Digest)
	}
	immutableAfterFirst, _ := f7dState(t, env.st)
	if immutableAfterFirst != immutableBefore {
		t.Fatalf("first print changed receipt, document or obligation: before=%s after=%s",
			immutableBefore, immutableAfterFirst)
	}
	f7dAssertPrintRows(t, env.st, []f7dPrintRow{
		{created.Receipt.Reference, 1, "principal-intake-a", t1},
	})

	t2 := f7bInstant.Add(time.Hour)
	env.clock.at = t2
	reprint := f7dDecodePrint(t, f7dPostPrint(t, env.handler, f7dReprintOfficer(),
		created.Receipt.Reference))
	f7dAssertPrint(t, reprint, created, f7dPrintWant{
		count: 2, copyFlag: true, copyNumber: 2,
		printedBy: "principal-intake-reprint", at: t2,
	})
	if reprint.Receipt.Digest != created.Receipt.Digest {
		t.Fatalf("reprint digest = %q, want unchanged %q",
			reprint.Receipt.Digest, created.Receipt.Digest)
	}
	immutableAfterReprint, _ := f7dState(t, env.st)
	if immutableAfterReprint != immutableBefore {
		t.Fatalf("reprint changed receipt, document or obligation: before=%s after=%s",
			immutableBefore, immutableAfterReprint)
	}

	f7dAssertPrintRows(t, env.st, []f7dPrintRow{
		{created.Receipt.Reference, 1, "principal-intake-a", t1},
		{created.Receipt.Reference, 2, "principal-intake-reprint", t2},
	})

	read := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, created.Reference), http.StatusOK)
	wantRead := created
	wantRead.Receipt.PrintCount = 2
	if !reflect.DeepEqual(read, wantRead) {
		t.Fatalf("document after reprints = %+v, want %+v", read, wantRead)
	}
}

func TestF7dPrintRefusalsKeepStateUnchanged(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	created := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(),
		f7bValidBody(t, tin), "f7d-refusal"), http.StatusCreated)
	before := f7dSnapshot(t, env.st)

	f7bAssertProblem(t, f7dPostPrint(t, env.handler, f7bApplicant(),
		created.Receipt.Reference), http.StatusForbidden, "/roles", "role_missing")
	if got := f7dSnapshot(t, env.st); got != before {
		t.Fatalf("applicant print changed state: before=%s after=%s", before, got)
	}
	f7bAssertProblem(t, f7dPostPrintNoPrincipal(t, env.handler, created.Receipt.Reference),
		http.StatusUnauthorized, "", "")
	f7bAssertProblem(t, f7dPostPrint(t, env.handler, f7bIntakeOfficeB(),
		created.Receipt.Reference), http.StatusForbidden, "/office", "office_scope")
	f7bAssertProblem(t, f7dPostPrint(t, env.handler, f7bIntake(), "receipt-999999"),
		http.StatusNotFound, "", "")
	get := f7bRequest(t, env.handler, f7bIntake(), http.MethodGet,
		f7dPath(created.Receipt.Reference))
	if get.Code != http.StatusMethodNotAllowed || get.Header().Get("Allow") != "POST" {
		t.Fatalf("GET receipt print = %d Allow %q", get.Code, get.Header().Get("Allow"))
	}
	f7bAssertProblem(t, f7bRequest(t, env.handler, f7bIntake(), http.MethodPost,
		"/api/v1/unknown"), http.StatusNotFound, "", "")
	if got := f7dSnapshot(t, env.st); got != before {
		t.Fatalf("refused prints changed state: before=%s after=%s", before, got)
	}

	if _, err := env.st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = 'bootstrapping'
		 WHERE registration_reference = 'typereg-1'`); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	f7bAssertProblem(t, f7dPostPrint(t, env.handler, f7bIntake(),
		created.Receipt.Reference), http.StatusConflict,
		"/registration_reference", "registration_view_not_ready")
	if got := f7dSnapshot(t, env.st); got != before {
		t.Fatalf("bootstrapping print changed state: before=%s after=%s", before, got)
	}
}

func TestF7dPrintEventIsAppendOnlyAndNumberUnique(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	created := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(),
		f7bValidBody(t, tin), "f7d-append"), http.StatusCreated)
	f7dDecodePrint(t, f7dPostPrint(t, env.handler, f7bIntake(),
		created.Receipt.Reference))

	if _, err := env.st.Exec(t.Context(),
		`INSERT INTO print_event (subject, print_no, printed_by, printed_at)
		 VALUES ($1, 1, 'principal-duplicate', $2)`,
		created.Receipt.Reference, f7bInstant); err == nil {
		t.Fatal("duplicate print number succeeded, want unique refusal")
	}
	if _, err := env.st.Exec(t.Context(),
		`UPDATE print_event SET printed_by = 'principal-changed' WHERE subject = $1`,
		created.Receipt.Reference); err == nil {
		t.Fatal("updating print_event succeeded, want append-only refusal")
	}
	if _, err := env.st.Exec(t.Context(),
		`DELETE FROM print_event WHERE subject = $1`,
		created.Receipt.Reference); err == nil {
		t.Fatal("deleting print_event succeeded, want append-only refusal")
	}
	var count int
	if err := env.st.QueryRow(t.Context(),
		`SELECT count(*) FROM print_event WHERE subject = $1`,
		created.Receipt.Reference).Scan(&count); err != nil {
		t.Fatalf("count print rows: %v", err)
	}
	if count != 1 {
		t.Fatalf("print rows after refused mutations = %d, want 1", count)
	}
	reprint := f7dDecodePrint(t, f7dPostPrint(t, env.handler, f7dReprintOfficer(),
		created.Receipt.Reference))
	if reprint.PrintNumber != 2 || !reprint.Copy || reprint.CopyNumber != 2 ||
		reprint.Receipt.PrintCount != 2 {
		t.Fatalf("reprint after refused mutations = %+v", reprint)
	}
}

func TestF7dConcurrentPrintsReceiveUniqueNumbers(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	created := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(),
		f7bValidBody(t, tin), "f7d-concurrent"), http.StatusCreated)

	const printers = 4
	start := make(chan struct{})
	recs := make([]*httptest.ResponseRecorder, printers)
	var wg sync.WaitGroup
	for i := range printers {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			recs[i] = f7dPostPrint(t, env.handler, f7bIntake(),
				created.Receipt.Reference)
		}(i)
	}
	close(start)
	wg.Wait()

	seen := make(map[int]bool, printers)
	for _, rec := range recs {
		view := f7dDecodePrint(t, rec)
		if view.PrintNumber < 1 || view.PrintNumber > printers || seen[view.PrintNumber] {
			t.Fatalf("print number = %d, seen = %v", view.PrintNumber, seen)
		}
		seen[view.PrintNumber] = true
		if view.Receipt.PrintCount != view.PrintNumber {
			t.Fatalf("print count = %d, print number = %d",
				view.Receipt.PrintCount, view.PrintNumber)
		}
		wantCopyNumber := 0
		if view.PrintNumber > 1 {
			wantCopyNumber = view.PrintNumber
		}
		if view.Copy != (view.PrintNumber > 1) ||
			view.CopyNumber != wantCopyNumber {
			t.Fatalf("copy = %v copy_number = %d for print %d",
				view.Copy, view.CopyNumber, view.PrintNumber)
		}
	}
	var rows int
	if err := env.st.QueryRow(t.Context(),
		`SELECT count(*) FROM print_event WHERE subject = $1`,
		created.Receipt.Reference).Scan(&rows); err != nil {
		t.Fatalf("count print rows: %v", err)
	}
	if rows != printers {
		t.Fatalf("print rows = %d, want %d", rows, printers)
	}
}

func TestF7dPrintServiceUnavailableRefuses(t *testing.T) {
	t.Parallel()
	var nilService *Service
	if _, err := nilService.PrintReceipt(t.Context(), f7bIntake(), "receipt-1"); err == nil {
		t.Fatal("nil service PrintReceipt succeeded, want error")
	}
	service := NewService(nil, f7bPack(t), nil)
	if _, err := service.PrintReceipt(t.Context(), f7bIntake(), "receipt-1"); err == nil {
		t.Fatal("unavailable store PrintReceipt succeeded, want error")
	}
}
