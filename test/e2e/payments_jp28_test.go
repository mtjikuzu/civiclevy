package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/wiring"
)

const (
	jp28OperatorPrincipal = "principal-refund-operator-a"
	jp28Licence           = "OP-JP28-001"
	jp28LicenceEnds       = "2026-12-16"
	jp28LicenceEndedDay   = "2026-12-14"
	jp28BondEnds          = "2027-03-31"
	jp28Bond              = "100000.00"
	jp28Commission        = "0.20"
	jp28CommissionAbove   = "0.30"
	jp28CommissionCap     = "0.25"
	jp28Document          = "TRAVEL-JP28-1"
	jp28Departure         = "2026-12-20"
	jp28InvoiceDay        = "2026-12-10"
	jp28DeskInvoice       = "JP28-DESK-1"
	jp28DeskSpend         = "1440.00"
	jp28DeskVAT           = "240.00"
	jp28FileSpend         = "120.00"
	jp28FileVAT           = "20.00"
	jp28LowSpend          = "80.00"
	jp28Unregistered      = "FIN-JP28-NOBODY"
	jp28DeskKey           = "jp28-desk-claim"
	jp28FileName          = "claims.json"
	jp28FileRows          = 10
	jp28FileAccepted      = 7
	jp28FileRefused       = 3
	jp28SellerPointer     = "/invoices/0/seller_registration"
	jp28SpendPointer      = "/invoices/0/spend"
	jp28PassportPointer   = "/traveller_document"
	jp28InvoicesPointer   = "/invoices"
	jp28CommissionPointer = "/commission"
	jp28LicencePointer    = "/licence_valid_until"
	jp28FilePointer       = "/file"
	jp28ReasonSeller      = "seller_not_registered"
	jp28ReasonSpend       = "spend_below_minimum"
	jp28ReasonPassport    = "passport_required"
	jp28ReasonClaimed     = "invoice_already_claimed"
	jp28ReasonExpired     = "operator_licence_expired"
	jp28ReasonCap         = "commission_above_cap"
	jp28ReasonLoaded      = "batch_already_loaded"
	jp28StepClaim         = "issue tourist claim"
	jp28StepUpload        = "upload claim file"
	jp28StepRegister      = "register refund operator"
	jp28ClaimCountSQL     = `SELECT count(*) FROM payments.tourist_claim`
	jp28InvoiceCountSQL   = `SELECT count(*) FROM payments.tourist_invoice`
	jp28BatchCountSQL     = `SELECT count(*) FROM payments.tourist_claim_batch`
	jp28OperatorCountSQL  = `SELECT count(*) FROM payments.refund_operator`
	jp28EventCountSQL     = `SELECT count(*) FROM payments.outbox WHERE event_type = $1`
	jp28SealedSQL         = `SELECT c.traveller_document_cipher,
		(SELECT COALESCE(string_agg(envelope::text, ''), '') FROM payments.outbox WHERE subject = c.reference),
		(SELECT COALESCE(string_agg(convert_from(body, 'UTF8'), ''), '')
			FROM core.idempotency_record WHERE key = $2)
		FROM payments.tourist_claim c WHERE c.reference = $1`
	jp28ReadAuditSQL = `SELECT count(*) FROM core.audit_record
		WHERE actor = $1 AND action = 'protected_read' AND reason = 'traveller_document_read'`
)

// jp28Journey carries the operator and the first desk claim between steps.
type jp28Journey struct {
	t        *testing.T
	a        *app
	seller   string
	operator paymentsmodule.RefundOperator
	claim    paymentsmodule.TouristClaim
}

// TestJP28IssueTouristClaimsAtADeskAndInBulk follows one licensed operator
// from registration to a desk claim, a claim file and the refusals around both.
// It moves no money, so it has no ledger figure to compare.
func TestJP28IssueTouristClaimsAtADeskAndInBulk(t *testing.T) {
	t.Parallel()
	j := newJP28Journey(t)
	j.registerOperator()
	j.issueDeskClaim()
	j.replayDeskClaim()
	j.officerReadsProtectedDocument()
	j.uploadClaimFile()
	j.replayClaimFile()
	j.refuseInvalidClaims()
	j.refuseClaimedInvoiceAndSealedAmounts()
	j.refuseEndedLicence()
}

