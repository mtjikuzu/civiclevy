package payments

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	payoutStatusTestNamespace = "urn:iso:std:iso:20022:tech:xsd:pain.002.001.10"
	payoutStatusTestSecond    = "RFC-PB-TWO"
)

type payoutStatusTestLine struct {
	endToEnd string
	status   string
	reason   string
	amount   string
	currency string
}

func payoutStatusTestXML(messageID, originalID, created, group string,
	lines ...payoutStatusTestLine,
) []byte {
	var body strings.Builder
	body.WriteString(`<Document xmlns="` + payoutStatusTestNamespace + `"><CstmrPmtStsRpt><GrpHdr><MsgId>` +
		messageID + `</MsgId><CreDtTm>` + created + `</CreDtTm></GrpHdr><OrgnlGrpInfAndSts><OrgnlMsgId>` +
		originalID + `</OrgnlMsgId><OrgnlMsgNmId>pain.001.001.09</OrgnlMsgNmId><GrpSts>` + group +
		`</GrpSts></OrgnlGrpInfAndSts><OrgnlPmtInfAndSts><OrgnlPmtInfId>` + originalID + `</OrgnlPmtInfId>`)
	for _, line := range lines {
		body.WriteString(`<TxInfAndSts><OrgnlEndToEndId>` + line.endToEnd + `</OrgnlEndToEndId><TxSts>` +
			line.status + `</TxSts>` + payoutStatusReasonXML(line.reason))
		if line.amount != "" {
			body.WriteString(`<OrgnlTxRef><Amt><InstdAmt Ccy="` + line.currency + `">` + line.amount + `</InstdAmt></Amt></OrgnlTxRef>`)
		}
		body.WriteString(`</TxInfAndSts>`)
	}
	body.WriteString(`</OrgnlPmtInfAndSts></CstmrPmtStsRpt></Document>`)
	return []byte(body.String())
}

func payoutStatusReasonXML(reason string) string {
	if reason == "" {
		return ""
	}
	return `<StsRsnInf><Rsn><Cd>` + reason + `</Cd></Rsn></StsRsnInf>`
}

func prepareReleasedTwoClaimBatch(t *testing.T) (payoutReleaseTestEnv, PayoutBatch) {
	t.Helper()
	env := newPayoutReleaseTestEnv(t)
	second := secondVerifiedPayoutAccount(t, env.payoutBatchTestEnv)
	seedPayoutBatchQueuedClaim(t, env.payoutBatchTestEnv, defaultPayoutBatchClaim(env.payoutBatchTestEnv))
	seedPayoutBatchQueuedClaim(t, env.payoutBatchTestEnv, payoutBatchClaimSeed{
		Reference: payoutStatusTestSecond, Taxpayer: second.TaxpayerReference,
		Payout: second.Reference, AmountMinor: 50000, ResidualMinor: 30050,
	})
	batch, err := env.svc.Prepare(t.Context(), fundingOfficer(payoutBatchTestActor), "req-status-prepare",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne, payoutStatusTestSecond}})
	if err != nil {
		t.Fatal(err)
	}
	released, err := env.svc.Release(t.Context(), fundingOfficer(payoutReleaseTestActor),
		"req-status-release", batch.Reference)
	if err != nil {
		t.Fatal(err)
	}
	return env, released
}

func releasedBatchForStatusTest(t *testing.T, env payoutReleaseTestEnv) PayoutBatch {
	t.Helper()
	batch := prepareReleaseBatch(t, env.payoutBatchTestEnv)
	released, err := env.svc.Release(t.Context(), fundingOfficer(payoutReleaseTestActor),
		"req-status-release", batch.Reference)
	if err != nil {
		t.Fatal(err)
	}
	return released
}

func statusServiceForTest(env payoutReleaseTestEnv) *PayoutStatusService {
	return NewPayoutStatusService(PayoutStatusDeps{
		Store: env.store, Pack: env.pack, Clock: env.clock,
	})
}

