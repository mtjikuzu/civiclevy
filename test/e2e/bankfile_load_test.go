package e2e

import (
	"bytes"
	"io"
	"mime/multipart"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/bankfile"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	bankFileAccount = "collections"
	bankFilePart    = "file"
	bankAccountPart = "bank_account"
	bankUploadName  = "bank-file.xml"
)

func acceptCamtCollections(pack *countrypack.Pack) {
	for i := range pack.Accounting.BankAccounts {
		if pack.Accounting.BankAccounts[i].Code == bankFileAccount {
			pack.Accounting.BankAccounts[i].StatementFormat = bankfile.FormatCamt
		}
	}
}

func loadBankFile(t *testing.T, a *app, token, bankAccount string, content []byte) accounting.BankStatement {
	t.Helper()
	result := uploadBankFile(t, a, token, bankAccount, content, http.StatusOK)
	var loaded accounting.BankStatement
	journeyDecode(t, "load bank file", result, &loaded)
	return loaded
}

func uploadBankFile(t *testing.T, a *app, token, bankAccount string, content []byte, want int) httpResult {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField(bankAccountPart, bankAccount); err != nil {
		t.Fatalf("write bank account field: %v", err)
	}
	part, err := writer.CreateFormFile(bankFilePart, bankUploadName)
	if err != nil {
		t.Fatalf("create bank file part: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write bank file: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close bank upload: %v", err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		a.baseURL+accounting.BankStatementsPath, &body)
	if err != nil {
		t.Fatalf("build bank upload request: %v", err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set(auth.SyntheticPrincipalHeader, token)
	resp, err := a.client.Do(req)
	if err != nil {
		t.Fatalf("load bank file: %v", err)
	}
	data, readErr := io.ReadAll(resp.Body)
	closeErr := resp.Body.Close()
	if readErr != nil {
		t.Fatalf("read bank upload response: %v", readErr)
	}
	if closeErr != nil {
		t.Fatalf("close bank upload response: %v", closeErr)
	}
	result := httpResult{Status: resp.StatusCode, Header: resp.Header.Clone(), Body: data}
	if err := expectStatus("load bank file", result, want); err != nil {
		t.Fatal(err)
	}
	return result
}

func storedBankLineCount(t *testing.T, a *app, statementReference string) int64 {
	t.Helper()
	return readJSONCount(t, a.accountingStore,
		`SELECT count(*) FROM bank_statement_line
		 WHERE statement_id = (SELECT id FROM bank_statement WHERE statement_reference = $1)`,
		statementReference)
}
