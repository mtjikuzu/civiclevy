package accounting

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/credential"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func statementIssueCall(t *testing.T, h http.Handler, actor auth.Principal,
	method, path, body, accept string,
) *httptest.ResponseRecorder {
	t.Helper()
	ctx := auth.WithPrincipal(api.WithRequestID(t.Context(), path), actor)
	var reader io.Reader = http.NoBody
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequestWithContext(ctx, method, path, reader)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeStatementIssue(t *testing.T, rec *httptest.ResponseRecorder) StatementIssue {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("statement issue = %d %s", rec.Code, rec.Body)
	}
	var issue StatementIssue
	if err := json.Unmarshal(rec.Body.Bytes(), &issue); err != nil {
		t.Fatalf("decode statement issue: %v (%s)", err, rec.Body)
	}
	return issue
}

func TestStatementIssueFixesDocumentAndDeliversOnPost(t *testing.T) {
	t.Parallel()
	f, second := consolidatedStatementFixture(t)
	ctx := t.Context()
	actor := auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}
	h := NewStatementIssueHandler(f.store, f.pack, f.clock, statementLookup(), projectedOffice, statementSigner(t, f))
	const body = `{"taxpayer_reference":"tp-1","from":"2026-01-01","to":"2026-12-31","channel":"post"}`
	issue := decodeStatementIssue(t, statementIssueCall(t, h, actor, http.MethodPost, StatementIssuesPath, body, ""))

	if issue.IssueReference == "" || issue.StatementType != statementConsolidated ||
		issue.TaxpayerReference != "tp-1" || issue.From != "2026-01-01" || issue.To != "2026-12-31" ||
		issue.Channel != "post" || issue.OpeningBalance != "0.00" || issue.ClosingBalance != "24.68" ||
		!issue.Cutoff.Equal(f.clock.Now().UTC().Truncate(time.Microsecond)) {
		t.Fatalf("issued statement = %+v", issue)
	}
	assertStatementProof(t, f, second, issue)
	assertPublicStatementRead(t, f, h, issue)
	if !bytes.HasPrefix(issue.Document, []byte("%PDF-1.7")) {
		t.Fatalf("document is not a PDF: %q", issue.Document[:min(len(issue.Document), 16)])
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(issue.Document))
	if issue.DocumentSHA256 != digest {
		t.Fatalf("document hash = %s, want %s", issue.DocumentSHA256, digest)
	}
	var storedDigest, storedChannel, storedSubject string
	var storedDocument []byte
	err := f.store.QueryRow(ctx, `SELECT document_sha256,channel,subject,document
		FROM statement_issue WHERE issue_reference=$1`, issue.IssueReference).
		Scan(&storedDigest, &storedChannel, &storedSubject, &storedDocument)
	if err != nil || storedDigest != digest || storedChannel != "post" || storedSubject != "tp-1" ||
		!bytes.Equal(storedDocument, issue.Document) {
		t.Fatalf("stored issue = %s/%s/%s/%d, err=%v", storedDigest, storedChannel, storedSubject, len(storedDocument), err)
	}
	if count := statementEventCount(t, f, issue); count != 1 {
		t.Fatalf("statement_issued events = %d, want 1", count)
	}
	marker := domain.VersionOne(SchemaStatementIssued)
	if (StatementIssued{PayloadSchema: marker}).Schema() != marker {
		t.Fatal("statement issued schema marker differs")
	}

	// A payment recorded after the fixed cutoff must not change the issued bytes.
	if _, err := f.store.Exec(ctx, acctest.InsertCredit, 8, f.account.ID); err != nil {
		t.Fatal(err)
	}
	later := f.payment()
	later.BusinessReference = "cleared-later"
	later.EffectiveOn = "2026-03-01"
	later.Parts = []postingPart{{Amount: f.amount, BankAccount: "cash", TaxType: "vat",
		Credit: postingTarget{AccountID: f.account.ID, CreditID: 8}}}
	f.clock = clock.NewFixedClock(time.Date(2026, 7, 2, 0, 0, 0, 0, time.UTC))
	if _, err := f.post(ctx, later); err != nil {
		t.Fatal(err)
	}
	refetched := decodeStatementIssue(t, statementIssueCall(t, h, actor, http.MethodGet,
		StatementIssuesPath+"/"+issue.IssueReference, "", ""))
	if refetched.Credential != issue.Credential || !bytes.Equal(refetched.Document, issue.Document) || refetched.DocumentSHA256 != issue.DocumentSHA256 {
		t.Fatalf("refetched issue changed: digest %s -> %s", issue.DocumentSHA256, refetched.DocumentSHA256)
	}
	pdf := statementIssueCall(t, h, actor, http.MethodGet,
		StatementIssuesPath+"/"+issue.IssueReference, "", "application/pdf")
	if pdf.Code != http.StatusOK || pdf.Header().Get("Content-Type") != "application/pdf" ||
		pdf.Header().Get("Content-Disposition") != `attachment; filename="statement-`+issue.IssueReference+`.pdf"` ||
		!bytes.Equal(pdf.Body.Bytes(), issue.Document) {
		t.Fatalf("issue PDF = %d %v", pdf.Code, pdf.Header())
	}
}

