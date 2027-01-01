package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/filing"
)

func (a *app) filingSubmitCall(t *testing.T, step, method, path, token, body, key string) httpResult {
	t.Helper()
	resp, err := a.do(t.Context(), method, path, token, body, key)
	if err != nil {
		t.Fatalf("%s: %v", step, err)
	}
	return resp
}

func filingCleanDraftAtRevision(t *testing.T, revision int) string {
	t.Helper()
	return journeyBody(t, "save clean return draft", map[string]any{
		"revision": revision,
		"fields": map[string]any{
			"box_01_std_sales":   "250000.00",
			"box_02_output_vat":  "25000.00",
			"box_03_input_vat":   "9000.00",
			"box_04_import_vat":  "1000.00",
			"box_05_net_tax_due": "15000.00",
		},
	})
}

func filingCleanDraftBody(t *testing.T) string {
	t.Helper()
	return filingCleanDraftAtRevision(t, 1)
}

func filingOpenReturn(t *testing.T, a *app, token, obligation string) filing.ReturnView {
	t.Helper()
	return journeyDecodeResponse[filing.ReturnView](t, "owner opens return",
		a.filingSubmitCall(t, "owner opens return", http.MethodPost,
			"/api/v1/obligations/"+obligation+"/returns", token, "", ""),
		http.StatusCreated)
}

func filingSaveCleanDraft(t *testing.T, a *app, token, obligation string) filing.ReturnView {
	t.Helper()
	opened := filingOpenReturn(t, a, token, obligation)
	saved := journeyDecodeResponse[filing.ReturnView](t, "owner saves clean return",
		a.filingSubmitCall(t, "owner saves clean return", http.MethodPut,
			"/api/v1/returns/"+opened.Reference+"/draft", token, filingCleanDraftBody(t), ""),
		http.StatusOK)
	if saved.Revision != 2 {
		t.Fatalf("saved draft revision = %d, want 2", saved.Revision)
	}
	return opened
}

func filingOpenObligation(t *testing.T, a *app, token, registration string) filing.ObligationView {
	t.Helper()
	page := journeyDecodeResponse[filing.ObligationPage](t, "owner lists obligations",
		a.filingSubmitCall(t, "owner lists obligations", http.MethodGet,
			"/api/v1/registrations/"+registration+"/obligations", token, "", ""),
		http.StatusOK)
	for _, obligation := range page.Obligations {
		if obligation.State == "open" {
			return obligation
		}
	}
	t.Fatalf("registration %s has no open obligation: %+v", registration, page.Obligations)
	return filing.ObligationView{}
}

