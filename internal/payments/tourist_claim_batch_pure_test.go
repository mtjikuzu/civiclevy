package payments

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	batchTestJSONFile = "claims.json"
	batchTestCSVFile  = "claims.csv"
)

const batchTestClaimJSON = `{"traveller_document":"TRAVEL-1","planned_departure":"2026-12-20",` +
	`"payout_mode":"card","invoices":[{"seller_registration":"VAT-SHOP","invoice_number":"INV-1",` +
	`"invoice_day":"2026-12-10","spend":"120.00","vat":"10.00"}]}`

const batchTestCSVHeader = "traveller_document,planned_departure,payout_mode," +
	"seller_registration,invoice_number,invoice_day,spend,vat\n"

func TestParseTouristClaimBatchFileFormats(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		fileName    string
		contentType string
		content     string
		wantFormat  string
		wantRows    int
	}{
		{"json filename", batchTestJSONFile, "application/octet-stream",
			"[" + batchTestClaimJSON + "]", touristClaimBatchFormatJSON, 1},
		{"json media", "claims", "application/json; charset=utf-8",
			"[" + batchTestClaimJSON + "]", touristClaimBatchFormatJSON, 1},
		{"json sniffed", "claims", "application/octet-stream",
			" [ " + batchTestClaimJSON + " ] ", touristClaimBatchFormatJSON, 1},
		{"csv filename", batchTestCSVFile, "application/octet-stream",
			batchTestCSVHeader + "TRAVEL-1,2026-12-20,card,VAT-SHOP,INV-1,2026-12-10,120.00,10.00\n",
			touristClaimBatchFormatCSV, 1},
		{"csv media", "claims", "text/csv; charset=utf-8",
			batchTestCSVHeader + "TRAVEL-1,2026-12-20,card,VAT-SHOP,INV-1,2026-12-10,120.00,10.00\n",
			touristClaimBatchFormatCSV, 1},
		{"csv sniffed", "claims", "",
			batchTestCSVHeader + "TRAVEL-1,2026-12-20,card,VAT-SHOP,INV-1,2026-12-10,120.00,10.00\n",
			touristClaimBatchFormatCSV, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			format, rows, err := parseTouristClaimBatchFile(tc.fileName, tc.contentType, []byte(tc.content))
			if err != nil || format != tc.wantFormat || len(rows) != tc.wantRows {
				t.Fatalf("parse = %q %d %v", format, len(rows), err)
			}
		})
	}
}

func TestParseTouristClaimBatchCSVReorderedAndInvoicesColumn(t *testing.T) {
	t.Parallel()
	header := "vat,spend,invoice_day,invoice_number,seller_registration,payout_mode,planned_departure,traveller_document\n"
	format, rows, err := parseTouristClaimBatchFile(batchTestCSVFile, "", []byte(header+
		"10.00,120.00,2026-12-10,INV-1,VAT-SHOP,card,2026-12-20,TRAVEL-1\n"))
	if err != nil || format != touristClaimBatchFormatCSV || len(rows) != 1 {
		t.Fatalf("reordered csv = %q %d %v", format, len(rows), err)
	}
	req, ok := decodeTouristClaimBatchRow(rows[0])
	if !ok || req.TravellerDocument != "TRAVEL-1" || len(req.Invoices) != 1 ||
		req.Invoices[0].SellerRegistration != claimSeller || req.Invoices[0].Spend != "120.00" {
		t.Fatalf("decoded reordered claim = %+v %t", req, ok)
	}
	invoices := `[{"seller_registration":"VAT-SHOP","invoice_number":"INV-2",` +
		`"invoice_day":"2026-12-10","spend":"120.00","vat":"10.00"}]`
	invoicesHeader := "traveller_document,planned_departure,payout_mode,invoices\n"
	invoicesCell := `"` + strings.ReplaceAll(invoices, `"`, `""`) + `"`
	format, rows, err = parseTouristClaimBatchFile(batchTestCSVFile, "", []byte(invoicesHeader+
		"TRAVEL-2,2026-12-20,card,"+invoicesCell+"\n"))
	if err != nil || format != touristClaimBatchFormatCSV || len(rows) != 1 {
		t.Fatalf("invoices csv = %q %d %v", format, len(rows), err)
	}
	req, ok = decodeTouristClaimBatchRow(rows[0])
	if !ok || len(req.Invoices) != 1 || req.Invoices[0].InvoiceNumber != "INV-2" {
		t.Fatalf("decoded invoices claim = %+v %t", req, ok)
	}
}

