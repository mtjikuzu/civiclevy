package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const (
	payoutBatchAPIQueuedClaim   = "RFC-PB1"
	payoutBatchAPIPath          = "/api/v1/payout-batches"
	payoutBatchAPIClaimedMinor  = int64(2000000)
	payoutBatchAPIPaidMinor     = int64(1250000)
	payoutBatchAPITotal         = "12500.00"
	payoutBatchFileDigestHeader = "X-Content-SHA256"
)

func seedAPIQueuedClaim(t *testing.T, env *testEnv, payout string) {
	t.Helper()
	_, err := env.payments.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference,taxpayer,account_reference,tax_type,payout_account_reference,amount_minor,currency,
		 fractional_digits,intake,state,refund_reference,requested_by,created_at,pack_version,
		 net_residual_minor,voucher_number)
		VALUES ($1,'taxpayer-payout','ACC-API','vat',$2,$3,$4,$5,'claim','queued',$1,'principal-owner',
		        $6,$7,$8,$9)`,
		payoutBatchAPIQueuedClaim, payout, payoutBatchAPIClaimedMinor,
		env.pack.Currency, env.pack.FractionalDigits,
		env.clock.Now().UTC(), env.pack.Edition, payoutBatchAPIPaidMinor,
		"VOUCHER-"+payoutBatchAPIQueuedClaim)
	if err != nil {
		t.Fatalf("seed queued claim %s: %v", payoutBatchAPIQueuedClaim, err)
	}
}

func TestPayoutBatchAPIPreparesFromResidualAndRefusesSecondBatch(t *testing.T) {
	t.Parallel()
	env, payout := newRefundFundingEnv(t)
	seedAPIQueuedClaim(t, env, payout)
	created := payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		`{"claims":["`+payoutBatchAPIQueuedClaim+`"]}`, http.StatusCreated)
	var batch paymentsmodule.PayoutBatch
	if err := json.Unmarshal([]byte(created), &batch); err != nil {
		t.Fatal(err)
	}
	assertCreatedPayoutBatch(t, batch, payout)
	assertReadPayoutBatch(t, env, batch)
	assertReadPayoutFile(t, env, batch)
	refused := payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		`{"claims":["`+payoutBatchAPIQueuedClaim+`"]}`, http.StatusUnprocessableEntity)
	if !strings.Contains(refused, "claim_not_queued") ||
		!strings.Contains(refused, "/claims/0") {
		t.Fatalf("second batch refusal = %s", refused)
	}
	assertPayoutBatchStorage(t, env, 1, 1, 1)
}

func TestPayoutBatchAPIListShowsCountsControlSumsAndStates(t *testing.T) {
	t.Parallel()
	env, payout := newRefundFundingEnv(t)
	empty := payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		"", http.StatusOK)
	if strings.TrimSpace(empty) != "[]" {
		t.Fatalf("empty payout batch list = %s", empty)
	}
	seedAPIQueuedClaim(t, env, payout)
	created := payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		`{"claims":["`+payoutBatchAPIQueuedClaim+`"]}`, http.StatusCreated)
	var batch paymentsmodule.PayoutBatch
	if err := json.Unmarshal([]byte(created), &batch); err != nil {
		t.Fatal(err)
	}
	listed := payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		"", http.StatusOK)
	var batches []paymentsmodule.PayoutBatchSummary
	if err := json.Unmarshal([]byte(listed), &batches); err != nil {
		t.Fatal(err)
	}
	if len(batches) != 1 || batches[0].Reference != batch.Reference ||
		batches[0].State != paymentsmodule.PayoutBatchStatePrepared ||
		batches[0].InstructionCount != 1 || batches[0].ControlSum != payoutBatchAPITotal ||
		batches[0].Total != payoutBatchAPITotal {
		t.Fatalf("payout batch list = %+v", batches)
	}
}

func assertCreatedPayoutBatch(t *testing.T, batch paymentsmodule.PayoutBatch, payout string) {
	t.Helper()
	if !strings.HasPrefix(batch.Reference, "PBT-") ||
		batch.State != paymentsmodule.PayoutBatchStatePrepared ||
		batch.Total != payoutBatchAPITotal || len(batch.FileSHA256) != 64 ||
		batch.InstructionCount != 1 || batch.ControlSum != payoutBatchAPITotal ||
		len(batch.Instructions) != 1 {
		t.Fatalf("prepared batch = %+v", batch)
	}
	item := batch.Instructions[0]
	if item.LineNumber != 1 || item.ClaimReference != payoutBatchAPIQueuedClaim ||
		item.PayoutAccountReference != payout || item.EndToEndID != payoutBatchAPIQueuedClaim ||
		item.Amount != payoutBatchAPITotal || item.State != paymentsmodule.PayoutInstructionStateQueued {
		t.Fatalf("prepared instruction = %+v", item)
	}
}

func assertReadPayoutFile(t *testing.T, env *testEnv, batch paymentsmodule.PayoutBatch) {
	t.Helper()
	path := payoutBatchAPIPath + "/" + batch.Reference + "/file"
	first := payoutFileHTTP(t, env, path)
	second := payoutFileHTTP(t, env, path)
	sum := sha256.Sum256(first.Body.Bytes())
	if !bytes.Equal(first.Body.Bytes(), second.Body.Bytes()) ||
		first.Header().Get(payoutBatchFileDigestHeader) != hex.EncodeToString(sum[:]) ||
		first.Header().Get(payoutBatchFileDigestHeader) != second.Header().Get(payoutBatchFileDigestHeader) ||
		first.Header().Get("X-Instruction-Count") != "1" ||
		first.Header().Get("X-Control-Sum") != payoutBatchAPITotal ||
		!strings.Contains(first.Body.String(), "<Document") {
		t.Fatalf("file response = %d headers %v body %s", first.Code, first.Header(), first.Body)
	}
}

func payoutFileHTTP(t *testing.T, env *testEnv, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	req.Header.Set(auth.SyntheticPrincipalHeader, fundingAPITreasuryToken)
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body)
	}
	return rec
}

func assertReadPayoutBatch(t *testing.T, env *testEnv, want paymentsmodule.PayoutBatch) {
	t.Helper()
	read := payoutHistoryRequest(t, env, fundingAPITreasuryToken,
		payoutBatchAPIPath+"/"+want.Reference, "", http.StatusOK)
	var batch paymentsmodule.PayoutBatch
	if err := json.Unmarshal([]byte(read), &batch); err != nil ||
		batch.Reference != want.Reference || batch.State != want.State ||
		len(batch.Instructions) != len(want.Instructions) ||
		batch.Instructions[0].Amount != want.Instructions[0].Amount {
		t.Fatalf("read batch = %s, %v", read, err)
	}
}

func assertPayoutBatchStorage(t *testing.T, env *testEnv, batches, instructions, queued int) {
	t.Helper()
	var gotBatches, gotInstructions, gotQueued int
	err := env.payments.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.payout_batch),
		(SELECT count(*) FROM payments.payout_instruction),
		(SELECT count(*) FROM payments.payout_instruction WHERE state='queued')`).
		Scan(&gotBatches, &gotInstructions, &gotQueued)
	if err != nil || gotBatches != batches || gotInstructions != instructions || gotQueued != queued {
		t.Fatalf("batch rows = %d, instruction rows = %d, queued = %d, err %v",
			gotBatches, gotInstructions, gotQueued, err)
	}
}