// TestFilingJ02SubmitDraftThroughHTTP proves F1l and F1o on the production
// build: the required idempotency key refuses a missing header without changing
// state, a validation failure consumes no receipt number, a clean draft becomes
// immutable version 1 in submitted with canonical digest and statutory local
// day, the signed receipt is returned in the reply and read and verified on its
// own path, the obligation moves to filed, the draft is removed, the
// return_submitted event is published once and a repeated key returns the
// stored reply with one receipt from the version and history routes.
func TestFilingJ02SubmitDraftThroughHTTP(t *testing.T) {
	t.Parallel()
	a := startAppWithSteppedDelivery(t, newTestDatabase(t, "filingj02submit").url)
	fx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	vat := activateVAT(t, a, fx, "", "")
	a.dispatchPass(t)

	clk := newFilingClock(t, a)
	clk.atLocal("2027-01-05", "09:00:00")
	clk.runDailyWork()
	obligation := filingOpenObligation(t, a, testTokenApplicant1, vat.Reference)
	opened := filingOpenReturn(t, a, testTokenApplicant1, obligation.Reference)
	returnPath := "/api/v1/returns/" + opened.Reference
	submitPath := returnPath + "/submission"
	filingSaveIncompleteDraft(t, a, testTokenApplicant1, returnPath)
	filingAssertInvalidSubmissionConsumesNoReceiptNumber(t, a, submitPath)
	saved := journeyDecodeResponse[filing.ReturnView](t, "owner saves clean return",
		a.filingSubmitCall(t, "owner saves clean return", http.MethodPut,
			returnPath+"/draft", testTokenApplicant1, filingCleanDraftAtRevision(t, 2), ""),
		http.StatusOK)
	if saved.Revision != 3 {
		t.Fatalf("saved clean draft revision = %d, want 3", saved.Revision)
	}

	filingAssertMissingKeyRefused(t, a, submitPath)
	submitted := a.filingSubmitCall(t, "owner submits return", http.MethodPost,
		submitPath, testTokenApplicant1, `{"acknowledged_warnings":[]}`, "submit-j02")
	version := journeyDecodeResponse[filing.ReturnVersionView](t, "owner submits return",
		submitted, http.StatusCreated)
	filingAssertJ02Version(t, version, opened.Reference)
	filingAssertJ02Replay(t, a, submitPath, submitted, version)
	filingAssertJ02Receipt(t, a, opened.Reference, version, obligation)
	filingAssertJ02Reads(t, a, opened.Reference, version)
	obligationRead := journeyDecodeResponse[filing.ObligationView](t, "read filed obligation",
		a.filingSubmitCall(t, "read filed obligation", http.MethodGet,
			"/api/v1/obligations/"+obligation.Reference, testTokenApplicant1, "", ""),
		http.StatusOK)
	if obligationRead.State != "filed" || obligationRead.FiledReturn != opened.Reference {
		t.Fatalf("obligation after filing = %+v, want filed for %s", obligationRead, opened.Reference)
	}
	filingAssertJ02Rows(t, a, opened.Reference, version)
	filingAssertJ02ReceiptNotice(t, a, opened.Reference, version, obligation)
	a.finishDelivery(t)
}

