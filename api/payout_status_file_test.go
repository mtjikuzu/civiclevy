package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
)

const payoutStatusAPINamespace = "urn:iso:std:iso:20022:tech:xsd:pain.002.001.10"

type payoutStatusAPILine struct {
	endToEnd string
	status   string
}

func payoutStatusAPIXML(messageID, originalID, created string, lines ...payoutStatusAPILine) string {
	var body strings.Builder
	body.WriteString(`<Document xmlns="` + payoutStatusAPINamespace + `"><CstmrPmtStsRpt><GrpHdr><MsgId>` +
		messageID + `</MsgId><CreDtTm>` + created + `</CreDtTm></GrpHdr><OrgnlGrpInfAndSts><OrgnlMsgId>` +
		originalID + `</OrgnlMsgId><OrgnlMsgNmId>pain.001.001.09</OrgnlMsgNmId><GrpSts>ACCP` +
		`</GrpSts></OrgnlGrpInfAndSts><OrgnlPmtInfAndSts><OrgnlPmtInfId>` + originalID + `</OrgnlPmtInfId>`)
	for _, line := range lines {
		body.WriteString(`<TxInfAndSts><OrgnlEndToEndId>` + line.endToEnd + `</OrgnlEndToEndId><TxSts>` +
			line.status + `</TxSts></TxInfAndSts>`)
	}
	body.WriteString(`</OrgnlPmtInfAndSts></CstmrPmtStsRpt></Document>`)
	return body.String()
}

func payoutStatusAPIRequest(t *testing.T, env *testEnv, token, contentType, body string,
	status int,
) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost,
		paymentsmodule.PayoutStatusFilesPath, strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != status {
		t.Fatalf("POST payout status files = %d %s, want %d", rec.Code, rec.Body, status)
	}
	return rec
}

func prepareReleasedPayoutBatchForStatusAPI(t *testing.T, env *testEnv, payout string) string {
	t.Helper()
	seedAPIQueuedClaim(t, env, payout)
	created := payoutHistoryRequest(t, env, fundingAPITreasuryToken, payoutBatchAPIPath,
		`{"claims":["`+payoutBatchAPIQueuedClaim+`"]}`, http.StatusCreated)
	var batch paymentsmodule.PayoutBatch
	if err := json.Unmarshal([]byte(created), &batch); err != nil {
		t.Fatal(err)
	}
	payoutHistoryRequest(t, env, payoutBatchAPIReleaseToken,
		payoutBatchAPIPath+"/"+batch.Reference+"/signature", "{}", http.StatusOK)
	return batch.Reference
}