func TestParseTouristClaimBatchRejectsMalformedFiles(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		content string
	}{
		{"empty", ""},
		{"json object", "{}"},
		{"json empty array", "[]"},
		{"json scalar row", "[1]"},
		{"json null row", "[null]"},
		{"json syntax", "[{"},
		{"csv header only", batchTestCSVHeader},
		{"csv unknown column", "traveller_document,bad\nA,B\n"},
		{"csv duplicate column", "traveller_document,traveller_document\nA,B\n"},
		{"csv bad quote", "traveller_document\n\"unterminated\n"},
		{"csv short row", "traveller_document,planned_departure\nA\n"},
		{"csv bad invoices json", "traveller_document,invoices\nA,{bad\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			name := batchTestCSVFile
			if strings.HasPrefix(tc.content, "[") || strings.HasPrefix(tc.content, "{") {
				name = batchTestJSONFile
			}
			if _, _, err := parseTouristClaimBatchFile(name, "", []byte(tc.content)); err == nil {
				t.Fatal("malformed file accepted")
			}
		})
	}
}

func TestDecodeTouristClaimBatchRow(t *testing.T) {
	t.Parallel()
	request, ok := decodeTouristClaimBatchRow([]byte(batchTestClaimJSON))
	if !ok || request.TravellerDocument != "TRAVEL-1" || len(request.Invoices) != 1 {
		t.Fatalf("valid row = %+v %t", request, ok)
	}
	for _, raw := range []string{
		`{"traveller_document":123}`,
		`{"traveller_document":"A","unknown":true}`,
		batchTestClaimJSON + `{}`,
	} {
		if _, ok := decodeTouristClaimBatchRow([]byte(raw)); ok {
			t.Errorf("invalid row %s accepted", raw)
		}
	}
}

func TestTouristClaimBatchTokenAndDigestHelpers(t *testing.T) {
	t.Parallel()
	if touristClaimBatchStatusLink("batch-1") != "/api/v1/tourist-claim-batches/batch-1" {
		t.Fatal("status link is wrong")
	}
	if token := newBatchToken(); token == "" || token != strings.ToLower(token) {
		t.Fatalf("token = %q", token)
	}
	if digest := touristClaimBatchDigest([]byte("x")); len(digest) != 64 || digest != touristClaimBatchDigest([]byte("x")) {
		t.Fatalf("digest = %q", digest)
	}
	var req TouristClaimRequest
	if err := json.Unmarshal([]byte(batchTestClaimJSON), &req); err != nil || len(req.Invoices) != 1 {
		t.Fatalf("fixture claim = %+v %v", req, err)
	}
}

func TestTouristClaimBatchIssueAndCheckpointHelpers(t *testing.T) {
	t.Parallel()
	if got := nonNilIssues(nil); got == nil || len(got) != 0 {
		t.Fatalf("nonNilIssues(nil) = %#v", got)
	}
	if got := nonNilIssues([]api.FieldError{}); got == nil || len(got) != 0 {
		t.Fatalf("nonNilIssues(empty) = %#v", got)
	}
	for _, tc := range []struct {
		checkpoint string
		want       int64
		wantErr    bool
	}{
		{"", 0, false},
		{"42", 42, false},
		{"bad", 0, true},
		{"-1", 0, true},
	} {
		got, err := parseBatchCheckpoint(tc.checkpoint)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Fatalf("parseBatchCheckpoint(%q) = %d, %v; want %d, error=%t",
				tc.checkpoint, got, err, tc.want, tc.wantErr)
		}
	}
}

func TestTouristClaimBatchConflictAndViewHelpers(t *testing.T) {
	t.Parallel()
	if !isJobRunningConflict(domain.NewConflict(domain.ReasonJobRunning, "/kind", "running")) {
		t.Fatal("job_running conflict not recognised")
	}
	if isJobRunningConflict(errors.New("other")) {
		t.Fatal("plain error recognised as job_running")
	}
	view := touristClaimBatchView(storedTouristClaimBatch{Reference: "batch-1"}, nil)
	if view.Reference != "batch-1" || view.Rows == nil || len(view.Rows) != 0 {
		t.Fatalf("empty batch view = %+v", view)
	}
}