func filingAssertJ02ReceiptNotice(t *testing.T, a *app, ref string,
	version filing.ReturnVersionView, obligation filing.ObligationView,
) {
	t.Helper()
	if version.Receipt == nil {
		t.Fatal("submitted version has no receipt to notify")
	}
	a.dispatchPass(t)
	eventID := "filing-receipt:" + ref + ":v1"
	var channel, recipient, body, noticeNumber string
	var templateVersion int
	if err := a.store.QueryRow(t.Context(),
		`SELECT COALESCE(channel,''), COALESCE(recipient,''), COALESCE(body,''),
		        COALESCE(notice_number,''), COALESCE(template_version,0)
		 FROM owner_notice WHERE event_id = $1 AND family = 'filing_receipt'`, eventID).
		Scan(&channel, &recipient, &body, &noticeNumber, &templateVersion); err != nil {
		t.Fatalf("read filing receipt notice: %v", err)
	}
	if channel != "email" || recipient != "ada@example.test" ||
		noticeNumber != "notice-000001" || templateVersion != 1 {
		t.Fatalf("filing receipt notice = %s/%s number=%s version=%d",
			channel, recipient, noticeNumber, templateVersion)
	}
	for _, want := range []string{
		version.Receipt.Reference, obligation.PeriodStart, obligation.PeriodEnd,
		"notice-000001", "****st", "****78",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("filing receipt notice body %q does not contain %q", body, want)
		}
	}
	for _, forbidden := range []string{"ada@example.test", "+12345678"} {
		if strings.Contains(body, forbidden) {
			t.Errorf("filing receipt notice body %q exposes %q", body, forbidden)
		}
	}
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM owner_notice WHERE event_id = $1 AND family = 'filing_receipt'`,
		eventID); got != 1 {
		t.Fatalf("filing receipt notices = %d, want 1", got)
	}

	if _, err := a.filingStore.Exec(t.Context(), `
		UPDATE filing.event_delivery
		SET state = 'pending', next_attempt_at = $3, acknowledged_at = NULL,
		    lease_owner = '', lease_token = '', lease_expires_at = NULL,
		    last_error = '', updated_at = $3
		WHERE destination = 'owner_notices' AND event_id = $1 AND state = $2`,
		eventID, "acknowledged", a.clock.Now().UTC()); err != nil {
		t.Fatalf("reset receipt notice delivery for redelivery: %v", err)
	}
	a.dispatchPass(t)
	if got := readJSONCount(t, a.store,
		`SELECT count(*) FROM owner_notice WHERE event_id = $1 AND family = 'filing_receipt'`,
		eventID); got != 1 {
		t.Fatalf("filing receipt notices after redelivery = %d, want 1", got)
	}
}

var filingIncompleteDraftFields = map[string]any{
	"box_01_std_sales":  "250000.00",
	"box_02_output_vat": "25000.00",
	"box_03_input_vat":  "9000.00",
	"box_04_import_vat": "1000.00",
}

func filingSaveIncompleteDraft(t *testing.T, a *app, token, returnPath string) {
	t.Helper()
	saved := journeyDecodeResponse[filing.ReturnView](t, "owner saves incomplete draft",
		a.filingSubmitCall(t, "owner saves incomplete draft", http.MethodPut,
			returnPath+"/draft", token, journeyBody(t, "save incomplete draft", map[string]any{
				"revision": 1, "fields": filingIncompleteDraftFields,
			}), ""), http.StatusOK)
	if saved.Revision != 2 {
		t.Fatalf("incomplete draft revision = %d, want 2", saved.Revision)
	}
}

func filingAssertInvalidSubmissionConsumesNoReceiptNumber(t *testing.T, a *app, submitPath string) {
	t.Helper()
	before := filingSnapshot(t, a)
	sequenceBefore := filingReceiptSequence(t, a)
	refused := a.filingSubmitCall(t, "owner submits incomplete draft", http.MethodPost,
		submitPath, testTokenApplicant1, `{"acknowledged_warnings":[]}`, "submit-j02-invalid")
	journeyAssertIssue(t, "owner submits incomplete draft", refused,
		"/fields/box_05_net_tax_due", "required", "")
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("invalid submission changed snapshot: before=%+v after=%+v", before, got)
	}
	if got := filingReceiptSequence(t, a); got != sequenceBefore {
		t.Fatalf("invalid submission consumed a receipt number: before=%s after=%s",
			sequenceBefore, got)
	}
}

func filingReceiptSequence(t *testing.T, a *app) string {
	t.Helper()
	return readJSONString(t, a.filingStore,
		`SELECT last_value::text || ':' || is_called::text FROM filing.filing_receipt_reference_seq`)
}

func filingAssertMissingKeyRefused(t *testing.T, a *app, submitPath string) {
	t.Helper()
	before := filingSnapshot(t, a)
	beforeVersions := readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.return_version`)
	beforeDrafts := readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.return_draft`)
	beforeReceipts := readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.filing_receipt`)
	missing := a.filingSubmitCall(t, "submit without idempotency key", http.MethodPost,
		submitPath, testTokenApplicant1, `{}`, "")
	problem := journeyProblemResponse(t, "submit without idempotency key", missing, http.StatusBadRequest)
	foundKeyIssue := false
	for _, issue := range problem.Errors {
		if issue.Pointer == "/idempotency_key" && issue.Reason == "idempotency_key_required" &&
			issue.Detail != "" {
			foundKeyIssue = true
		}
	}
	if !foundKeyIssue {
		t.Fatalf("missing key problem errors = %+v, want idempotency_key_required", problem.Errors)
	}
	if got := filingSnapshot(t, a); got != before {
		t.Fatalf("missing key changed snapshot: before=%+v after=%+v", before, got)
	}
	if readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.return_version`) != beforeVersions ||
		readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.return_draft`) != beforeDrafts ||
		readJSONCount(t, a.filingStore, `SELECT count(*) FROM filing.filing_receipt`) != beforeReceipts {
		t.Fatal("missing key changed version, draft or receipt rows")
	}
}