func TestPayoutStatusFileAPIAppliesDeduplicatesAndRefusesMalformed(t *testing.T) {
	t.Parallel()
	env, payout := newRefundFundingEnv(t)
	batch := prepareReleasedPayoutBatchForStatusAPI(t, env, payout)
	xml := payoutStatusAPIXML("STATUS-1", batch, "2026-12-15T12:05:00Z",
		payoutStatusAPILine{endToEnd: payoutBatchAPIQueuedClaim, status: "ACSC"})
	rec := payoutStatusAPIRequest(t, env, fundingAPITreasuryToken,
		"application/xml; charset=utf-8", xml, http.StatusCreated)
	var loaded paymentsmodule.PayoutStatusFile
	if err := json.Unmarshal(rec.Body.Bytes(), &loaded); err != nil || !loaded.Applied ||
		loaded.BatchReference != batch || loaded.FileSHA256 == "" ||
		loaded.Reference == "" || loaded.CreatedAt.IsZero() || loaded.LoadedAt.IsZero() {
		t.Fatalf("loaded status file = %s, %v", rec.Body, err)
	}
	read := payoutHistoryRequest(t, env, fundingAPITreasuryToken,
		payoutBatchAPIPath+"/"+batch, "", http.StatusOK)
	var after paymentsmodule.PayoutBatch
	if err := json.Unmarshal([]byte(read), &after); err != nil ||
		after.State != paymentsmodule.PayoutBatchStateSettled ||
		after.Instructions[0].State != paymentsmodule.PayoutInstructionStateSettled {
		t.Fatalf("settled batch = %s, %v", read, err)
	}
	repeated := payoutStatusAPIRequest(t, env, fundingAPITreasuryToken,
		"application/xml", xml, http.StatusConflict)
	if !strings.Contains(repeated.Body.String(), string(domain.ReasonStatusFileAlreadyLoaded)) ||
		!strings.Contains(repeated.Body.String(), `"pointer":"/file"`) {
		t.Fatalf("repeated status file = %s", repeated.Body)
	}
	malformed := payoutStatusAPIRequest(t, env, fundingAPITreasuryToken,
		"application/xml", "<not-xml", http.StatusUnprocessableEntity)
	if !strings.Contains(malformed.Body.String(), string(domain.ReasonStatusFileMalformed)) ||
		!strings.Contains(malformed.Body.String(), `"pointer":"/file"`) {
		t.Fatalf("malformed status file = %s", malformed.Body)
	}
	unknown := payoutStatusAPIRequest(t, env, fundingAPITreasuryToken, "application/xml",
		payoutStatusAPIXML("STATUS-2", batch, "2026-12-15T12:06:00Z",
			payoutStatusAPILine{endToEnd: "RFC-MISSING", status: "ACSC"}), http.StatusUnprocessableEntity)
	if !strings.Contains(unknown.Body.String(), string(domain.ReasonEndToEndUnknown)) {
		t.Fatalf("unknown end to end = %s", unknown.Body)
	}
}

func TestPayoutStatusFileAPIRefusesWrongRole(t *testing.T) {
	t.Parallel()
	env, _ := newRefundFundingEnv(t)
	rec := payoutStatusAPIRequest(t, env, "owner", "application/xml",
		payoutStatusAPIXML("STATUS-3", "PBT-1", "2026-12-15T12:05:00Z"),
		http.StatusForbidden)
	if !strings.Contains(rec.Body.String(), string(domain.ReasonRoleMissing)) {
		t.Fatalf("role refusal = %s", rec.Body)
	}
}

func observePayoutStatusFileHistory(t *testing.T) bool {
	t.Helper()
	env, payout := newRefundFundingEnv(t)
	batch := prepareReleasedPayoutBatchForStatusAPI(t, env, payout)
	xml := payoutStatusAPIXML("STATUS-HIST", batch, "2026-12-15T12:05:00Z")
	payoutStatusAPIRequest(t, env, fundingAPITreasuryToken, "application/xml", xml, http.StatusCreated)
	var rows int
	err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind='payout_status_file' AND action='payout_status_file_loaded'`).Scan(&rows)
	return err == nil && rows == 1
}

func observePayoutOutcomeHistory(t *testing.T) bool {
	t.Helper()
	env, payout := newRefundFundingEnv(t)
	batch := prepareReleasedPayoutBatchForStatusAPI(t, env, payout)
	xml := payoutStatusAPIXML("STATUS-OUTCOME-HIST", batch, "2026-12-15T12:05:00Z",
		payoutStatusAPILine{endToEnd: payoutBatchAPIQueuedClaim, status: "ACSC"})
	payoutStatusAPIRequest(t, env, fundingAPITreasuryToken, "application/xml", xml, http.StatusCreated)
	path := strings.Replace(paymentsmodule.PayoutInstructionOutcomePath,
		"{instruction}", payoutBatchAPIQueuedClaim, 1)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path,
		strings.NewReader(`{"outcome":"unclaimed","reason":"AC04"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(auth.SyntheticPrincipalHeader, fundingAPITreasuryToken)
	rec := httptest.NewRecorder()
	env.server.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST payout outcome = %d %s", rec.Code, rec.Body)
	}
	var rows int
	err := env.db.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE target_kind='payout_instruction' AND action='payout_instruction_unclaimed'`).Scan(&rows)
	return err == nil && rows == 1
}