func assertPayoutStatusState(t *testing.T, env payoutReleaseTestEnv,
	batchRef, batchState, secondState string,
) {
	t.Helper()
	var state, first, second string
	err := env.store.QueryRow(t.Context(), `SELECT b.state,
		(SELECT state FROM payments.payout_instruction WHERE batch_reference=b.reference AND line_number=1),
		(SELECT state FROM payments.payout_instruction WHERE batch_reference=b.reference AND line_number=2)
		FROM payments.payout_batch b WHERE b.reference=$1`, batchRef).
		Scan(&state, &first, &second)
	if err != nil || state != batchState || first != PayoutInstructionStateSettled || second != secondState {
		t.Fatalf("batch state = %s/%s/%s, err %v; want %s/%s/%s",
			state, first, second, err, batchState, PayoutInstructionStateSettled, secondState)
	}
}

func assertRefundDisbursedOutbox(t *testing.T, env payoutReleaseTestEnv, count int) {
	t.Helper()
	var rows int
	err := env.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox
		WHERE event_type=$1`, paymentcontractType("refund_disbursed")).Scan(&rows)
	if err != nil || rows != count {
		t.Fatalf("refund_disbursed outbox rows = %d, err %v; want %d", rows, err, count)
	}
}

func assertRefundDisbursedPayload(t *testing.T, env payoutReleaseTestEnv, claimRef, amount string) {
	t.Helper()
	var raw []byte
	err := env.store.QueryRow(t.Context(), `SELECT data FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`, paymentcontractType("refund_disbursed"), claimRef).Scan(&raw)
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		SchemaID        string `json:"schema_id"`
		SchemaVersion   int    `json:"schema_version"`
		RefundReference string `json:"refund_reference"`
		Amount          string `json:"amount"`
		BankAccount     string `json:"bank_account"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.SchemaID != "RefundDisbursed" || payload.SchemaVersion != 1 ||
		payload.RefundReference != claimRef || payload.Amount != amount ||
		payload.BankAccount != "refunds" {
		t.Fatalf("refund_disbursed payload = %+v", payload)
	}
}

func TestPayoutStatusFileSettlesOneOfTwoInstructions(t *testing.T) {
	t.Parallel()
	env, batch := prepareReleasedTwoClaimBatch(t)
	svc := statusServiceForTest(env)
	actor := fundingOfficer(payoutBatchTestActor)
	first := payoutStatusTestXML("STATUS-1", batch.Reference, "2026-12-15T12:05:00Z", "PART",
		payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: "ACSC"},
		payoutStatusTestLine{endToEnd: payoutStatusTestSecond, status: "PDNG"})
	loaded, err := svc.Load(t.Context(), actor, "req-status-one", first)
	if err != nil || !loaded.Applied || loaded.BatchReference != batch.Reference ||
		loaded.MessageID != "STATUS-1" || loaded.OriginalMessageID != batch.Reference ||
		loaded.FileSHA256 != payoutStatusFileDigest(first) {
		t.Fatalf("loaded status = %+v, err %v", loaded, err)
	}
	assertPayoutStatusState(t, env, batch.Reference, PayoutBatchStatePartSettled,
		PayoutInstructionStateSent)
	assertRefundDisbursedOutbox(t, env, 1)
	assertRefundDisbursedPayload(t, env, payoutBatchTestClaimOne, "12500.00")
	var paidInstruction int
	if err := env.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.instruction
		WHERE message='refund_disbursed' AND reference=$1 AND state='sent'`,
		payoutBatchTestClaimOne).Scan(&paidInstruction); err != nil || paidInstruction != 1 {
		t.Fatalf("refund_disbursed instruction = %d, %v", paidInstruction, err)
	}
	if _, err := svc.Load(t.Context(), actor, "req-status-duplicate", first); conflictReason(err) != domain.ReasonStatusFileAlreadyLoaded {
		t.Fatalf("duplicate status error = %v", err)
	}
	older := payoutStatusTestXML("STATUS-OLD", batch.Reference, "2026-12-15T12:04:00Z", "ACCP",
		payoutStatusTestLine{endToEnd: payoutStatusTestSecond, status: "PDNG"})
	oldResult, err := svc.Load(t.Context(), actor, "req-status-old", older)
	if err != nil || oldResult.Applied {
		t.Fatalf("older status = %+v, err %v", oldResult, err)
	}
	assertPayoutStatusState(t, env, batch.Reference, PayoutBatchStatePartSettled,
		PayoutInstructionStateSent)
	assertRefundDisbursedOutbox(t, env, 1)
	backwards := payoutStatusTestXML("STATUS-PENDING", batch.Reference, "2026-12-15T12:06:00Z", "ACCP",
		payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: "PDNG"})
	pendingResult, err := svc.Load(t.Context(), actor, "req-status-pending", backwards)
	if err != nil || pendingResult.Applied {
		t.Fatalf("backwards status = %+v, err %v", pendingResult, err)
	}
	assertPayoutStatusState(t, env, batch.Reference, PayoutBatchStatePartSettled,
		PayoutInstructionStateSent)
	assertRefundDisbursedOutbox(t, env, 1)
	// An earlier terminal line must settle the remaining instruction.
	second := payoutStatusTestXML("STATUS-2", batch.Reference, "2026-12-15T12:04:00Z", "ACCP",
		payoutStatusTestLine{endToEnd: payoutStatusTestSecond, status: "ACSC"})
	done, err := svc.Load(t.Context(), actor, "req-status-two", second)
	if err != nil || !done.Applied {
		t.Fatalf("second status = %+v, err %v", done, err)
	}
	assertPayoutStatusState(t, env, batch.Reference, PayoutBatchStateSettled,
		PayoutInstructionStateSettled)
	assertRefundDisbursedOutbox(t, env, 2)
	assertRefundDisbursedPayload(t, env, payoutStatusTestSecond, "300.50")
	later := payoutStatusTestXML("STATUS-3", batch.Reference, "2026-12-15T12:07:00Z", "ACCP",
		payoutStatusTestLine{endToEnd: payoutStatusTestSecond, status: "ACSC"})
	if repeated, err := svc.Load(t.Context(), actor, "req-status-later", later); err != nil || repeated.Applied {
		t.Fatalf("repeat settlement = %+v, err %v", repeated, err)
	}
	assertRefundDisbursedOutbox(t, env, 2)
	var statusFiles int
	if err := env.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.payout_status_file`).
		Scan(&statusFiles); err != nil || statusFiles != 5 {
		t.Fatalf("status file rows = %d, err %v; want 5", statusFiles, err)
	}
}

