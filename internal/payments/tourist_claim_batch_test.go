package payments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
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
)

const (
	batchTestActor       = "operator-batch"
	batchTestUploadLimit = 5 * time.Second
)

func newBatchRuntime(t *testing.T) (*Store, *countrypack.Pack, clock.Clock, http.Handler) {
	t.Helper()
	st, pack, c := payoutTestRuntime(t)
	h := NewTouristClaimBatchHandler(st, pack, c, claimRegistry{})
	return st, pack, c, h
}

func batchTestClaim(index int) map[string]any {
	return map[string]any{
		"traveller_document": fmt.Sprintf("TRAVEL-%d", index),
		"planned_departure":  "2026-12-20",
		"payout_mode":        "card",
		"invoices": []map[string]any{{
			"seller_registration": claimSeller,
			"invoice_number":      fmt.Sprintf("INV-%d", index),
			"invoice_day":         "2026-12-10",
			"spend":               "120.00",
			"vat":                 "10.00",
		}},
	}
}

func batchTestClaimsJSON(t *testing.T, count int, mutate func(int, map[string]any)) []byte {
	t.Helper()
	claims := make([]map[string]any, count)
	for i := range claims {
		claim := batchTestClaim(i + 1)
		if mutate != nil {
			mutate(i+1, claim)
		}
		claims[i] = claim
	}
	content, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return content
}

func postTouristClaimBatch(t *testing.T, h http.Handler, actor auth.Principal,
	fileName string, content []byte,
) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", fileName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, TouristClaimBatchesPath, &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func getTouristClaimBatch(t *testing.T, h http.Handler, actor auth.Principal, reference string) TouristClaimBatch {
	t.Helper()
	rec := payoutHTTP(t, h, actor, http.MethodGet, TouristClaimBatchesPath+"/"+reference, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("read batch = %d %s", rec.Code, rec.Body)
	}
	var view TouristClaimBatch
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode batch: %v", err)
	}
	return view
}

func waitTouristClaimBatch(t *testing.T, h http.Handler, actor auth.Principal, reference string) TouristClaimBatch {
	t.Helper()
	deadline := time.After(batchTestUploadLimit)
	for {
		view := getTouristClaimBatch(t, h, actor, reference)
		if view.State == TouristClaimBatchStateComplete {
			return view
		}
		select {
		case <-deadline:
			t.Fatalf("batch %s did not complete: %+v", reference, view)
		case <-time.After(5 * time.Millisecond):
		}
	}
}

func assertBatchProblem(t *testing.T, rec *httptest.ResponseRecorder, status int,
	pointer, reason string,
) {
	t.Helper()
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil || rec.Code != status {
		t.Fatalf("problem = %d %s; want %d", rec.Code, rec.Body, status)
	}
	if len(problem.Errors) == 0 || problem.Errors[0].Pointer != pointer || problem.Errors[0].Reason != reason {
		t.Fatalf("problem errors = %+v; want %s %s", problem.Errors, pointer, reason)
	}
}

func assertBatchRefusedRow(t *testing.T, batch TouristClaimBatch, row int, pointer, reason string) {
	t.Helper()
	for _, item := range batch.Rows {
		if item.Row != row {
			continue
		}
		if item.Outcome != TouristClaimBatchRowRefused || len(item.Issues) == 0 ||
			item.Issues[0].Pointer != pointer || item.Issues[0].Reason != reason {
			t.Fatalf("batch row %d = %+v; want refused %s %s", row, item, pointer, reason)
		}
		return
	}
	t.Fatalf("batch row %d missing", row)
}