func newJP28Journey(t *testing.T) *jp28Journey {
	t.Helper()
	capValue, err := domain.ParseDecimal(jp28CommissionCap, 9)
	if err != nil {
		t.Fatalf("parse commission cap: %v", err)
	}
	a := startPaymentsApp(t, "paymentsjp28", func(pack *countrypack.Pack) {
		pack.Payments.TouristRefunds.MaximumOperatorCommission = capValue
	})
	party := a1sRegisterIndividual(t, a)
	a.dispatchPass(t)
	return &jp28Journey{t: t, a: a, seller: readJSONString(t, a.store,
		`SELECT fin FROM type_registration WHERE reference = $1`, party.vat.reference)}
}

func (j *jp28Journey) count(query string, args ...any) int64 {
	j.t.Helper()
	return readJSONCount(j.t, j.a.services.PaymentsStore, query, args...)
}

func (j *jp28Journey) operatorRequest() paymentsmodule.CreateRefundOperatorRequest {
	return paymentsmodule.CreateRefundOperatorRequest{
		Principal: jp28OperatorPrincipal, LicenceNumber: jp28Licence,
		LicenceValidUntil: jp28LicenceEnds, BondAmount: jp28Bond,
		BondExpiresOn: jp28BondEnds, Commission: jp28Commission,
	}
}

func (j *jp28Journey) claimRequest(seller, number, spend, vat string) paymentsmodule.TouristClaimRequest {
	return paymentsmodule.TouristClaimRequest{
		TravellerDocument: jp28Document, PlannedDeparture: jp28Departure,
		PayoutMode: countrypack.TouristRefundPayoutCard,
		Invoices: []paymentsmodule.TouristInvoice{{
			SellerRegistration: seller, InvoiceNumber: number, InvoiceDay: jp28InvoiceDay,
			Spend: spend, VAT: vat,
		}},
	}
}

func (j *jp28Journey) postClaim(step, token, key string, request paymentsmodule.TouristClaimRequest) httpResult {
	j.t.Helper()
	resp, err := j.a.do(j.t.Context(), http.MethodPost, paymentsmodule.TouristClaimsPath,
		token, journeyBody(j.t, step, request), key)
	if err != nil {
		j.t.Fatalf("%s: %v", step, err)
	}
	return resp
}

// Step 1: PO1 registers OP1. The cap is the pack's, so 30% is refused, and an
// operator whose licence ended yesterday is not registered.
func (j *jp28Journey) registerOperator() {
	j.t.Helper()
	tooHigh := j.operatorRequest()
	tooHigh.Commission = jp28CommissionAbove
	journeyAssertIssue(j.t, "register above the cap", journeyStepRequest(j.t, j.a, "register above the cap",
		http.MethodPost, paymentsmodule.RefundOperatorsPath, cast.PaymentsOfficer.Token, tooHigh),
		jp28CommissionPointer, jp28ReasonCap, "")
	ended := j.operatorRequest()
	ended.LicenceValidUntil = jp28LicenceEndedDay
	journeyConflict(j.t, "register with an ended licence", journeyStepRequest(j.t, j.a,
		"register with an ended licence", http.MethodPost, paymentsmodule.RefundOperatorsPath,
		cast.PaymentsOfficer.Token, ended), jp28LicencePointer, jp28ReasonExpired)
	requireJourneyEqual(j.t, "operators after refusals", j.count(jp28OperatorCountSQL), int64(0))

	j.operator = journeyDecodeResponse[paymentsmodule.RefundOperator](j.t, jp28StepRegister,
		journeyStepRequest(j.t, j.a, jp28StepRegister, http.MethodPost, paymentsmodule.RefundOperatorsPath,
			cast.PaymentsOfficer.Token, j.operatorRequest()), http.StatusCreated)
	if j.operator.Reference == "" || j.operator.Principal != jp28OperatorPrincipal ||
		j.operator.Commission != jp28Commission || j.operator.CommissionCap != jp28CommissionCap ||
		j.operator.LicenceValidUntil != jp28LicenceEnds || j.operator.BondAmount != jp28Bond {
		j.t.Fatalf("registered operator = %+v", j.operator)
	}
	requireJourneyEqual(j.t, "operators after registering", j.count(jp28OperatorCountSQL), int64(1))
}