func TestPayoutStatusFileSettlesLateClaimWithFinalInterest(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	seedLatePayoutClaim(t, env.payoutBatchTestEnv)
	actor := fundingOfficer(payoutBatchTestActor)
	if _, err := env.svc.Prepare(t.Context(), actor, "req-interest-pending",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}}); conflictReason(err) != domain.ReasonInterestPending {
		t.Fatalf("pending interest prepare = %v", err)
	}
	consumer := newInterestAnswerConsumer(env.payoutBatchTestEnv)
	event := claimInterestCreditedEvent(t, env.store, payoutBatchTestClaimOne, "12517.12", "17.12")
	if err := consumer.Consume(t.Context(), event); err != nil {
		t.Fatal(err)
	}
	batch, err := env.svc.Prepare(t.Context(), actor, "req-interest-ready",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	if err != nil {
		t.Fatal(err)
	}
	assertRefundDisbursedOutbox(t, env, 0)
	if _, err := env.svc.Release(t.Context(), fundingOfficer(payoutReleaseTestActor),
		"req-interest-release", batch.Reference); err != nil {
		t.Fatal(err)
	}
	status := payoutStatusTestXML("STATUS-INTEREST", batch.Reference,
		"2026-12-15T12:05:00Z", "ACCP",
		payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: "ACSC"})
	if _, err := statusServiceForTest(env).Load(t.Context(), actor, "req-interest-status", status); err != nil {
		t.Fatal(err)
	}
	assertRefundDisbursedOutbox(t, env, 1)
	assertRefundDisbursedAmount(t, env.payoutBatchTestEnv, "12517.12")
}

func TestPayoutStatusFileAcceptedGroupMovesBatchAccepted(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := releasedBatchForStatusTest(t, env)
	svc := statusServiceForTest(env)
	accepted := payoutStatusTestXML("STATUS-ACCEPT", batch.Reference, "2026-12-15T12:05:00Z", "ACCP")
	loaded, err := svc.Load(t.Context(), fundingOfficer(payoutBatchTestActor), "req-accept", accepted)
	if err != nil || !loaded.Applied {
		t.Fatalf("accepted status = %+v, err %v", loaded, err)
	}
	var state string
	if err := env.store.QueryRow(t.Context(), `SELECT state FROM payments.payout_batch WHERE reference=$1`,
		batch.Reference).Scan(&state); err != nil || state != PayoutBatchStateAccepted {
		t.Fatalf("batch state = %q, err %v", state, err)
	}
	assertRefundDisbursedOutbox(t, env, 0)
	if _, err := svc.Load(t.Context(), refundOfficer("other"), "req-no-role",
		accepted); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("role refusal = %v", err)
	}
}