func statementEventCount(t *testing.T, f postingFixture, issue StatementIssue) int {
	t.Helper()
	var count int
	err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM outbox
		WHERE event_type=$1 AND data->>'issue_reference'=$2 AND data->>'document_sha256'=$3`,
		StatementIssuedType, issue.IssueReference, issue.DocumentSHA256).Scan(&count)
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func TestStatementIssueServiceCallerAndValidation(t *testing.T) {
	t.Parallel()
	f, _ := consolidatedStatementFixture(t)
	h := NewStatementIssueHandler(f.store, f.pack, f.clock, statementLookup(), projectedOffice, statementSigner(t, f))
	owner := auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}
	service := auth.Principal{ID: "service", Roles: []auth.Role{auth.RoleService}, Office: "A", Offices: []auth.Office{"A"}}

	body := `{"registration_reference":"reg-1","from":"2026-01-01","to":"2026-12-31","channel":"portal"}`
	issued := decodeStatementIssue(t, statementIssueCall(t, h, service, http.MethodPost, StatementIssuesPath, body, ""))
	if issued.StatementType != statementInterim || issued.TaxpayerReference != "tp-1" ||
		issued.RegistrationReference != "reg-1" || issued.TaxType != "vat" || issued.ClosingBalance != "0.00" {
		t.Fatalf("service issued statement = %+v", issued)
	}

	assertStatementIssueProblem(t, h, owner, `{"taxpayer_reference":"tp-1","from":"2026-01-01","to":"2026-12-31","channel":"fax"}`,
		"/channel", "channel_unknown")
	assertStatementIssueProblem(t, h, owner, `{"from":"2026-01-01","to":"2026-12-31","channel":"post"}`,
		"/taxpayer_reference", "subject_required")
	assertStatementIssueProblem(t, h, owner, `{"taxpayer_reference":"tp-1","from":"2026-12-31","to":"2026-01-01","channel":"post"}`,
		"/from", "range_invalid")
	assertStatementIssueProblem(t, h, owner, `{"taxpayer_reference":"tp-1","from":"2026-01-01","to":"2026-12-31","channel":"post","recorded_before":"2026-07-02T00:00:00Z"}`,
		"/recorded_before", "cutoff_in_future")
	assertStatementIssueProblem(t, h, owner, `{"taxpayer_reference":"tp-1","statement_type":"interim","tax_type":"vat","from":"2026-01-01","to":"2026-12-31","channel":"post"}`,
		"/account_reference", string(domain.CodeInvalid))
	assertStatementIssueProblem(t, h, owner, `{"taxpayer_reference":"tp-1","statement_type":"monthly","from":"2026-01-01","to":"2026-12-31","channel":"post"}`,
		"/statement_type", string(domain.CodeInvalid))

	other := owner
	other.ID = "other"
	if rec := statementIssueCall(t, h, other, http.MethodGet, StatementIssuesPath+"/"+issued.IssueReference, "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("other applicant read = %d", rec.Code)
	}
	if rec := statementIssueCall(t, h, auth.Principal{ID: "maker", Roles: []auth.Role{auth.RoleMaker}}, http.MethodGet,
		StatementIssuesPath+"/"+issued.IssueReference, "", ""); rec.Code != http.StatusForbidden {
		t.Fatalf("maker read = %d", rec.Code)
	}
	if rec := statementIssueCall(t, h, owner, http.MethodGet, StatementIssuesPath+"/unknown", "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown issue read = %d", rec.Code)
	}
	if rec := statementIssueCall(t, h, owner, http.MethodGet, StatementIssuesPath, "", ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("collection GET = %d", rec.Code)
	}
	if rec := statementIssueCall(t, h, owner, http.MethodPost, StatementIssuesPath+"/"+issued.IssueReference, body, ""); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("item POST = %d", rec.Code)
	}
	unavailable := NewStatementIssueHandler(nil, f.pack, f.clock, nil, projectedOffice, statementSigner(t, f))
	if rec := statementIssueCall(t, unavailable, owner, http.MethodPost, StatementIssuesPath, body, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable POST = %d", rec.Code)
	}
	if rec := statementIssueCall(t, unavailable, owner, http.MethodGet, StatementIssuesPath+"/"+issued.IssueReference, "", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unavailable GET = %d", rec.Code)
	}
}

func assertStatementIssueProblem(t *testing.T, h http.Handler, actor auth.Principal, body, pointer, reason string) {
	t.Helper()
	rec := statementIssueCall(t, h, actor, http.MethodPost, StatementIssuesPath, body, "")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("problem for %s = %d %s", body, rec.Code, rec.Body)
	}
	var problem api.Problem
	if err := json.Unmarshal(rec.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	requireStatementIssue(t, problem, pointer, reason)
}

func TestStatementIssueInterimOwnerOfficerAndRequestBranches(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	f.clock = clock.NewFixedClock(time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC))
	h := NewStatementIssueHandler(f.store, f.pack, f.clock, statementLookup(), projectedOffice, statementSigner(t, f))
	owner := auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}
	service := auth.Principal{ID: "service", Roles: []auth.Role{auth.RoleService}, Office: "A", Offices: []auth.Office{"A"}}
	byAccount := assertStatementInterimIssuance(t, f, h, owner, service)
	assertStatementRequestBranches(t, f, h, owner, service, byAccount.IssueReference)
	assertStatementOfficerAndUnavailableBranches(t, f, h, owner, byAccount.IssueReference)
}

func assertStatementInterimIssuance(t *testing.T, f postingFixture,
	h http.Handler, owner, service auth.Principal,
) StatementIssue {
	t.Helper()
	byTaxType := decodeStatementIssue(t, statementIssueCall(t, h, owner, http.MethodPost, StatementIssuesPath,
		`{"taxpayer_reference":"tp-1","tax_type":"vat","from":"2026-01-01","to":"2026-12-31","channel":"email"}`, ""))
	if byTaxType.StatementType != statementInterim || byTaxType.TaxType != "vat" ||
		byTaxType.RegistrationReference != "reg-1" || byTaxType.ClosingBalance != "0.00" {
		t.Fatalf("interim by tax type = %+v", byTaxType)
	}
	byAccount := decodeStatementIssue(t, statementIssueCall(t, h, owner, http.MethodPost, StatementIssuesPath,
		`{"taxpayer_reference":"tp-1","statement_type":"interim","account_reference":"`+f.account.Reference+
			`","as_of":"2026-02-01","cutoff":"2026-06-30T00:00:00Z","from":"2026-01-01","to":"2026-12-31","channel":"portal"}`, ""))
	if byAccount.AsOf != "2026-02-01" || !byAccount.Cutoff.Equal(time.Date(2026, 6, 30, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("interim by account = %+v", byAccount)
	}
	if rec := statementIssueCall(t, h, service, http.MethodGet, StatementIssuesPath+"/"+byAccount.IssueReference, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("service read = %d %s", rec.Code, rec.Body)
	}
	return byAccount
}