// Step 2: OP1 issues a claim for one invoice of a VAT registered seller. The
// code is shown once and one tourist_claim_issued event is published.
func (j *jp28Journey) issueDeskClaim() {
	j.t.Helper()
	resp := j.postClaim(jp28StepClaim, cast.RefundOperator.Token, jp28DeskKey,
		j.claimRequest(j.seller, jp28DeskInvoice, jp28DeskSpend, jp28DeskVAT))
	j.claim = journeyDecodeResponse[paymentsmodule.TouristClaim](j.t, jp28StepClaim, resp, http.StatusCreated)
	if j.claim.Reference == "" || j.claim.State != paymentsmodule.TouristClaimStateIssued ||
		j.claim.VerificationCode == "" || j.claim.TravellerDocument != "" ||
		len(j.claim.Invoices) != 1 || j.claim.Invoices[0].Spend != jp28DeskSpend ||
		j.claim.Invoices[0].VAT != jp28DeskVAT {
		j.t.Fatalf("issued claim = %+v", j.claim)
	}
	wantLocation := paymentsmodule.TouristClaimsPath + "/" + j.claim.Reference
	requireJourneyEqual(j.t, "claim location", resp.Header.Get("Location"), wantLocation)
	paymentFamilyDrain(j.t, j.a)
	requireJourneyEqual(j.t, "claims issued", j.count(jp28ClaimCountSQL), int64(1))
	requireJourneyEqual(j.t, "claim issued events",
		j.count(jp28EventCountSQL, paymentsmodule.TouristClaimIssuedType), int64(1))
	requireJourneyEqual(j.t, "claim event subject", j.count(
		`SELECT count(*) FROM payments.outbox WHERE event_type = $1 AND subject = $2`,
		paymentsmodule.TouristClaimIssuedType, j.claim.Reference), int64(1))
}

// The same idempotency key answers the same claim and shows no code again.
func (j *jp28Journey) replayDeskClaim() {
	j.t.Helper()
	resp := j.postClaim("replay tourist claim", cast.RefundOperator.Token, jp28DeskKey,
		j.claimRequest(j.seller, jp28DeskInvoice, jp28DeskSpend, jp28DeskVAT))
	replayed := journeyDecodeResponse[paymentsmodule.TouristClaim](j.t, "replay tourist claim",
		resp, http.StatusCreated)
	requireJourneyEqual(j.t, "replayed claim", replayed.Reference, j.claim.Reference)
	if replayed.VerificationCode != "" || strings.Contains(string(resp.Body), "verification_code") {
		j.t.Fatalf("replayed claim shows the code again: %s", resp.Body)
	}
	requireJourneyEqual(j.t, "claims after replay", j.count(jp28ClaimCountSQL), int64(1))
	requireJourneyEqual(j.t, "invoices after replay", j.count(jp28InvoiceCountSQL), int64(1))
	requireJourneyEqual(j.t, "events after replay",
		j.count(jp28EventCountSQL, paymentsmodule.TouristClaimIssuedType), int64(1))
}