func TestPayoutBatchAPIWithdrawsPreparedBatchAndRebatchesClaim(t *testing.T) {
	t.Parallel()
	env, payout := newRefundFundingEnv(t)
	seedAPIQueuedClaim(t, env, payout)
	created := payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		`{"claims":["`+payoutBatchAPIQueuedClaim+`"]}`, http.StatusCreated)
	var batch paymentsmodule.PayoutBatch
	if err := json.Unmarshal([]byte(created), &batch); err != nil {
		t.Fatal(err)
	}
	withdrawn := payoutHistoryRequest(t, env, fundingAPITreasuryToken,
		payoutBatchAPIPath+"/"+batch.Reference+"/withdrawal", "{}", http.StatusOK)
	var closed paymentsmodule.PayoutBatch
	if err := json.Unmarshal([]byte(withdrawn), &closed); err != nil ||
		closed.State != paymentsmodule.PayoutBatchStateWithdrawn ||
		closed.Instructions[0].State != paymentsmodule.PayoutInstructionStateWithdrawn ||
		closed.WithdrawnAt == nil {
		t.Fatalf("withdrawn batch = %s, %v", withdrawn, err)
	}
	assertPayoutBatchStorage(t, env, 1, 1, 0)
	again := payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		`{"claims":["`+payoutBatchAPIQueuedClaim+`"]}`, http.StatusCreated)
	if !strings.Contains(again, `"state":"queued"`) {
		t.Fatalf("rebatched claim = %s", again)
	}
	assertPayoutBatchStorage(t, env, 2, 2, 1)
}