func assertStatementRequestBranches(t *testing.T, f postingFixture,
	h http.Handler, owner, service auth.Principal, issueReference string,
) {
	t.Helper()
	path := StatementIssuesPath + "/" + issueReference
	cases := []struct {
		name            string
		actor           auth.Principal
		method, target  string
		body, accept    string
		want            int
		wantContentType string
	}{
		{"unauthenticated POST", auth.Principal{}, http.MethodPost, StatementIssuesPath,
			`{"taxpayer_reference":"tp-1","from":"2026-01-01","to":"2026-12-31","channel":"post"}`, "", http.StatusUnauthorized, ""},
		{"unauthenticated GET", auth.Principal{}, http.MethodGet, path, "", "", http.StatusUnauthorized, ""},
		{"malformed POST", owner, http.MethodPost, StatementIssuesPath, `{`, "", http.StatusBadRequest, ""},
		{"q=0 GET", owner, http.MethodGet, path, "", "application/pdf;q=0", http.StatusOK, "application/json"},
	}
	for _, tc := range cases {
		rec := statementIssueCall(t, h, tc.actor, tc.method, tc.target, tc.body, tc.accept)
		if rec.Code != tc.want || (tc.wantContentType != "" && rec.Header().Get("Content-Type") != tc.wantContentType) {
			t.Fatalf("%s = %d %q %s", tc.name, rec.Code, rec.Header().Get("Content-Type"), rec.Body)
		}
	}
	if _, err := f.store.Exec(t.Context(), `INSERT INTO registration_view VALUES ('reg-view','vat','tp-1','A','active','active',1)`); err != nil {
		t.Fatal(err)
	}
	for _, registration := range []string{"reg-view", "missing"} {
		body := `{"registration_reference":"` + registration + `","from":"2026-01-01","to":"2026-12-31","channel":"post"}`
		if rec := statementIssueCall(t, h, service, http.MethodPost, StatementIssuesPath, body, ""); rec.Code != http.StatusNotFound {
			t.Fatalf("registration %s = %d %s", registration, rec.Code, rec.Body)
		}
	}
}