// An officer reads the document through the audited protected read only. It
// is sealed in the claim row and absent from the event and the replay record.
func (j *jp28Journey) officerReadsProtectedDocument() {
	j.t.Helper()
	path := paymentsmodule.TouristClaimsPath + "/" + j.claim.Reference
	resp := journeyCall(j.t, j.a, "officer reads claim", http.MethodGet, path, cast.RefundOfficer.Token, "")
	read := journeyDecodeResponse[paymentsmodule.TouristClaim](j.t, "officer reads claim", resp, http.StatusOK)
	if read.Reference != j.claim.Reference || read.State != paymentsmodule.TouristClaimStateIssued ||
		read.TravellerDocument != jp28Document || strings.Contains(string(resp.Body), "verification_code") ||
		len(read.Invoices) != 1 || read.Invoices[0] != j.claim.Invoices[0] {
		j.t.Fatalf("officer read = %+v", read)
	}
	requireJourneyEqual(j.t, "protected reads", j.count(jp28ReadAuditSQL,
		"principal-"+cast.RefundOfficer.Token), int64(1))
	var cipher []byte
	var events, replay string
	err := j.a.services.PaymentsStore.QueryRow(j.t.Context(), jp28SealedSQL,
		j.claim.Reference, jp28DeskKey).Scan(&cipher, &events, &replay)
	if err != nil {
		j.t.Fatalf("read sealed claim: %v", err)
	}
	if len(cipher) == 0 || bytes.Contains(cipher, []byte(jp28Document)) ||
		strings.Contains(events, jp28Document) || strings.Contains(replay, jp28Document) ||
		strings.Contains(events, j.claim.VerificationCode) || strings.Contains(replay, j.claim.VerificationCode) {
		j.t.Fatal("travel document or code stored in the clear")
	}
}

type jp28Row struct {
	TravellerDocument string                          `json:"traveller_document"`
	PlannedDeparture  string                          `json:"planned_departure"`
	PayoutMode        string                          `json:"payout_mode"`
	Invoices          []paymentsmodule.TouristInvoice `json:"invoices"`
}

// fileRows builds the ten rows of the operator's file. Rows 3, 6 and 9 are bad.
func (j *jp28Journey) fileRows() []jp28Row {
	rows := make([]jp28Row, 0, jp28FileRows)
	for i := 1; i <= jp28FileRows; i++ {
		request := j.claimRequest(j.seller, fmt.Sprintf("JP28-FILE-%d", i), jp28FileSpend, jp28FileVAT)
		rows = append(rows, jp28Row{
			TravellerDocument: fmt.Sprintf("TRAVEL-JP28-F%d", i), PlannedDeparture: request.PlannedDeparture,
			PayoutMode: request.PayoutMode, Invoices: request.Invoices,
		})
	}
	rows[2].Invoices[0].SellerRegistration = jp28Unregistered
	rows[5].Invoices[0].Spend = jp28LowSpend
	rows[8].TravellerDocument = ""
	return rows
}

func (j *jp28Journey) fileContent() []byte {
	j.t.Helper()
	content, err := json.Marshal(j.fileRows())
	if err != nil {
		j.t.Fatalf("encode claim file: %v", err)
	}
	return content
}