func TestPayoutBatchAPIRejectsCoolingOffAccountWithoutCreatingBatch(t *testing.T) {
	t.Parallel()
	env, _ := newRefundFundingEnv(t)
	cooling := createPayoutForHistory(t, env, "PAYOUT000002")
	if checkPayoutLetterHistory(t, env, cooling) != "cooling_off" {
		t.Fatal("replacement account did not cool")
	}
	seedAPIQueuedClaim(t, env, cooling)
	refused := payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		`{"claims":["`+payoutBatchAPIQueuedClaim+`"]}`, http.StatusConflict)
	if !strings.Contains(refused, "payout_account_cooling_off") {
		t.Fatalf("cooling refusal = %s", refused)
	}
	assertPayoutBatchStorage(t, env, 0, 0, 0)
}

func observePayoutBatchHistory(t *testing.T) bool {
	t.Helper()
	env, payout := newRefundFundingEnv(t)
	seedAPIQueuedClaim(t, env, payout)
	payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		`{"claims":["`+payoutBatchAPIQueuedClaim+`"]}`, http.StatusCreated)
	var batches, instructions int
	err := env.db.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM history_record WHERE target_kind='payout_batch' AND action='payout_batch_prepared'),
		(SELECT count(*) FROM history_record WHERE target_kind='payout_instruction' AND action='payout_instruction_queued')`).
		Scan(&batches, &instructions)
	return err == nil && batches == 1 && instructions == 1
}

func observePayoutBatchWithdrawalHistory(t *testing.T) bool {
	t.Helper()
	env, payout := newRefundFundingEnv(t)
	seedAPIQueuedClaim(t, env, payout)
	created := payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		`{"claims":["`+payoutBatchAPIQueuedClaim+`"]}`, http.StatusCreated)
	var batch paymentsmodule.PayoutBatch
	if err := json.Unmarshal([]byte(created), &batch); err != nil {
		t.Fatal(err)
	}
	payoutHistoryRequest(t, env, fundingAPITreasuryToken,
		payoutBatchAPIPath+"/"+batch.Reference+"/withdrawal", "{}", http.StatusOK)
	var batches, instructions int
	err := env.db.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM history_record WHERE target_kind='payout_batch' AND action='payout_batch_withdrawn'),
		(SELECT count(*) FROM history_record WHERE target_kind='payout_instruction' AND action='payout_instruction_withdrawn')`).
		Scan(&batches, &instructions)
	return err == nil && batches == 1 && instructions == 1
}

const (
	payoutBatchAPIReleaseToken = "treasury-second"
	payoutBatchAPISignature    = "signature"
	payoutBatchAPICancellation = "cancellation"
)

func TestPayoutBatchAPIReleasesPreparedBatch(t *testing.T) {
	t.Parallel()
	env, payout := newRefundFundingEnv(t)
	seedAPIQueuedClaim(t, env, payout)
	created := payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		`{"claims":["`+payoutBatchAPIQueuedClaim+`"]}`, http.StatusCreated)
	var batch paymentsmodule.PayoutBatch
	if err := json.Unmarshal([]byte(created), &batch); err != nil {
		t.Fatal(err)
	}
	path := payoutBatchAPIPath + "/" + batch.Reference
	refused := payoutHistoryRequest(t, env, fundingAPITreasuryToken,
		path+"/"+payoutBatchAPISignature, "{}", http.StatusForbidden)
	if !strings.Contains(refused, "preparer_is_releaser") {
		t.Fatalf("preparer release = %s", refused)
	}
	releasedBody := payoutHistoryRequest(t, env, payoutBatchAPIReleaseToken,
		path+"/"+payoutBatchAPISignature, "{}", http.StatusOK)
	var released paymentsmodule.PayoutBatch
	if err := json.Unmarshal([]byte(releasedBody), &released); err != nil ||
		released.State != paymentsmodule.PayoutBatchStateReleased ||
		released.ReleasedBy != "principal-treasury-second" ||
		released.Signature == "" || released.SigningKeyID == "" ||
		released.Instructions[0].State != paymentsmodule.PayoutInstructionStateSent {
		t.Fatalf("released = %s, %v", releasedBody, err)
	}
	repeated := payoutHistoryRequest(t, env, payoutBatchAPIReleaseToken,
		path+"/"+payoutBatchAPISignature, "{}", http.StatusConflict)
	if !strings.Contains(repeated, "batch_already_released") {
		t.Fatalf("repeated release = %s", repeated)
	}
}