func assertStatementOfficerAndUnavailableBranches(t *testing.T, f postingFixture,
	h http.Handler, owner auth.Principal, issueReference string,
) {
	t.Helper()
	ctx := t.Context()
	if _, err := f.store.Exec(ctx, `INSERT INTO registration_view VALUES ('reg-1','vat','tp-1','A','active','active',1)`); err != nil {
		t.Fatal(err)
	}
	issued := decodeStatementIssue(t, statementIssueCall(t, h, accountOfficer(), http.MethodPost, StatementIssuesPath,
		`{"taxpayer_reference":"tp-1","statement_type":"interim","account_reference":"`+f.account.Reference+
			`","from":"2026-01-01","to":"2026-12-31","channel":"post"}`, ""))
	if issued.IssueReference == "" {
		t.Fatal("officer interim issue missing reference")
	}
	if count := countAuditReads(t, f, f.account.Reference); count != 1 {
		t.Fatalf("officer interim protected reads = %d", count)
	}
	path := StatementIssuesPath + "/" + issueReference
	noLookup := NewStatementIssueHandler(f.store, f.pack, f.clock, nil, projectedOffice, statementSigner(t, f))
	unavailable := NewStatementIssueHandler(nil, f.pack, f.clock, nil, projectedOffice, statementSigner(t, f))
	for _, tc := range []struct {
		name           string
		handler        http.Handler
		method, target string
		body           string
	}{
		{"nil lookup POST", noLookup, http.MethodPost, StatementIssuesPath,
			`{"taxpayer_reference":"tp-1","from":"2026-01-01","to":"2026-12-31","channel":"post"}`},
		{"nil lookup GET", noLookup, http.MethodGet, path, ""},
		{"nil store POST", unavailable, http.MethodPost, StatementIssuesPath, `{}`},
		{"nil store GET", unavailable, http.MethodGet, path, ""},
	} {
		if rec := statementIssueCall(t, tc.handler, owner, tc.method, tc.target, tc.body, ""); rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s = %d", tc.name, rec.Code)
		}
	}
	f.pack.FractionalDigits = -1
	if rec := statementIssueCall(t, h, owner, http.MethodGet, path, "", ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("bad pack scale read = %d", rec.Code)
	}
}