func (j *jp28Journey) upload(token string, content []byte) httpResult {
	j.t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", jp28FileName)
	if err != nil {
		j.t.Fatalf("create claim file part: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		j.t.Fatalf("write claim file: %v", err)
	}
	if err := writer.Close(); err != nil {
		j.t.Fatalf("close claim upload: %v", err)
	}
	req, err := http.NewRequestWithContext(j.t.Context(), http.MethodPost,
		j.a.baseURL+paymentsmodule.TouristClaimBatchesPath, &body)
	if err != nil {
		j.t.Fatalf("build claim upload: %v", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	resp, err := j.a.client.Do(req)
	if err != nil {
		j.t.Fatalf("%s: %v", jp28StepUpload, err)
	}
	data, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil || closeErr != nil {
		j.t.Fatalf("read claim upload answer: %v / %v", readErr, closeErr)
	}
	return httpResult{Status: resp.StatusCode, Header: resp.Header.Clone(), Body: data}
}

func (j *jp28Journey) runBulkJob() {
	j.t.Helper()
	job := paymentsmodule.BulkTouristClaims{
		Store: j.a.services.PaymentsStore, Pack: j.a.pack, Clock: j.a.clock,
		Registry: wiring.NewRegistryFacts(j.a.services.Registration),
	}
	if err := job.RunDaily(j.t.Context(), "jp28"); err != nil {
		j.t.Fatalf("run bulk tourist claims: %v", err)
	}
}

// Step 3: a file of ten rows, three of them bad, answers 202 with a status
// link. When the job finishes seven claims exist and the three bad rows are
// named with their field reasons.
func (j *jp28Journey) uploadClaimFile() {
	j.t.Helper()
	resp := j.upload(cast.RefundOperator.Token, j.fileContent())
	queued := journeyDecodeResponse[paymentsmodule.TouristClaimBatch](j.t, jp28StepUpload,
		resp, http.StatusAccepted)
	if queued.Reference == "" || queued.StatusLink != paymentsmodule.TouristClaimBatchesPath+"/"+queued.Reference ||
		resp.Header.Get("Location") != queued.StatusLink || queued.TotalRows != jp28FileRows ||
		queued.State != paymentsmodule.TouristClaimBatchStateQueued {
		j.t.Fatalf("queued batch = %+v, location %q", queued, resp.Header.Get("Location"))
	}
	j.runBulkJob()
	done := journeyDecodeResponse[paymentsmodule.TouristClaimBatch](j.t, "read claim file status",
		journeyCall(j.t, j.a, "read claim file status", http.MethodGet, queued.StatusLink,
			cast.RefundOperator.Token, ""), http.StatusOK)
	if done.State != paymentsmodule.TouristClaimBatchStateComplete || done.ProcessedRows != jp28FileRows ||
		done.AcceptedRows != jp28FileAccepted || done.RefusedRows != jp28FileRefused {
		j.t.Fatalf("finished batch = %+v", done)
	}
	j.requireFileRows(done)
	requireJourneyEqual(j.t, "claims after the file", j.count(jp28ClaimCountSQL), int64(1+jp28FileAccepted))
	requireJourneyEqual(j.t, "invoices after the file", j.count(jp28InvoiceCountSQL), int64(1+jp28FileAccepted))
	requireJourneyEqual(j.t, "claim events after the file",
		j.count(jp28EventCountSQL, paymentsmodule.TouristClaimIssuedType), int64(1+jp28FileAccepted))
}

func (j *jp28Journey) requireFileRows(batch paymentsmodule.TouristClaimBatch) {
	j.t.Helper()
	refused := map[int][2]string{
		3: {jp28SellerPointer, jp28ReasonSeller},
		6: {jp28SpendPointer, jp28ReasonSpend},
		9: {jp28PassportPointer, jp28ReasonPassport},
	}
	requireJourneyEqual(j.t, "row results", len(batch.Rows), jp28FileRows)
	for _, row := range batch.Rows {
		want, bad := refused[row.Row]
		if !bad {
			if row.Outcome != paymentsmodule.TouristClaimBatchRowAccepted || row.ClaimReference == "" ||
				len(row.Issues) != 0 {
				j.t.Fatalf("row %d = %+v, want an accepted claim", row.Row, row)
			}
			continue
		}
		if row.Outcome != paymentsmodule.TouristClaimBatchRowRefused || row.ClaimReference != "" ||
			len(row.Issues) != 1 || row.Issues[0].Pointer != want[0] || row.Issues[0].Reason != want[1] {
			j.t.Fatalf("row %d = %+v, want refused %v", row.Row, row, want)
		}
	}
}

// The same file again is refused and nothing new exists.
func (j *jp28Journey) replayClaimFile() {
	j.t.Helper()
	before := j.count(jp28BatchCountSQL)
	journeyConflict(j.t, "upload the same file again", j.upload(cast.RefundOperator.Token, j.fileContent()),
		jp28FilePointer, jp28ReasonLoaded)
	requireJourneyEqual(j.t, "batches after the same file", j.count(jp28BatchCountSQL), before)
	j.runBulkJob()
	requireJourneyEqual(j.t, "claims after the same file", j.count(jp28ClaimCountSQL), int64(1+jp28FileAccepted))
}

// Three single-claim refusals, each with its status, reason and pointer.
func (j *jp28Journey) refuseInvalidClaims() {
	j.t.Helper()
	token := cast.RefundOperator.Token
	cases := []struct {
		step    string
		request paymentsmodule.TouristClaimRequest
		pointer string
		reason  string
	}{
		{"seller without a VAT registration",
			j.claimRequest(jp28Unregistered, "JP28-REFUSED-1", jp28DeskSpend, jp28DeskVAT),
			jp28SellerPointer, jp28ReasonSeller},
		{"spend below the minimum",
			j.claimRequest(j.seller, "JP28-REFUSED-2", jp28LowSpend, jp28FileVAT),
			jp28SpendPointer, jp28ReasonSpend},
		{"no travel document",
			func() paymentsmodule.TouristClaimRequest {
				request := j.claimRequest(j.seller, "JP28-REFUSED-3", jp28DeskSpend, jp28DeskVAT)
				request.TravellerDocument = ""
				return request
			}(), jp28PassportPointer, jp28ReasonPassport},
	}
	for _, c := range cases {
		journeyAssertIssue(j.t, c.step, j.postClaim(c.step, token, "", c.request), c.pointer, c.reason, "")
	}
	requireJourneyEqual(j.t, "claims after the refusals", j.count(jp28ClaimCountSQL), int64(1+jp28FileAccepted))
}

// An invoice already in another issuer's claim is refused, and the issued
// invoice amounts cannot be changed by a direct update or delete.
func (j *jp28Journey) refuseClaimedInvoiceAndSealedAmounts() {
	j.t.Helper()
	other := j.postClaim("claim an invoice already claimed", cast.RefundOfficer.Token, "",
		j.claimRequest(j.seller, jp28DeskInvoice, jp28DeskSpend, jp28DeskVAT))
	journeyConflict(j.t, "claim an invoice already claimed", other, jp28InvoicesPointer, jp28ReasonClaimed)
	requireJourneyEqual(j.t, "claims after the claimed invoice", j.count(jp28ClaimCountSQL),
		int64(1+jp28FileAccepted))

	// Guard check: the runtime holds no update or delete right on an issued
	// invoice, and the table's own trigger refuses even its owner.
	for _, statement := range []string{
		`UPDATE payments.tourist_invoice SET spend_minor = 1`,
		`DELETE FROM payments.tourist_invoice`,
	} {
		_, err := j.a.services.PaymentsStore.Exec(j.t.Context(), statement)
		requireJP28PgError(j.t, statement, err, "42501")
	}
	conn, err := pgx.Connect(j.t.Context(), j.a.dbURL)
	if err != nil {
		j.t.Fatalf("guard check connect: %v", err)
	}
	defer func() { _ = conn.Close(j.t.Context()) }()
	_, err = conn.Exec(j.t.Context(),
		`UPDATE payments.tourist_invoice SET spend_minor = 1 WHERE claim = $1`, j.claim.Reference)
	requireJP28PgError(j.t, "owner update of an issued invoice", err, "P0001")
	var spend int64
	if err := conn.QueryRow(j.t.Context(),
		`SELECT spend_minor FROM payments.tourist_invoice WHERE claim = $1`, j.claim.Reference).
		Scan(&spend); err != nil || spend != 144000 {
		j.t.Fatalf("issued invoice spend = %d, %v; want unchanged 144000", spend, err)
	}
}

func requireJP28PgError(t *testing.T, step string, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("%s error = %v, want SQLSTATE %s", step, err, code)
	}
}

// Once the licence has ended a day ago, OP1 can issue no claim and load no file.
func (j *jp28Journey) refuseEndedLicence() {
	j.t.Helper()
	j.a.clock.Set(time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC))
	claims := j.count(jp28ClaimCountSQL)
	batches := j.count(jp28BatchCountSQL)
	resp := j.postClaim("issue with an ended licence", cast.RefundOperator.Token, "",
		j.claimRequest(j.seller, "JP28-LATE-1", jp28DeskSpend, jp28DeskVAT))
	journeyConflict(j.t, "issue with an ended licence", resp, jp28LicencePointer, jp28ReasonExpired)
	late := j.fileRows()[:1]
	late[0].Invoices[0].InvoiceNumber = "JP28-LATE-FILE"
	content, err := json.Marshal(late)
	if err != nil {
		j.t.Fatalf("encode late claim file: %v", err)
	}
	journeyConflict(j.t, "upload with an ended licence", j.upload(cast.RefundOperator.Token, content),
		jp28LicencePointer, jp28ReasonExpired)
	requireJourneyEqual(j.t, "claims after the ended licence", j.count(jp28ClaimCountSQL), claims)
	requireJourneyEqual(j.t, "batches after the ended licence", j.count(jp28BatchCountSQL), batches)
}
