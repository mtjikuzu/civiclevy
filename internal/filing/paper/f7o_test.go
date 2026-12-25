package paper

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/idempotency"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type f7oReturnSigner struct{}

func (f7oReturnSigner) SignReceipt(in filing.ReceiptSigningInput) (filing.SignedReceipt, error) {
	if in.Kind != filing.ReceiptKindElectronic || in.Digest == "" ||
		in.FiledOn == "" || in.IssuanceKey == "" {
		return filing.SignedReceipt{}, errors.New("incomplete signing input")
	}
	serial := "CLELECTRONIC-" + strings.NewReplacer(":", "-", "/", "-").Replace(in.IssuanceKey)
	credential := fmt.Sprintf("signed:%s:%s:%d:%s:%s:%s:%s",
		in.Digest, in.FiledOn, in.Version, in.Taxpayer, in.ReturnType,
		in.PeriodStart, in.PeriodEnd)
	return filing.SignedReceipt{Serial: serial, Credential: credential}, nil
}

func f7oCreatePath(obligation string) string {
	return "/api/v1/obligations/" + obligation + "/prepopulated-returns"
}

func f7oPrintPath(id string) string {
	return "/api/v1/prepopulated-returns/" + id + "/prints"
}

func f7oPost(t *testing.T, handler http.Handler, actor auth.Principal,
	path, body, key string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, path, strings.NewReader(body))
	if body == "" {
		req.Body = http.NoBody
	}
	if key != "" {
		req.Header.Set(idempotency.HeaderKey, key)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7oPostNoPrincipal(t *testing.T, handler http.Handler,
	path string,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, http.NoBody)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func f7oDecodeCreated(t *testing.T, rec *httptest.ResponseRecorder) PrepopulatedReturnView {
	t.Helper()
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusCreated, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var view PrepopulatedReturnView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode pre-populated return: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f7oDecodePrint(t *testing.T, rec *httptest.ResponseRecorder) PrepopulatedPrintView {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", got)
	}
	var view PrepopulatedPrintView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode pre-populated print: %v; body=%s", err, rec.Body.String())
	}
	return view
}