func countAuditReads(t *testing.T, f postingFixture, account string) int {
	t.Helper()
	var reads int
	err := f.store.QueryRow(t.Context(), `SELECT count(*) FROM core.audit_record WHERE target_kind='account'
		AND target=$1 AND actor='staff' AND office='A' AND action=$2 AND reason=$3`,
		account, audit.ActionProtectedRead, readAccount).Scan(&reads)
	if err != nil {
		t.Fatal(err)
	}
	return reads
}

func TestStatementIssueOfficerReadAuditsAndScope(t *testing.T) {
	t.Parallel()
	f, second := consolidatedStatementFixture(t)
	ctx := t.Context()
	owner := auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}
	h := NewStatementIssueHandler(f.store, f.pack, f.clock, statementLookup(), projectedOffice, statementSigner(t, f))
	issued := decodeStatementIssue(t, statementIssueCall(t, h, owner, http.MethodPost, StatementIssuesPath,
		`{"taxpayer_reference":"tp-1","from":"2026-01-01","to":"2026-12-31","channel":"email"}`, ""))
	if _, err := f.store.Exec(ctx, `INSERT INTO registration_view VALUES
		('reg-1','vat','tp-1','A','active','active',1),
		('reg-2','vat','tp-1','A','active','active',1)`); err != nil {
		t.Fatal(err)
	}
	officer := accountOfficer()
	if rec := statementIssueCall(t, h, officer, http.MethodGet, StatementIssuesPath+"/"+issued.IssueReference, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("officer read = %d %s", rec.Code, rec.Body)
	}
	var reads int
	err := f.store.QueryRow(ctx, `SELECT count(*) FROM core.audit_record WHERE target_kind='account'
		AND target IN ($1,$2) AND actor='staff' AND office='A' AND action=$3 AND reason=$4`,
		f.account.Reference, second.Reference, audit.ActionProtectedRead, readAccount).Scan(&reads)
	if err != nil || reads != 2 {
		t.Fatalf("protected reads = %d, err = %v", reads, err)
	}
	if _, err := f.store.Exec(ctx, "UPDATE registration_view SET office='C' WHERE registration_reference='reg-2'"); err != nil {
		t.Fatal(err)
	}
	if rec := statementIssueCall(t, h, officer, http.MethodGet, StatementIssuesPath+"/"+issued.IssueReference, "", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("out-of-office read = %d", rec.Code)
	}
}

func statementSigner(t *testing.T, f postingFixture) *credential.Signer {
	t.Helper()
	signer, err := credential.NewSigner(f.pack)
	if err != nil {
		t.Fatal(err)
	}
	return signer
}

func assertStatementProof(t *testing.T, f postingFixture, second TaxpayerAccount, issue StatementIssue) {
	t.Helper()
	signer := statementSigner(t, f)
	claims, ok := signer.VerifyStatement(issue.Credential)
	if !ok || claims.TaxpayerReference != issue.TaxpayerReference || len(claims.ClosingBalances) != 2 ||
		claims.ClosingBalances[f.account.Reference] != "0.00" || claims.ClosingBalances[second.Reference] != "24.68" {
		t.Fatalf("signed balances = %+v, valid = %v", claims, ok)
	}
	if !verifyStatement(signer, issue, nil).Valid {
		t.Fatal("original issue did not verify")
	}
	corrupt := issue
	corrupt.Document = bytes.Clone(issue.Document)
	corrupt.Document[0] ^= 1
	if verifyStatement(signer, corrupt, nil) != (StatementVerification{}) {
		t.Fatal("accepted corrupt stored PDF")
	}
	corrupt.DocumentSHA256 = fmt.Sprintf("%x", sha256.Sum256(corrupt.Document))
	if verifyStatement(signer, corrupt, nil).Valid {
		t.Fatal("accepted replaced document and digest")
	}
	issue.Credential += "x"
	if verifyStatement(signer, issue, nil).Valid {
		t.Fatal("accepted modified proof")
	}
}