func filingAssertJ02Version(t *testing.T, version filing.ReturnVersionView, ref string) {
	t.Helper()
	wantAt := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	if version.Return != ref || version.Version != 1 ||
		version.State != filing.ReturnStateSubmitted || version.Channel != filing.ReturnChannelAPI ||
		version.Digest == "" || len(version.Digest) != 64 ||
		!version.FiledAt.Equal(wantAt) || version.FiledOn != "2027-01-05" ||
		string(version.Content.Fields["box_01_std_sales"]) != `"250000.00"` ||
		string(version.Content.Fields["box_05_net_tax_due"]) != `"15000.00"` ||
		version.Receipt == nil {
		t.Fatalf("submitted version = %+v", version)
	}
	filingAssertReceiptMatchesVersion(t, *version.Receipt, version)
}

func filingAssertReceiptMatchesVersion(t *testing.T, receipt filing.ReturnReceiptView,
	version filing.ReturnVersionView,
) {
	t.Helper()
	wantAt := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	if receipt.Reference != "receipt-000001" || receipt.Return != version.Return ||
		receipt.Version != version.Version || receipt.Kind != filing.ReceiptKindElectronic ||
		receipt.Serial == "" || receipt.Digest != version.Digest ||
		receipt.FiledOn != version.FiledOn || !receipt.FiledAt.Equal(wantAt) ||
		!receipt.IssuedAt.Equal(wantAt) || receipt.CredentialReference != "cred-"+receipt.Serial ||
		receipt.Credential == "" || receipt.PrintCount != 0 || receipt.RevokedAt != nil {
		t.Fatalf("receipt = %+v, version = %+v", receipt, version)
	}
}