func TestPayoutBatchAPICancelsPreparedBatch(t *testing.T) {
	t.Parallel()
	env, payout := newRefundFundingEnv(t)
	seedAPIQueuedClaim(t, env, payout)
	created := payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		`{"claims":["`+payoutBatchAPIQueuedClaim+`"]}`, http.StatusCreated)
	var batch paymentsmodule.PayoutBatch
	if err := json.Unmarshal([]byte(created), &batch); err != nil {
		t.Fatal(err)
	}
	cancelledBody := payoutHistoryRequest(t, env, payoutBatchAPIReleaseToken,
		payoutBatchAPIPath+"/"+batch.Reference+"/"+payoutBatchAPICancellation, "{}", http.StatusOK)
	var cancelled paymentsmodule.PayoutBatch
	if err := json.Unmarshal([]byte(cancelledBody), &cancelled); err != nil ||
		cancelled.State != paymentsmodule.PayoutBatchStateCancelled ||
		cancelled.CancelledBy != "principal-treasury-second" ||
		cancelled.Instructions[0].State != paymentsmodule.PayoutInstructionStateWithdrawn {
		t.Fatalf("cancelled = %s, %v", cancelledBody, err)
	}
}

func observePayoutBatchReleaseHistory(t *testing.T) bool {
	t.Helper()
	env, payout := newRefundFundingEnv(t)
	seedAPIQueuedClaim(t, env, payout)
	created := payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		`{"claims":["`+payoutBatchAPIQueuedClaim+`"]}`, http.StatusCreated)
	var batch paymentsmodule.PayoutBatch
	if err := json.Unmarshal([]byte(created), &batch); err != nil {
		t.Fatal(err)
	}
	payoutHistoryRequest(t, env, payoutBatchAPIReleaseToken,
		payoutBatchAPIPath+"/"+batch.Reference+"/"+payoutBatchAPISignature, "{}", http.StatusOK)
	var batches, instructions int
	err := env.db.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM history_record WHERE target_kind='payout_batch' AND action='payout_batch_released'),
		(SELECT count(*) FROM history_record WHERE target_kind='payout_instruction' AND action='payout_instruction_sent')`).
		Scan(&batches, &instructions)
	return err == nil && batches == 1 && instructions == 1
}

func observePayoutBatchCancellationHistory(t *testing.T) bool {
	t.Helper()
	env, payout := newRefundFundingEnv(t)
	seedAPIQueuedClaim(t, env, payout)
	created := payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		`{"claims":["`+payoutBatchAPIQueuedClaim+`"]}`, http.StatusCreated)
	var batch paymentsmodule.PayoutBatch
	if err := json.Unmarshal([]byte(created), &batch); err != nil {
		t.Fatal(err)
	}
	payoutHistoryRequest(t, env, payoutBatchAPIReleaseToken,
		payoutBatchAPIPath+"/"+batch.Reference+"/"+payoutBatchAPICancellation, "{}", http.StatusOK)
	var batches, instructions int
	err := env.db.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM history_record WHERE target_kind='payout_batch' AND action='payout_batch_cancelled'),
		(SELECT count(*) FROM history_record WHERE target_kind='payout_instruction' AND action='payout_instruction_withdrawn')`).
		Scan(&batches, &instructions)
	return err == nil && batches == 1 && instructions == 1
}