func TestStatementVerificationRefusals(t *testing.T) {
	t.Parallel()
	f := newPostingFixture(t)
	actor := auth.Principal{ID: accountOwner, Roles: []auth.Role{auth.RoleApplicant}}
	h := NewStatementIssueHandler(f.store, f.pack, f.clock, statementLookup(), projectedOffice, nil)
	create := func() *httptest.ResponseRecorder {
		return statementIssueCall(t, h, actor, http.MethodPost, StatementIssuesPath,
			`{"taxpayer_reference":"tp-1","tax_type":"vat","from":"2026-01-01","to":"2026-12-31","channel":"portal"}`, "")
	}
	if got := create(); got.Code != http.StatusServiceUnavailable {
		t.Fatalf("missing signer = %d %s", got.Code, got.Body)
	}
	f.pack.Accounting.Statements.CredentialType = ""
	issue := decodeStatementIssue(t, create())
	if issue.Credential != "" || bytes.Contains(issue.Document, []byte("/QR Do")) {
		t.Fatal("unsigned issue has a proof or QR")
	}
	path := StatementIssuesPath + "/" + issue.IssueReference + "/verification"
	f.pack.PublicLookup.PerClientPerMinute = 2
	get := func(target string) *httptest.ResponseRecorder {
		return statementIssueCall(t, h, auth.Principal{}, http.MethodGet, target, "", "")
	}
	got := get(path)
	var problem api.Problem
	if got.Code != http.StatusConflict || json.Unmarshal(got.Body.Bytes(), &problem) != nil {
		t.Fatalf("unsigned issue = %d %s", got.Code, got.Body)
	}
	requireStatementIssue(t, problem, "/issue", "credential_not_issued")
	if got := get(StatementIssuesPath + "/unknown/verification"); got.Code != http.StatusNotFound {
		t.Fatalf("unknown issue = %d", got.Code)
	}
	if got := get(path); got.Code != http.StatusTooManyRequests || got.Header().Get("Retry-After") == "" {
		t.Fatalf("public limit = %d %v", got.Code, got.Header())
	}
	if got := statementIssueCall(t, h, actor, http.MethodPost, path, "", ""); got.Code != http.StatusMethodNotAllowed {
		t.Fatalf("verification POST = %d", got.Code)
	}
}

func assertPublicStatementRead(t *testing.T, f postingFixture, h http.Handler, issue StatementIssue) {
	t.Helper()
	path := StatementIssuesPath + "/" + issue.IssueReference + "/verification"
	get := func(handler http.Handler, query string) *httptest.ResponseRecorder {
		return statementIssueCall(t, handler, auth.Principal{}, http.MethodGet, path+query, "", "")
	}
	got := get(h, "")
	var view StatementVerification
	if got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &view) != nil || !view.Valid ||
		view.ClosingBalance != issue.ClosingBalance || view.Cutoff == nil || !view.Cutoff.Equal(issue.Cutoff) {
		t.Fatalf("verification = %d %s", got.Code, got.Body)
	}
	for _, query := range []string{"?document_sha256=%zz", "?document_sha256=", "?document_sha256=" + issue.DocumentSHA256 + "&document_sha256=other"} {
		got := get(h, query)
		if got.Code != http.StatusOK || strings.TrimSpace(got.Body.String()) != `{"valid":false}` {
			t.Fatalf("invalid digest = %d %s", got.Code, got.Body)
		}
	}
	for _, st := range []*Store{nil, f.store} {
		unavailable := NewStatementIssueHandler(st, f.pack, f.clock, nil, projectedOffice, nil)
		if got := get(unavailable, ""); got.Code != http.StatusServiceUnavailable {
			t.Fatalf("unavailable verification = %d", got.Code)
		}
	}
}