func filingAssertJ02Replay(t *testing.T, a *app, submitPath string,
	submitted httpResult, version filing.ReturnVersionView,
) {
	t.Helper()
	replay := a.filingSubmitCall(t, "repeat submission with same key", http.MethodPost,
		submitPath, testTokenApplicant1, `{"acknowledged_warnings":[]}`, "submit-j02")
	replayed := journeyDecodeResponse[filing.ReturnVersionView](t, "repeat submission with same key",
		replay, http.StatusCreated)
	if snapshotBody(replay) != snapshotBody(submitted) || replayed.Digest != version.Digest {
		t.Fatalf("idempotent replay differs: first=%s replay=%s", submitted.Body, replay.Body)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.filing_receipt`); got != 1 {
		t.Fatalf("stored receipts after idempotent retry = %d, want 1", got)
	}
}

func filingAssertJ02Receipt(t *testing.T, a *app, ref string,
	version filing.ReturnVersionView, obligation filing.ObligationView,
) {
	t.Helper()
	path := "/api/v1/returns/" + ref + "/versions/1/receipt"
	read := a.filingSubmitCall(t, "owner reads receipt", http.MethodGet,
		path, testTokenApplicant1, "", "")
	receipt := journeyDecodeResponse[filing.ReturnReceiptView](t, "owner reads receipt",
		read, http.StatusOK)
	filingAssertReceiptMatchesVersion(t, receipt, version)
	if version.Receipt == nil || receipt.Serial != version.Receipt.Serial ||
		receipt.Credential != version.Receipt.Credential {
		t.Fatalf("read receipt = %+v, submission receipt = %+v", receipt, version.Receipt)
	}
	again := journeyDecodeResponse[filing.ReturnReceiptView](t, "owner rereads receipt",
		a.filingSubmitCall(t, "owner rereads receipt", http.MethodGet,
			path, testTokenApplicant1, "", ""), http.StatusOK)
	if again.Reference != receipt.Reference || again.Serial != receipt.Serial ||
		again.Credential != receipt.Credential || again.Digest != receipt.Digest ||
		again.IssuedAt != receipt.IssuedAt {
		t.Fatalf("second receipt read differs: first=%+v second=%+v", receipt, again)
	}
	signer := a.services.Signer
	if signer == nil {
		t.Fatal("production build has no credential signer")
	}
	document, err := credential.VerifyReceipt(receipt.Credential, signer.PublicKey())
	if err != nil {
		t.Fatalf("verify receipt credential: %v", err)
	}
	subject := document.CredentialSubject
	if document.ID != "urn:civiclevy:credential:"+receipt.Serial ||
		subject.Digest != version.Digest || subject.FiledOn != version.FiledOn ||
		subject.Version != 1 || subject.ReturnType != version.DefinitionCode ||
		subject.PeriodStart != obligation.PeriodStart ||
		subject.PeriodEnd != obligation.PeriodEnd ||
		subject.FiledAt != "2027-01-05T09:00:00Z" {
		t.Fatalf("verified receipt document = %+v, version = %+v", document, version)
	}
	other := a.filingSubmitCall(t, "other applicant reads receipt", http.MethodGet,
		path, testTokenApplicant2, "", "")
	if snapshotBody(other) == snapshotBody(read) {
		t.Fatal("other applicant read the receipt")
	}
	journeyProblem(t, "other applicant reads receipt", other, http.StatusNotFound)

	public := journeyDecodeResponse[filing.ReceiptVerificationView](t,
		"anonymous verifies receipt", journeyCall(t, a, "anonymous verifies receipt",
			http.MethodGet, "/api/v1/filing-receipts/"+receipt.Reference+"/verification",
			"", ""), http.StatusOK)
	if public.Reference != receipt.Reference || public.Status != filing.ReceiptStatusValid ||
		public.TaxpayerReference != subject.Taxpayer || public.ReturnType != subject.ReturnType ||
		public.PeriodStart != subject.PeriodStart || public.PeriodEnd != subject.PeriodEnd ||
		public.Version != subject.Version || public.Digest != subject.Digest ||
		public.FiledOn != subject.FiledOn || !public.FiledAt.Equal(version.FiledAt) {
		t.Fatalf("public receipt verification = %+v, signed subject = %+v", public, subject)
	}
	filingAssertJ02ReceiptDocument(t, a, path, receipt, version)
}

func filingAssertJ02Reads(t *testing.T, a *app, ref string, version filing.ReturnVersionView) {
	t.Helper()
	versions := journeyDecodeResponse[[]filing.ReturnVersionView](t, "read versions",
		a.filingSubmitCall(t, "read versions", http.MethodGet,
			"/api/v1/returns/"+ref+"/versions", testTokenApplicant1, "", ""),
		http.StatusOK)
	if len(versions) != 1 || versions[0].Version != 1 || versions[0].Digest != version.Digest {
		t.Fatalf("versions = %+v, want one submitted version", versions)
	}
	detail := journeyDecodeResponse[filing.ReturnVersionView](t, "read version 1",
		a.filingSubmitCall(t, "read version 1", http.MethodGet,
			"/api/v1/returns/"+ref+"/versions/1", testTokenApplicant1, "", ""),
		http.StatusOK)
	if detail.Digest != version.Digest || detail.State != filing.ReturnStateHandedOver ||
		len(detail.History) != 3 ||
		detail.History[0].ToState != filing.ReturnStateSubmitted ||
		detail.History[1].ToState != filing.ReturnStateAssessed ||
		detail.History[2].ToState != filing.ReturnStateHandedOver {
		t.Fatalf("version 1 = %+v", detail)
	}
	assessment := journeyDecodeResponse[filing.AssessmentView](t, "read assessment",
		a.filingSubmitCall(t, "read assessment", http.MethodGet,
			"/api/v1/returns/"+ref+"/versions/1/assessment", testTokenApplicant1, "", ""),
		http.StatusOK)
	if assessment.Return != ref || assessment.Version != 1 ||
		assessment.Outcome != filing.AssessmentOutcomePassed ||
		assessment.DeclaredTaxDue != "15000.00" || assessment.AssessedTaxDue != "15000.00" ||
		assessment.PackEdition != "EXAMPLE-1" || assessment.PackChecksum != a.pack.Checksum() ||
		len(assessment.RuleRows) != 1 || assessment.RuleRows[0].Rate != "10" ||
		assessment.RuleRows[0].From != "2026-01-01" ||
		assessment.Computed["box_05_net_tax_due"] != "15000.00" {
		t.Fatalf("assessment = %+v", assessment)
	}
	other := a.filingSubmitCall(t, "other applicant reads version", http.MethodGet,
		"/api/v1/returns/"+ref+"/versions/1", testTokenApplicant2, "", "")
	journeyProblem(t, "other applicant reads version", other, http.StatusNotFound)
}

func filingAssertJ02Rows(t *testing.T, a *app, ref string, version filing.ReturnVersionView) {
	t.Helper()
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.return_version WHERE "return" = $1 AND state = 'handed_over'`,
		ref); got != 1 {
		t.Fatalf("stored handed over versions = %d, want 1", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.return_version_history WHERE "return" = $1`,
		ref); got != 3 {
		t.Fatalf("stored version history rows = %d, want 3", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.assessment WHERE "return" = $1`, ref); got != 1 {
		t.Fatalf("stored assessment rows = %d, want 1", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.return_draft WHERE "return" = $1`, ref); got != 0 {
		t.Fatalf("stored drafts after submission = %d, want 0", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnSubmitted)); got != 1 {
		t.Fatalf("return_submitted events = %d, want 1", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnAssessed)); got != 1 {
		t.Fatalf("return_assessed events = %d, want 1", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM core.pack_archive WHERE checksum = $1`,
		a.pack.Checksum()); got != 1 {
		t.Fatalf("archived pack editions = %d, want 1", got)
	}
	filingAssertJ02ReceiptRow(t, a, ref, version)
}

func filingAssertJ02ReceiptRow(t *testing.T, a *app, ref string,
	version filing.ReturnVersionView,
) {
	t.Helper()
	if version.Receipt == nil {
		t.Fatal("submitted version has no receipt")
	}
	var receipt filing.ReturnReceiptView
	var revokedAt *time.Time
	err := a.filingStore.QueryRow(t.Context(),
		`SELECT r.reference, r."return", r.version_no, r.kind, r.serial, r.digest,
		        v.filed_at, v.filed_on, r.issued_at, r.credential_reference,
		        r.credential, r.print_count, r.revoked_at
		 FROM filing.filing_receipt r
		 JOIN filing.return_version v
		   ON v."return" = r."return" AND v.version_no = r.version_no
		 WHERE r."return" = $1 AND r.version_no = 1`, ref).
		Scan(&receipt.Reference, &receipt.Return, &receipt.Version, &receipt.Kind,
			&receipt.Serial, &receipt.Digest, &receipt.FiledAt, &receipt.FiledOn,
			&receipt.IssuedAt, &receipt.CredentialReference, &receipt.Credential,
			&receipt.PrintCount, &revokedAt)
	if err != nil {
		t.Fatalf("read stored receipt: %v", err)
	}
	if revokedAt != nil {
		t.Fatalf("stored receipt revoked at %s, want none", revokedAt)
	}
	if receipt.Reference != version.Receipt.Reference || receipt.Return != version.Receipt.Return ||
		receipt.Version != version.Receipt.Version || receipt.Kind != version.Receipt.Kind ||
		receipt.Serial != version.Receipt.Serial || receipt.Digest != version.Receipt.Digest ||
		receipt.FiledOn != version.Receipt.FiledOn ||
		!receipt.IssuedAt.Equal(version.Receipt.IssuedAt) ||
		receipt.CredentialReference != version.Receipt.CredentialReference ||
		receipt.Credential != version.Receipt.Credential ||
		receipt.PrintCount != version.Receipt.PrintCount {
		t.Fatalf("stored receipt = %+v, reply receipt = %+v", receipt, version.Receipt)
	}
}

func filingRegisterEIDTaxpayer(t *testing.T, a *app, token, assertion string,
	profile map[string]any,
) approvedTaxpayer {
	t.Helper()
	created := journeyCall(t, a, "create EID filing taxpayer draft", http.MethodPost,
		"/api/v1/parties/drafts", token, journeyBody(t, "create EID filing taxpayer draft", map[string]any{
			"kind": "individual", "purpose": "full", "eid_assertion": assertion,
			"profile": map[string]any{},
		}))
	journeyStatus(t, "create EID filing taxpayer draft", created, http.StatusCreated)
	var draft draftResponse
	journeyDecode(t, "create EID filing taxpayer draft", created, &draft)
	revised := journeyCall(t, a, "complete EID filing taxpayer draft", http.MethodPut,
		"/api/v1/parties/drafts/"+draft.Reference, token,
		journeyBody(t, "complete EID filing taxpayer draft", map[string]any{
			"revision": draft.Revision, "profile": profile,
		}))
	journeyStatus(t, "complete EID filing taxpayer draft", revised, http.StatusOK)
	journeyDecode(t, "complete EID filing taxpayer draft", revised, &draft)
	evidencePath := "/api/v1/parties/drafts/" + draft.Reference + "/evidence"
	uploaded := journeyCall(t, a, "attach EID turnover proof", http.MethodPost, evidencePath, token,
		journeyBody(t, "attach EID turnover proof", map[string]any{
			"revision": draft.Revision, "reference": "TURNOVERPROOF",
			"media_type": "application/pdf", "content": []byte("%PDF-1.7\nscan\n%%EOF"),
		}))
	journeyStatus(t, "attach EID turnover proof", uploaded, http.StatusCreated)
	verified := journeyCall(t, a, "verify EID turnover proof", http.MethodPost,
		evidencePath+"/TURNOVERPROOF", testTokenCheckerA,
		journeyBody(t, "verify EID turnover proof", map[string]any{
			"revision": draft.Revision, "version": 1, "action": "verify",
		}))
	journeyStatus(t, "verify EID turnover proof", verified, http.StatusOK)
	submitted := journeyCall(t, a, "submit EID filing taxpayer", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/submit", token,
		journeyBody(t, "submit EID filing taxpayer", map[string]any{"revision": draft.Revision}))
	journeyStatus(t, "submit EID filing taxpayer", submitted, http.StatusOK)
	var pending applicationResponse
	journeyDecode(t, "submit EID filing taxpayer", submitted, &pending)
	approved := journeyCall(t, a, "approve EID filing taxpayer", http.MethodPost,
		"/api/v1/registrations/"+draft.Reference+"/approve", testTokenCheckerA,
		mustApprove(pending.Revision))
	journeyStatus(t, "approve EID filing taxpayer", approved, http.StatusOK)
	var completed applicationResponse
	journeyDecode(t, "approve EID filing taxpayer", approved, &completed)
	if completed.Party == "" || completed.Taxpayer == nil || completed.Taxpayer.TIN == "" ||
		completed.Taxpayer.Status != "active" {
		t.Fatalf("approved EID filing taxpayer = %+v", completed)
	}
	return approvedTaxpayer{
		Application: completed, Reference: draft.Reference,
		Party: completed.Party, TIN: completed.Taxpayer.TIN,
	}
}

// TestFilingJ03DeadlineSecondByLocalDateThroughHTTP proves F1l's legal filing
// day on the production build: in a zone two hours ahead of UTC, 23:59:58
// local on the due date files on that day and two seconds after local midnight
// files on the next day even though the UTC date is still the due date.
func TestFilingJ03DeadlineSecondByLocalDateThroughHTTP(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	claims := eidClaims("000000002", "Grace", "Hopper", "1985-05-05")
	writeEIDAssertion(t, dir, "second", claims)
	a := startAppWithClock(t, newTestDatabase(t, "filingj03deadline").url,
		func(pack *countrypack.Pack) { pack.Timezone = "Etc/GMT-2" }, deliveryStepped,
		map[string]string{"CIVICLEVY_EID_DIR": dir}, newMutableClock(testInstant))
	firstFx := registerAndApproveTaxpayer(t, a, registrationSetup{})
	firstVAT := activateVAT(t, a, firstFx, "", "")
	profile := eidIndividualProfile(claims, map[string]any{
		"contact":        map[string]any{"email": "grace@example.test", "phone": "+19876543"},
		"bank_reference": "BANKU1234567",
		"addresses": []any{map[string]any{
			"use": "physical", "first_line": "2 Other Road", "locality": "Town",
			"region": "NORTH", "postal_code": "12345", "country": "HOME",
		}},
	})
	secondFx := filingRegisterEIDTaxpayer(t, a, testTokenApplicant2, "second", profile)
	secondVAT := activateVAT(t, a, secondFx, testTokenApplicant2, testTokenCheckerA)
	a.dispatchPass(t)

	clk := newFilingClock(t, a)
	clk.toDay("2027-01-05")
	firstObligation := filingOpenObligation(t, a, testTokenApplicant1, firstVAT.Reference)
	secondObligation := filingOpenObligation(t, a, testTokenApplicant2, secondVAT.Reference)
	firstReturn := filingSaveCleanDraft(t, a, testTokenApplicant1, firstObligation.Reference)
	secondReturn := filingSaveCleanDraft(t, a, testTokenApplicant2, secondObligation.Reference)

	clk.atLocal("2027-01-20", "23:59:58")
	first := journeyDecodeResponse[filing.ReturnVersionView](t, "first taxpayer files on due date",
		a.filingSubmitCall(t, "first taxpayer files on due date", http.MethodPost,
			"/api/v1/returns/"+firstReturn.Reference+"/submission", testTokenApplicant1, "{}",
			"deadline-j03-first"), http.StatusCreated)
	if !first.FiledAt.Equal(time.Date(2027, 1, 20, 21, 59, 58, 0, time.UTC)) ||
		first.FiledOn != "2027-01-20" || first.State != filing.ReturnStateSubmitted {
		t.Fatalf("first filing = at %s on %s state %s, want due date",
			first.FiledAt.Format(time.RFC3339), first.FiledOn, first.State)
	}

	clk.atLocal("2027-01-21", "00:00:01")
	second := journeyDecodeResponse[filing.ReturnVersionView](t, "second taxpayer files after local midnight",
		a.filingSubmitCall(t, "second taxpayer files after local midnight", http.MethodPost,
			"/api/v1/returns/"+secondReturn.Reference+"/submission", testTokenApplicant2, "{}",
			"deadline-j03-second"), http.StatusCreated)
	if !second.FiledAt.Equal(time.Date(2027, 1, 20, 22, 0, 1, 0, time.UTC)) ||
		second.FiledOn != "2027-01-21" || second.State != filing.ReturnStateSubmitted {
		t.Fatalf("second filing = at %s on %s state %s, want next local day",
			second.FiledAt.Format(time.RFC3339), second.FiledOn, second.State)
	}
	firstDay, _ := time.Parse(time.DateOnly, first.FiledOn)
	secondDay, _ := time.Parse(time.DateOnly, second.FiledOn)
	if secondDay.Sub(firstDay) != 24*time.Hour {
		t.Fatalf("filing days = %s and %s, want one day apart", first.FiledOn, second.FiledOn)
	}

	secondRead := journeyDecodeResponse[filing.ObligationView](t, "second obligation is filed",
		a.filingSubmitCall(t, "second obligation is filed", http.MethodGet,
			"/api/v1/obligations/"+secondObligation.Reference, testTokenApplicant2, "", ""),
		http.StatusOK)
	if secondRead.State != "filed" || secondRead.FiledReturn != secondReturn.Reference {
		t.Fatalf("second obligation = %+v, want filed", secondRead)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnSubmitted)); got != 2 {
		t.Fatalf("return_submitted events = %d, want 2", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.return_version WHERE state = 'handed_over'`); got != 2 {
		t.Fatalf("handed over versions = %d, want 2", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.assessment`); got != 2 {
		t.Fatalf("assessments = %d, want 2", got)
	}
	if got := readJSONCount(t, a.filingStore,
		`SELECT count(*) FROM filing.outbox WHERE event_type = $1`,
		filing.EventType(filing.ActionReturnAssessed)); got != 2 {
		t.Fatalf("return_assessed events = %d, want 2", got)
	}
	a.finishDelivery(t)
}