func countBatchClaims(t *testing.T, st *Store) (claims, invoices, events, batches, rows int) {
	t.Helper()
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.tourist_claim),
		(SELECT count(*) FROM payments.tourist_invoice),
		(SELECT count(*) FROM payments.outbox),
		(SELECT count(*) FROM payments.tourist_claim_batch),
		(SELECT count(*) FROM payments.tourist_claim_batch_row)`).
		Scan(&claims, &invoices, &events, &batches, &rows)
	if err != nil {
		t.Fatal(err)
	}
	return claims, invoices, events, batches, rows
}

func TestTouristClaimBatchUploadsHundredRowsAndReportsBadRows(t *testing.T) {
	t.Parallel()
	st, _, _, h := newBatchRuntime(t)
	content := batchTestClaimsJSON(t, 100, func(index int, claim map[string]any) {
		switch index {
		case 5:
			claim["traveller_document"] = ""
		case 40:
			claim["payout_mode"] = "wire"
		case 77:
			claim["invoices"].([]map[string]any)[0]["seller_registration"] = "VAT-UNKNOWN"
		}
	})
	actor := claimOperator(batchTestActor)
	rec := postTouristClaimBatch(t, h, actor, batchTestJSONFile, content)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("upload = %d %s", rec.Code, rec.Body)
	}
	var accepted TouristClaimBatch
	if err := json.Unmarshal(rec.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	assertBatchAcceptedUpload(t, rec, accepted)
	done := waitTouristClaimBatch(t, h, actor, accepted.Reference)
	assertBatchCompletedResult(t, done)
	assertBatchRefusedRow(t, done, 5, "/traveller_document", "passport_required")
	assertBatchRefusedRow(t, done, 40, "/payout_mode", "payout_mode_unknown")
	assertBatchRefusedRow(t, done, 77, "/invoices/0/seller_registration", "seller_not_registered")
	claims, invoices, events, batches, rows := countBatchClaims(t, st)
	if claims != 97 || invoices != 97 || events != 97 || batches != 1 || rows != 100 {
		t.Fatalf("stored counts = claims %d invoices %d events %d batches %d rows %d",
			claims, invoices, events, batches, rows)
	}
	again := postTouristClaimBatch(t, h, actor, batchTestJSONFile, content)
	assertBatchProblem(t, again, http.StatusConflict, touristClaimBatchFilePointer, string(domain.ReasonBatchAlreadyLoaded))
	claims, invoices, events, batches, rows = countBatchClaims(t, st)
	if claims != 97 || invoices != 97 || events != 97 || batches != 1 || rows != 100 {
		t.Fatalf("duplicate upload changed counts = %d %d %d %d %d",
			claims, invoices, events, batches, rows)
	}
}

func assertBatchAcceptedUpload(t *testing.T, rec *httptest.ResponseRecorder, accepted TouristClaimBatch) {
	t.Helper()
	if !strings.HasPrefix(accepted.Reference, touristClaimBatchReferenceTag) ||
		accepted.State != TouristClaimBatchStateQueued || accepted.TotalRows != 100 ||
		accepted.ProcessedRows != 0 || accepted.AcceptedRows != 0 || accepted.RefusedRows != 0 ||
		accepted.StatusLink != TouristClaimBatchesPath+"/"+accepted.Reference ||
		len(accepted.Rows) != 100 || rec.Header().Get("Location") != accepted.StatusLink ||
		rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("accepted batch = %+v headers=%v", accepted, rec.Header())
	}
}

func assertBatchCompletedResult(t *testing.T, done TouristClaimBatch) {
	t.Helper()
	if done.State != TouristClaimBatchStateComplete || done.TotalRows != 100 ||
		done.ProcessedRows != 100 || done.AcceptedRows != 97 || done.RefusedRows != 3 ||
		len(done.Rows) != 100 {
		t.Fatalf("completed batch = %+v", done)
	}
	acceptedCount := 0
	for _, row := range done.Rows {
		if row.Outcome != TouristClaimBatchRowAccepted || row.ClaimReference == "" || len(row.Issues) != 0 {
			continue
		}
		acceptedCount++
	}
	if acceptedCount != 97 {
		t.Fatalf("accepted row references = %d, want 97", acceptedCount)
	}
}

func TestTouristClaimBatchCSVRefusesBadAndDuplicateRows(t *testing.T) {
	t.Parallel()
	st, _, _, h := newBatchRuntime(t)
	content := batchTestCSVHeader + strings.Join([]string{
		"TRAVEL-1,2026-12-20,card,VAT-SHOP,INV-CSV-1,2026-12-10,120.00,10.00",
		",2026-12-20,card,VAT-SHOP,INV-CSV-2,2026-12-10,120.00,10.00",
		"TRAVEL-3,2026-12-20,card,VAT-SHOP,INV-CSV-1,2026-12-10,120.00,10.00",
		"TRAVEL-4,2026-12-20,card,VAT-SHOP,INV-CSV-4,2026-12-10,120.00,10.00",
	}, "\n") + "\n"
	actor := claimOperator(batchTestActor)
	rec := postTouristClaimBatch(t, h, actor, batchTestCSVFile, []byte(content))
	if rec.Code != http.StatusAccepted {
		t.Fatalf("csv upload = %d %s", rec.Code, rec.Body)
	}
	var accepted TouristClaimBatch
	if err := json.Unmarshal(rec.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	done := waitTouristClaimBatch(t, h, actor, accepted.Reference)
	if done.State != TouristClaimBatchStateComplete || done.TotalRows != 4 ||
		done.ProcessedRows != 4 || done.AcceptedRows != 2 || done.RefusedRows != 2 {
		t.Fatalf("csv batch = %+v", done)
	}
	assertBatchRefusedRow(t, done, 2, "/traveller_document", "passport_required")
	assertBatchRefusedRow(t, done, 3, touristInvoicesPointer, "invoice_already_claimed")
	claims, invoices, _, _, _ := countBatchClaims(t, st)
	if claims != 2 || invoices != 2 {
		t.Fatalf("csv stored claims=%d invoices=%d", claims, invoices)
	}
}

func TestTouristClaimBatchRefusesMalformedFilesAndExpiredOperators(t *testing.T) {
	t.Parallel()
	st, pack, c, h := newBatchRuntime(t)
	actor := claimOperator(batchTestActor)
	rec := postTouristClaimBatch(t, h, actor, batchTestJSONFile, []byte("[{"))
	assertBatchProblem(t, rec, http.StatusUnprocessableEntity, touristClaimBatchFilePointer, touristClaimBatchFileReason)
	rec = postBatchWithoutFile(t, h, actor)
	assertBatchProblem(t, rec, http.StatusUnprocessableEntity, touristClaimBatchFilePointer, touristClaimBatchFileReason)
	assertBatchExpiredOperatorRefusal(t, st, pack, c, h)
	claims, invoices, events, batches, rows := countBatchClaims(t, st)
	if claims != 0 || invoices != 0 || events != 0 || batches != 0 || rows != 0 {
		t.Fatalf("refused uploads stored %d %d %d %d %d", claims, invoices, events, batches, rows)
	}
}

func postBatchWithoutFile(t *testing.T, h http.Handler, actor auth.Principal) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("other", "value"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, TouristClaimBatchesPath, &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func assertBatchExpiredOperatorRefusal(t *testing.T, st *Store, pack *countrypack.Pack,
	c clock.Clock, h http.Handler,
) {
	t.Helper()
	expired := claimOperator("operator-expired")
	now := c.Now().UTC()
	_, err := st.Exec(t.Context(), `INSERT INTO payments.refund_operator
		(reference, principal, licence_number, licence_valid_until, bond_amount_minor,
		 bond_expires_on, commission, pack_version, revision, created_at, updated_at)
		VALUES ('operator-expired', $1, 'OP-EXPIRED', '2026-12-14', 100000,
		        '2027-01-01', '0.10', $2, 1, $3, $3)`,
		string(expired.ID), pack.Edition, now)
	if err != nil {
		t.Fatal(err)
	}
	content := batchTestClaimsJSON(t, 1, nil)
	rec := postTouristClaimBatch(t, h, expired, batchTestJSONFile, content)
	assertBatchProblem(t, rec, http.StatusConflict, "/licence_valid_until",
		string(domain.ReasonOperatorLicenceExpired))
}

func TestBulkTouristClaimsProcessesQueuedBatchAndRefusesMalformedRow(t *testing.T) {
	t.Parallel()
	st, pack, c, _ := newBatchRuntime(t)
	actor := claimOperator("operator-daily")
	good, err := json.Marshal(batchTestClaim(1))
	if err != nil {
		t.Fatal(err)
	}
	content := "[" + string(good) + `,{"traveller_document":123}]`
	svc := NewTouristClaimBatchService(TouristClaimBatchDeps{
		Store: st, Pack: pack, Clock: c, Registry: claimRegistry{},
	})
	view, err := svc.Accept(t.Context(), actor, "req-accept", TouristClaimBatchUpload{
		FileName: batchTestJSONFile, Content: []byte(content),
	})
	if err != nil || view.State != TouristClaimBatchStateQueued || view.TotalRows != 2 {
		t.Fatalf("accept = %+v %v", view, err)
	}
	job := BulkTouristClaims{Store: st, Pack: pack, Clock: c, Registry: claimRegistry{}}
	if err := job.RunDaily(t.Context(), "daily-batch"); err != nil {
		t.Fatal(err)
	}
	done, err := svc.Get(t.Context(), actor, view.Reference)
	if err != nil || done.State != TouristClaimBatchStateComplete ||
		done.AcceptedRows != 1 || done.RefusedRows != 1 {
		t.Fatalf("done = %+v %v", done, err)
	}
	assertBatchRefusedRow(t, done, 2, "/", touristClaimBatchRowReason)
	if err := job.RunDaily(t.Context(), "daily-batch-again"); err != nil {
		t.Fatalf("empty daily run: %v", err)
	}
	if _, err := svc.Get(t.Context(), actor, "missing"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing batch error = %v", err)
	}
}

func TestTouristClaimBatchRejectsNonMultipartAndOversizeUploads(t *testing.T) {
	t.Parallel()
	_, _, _, h := newBatchRuntime(t)
	actor := claimOperator(batchTestActor)
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, TouristClaimBatchesPath, strings.NewReader("[]"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	assertBatchProblem(t, rec, http.StatusUnprocessableEntity, touristClaimBatchFilePointer, touristClaimBatchFileReason)
	content := bytes.Repeat([]byte("x"), int(touristClaimBatchUploadLimit)+1)
	rec = postTouristClaimBatch(t, h, actor, batchTestJSONFile, content)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversize upload = %d %s", rec.Code, rec.Body)
	}
	rec = postTouristClaimBatchPadded(t, h, actor, content[:64])
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("padded oversize upload = %d %s", rec.Code, rec.Body)
	}
}

func postTouristClaimBatchPadded(t *testing.T, h http.Handler, actor auth.Principal,
	content []byte,
) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	padding := int(touristClaimBatchUploadLimit + touristClaimBatchUploadOverhead + 1024)
	if err := writer.WriteField("padding", strings.Repeat("p", padding)); err != nil {
		t.Fatal(err)
	}
	part, err := writer.CreateFormFile("file", batchTestJSONFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, TouristClaimBatchesPath, &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestBulkTouristClaimsWaitsForActiveRun(t *testing.T) {
	t.Parallel()
	st, pack, c, _ := newBatchRuntime(t)
	svc := NewTouristClaimBatchService(TouristClaimBatchDeps{
		Store: st, Pack: pack, Clock: c, Registry: claimRegistry{},
	})
	actor := claimOperator("operator-wait")
	content := batchTestClaimsJSON(t, 1, nil)
	view, err := svc.Accept(t.Context(), actor, "req-wait", TouristClaimBatchUpload{
		FileName: batchTestJSONFile, Content: content,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := c.Now().UTC()
	if _, err := st.Exec(t.Context(), `INSERT INTO payments.job_run
		(kind, cutoff, state, started_at) VALUES ($1, $2, 'running', $2)`,
		JobBulkTouristClaims, now); err != nil {
		t.Fatal(err)
	}
	if err := svc.ProcessPending(t.Context()); err != nil {
		t.Fatalf("pending while active: %v", err)
	}
	if err := waitForActiveBatchRun(t.Context(), st, "other-kind"); err != nil {
		t.Fatalf("inactive wait: %v", err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := waitForActiveBatchRun(cancelled, st, JobBulkTouristClaims); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled wait = %v", err)
	}
	release := make(chan struct{})
	go func() {
		defer close(release)
		time.Sleep(25 * time.Millisecond)
		_, _ = st.Exec(t.Context(), `UPDATE payments.job_run
			SET state = 'finished', finished_at = $2, revision = revision + 1
			WHERE kind = $1 AND state = 'running'`, JobBulkTouristClaims, now)
	}()
	job := BulkTouristClaims{Store: st, Pack: pack, Clock: c, Registry: claimRegistry{}}
	if err := job.RunDaily(t.Context(), "wait-run"); err != nil {
		t.Fatalf("run after active: %v", err)
	}
	<-release
	done, err := svc.Get(t.Context(), actor, view.Reference)
	if err != nil || done.State != TouristClaimBatchStateComplete || done.AcceptedRows != 1 {
		t.Fatalf("waited batch = %+v %v", done, err)
	}
}

func TestTouristClaimBatchHandlerGuardsAndUnavailableJob(t *testing.T) {
	t.Parallel()
	assertTouristClaimBatchUnavailable(t)
	assertTouristClaimBatchHandlerGuards(t)
}

func assertTouristClaimBatchUnavailable(t *testing.T) {
	t.Helper()
	if (BulkTouristClaims{}).Name() != JobBulkTouristClaims {
		t.Fatal("bulk job name is wrong")
	}
	if err := (BulkTouristClaims{}).RunDaily(t.Context(), "req"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unavailable job = %v", err)
	}
	var nilService *TouristClaimBatchService
	if err := nilService.ProcessPending(t.Context()); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil service pending = %v", err)
	}
	empty := NewTouristClaimBatchService(TouristClaimBatchDeps{})
	_, err := empty.Accept(t.Context(), claimOperator("actor"), "req", TouristClaimBatchUpload{})
	if !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty service accept = %v", err)
	}
	if _, err := empty.Get(t.Context(), claimOperator("actor"), "batch"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty service get = %v", err)
	}
}

func assertTouristClaimBatchHandlerGuards(t *testing.T) {
	t.Helper()
	emptyHandler := NewTouristClaimBatchHandler(nil, nil, nil, nil)
	assertPayoutHTTPProblem(t, emptyHandler, claimOperator("actor"), payoutHTTPProblemCase{
		method: http.MethodPost, path: TouristClaimBatchesPath, body: "", status: http.StatusServiceUnavailable,
	})
	assertPayoutHTTPProblem(t, emptyHandler, claimOperator("actor"), payoutHTTPProblemCase{
		method: http.MethodGet, path: TouristClaimBatchesPath, status: http.StatusMethodNotAllowed,
	})
	assertPayoutHTTPProblem(t, emptyHandler, claimOperator("actor"), payoutHTTPProblemCase{
		method: http.MethodPost, path: TouristClaimBatchesPath + "/missing",
		status: http.StatusMethodNotAllowed,
	})
	anonymous := httptest.NewRecorder()
	emptyHandler.ServeHTTP(anonymous, httptest.NewRequestWithContext(t.Context(),
		http.MethodGet, TouristClaimBatchesPath+"/missing", nil))
	if anonymous.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous request = %d", anonymous.Code)
	}
	_, _, _, h := newBatchRuntime(t)
	assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{
		method: http.MethodPost, path: TouristClaimBatchesPath, body: "", status: http.StatusForbidden,
		reason: "role_missing",
	})
	assertPayoutHTTPProblem(t, h, payoutOwner(), payoutHTTPProblemCase{
		method: http.MethodGet, path: TouristClaimBatchesPath + "/missing",
		status: http.StatusForbidden, reason: "role_missing",
	})
	assertPayoutHTTPProblem(t, h, claimOperator("actor"), payoutHTTPProblemCase{
		method: http.MethodGet, path: TouristClaimBatchesPath + "/missing",
		status: http.StatusNotFound,
	})
}