func f7oSnapshot(t *testing.T, st *store.Store) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT
		   COALESCE((SELECT string_agg(to_jsonb(p)::text, ',' ORDER BY p.reference)
		             FROM prepopulated_return p), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(pe)::text, ',' ORDER BY pe.subject, pe.print_no)
		             FROM print_event pe), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(o)::text, ',' ORDER BY o.reference)
		             FROM obligation o), '') || '|' ||
		   COALESCE((SELECT string_agg(to_jsonb(oh)::text, ',' ORDER BY oh.id)
		             FROM obligation_history oh), '') || '|' ||
		   COALESCE((SELECT string_agg(event_id || ':' || event_type, ',' ORDER BY event_id)
		             FROM outbox), '')`).Scan(&snapshot); err != nil {
		t.Fatalf("read F7o snapshot: %v", err)
	}
	return snapshot
}

func f7oStored(t *testing.T, st *store.Store, ref string) (string, int) {
	t.Helper()
	var state string
	var count int
	if err := st.QueryRow(t.Context(),
		`SELECT state, print_count FROM prepopulated_return WHERE reference = $1`,
		ref).Scan(&state, &count); err != nil {
		t.Fatalf("read stored pre-populated return %s: %v", ref, err)
	}
	return state, count
}

type f7oPrintRow struct {
	subject   string
	printNo   int
	printedBy string
	printedAt time.Time
}

func f7oAssertPrintRows(t *testing.T, st *store.Store, want []f7oPrintRow) {
	t.Helper()
	rows, err := st.Query(t.Context(),
		`SELECT subject, print_no, printed_by, printed_at
		 FROM print_event ORDER BY subject, print_no`)
	if err != nil {
		t.Fatalf("read F7o print rows: %v", err)
	}
	defer rows.Close()
	var got []f7oPrintRow
	for rows.Next() {
		var row f7oPrintRow
		if err := rows.Scan(&row.subject, &row.printNo, &row.printedBy, &row.printedAt); err != nil {
			t.Fatalf("scan F7o print row: %v", err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate F7o print rows: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("print rows = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].subject != want[i].subject || got[i].printNo != want[i].printNo ||
			got[i].printedBy != want[i].printedBy ||
			!got[i].printedAt.Equal(want[i].printedAt) {
			t.Fatalf("print row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func f7oAssertCreatedView(t *testing.T, view PrepopulatedReturnView, tin string) {
	t.Helper()
	if !strings.HasPrefix(view.Reference, "prepop-") || view.Obligation != "ob-1" ||
		view.RegistrationReference != "typereg-1" ||
		view.TaxpayerReference != "taxpayer-"+tin || view.TIN != tin ||
		view.ReturnType != "vat_monthly" || view.PeriodStart != "2026-12-01" ||
		view.PeriodEnd != "2027-01-01" || view.State != PrepopulatedStateCreated ||
		!strings.HasPrefix(view.BarcodeToken, "barcode-") || view.PrintCount != 0 {
		t.Fatalf("pre-populated return = %+v", view)
	}
}

func f7oAssertPrint(t *testing.T, view PrepopulatedPrintView,
	base PrepopulatedReturnView, want PrepopulatedReturnView, printNo int,
	printedBy string, at time.Time,
) {
	t.Helper()
	if want.Reference == "" {
		want = base
		want.State = PrepopulatedStateIssued
		want.PrintCount = printNo
	}
	if view.PrepopulatedReturnView != want {
		t.Fatalf("printed pre-populated return = %+v, want %+v",
			view.PrepopulatedReturnView, want)
	}
	wantCopyNumber := 0
	if printNo > 1 {
		wantCopyNumber = printNo
	}
	if view.PrintNumber != printNo || view.Copy != (printNo > 1) ||
		view.CopyNumber != wantCopyNumber || view.PrintedBy != printedBy ||
		!view.PrintedAt.Equal(at) {
		t.Fatalf("print metadata = number %d copy %v copy_number %d by %q at %s",
			view.PrintNumber, view.Copy, view.CopyNumber, view.PrintedBy, view.PrintedAt)
	}
}

func TestF7oIssuesAndReprintsPrepopulatedReturn(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)

	created := f7oDecodeCreated(t, f7oPost(t, env.handler, f7bIntake(),
		f7oCreatePath("ob-1"), "", ""))
	f7oAssertCreatedView(t, created, tin)
	if state, count := f7oStored(t, env.st, created.Reference); state != "created" || count != 0 {
		t.Fatalf("stored created return = %s/%d, want created/0", state, count)
	}

	t1 := f7bInstant.Add(10 * time.Minute)
	env.clock.at = t1
	first := f7oDecodePrint(t, f7oPost(t, env.handler, f7bIntake(),
		f7oPrintPath(created.Reference), "", ""))
	f7oAssertPrint(t, first, created, PrepopulatedReturnView{}, 1,
		"principal-intake-a", t1)
	f7oAssertPrintRows(t, env.st, []f7oPrintRow{
		{created.Reference, 1, "principal-intake-a", t1},
	})
	if state, count := f7oStored(t, env.st, created.Reference); state != "issued" || count != 1 {
		t.Fatalf("stored first print = %s/%d, want issued/1", state, count)
	}
	f7oAssertObligationStillOpen(t, env.st)

	t2 := f7bInstant.Add(time.Hour)
	env.clock.at = t2
	reprint := f7oDecodePrint(t, f7oPost(t, env.handler, f7bChecker(),
		f7oPrintPath(created.Reference), "", ""))
	wantReprint := created
	wantReprint.State = PrepopulatedStateIssued
	wantReprint.PrintCount = 2
	f7oAssertPrint(t, reprint, created, wantReprint, 2, "principal-checker-a", t2)
	f7oAssertPrintRows(t, env.st, []f7oPrintRow{
		{created.Reference, 1, "principal-intake-a", t1},
		{created.Reference, 2, "principal-checker-a", t2},
	})
	if state, count := f7oStored(t, env.st, created.Reference); state != "issued" || count != 2 {
		t.Fatalf("stored reprint = %s/%d, want issued/2", state, count)
	}
	f7oAssertObligationStillOpen(t, env.st)
}

func f7oAssertObligationStillOpen(t *testing.T, st *store.Store) {
	t.Helper()
	var state, filedReturn string
	var history int
	if err := st.QueryRow(t.Context(),
		`SELECT state, filed_return,
		        (SELECT count(*) FROM obligation_history WHERE obligation = 'ob-1')
		 FROM obligation WHERE reference = 'ob-1'`).Scan(&state, &filedReturn, &history); err != nil {
		t.Fatalf("read obligation after prepopulated print: %v", err)
	}
	if state != "open" || filedReturn != "" || history != 0 {
		t.Fatalf("obligation after prepopulated print = %s/%q history %d, want open/empty/0",
			state, filedReturn, history)
	}
}

func TestF7oRefusesSecondIssueAndFiledObligation(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	created := f7oDecodeCreated(t, f7oPost(t, env.handler, f7bIntake(),
		f7oCreatePath("ob-1"), "", ""))

	before := f7oSnapshot(t, env.st)
	f7bAssertProblem(t, f7oPost(t, env.handler, f7bIntake(),
		f7oCreatePath("ob-1"), "", ""), http.StatusConflict,
		"/obligation", "already_issued")
	f7oAssertSnapshot(t, env.st, before, "second issue from created")

	f7oDecodePrint(t, f7oPost(t, env.handler, f7bIntake(),
		f7oPrintPath(created.Reference), "", ""))
	beforeIssued := f7oSnapshot(t, env.st)
	f7bAssertProblem(t, f7oPost(t, env.handler, f7bIntake(),
		f7oCreatePath("ob-1"), "", ""), http.StatusConflict,
		"/obligation", "already_issued")
	f7oAssertSnapshot(t, env.st, beforeIssued, "second issue after first print")

	if _, err := env.st.Exec(t.Context(),
		`UPDATE obligation SET state = 'filed', filed_return = 'return-filed'
		 WHERE reference = 'ob-1'`); err != nil {
		t.Fatalf("mark obligation filed: %v", err)
	}
	beforeFiled := f7oSnapshot(t, env.st)
	f7bAssertProblem(t, f7oPost(t, env.handler, f7bIntake(),
		f7oCreatePath("ob-1"), "", ""), http.StatusConflict,
		"/obligation", "obligation_filed")
	f7oAssertSnapshot(t, env.st, beforeFiled, "issue for filed obligation")
	if state, count := f7oStored(t, env.st, created.Reference); state != "filed" || count != 1 {
		t.Fatalf("pre-populated return after filing = %s/%d, want filed/1", state, count)
	}

	env.clock.at = f7bInstant.Add(time.Hour)
	printed := f7oDecodePrint(t, f7oPost(t, env.handler, f7bChecker(),
		f7oPrintPath(created.Reference), "", ""))
	wantFiled := created
	wantFiled.State = PrepopulatedStateFiled
	wantFiled.PrintCount = 2
	f7oAssertPrint(t, printed, created, wantFiled, 2, "principal-checker-a", env.clock.at)
}

func f7oAssertSnapshot(t *testing.T, st *store.Store, before, what string) {
	t.Helper()
	if got := f7oSnapshot(t, st); got != before {
		t.Fatalf("%s changed state: before=%s after=%s", what, before, got)
	}
}

func TestF7oCreateAndPrintRefusalsKeepStateUnchanged(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	created := f7oDecodeCreated(t, f7oPost(t, env.handler, f7bIntake(),
		f7oCreatePath("ob-1"), "", ""))
	before := f7oSnapshot(t, env.st)

	f7oRefusal := func(name string, rec *httptest.ResponseRecorder,
		status int, pointer, reason string,
	) {
		t.Helper()
		f7bAssertProblem(t, rec, status, pointer, reason)
		f7oAssertSnapshot(t, env.st, before, name)
	}
	f7oRefusal("applicant creates", f7oPost(t, env.handler, f7bApplicant(),
		f7oCreatePath("ob-1"), "", ""), http.StatusForbidden, "/roles", "role_missing")
	f7oRefusal("create without principal", f7oPostNoPrincipal(t, env.handler,
		f7oCreatePath("ob-1")), http.StatusUnauthorized, "", "")
	f7oRefusal("office B creates", f7oPost(t, env.handler, f7bIntakeOfficeB(),
		f7oCreatePath("ob-1"), "", ""), http.StatusForbidden, "/office", "office_scope")
	f7oRefusal("create for missing obligation", f7oPost(t, env.handler, f7bIntake(),
		f7oCreatePath("ob-missing"), "", ""), http.StatusNotFound, "", "")
	f7oRefusal("applicant prints", f7oPost(t, env.handler, f7bApplicant(),
		f7oPrintPath(created.Reference), "", ""), http.StatusForbidden, "/roles", "role_missing")
	f7oRefusal("print without principal", f7oPostNoPrincipal(t, env.handler,
		f7oPrintPath(created.Reference)), http.StatusUnauthorized, "", "")
	f7oRefusal("office B prints", f7oPost(t, env.handler, f7bIntakeOfficeB(),
		f7oPrintPath(created.Reference), "", ""), http.StatusForbidden, "/office", "office_scope")
	f7oRefusal("print missing return", f7oPost(t, env.handler, f7bIntake(),
		f7oPrintPath("prepop-missing"), "", ""), http.StatusNotFound, "", "")
	f7oRefusal("create wrong method", f7bRequest(t, env.handler, f7bIntake(),
		http.MethodGet, f7oCreatePath("ob-1")), http.StatusMethodNotAllowed, "", "")
	f7oRefusal("print wrong method", f7bRequest(t, env.handler, f7bIntake(),
		http.MethodGet, f7oPrintPath(created.Reference)), http.StatusMethodNotAllowed, "", "")
	f7oRefusal("create malformed body", f7oPost(t, env.handler, f7bIntake(),
		f7oCreatePath("ob-1"), "{", ""), http.StatusBadRequest, "", "")

	if _, err := env.st.Exec(t.Context(),
		`UPDATE registration_view SET view_state = 'bootstrapping'
		 WHERE registration_reference = 'typereg-1'`); err != nil {
		t.Fatalf("mark view bootstrapping: %v", err)
	}
	beforeBoot := f7oSnapshot(t, env.st)
	f7bAssertProblem(t, f7oPost(t, env.handler, f7bIntake(),
		f7oCreatePath("ob-1"), "", ""), http.StatusConflict,
		"/registration_reference", "registration_view_not_ready")
	f7oAssertSnapshot(t, env.st, beforeBoot, "create with bootstrapping view")
	f7bAssertProblem(t, f7oPost(t, env.handler, f7bIntake(),
		f7oPrintPath(created.Reference), "", ""), http.StatusConflict,
		"/registration_reference", "registration_view_not_ready")
	f7oAssertSnapshot(t, env.st, beforeBoot, "print with bootstrapping view")
}

func TestF7oRefusesCancelledAndWaivedObligations(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	f7bSeedObligation(t, env.st, "ob-cancelled", "typereg-1", "2026-11-01", "2027-01-01", "cancelled")
	f7bSeedObligation(t, env.st, "ob-waived", "typereg-1", "2026-10-01", "2027-01-01", "waived")
	before := f7oSnapshot(t, env.st)
	for _, tc := range []struct {
		obligation, reason string
	}{
		{"ob-cancelled", "obligation_cancelled"},
		{"ob-waived", "obligation_waived"},
	} {
		f7bAssertProblem(t, f7oPost(t, env.handler, f7bIntake(),
			f7oCreatePath(tc.obligation), "", ""), http.StatusConflict,
			"/obligation", tc.reason)
		f7oAssertSnapshot(t, env.st, before, "issue for "+tc.reason)
	}
}

func TestF7oDatabaseRulesAndFiledTrigger(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	f7bSeedObligation(t, env.st, "ob-2", "typereg-1", "2026-11-01", "2027-01-01", "open")
	created := f7oDecodeCreated(t, f7oPost(t, env.handler, f7bIntake(),
		f7oCreatePath("ob-1"), "", ""))

	insert := func(ref, obligation, state, token string, count int) error {
		_, err := env.st.Exec(t.Context(),
			`INSERT INTO prepopulated_return
			 (reference, obligation, state, barcode_token, print_count)
			 VALUES ($1, $2, $3, $4, $5)`,
			ref, obligation, state, token, count)
		return err
	}
	if err := insert("prepop-dup-obligation", "ob-1", "created",
		"barcode-second", 0); err == nil {
		t.Fatal("second pre-populated return for one obligation succeeded")
	}
	if err := insert("prepop-dup-token", "ob-2", "created",
		created.BarcodeToken, 0); err == nil {
		t.Fatal("duplicate barcode token succeeded")
	}
	if err := insert("prepop-bad-state", "ob-2", "printed",
		"barcode-other", 0); err == nil {
		t.Fatal("unknown pre-populated return state succeeded")
	}
	if err := insert("prepop-negative-count", "ob-2", "created",
		"barcode-negative", -1); err == nil {
		t.Fatal("negative print count succeeded")
	}

	if _, err := env.st.Exec(t.Context(),
		`UPDATE obligation SET state = 'filed', filed_return = 'return-filed'
		 WHERE reference = 'ob-1'`); err != nil {
		t.Fatalf("mark obligation filed: %v", err)
	}
	if state, count := f7oStored(t, env.st, created.Reference); state != "filed" || count != 0 {
		t.Fatalf("trigger set return to %s/%d, want filed/0", state, count)
	}
	printed := f7oDecodePrint(t, f7oPost(t, env.handler, f7bChecker(),
		f7oPrintPath(created.Reference), "", ""))
	want := created
	want.State = PrepopulatedStateFiled
	want.PrintCount = 1
	f7oAssertPrint(t, printed, created, want, 1, "principal-checker-a", f7bInstant)
}

func TestF7oAPIFilingMarksPrepopulatedReturnFiled(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	created := f7oDecodeCreated(t, f7oPost(t, env.handler, f7bIntake(),
		f7oCreatePath("ob-1"), "", ""))
	f7oDecodePrint(t, f7oPost(t, env.handler, f7bIntake(),
		f7oPrintPath(created.Reference), "", ""))

	returns := filing.NewReturnHandler(env.st, env.pack, env.clock,
		filing.WithReceiptSigner(f7oReturnSigner{}))
	openedRec := f7oPost(t, returns, f7bApplicant(),
		"/api/v1/obligations/ob-1/returns", "", "")
	if openedRec.Code != http.StatusCreated {
		t.Fatalf("open return status = %d, body=%s", openedRec.Code, openedRec.Body.String())
	}
	var opened filing.ReturnView
	if err := json.Unmarshal(openedRec.Body.Bytes(), &opened); err != nil {
		t.Fatalf("decode opened return: %v; body=%s", err, openedRec.Body.String())
	}
	draftBody := `{"revision":1,"fields":{"box_01_std_sales":"250000.00",` +
		`"box_02_output_vat":"25000.00","box_03_input_vat":"9000.00",` +
		`"box_04_import_vat":"1000.00","box_05_net_tax_due":"15000.00"}}`
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), f7bApplicant()),
		http.MethodPut, "/api/v1/returns/"+opened.Reference+"/draft", strings.NewReader(draftBody))
	rec := httptest.NewRecorder()
	returns.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("save draft status = %d, body=%s", rec.Code, rec.Body.String())
	}
	submitted := f7oPost(t, returns, f7bApplicant(),
		"/api/v1/returns/"+opened.Reference+"/submission",
		`{"acknowledged_warnings":[]}`, "f7o-submit")
	if submitted.Code != http.StatusCreated {
		t.Fatalf("submit return status = %d, body=%s", submitted.Code, submitted.Body.String())
	}
	if state, count := f7oStored(t, env.st, created.Reference); state != "filed" || count != 1 {
		t.Fatalf("pre-populated return after API filing = %s/%d, want filed/1", state, count)
	}
	var obligationState string
	if err := env.st.QueryRow(t.Context(),
		`SELECT state FROM obligation WHERE reference = 'ob-1'`).Scan(&obligationState); err != nil {
		t.Fatalf("read filed obligation: %v", err)
	}
	if obligationState != "filed" {
		t.Fatalf("obligation state = %q, want filed", obligationState)
	}
}

func TestF7oServiceUnavailableRefuses(t *testing.T) {
	t.Parallel()
	var nilService *Service
	if _, err := nilService.CreatePrepopulated(t.Context(), f7bIntake(), "ob-1"); err == nil {
		t.Fatal("nil service CreatePrepopulated succeeded, want error")
	}
	if _, err := nilService.PrintPrepopulated(t.Context(), f7bIntake(), "prepop-1"); err == nil {
		t.Fatal("nil service PrintPrepopulated succeeded, want error")
	}
	service := NewService(nil, f7bPack(t), nil)
	if _, err := service.CreatePrepopulated(t.Context(), f7bIntake(), "ob-1"); err == nil {
		t.Fatal("unavailable store CreatePrepopulated succeeded, want error")
	}
	if _, err := service.PrintPrepopulated(t.Context(), f7bIntake(), "prepop-1"); err == nil {
		t.Fatal("unavailable store PrintPrepopulated succeeded, want error")
	}
}