func TestPayoutStatusFileRefusesMalformedAndUnknownAndWrongRole(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := releasedBatchForStatusTest(t, env)
	svc := statusServiceForTest(env)
	actor := fundingOfficer(payoutBatchTestActor)
	for _, tc := range []struct {
		name    string
		content []byte
		reason  domain.Code
	}{
		{"malformed", []byte("<bad"), domain.ReasonStatusFileMalformed},
		{"unknown end to end", payoutStatusTestXML("STATUS-UNKNOWN", batch.Reference,
			"2026-12-15T12:05:00Z", "ACCP",
			payoutStatusTestLine{endToEnd: "RFC-MISSING", status: "ACSC"}), domain.ReasonEndToEndUnknown},
		{"unknown batch", payoutStatusTestXML("STATUS-MISSING", "PBT-MISSING",
			"2026-12-15T12:05:00Z", "ACCP"), domain.ReasonEndToEndUnknown},
		{"unknown batch with transaction", payoutStatusTestXML("STATUS-MISSING-TX", "PBT-MISSING",
			"2026-12-15T12:05:00Z", "ACCP",
			payoutStatusTestLine{endToEnd: "RFC-MISSING", status: "ACSC"}), domain.ReasonEndToEndUnknown},
	} {
		var validation *fieldValidationError
		_, err := svc.Load(t.Context(), actor, "req-refuse", tc.content)
		if !errors.As(err, &validation) || len(validation.Issues) != 1 ||
			validation.Issues[0].Pointer != "/file" ||
			validation.Issues[0].Reason != string(tc.reason) {
			t.Errorf("%s: error = %v", tc.name, err)
		}
	}
	if _, err := svc.Load(t.Context(), refundOfficer("other"), "req-role", nil); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("role error = %v", err)
	}
	var statusFiles, outbox int
	if err := env.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.payout_status_file),
		(SELECT count(*) FROM payments.outbox WHERE event_type=$1)`,
		paymentcontractType("refund_disbursed")).Scan(&statusFiles, &outbox); err != nil ||
		statusFiles != 0 || outbox != 0 {
		t.Fatalf("refused rows = %d/%d, err %v", statusFiles, outbox, err)
	}
	if _, err := NewPayoutStatusService(PayoutStatusDeps{}).Load(t.Context(), actor, "req", nil); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unavailable service error = %v", err)
	}
	if _, err := svc.Load(t.Context(), auth.Principal{}, "req-empty-actor", []byte("x")); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("empty actor error = %v", err)
	}
	env.pack.Accounting.BankAccounts = nil
	noBank := payoutStatusTestXML("STATUS-NO-BANK", batch.Reference, "2026-12-15T12:05:00Z", "ACCP",
		payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: "ACSC"})
	if _, err := svc.Load(t.Context(), actor, "req-no-bank", noBank); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing refund bank error = %v", err)
	}
}

func TestPayoutStatusFileFallsBackToEndToEndBatchLookup(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := releasedBatchForStatusTest(t, env)
	svc := statusServiceForTest(env)
	xml := payoutStatusTestXML("STATUS-FALLBACK", "OTHER-ORIGINAL", "2026-12-15T12:05:00Z", "ACCP",
		payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: "ACSC"})
	loaded, err := svc.Load(t.Context(), fundingOfficer(payoutBatchTestActor), "req-fallback", xml)
	if err != nil || !loaded.Applied || loaded.BatchReference != batch.Reference || loaded.OriginalMessageID != "OTHER-ORIGINAL" {
		t.Fatalf("fallback status = %+v, err %v", loaded, err)
	}
	var state, instruction string
	if err := env.store.QueryRow(t.Context(), `SELECT b.state,i.state
		FROM payments.payout_batch b JOIN payments.payout_instruction i
		  ON i.batch_reference=b.reference WHERE b.reference=$1 AND i.line_number=1`,
		batch.Reference).Scan(&state, &instruction); err != nil ||
		state != PayoutBatchStateSettled || instruction != PayoutInstructionStateSettled {
		t.Fatalf("fallback batch state = %q/%q, err %v", state, instruction, err)
	}
}

type payoutStatusFailingReader struct{}

func (payoutStatusFailingReader) Read([]byte) (int, error) {
	return 0, errors.New("read failed")
}

func multipartStatusRequest(t *testing.T, actor auth.Principal, fileName string, content []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if fileName == "" {
		if err := writer.WriteField("other", "value"); err != nil {
			t.Fatal(err)
		}
	} else {
		part, err := writer.CreateFormFile("file", fileName)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, PayoutStatusFilesPath, &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	return req
}

func TestPayoutStatusFileSettlesTouristBankTransferInstruction(t *testing.T) {
	t.Parallel()
	rt := newTouristPayoutRuntime(t)
	account := createPayoutTestAccount(t, rt.accounts)
	verifyRefundDestination(t, rt.accounts, account.Reference)
	claim := rt.issueClaim(t, "bank_transfer", "INV-TOUR", "240.00", "240.00")
	rt.validateExit(t, claim)
	rec := rt.postPayout(t, payoutOfficerPrincipal(), claim.Reference,
		bankAccountPayoutBody(account.Reference))
	if rec.Code != http.StatusOK {
		t.Fatalf("tourist bank payout = %d %s", rec.Code, rec.Body)
	}
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{0x33}, ed25519.SeedSize))
	batchSvc := NewPayoutBatchService(PayoutBatchDeps{
		Store: rt.store, Pack: rt.pack, Clock: rt.clock,
		Signer:  &releaseTestSigner{keyID: payoutReleaseTestKeyID, key: key},
		Channel: &releaseTestChannel{},
	})
	batch, err := batchSvc.Prepare(t.Context(), fundingOfficer(payoutBatchTestActor),
		"req-tourist-prepare", PayoutBatchRequest{Claims: []string{claim.Reference}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := batchSvc.Release(t.Context(), fundingOfficer(payoutReleaseTestActor),
		"req-tourist-release", batch.Reference); err != nil {
		t.Fatal(err)
	}
	status := payoutStatusTestXML("STATUS-TOURIST", batch.Reference,
		"2026-12-15T12:05:00Z", "ACCP",
		payoutStatusTestLine{endToEnd: touristPayoutEndToEndID(claim.Reference), status: "ACSC"})
	svc := NewPayoutStatusService(PayoutStatusDeps{Store: rt.store, Pack: rt.pack, Clock: rt.clock})
	if _, err := svc.Load(t.Context(), fundingOfficer(payoutBatchTestActor),
		"req-tourist-status", status); err != nil {
		t.Fatal(err)
	}
	var batchState, instructionState, claimState, payoutState string
	err = rt.store.QueryRow(t.Context(), `SELECT
		(SELECT state FROM payments.payout_batch WHERE reference=$1),
		(SELECT state FROM payments.payout_instruction WHERE batch_reference=$1),
		(SELECT state FROM payments.tourist_claim WHERE reference=$2),
		(SELECT state FROM payments.tourist_payout WHERE claim=$2)`,
		batch.Reference, claim.Reference).Scan(&batchState, &instructionState, &claimState, &payoutState)
	if err != nil || batchState != PayoutBatchStateSettled ||
		instructionState != PayoutInstructionStateSettled ||
		claimState != TouristClaimStatePaid || payoutState != touristPayoutStatePaid {
		t.Fatalf("tourist settlement = %s/%s/%s/%s, err %v",
			batchState, instructionState, claimState, payoutState, err)
	}
	var paidEvents int
	if err := rt.store.QueryRow(t.Context(), `SELECT count(*) FROM payments.outbox
		WHERE event_type=$1 AND subject=$2`,
		paymentcontractType(touristRefundPaidMessage), claim.Reference).Scan(&paidEvents); err != nil || paidEvents != 1 {
		t.Fatalf("tourist_refund_paid events = %d, err %v", paidEvents, err)
	}
}

func servePayoutStatusRequest(t *testing.T, handler http.Handler, req *http.Request,
	want int, reason string,
) {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != want || (reason != "" && !strings.Contains(rec.Body.String(), reason)) {
		t.Fatalf("status file response = %d %s, want %d %s", rec.Code, rec.Body, want, reason)
	}
}

func assertPayoutStatusUploadSuccess(t *testing.T, handler http.Handler, actor auth.Principal,
	xml []byte,
) {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, multipartStatusRequest(t, actor, "status.xml", xml))
	if rec.Code != http.StatusCreated {
		t.Fatalf("multipart upload = %d %s", rec.Code, rec.Body)
	}
	var file PayoutStatusFile
	if err := json.Unmarshal(rec.Body.Bytes(), &file); err != nil || !file.Applied {
		t.Fatalf("uploaded file = %s, %v", rec.Body, err)
	}
}

func payoutStatusRawRequest(actor auth.Principal, body string) *http.Request {
	req := httptest.NewRequestWithContext(auth.WithPrincipal(context.Background(), actor),
		http.MethodPost, PayoutStatusFilesPath, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/xml")
	return req
}

func TestPayoutStatusFileHandlerUploadsAndGuards(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := releasedBatchForStatusTest(t, env)
	handler := NewPayoutStatusFileHandler(statusServiceForTest(env))
	actor := fundingOfficer(payoutBatchTestActor)
	xml := payoutStatusTestXML("STATUS-HTTP", batch.Reference, "2026-12-15T12:05:00Z", "ACCP")
	assertPayoutStatusUploadSuccess(t, handler, actor, xml)
	rawXML := payoutStatusTestXML("STATUS-HTTP-RAW", batch.Reference, "2026-12-15T12:06:00Z", "ACCP")
	servePayoutStatusRequest(t, handler, payoutStatusRawRequest(actor, string(rawXML)),
		http.StatusCreated, "")
	servePayoutStatusRequest(t, handler, payoutStatusRawRequest(actor, "<bad"),
		http.StatusUnprocessableEntity, string(domain.ReasonStatusFileMalformed))
	servePayoutStatusRequest(t, handler, multipartStatusRequest(t, actor, "", nil),
		http.StatusUnprocessableEntity, string(domain.ReasonStatusFileMalformed))
	bad := payoutStatusRawRequest(actor, "not multipart")
	bad.Header.Set("Content-Type", "multipart/form-data; boundary=broken")
	servePayoutStatusRequest(t, handler, bad,
		http.StatusUnprocessableEntity, string(domain.ReasonStatusFileMalformed))
	noBoundary := payoutStatusRawRequest(actor, "x")
	noBoundary.Header.Set("Content-Type", "multipart/form-data")
	servePayoutStatusRequest(t, handler, noBoundary, http.StatusUnprocessableEntity, "")
	oversize := payoutStatusRawRequest(actor, strings.Repeat("x", int(payoutStatusFileUploadLimit)+1))
	servePayoutStatusRequest(t, handler, oversize, http.StatusRequestEntityTooLarge, "")
	servePayoutStatusRequest(t, handler, payoutStatusRawRequest(actor, ""), http.StatusUnprocessableEntity, "")
	wrongRole := multipartStatusRequest(t, refundOfficer("wrong-role"), "status.xml", xml)
	servePayoutStatusRequest(t, handler, wrongRole,
		http.StatusForbidden, string(domain.ReasonRoleMissing))
	notFound := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodGet, "/", nil)
	servePayoutStatusRequest(t, handler, notFound, http.StatusNotFound, "")
	failingRaw := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
		http.MethodPost, PayoutStatusFilesPath, payoutStatusFailingReader{})
	servePayoutStatusRequest(t, handler, failingRaw, http.StatusUnprocessableEntity, "")
	oversizePart := multipartStatusRequest(t, actor, "status.xml",
		bytes.Repeat([]byte("x"), int(payoutStatusFileUploadLimit)+1))
	servePayoutStatusRequest(t, handler, oversizePart, http.StatusRequestEntityTooLarge, "")
	if err := payoutStatusUploadReadError(&http.MaxBytesError{}); !errors.Is(err, api.ErrBodyTooLarge) {
		t.Fatalf("max bytes error = %v", err)
	}
	if err := payoutStatusUploadReadError(io.ErrUnexpectedEOF); err == nil {
		t.Fatal("unexpected read error was nil")
	}
	if err := payoutStatusUploadReadError(nil); err != nil {
		t.Fatalf("nil read error = %v", err)
	}
}

func TestPayoutStatusFileHandlerGuardsUnavailableAndMethod(t *testing.T) {
	t.Parallel()
	handler := NewPayoutStatusFileHandler(nil)
	actor := fundingOfficer(payoutBatchTestActor)
	for _, tc := range []struct {
		name   string
		actor  auth.Principal
		method string
		code   int
	}{
		{"anonymous", auth.Principal{}, http.MethodPost, http.StatusUnauthorized},
		{"unwired", actor, http.MethodPost, http.StatusServiceUnavailable},
		{"method", actor, http.MethodGet, http.StatusMethodNotAllowed},
	} {
		req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), tc.actor),
			tc.method, PayoutStatusFilesPath, nil)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != tc.code {
			t.Errorf("%s: response = %d %s", tc.name, rec.Code, rec.Body)
		}
		if tc.code == http.StatusMethodNotAllowed && rec.Header().Get("Allow") != http.MethodPost {
			t.Errorf("method allow = %q", rec.Header().Get("Allow"))
		}
	}
}

func TestPayoutStatusFileStoreAndEmitGuards(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := releasedBatchForStatusTest(t, env)
	svc := statusServiceForTest(env)
	err := env.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return updatePayoutBatchStatus(ctx, tx, storedPayoutBatch{
			Reference: batch.Reference, State: PayoutBatchStateAccepted,
		}, 0)
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale batch status update = %v", err)
	}
	err = env.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := settlePayoutInstructionRow(ctx, tx, batch.Reference, 1); err != nil {
			return err
		}
		return settlePayoutInstructionRow(ctx, tx, batch.Reference, 1)
	})
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("repeated instruction settle = %v", err)
	}
	if err := svc.emitRefundDisbursed(t.Context(), nil, storedPayoutInstruction{}, env.clock.Now()); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("blank refund disbursement = %v", err)
	}
}

func TestRefundSettlementConsumerMarksQueuedClaimPaidOnce(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, true)
	claim := defaultPayoutBatchClaim(env)
	claim.AmountMinor = claim.ResidualMinor
	seedPayoutBatchQueuedClaim(t, env, claim)
	consumer := NewRefundSettlementConsumer(env.store, env.clock)
	if plain := NewRefundSettlementConsumer(env.store, nil); plain == nil || plain.clock == nil {
		t.Fatal("consumer with nil clock did not get a real clock")
	}
	event := refundSettledEvent(payoutBatchTestClaimOne, "settled-1")
	if err := consumer.Consume(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	var state string
	var revision, history int
	err := env.store.QueryRow(t.Context(), `SELECT state,revision,
		(SELECT count(*) FROM history_record WHERE target=$1 AND action='refund_claim_paid')
		FROM payments.refund_claim WHERE reference=$1`, payoutBatchTestClaimOne).
		Scan(&state, &revision, &history)
	if err != nil || state != RefundClaimStatePaid || revision != 2 || history != 1 {
		t.Fatalf("paid claim = %s rev %d history %d, err %v", state, revision, history, err)
	}
	if err := consumer.Consume(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	var afterRevision int
	if err := env.store.QueryRow(t.Context(), `SELECT revision FROM payments.refund_claim
		WHERE reference=$1`, payoutBatchTestClaimOne).Scan(&afterRevision); err != nil || afterRevision != 2 {
		t.Fatalf("redelivered claim revision = %d, err %v", afterRevision, err)
	}
	if err := consumer.Consume(context.Background(),
		refundSettledEvent("RFC-MISSING", "settled-missing")); err != nil {
		t.Fatalf("unknown claim settlement = %v", err)
	}
	if err := consumer.Consume(context.Background(),
		delivery.Event{Source: "urn:other"}); err == nil {
		t.Fatal("unsupported settlement source succeeded")
	}
	if err := (&RefundSettlementConsumer{}).Consume(context.Background(), event); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unwired consumer = %v", err)
	}
}

func TestConcurrentBankReportsResolvePendingHandoffOnce(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	env.channel.failRemaining = 1
	env.channel.failAfterStore = true
	batch := releasedBatchForStatusTest(t, env)
	assertPayoutHandoffState(t, env, batch.Reference, payoutHandoffStatePending, 1)
	svc := statusServiceForTest(env)
	type result struct {
		file PayoutStatusFile
		err  error
	}
	results := make(chan result, 2)
	for _, id := range []string{"REPLY-A", "REPLY-B"} {
		go func() {
			xml := payoutStatusTestXML(id, batch.Reference, "2026-12-15T12:05:00Z", "ACSC", payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: "ACSC"})
			file, err := svc.Load(t.Context(), fundingOfficer(payoutBatchTestActor), id, xml)
			results <- result{file, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || first.file.Applied == second.file.Applied {
		t.Fatalf("concurrent status: %+v, %+v", first, second)
	}
	assertRefundDisbursedOutbox(t, env, 1)
	if err := env.svc.RetryHandoffs(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertPayoutHandoffState(t, env, batch.Reference, payoutHandoffStateConfirmed, 1)
	if calls, writes, _ := env.channel.counts(); calls != 1 || writes != 1 {
		t.Fatalf("channel calls=%d writes=%d", calls, writes)
	}
}

func TestRejectedInstructionStopsPendingPayout(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	env.channel.failRemaining = 1
	batch := releasedBatchForStatusTest(t, env)
	load := func(code string) {
		t.Helper()
		xml := payoutStatusTestXML(code, batch.Reference, "2026-12-15T12:05:00Z", "PDNG", payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: code})
		if _, err := statusServiceForTest(env).Load(t.Context(), fundingOfficer(payoutBatchTestActor), code, xml); err != nil {
			t.Fatal(err)
		}
	}
	load("PDNG")
	assertPayoutHandoffState(t, env, batch.Reference, payoutHandoffStatePending, 1)
	load("RJCT")
	assertPayoutHandoffState(t, env, batch.Reference, payoutHandoffStateConfirmed, 1)
	// A pre-existing interrupted handoff must also be safe on the retry path.
	if _, err := env.store.Exec(t.Context(), `UPDATE payments.payout_handoff SET state='pending', confirmed_at=NULL WHERE batch_reference=$1`, batch.Reference); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.RetryHandoffs(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertPayoutHandoffState(t, env, batch.Reference, payoutHandoffStateConfirmed, 1)
	if calls, writes, _ := env.channel.counts(); calls != 1 || writes != 0 {
		t.Fatalf("channel calls=%d writes=%d", calls, writes)
	}
}

func TestBankConfirmationRollsBackWithSettlement(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	env.channel.failRemaining = 1
	batch := releasedBatchForStatusTest(t, env)
	svc := statusServiceForTest(env)
	xml := payoutStatusTestXML("BANK", batch.Reference, "2026-12-15T12:05:00Z", "ACSC",
		payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: "ACSC"})
	env.pack.Accounting.BankAccounts = nil
	if _, err := svc.Load(t.Context(), fundingOfficer(payoutBatchTestActor), "missing-bank", xml); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("no refund bank: %v", err)
	}
	assertPayoutHandoffState(t, env, batch.Reference, payoutHandoffStatePending, 1)
	assertRefundDisbursedOutbox(t, env, 0)
}

func TestBankGroupConfirmsBeforeFirstSend(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := prepareReleaseBatch(t, env.payoutBatchTestEnv)
	actor := fundingOfficer(payoutReleaseTestActor)
	err := env.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := env.svc.releaseTx(ctx, tx, actor, "release", batch.Reference)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	xml := payoutStatusTestXML("BANK", batch.Reference, "2026-12-15T12:05:00Z", "RJCT")
	file, err := statusServiceForTest(env).Load(t.Context(), actor, "group", xml)
	if err != nil || !file.Applied {
		t.Fatalf("bank rejection: %+v, %v", file, err)
	}
	if err := env.svc.handOff(t.Context(), batch.Reference); err != nil {
		t.Fatal(err)
	}
	assertPayoutHandoffState(t, env, batch.Reference, payoutHandoffStateConfirmed, 0)
	if calls, _, _ := env.channel.counts(); calls != 0 {
		t.Fatalf("channel called %d times", calls)
	}
}

func TestUnreleasedBatchCannotConfirmBankReceipt(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := prepareReleaseBatch(t, env.payoutBatchTestEnv)
	xml := payoutStatusTestXML("BEFORE-RELEASE", batch.Reference, "2026-12-15T12:05:00Z", "ACSC",
		payoutStatusTestLine{endToEnd: payoutBatchTestClaimOne, status: "ACSC"})
	_, err := statusServiceForTest(env).Load(t.Context(), fundingOfficer(payoutBatchTestActor), "early", xml)
	if !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("unreleased status: %v", err)
	}
	assertPayoutBatchUntouchedByRelease(t, env, batch.Reference)
	assertRefundDisbursedOutbox(t, env, 0)
}
