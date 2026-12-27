package accounting

import (
	"fmt"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

type statementDocumentSection struct {
	account, closing, heading string
	lines                     []string
}

type statementDocument struct {
	issuer, title, issueReference, taxpayer, statementType string
	from, to, asOf, cutoff                                 string
	qr, opening, closing                                   string
	sections                                               []statementDocumentSection
	totals                                                 []string
}

func consolidatedStatementDocument(pack *countrypack.Pack, issue StatementIssue, statement ConsolidatedStatement) statementDocument {
	doc := baseStatementDocument(pack, issue)
	doc.opening, doc.closing = statement.TotalOpeningBalance, statement.TotalClosingBalance
	for _, account := range statement.Accounts {
		doc.sections = append(doc.sections, statementAccountSection(account))
	}
	doc.totals = []string{
		"Total opening balance: " + statement.TotalOpeningBalance,
		"Total debit: " + statement.TotalDebit,
		"Total credit: " + statement.TotalCredit,
		"Total closing balance: " + statement.TotalClosingBalance,
		"Collectable arrears: " + statement.CollectableArrears,
		"Held amounts: " + statement.HeldAmounts,
		"Credit: " + statement.Credit,
	}
	return doc
}

func interimStatementDocument(pack *countrypack.Pack, issue StatementIssue, statement AccountStatement) statementDocument {
	doc := baseStatementDocument(pack, issue)
	doc.opening, doc.closing = statement.OpeningBalance, statement.ClosingBalance
	doc.sections = []statementDocumentSection{statementAccountSection(ConsolidatedStatementAccount{
		Account: statement.Account, OpeningBalance: statement.OpeningBalance,
		Lines: statement.Lines, ClosingBalance: statement.ClosingBalance,
	})}
	return doc
}

func baseStatementDocument(pack *countrypack.Pack, issue StatementIssue) statementDocument {
	return statementDocument{
		issuer: pack.Credential.Issuer, title: "Statement of account",
		issueReference: issue.IssueReference, taxpayer: issue.TaxpayerReference,
		statementType: issue.StatementType, from: issue.From, to: issue.To,
		asOf: issue.AsOf, cutoff: issue.Cutoff.UTC().Format(time.RFC3339Nano),
	}
}

func statementAccountSection(account ConsolidatedStatementAccount) statementDocumentSection {
	heading := fmt.Sprintf("Account %s", account.Account)
	if account.Registration != "" || account.TaxType != "" {
		heading = fmt.Sprintf("Account %s (%s, %s)", account.Account, account.Registration, account.TaxType)
	}
	lines := make([]string, 0, len(account.Lines))
	for _, line := range account.Lines {
		lines = append(lines, fmt.Sprintf("%s %s %s %s %s D %s C %s",
			line.EffectiveOn, line.JournalReference, line.Kind, line.Component,
			line.BusinessReference, line.Debit, line.Credit))
	}
	return statementDocumentSection{
		account: account.Account, closing: account.ClosingBalance, heading: heading,
		lines: append([]string{
			"Opening balance: " + account.OpeningBalance,
			"Closing balance: " + account.ClosingBalance,
		}, lines...),
	}
}

func writeStatementPDF(doc statementDocument) []byte {
	lines := []string{doc.title, "Issuer: " + doc.issuer}
	if doc.qr != "" {
		lines = append(lines, "Verification code: "+doc.issueReference)
	} else {
		lines = append(lines, "Issue reference: "+doc.issueReference)
	}
	lines = append(lines,
		"Taxpayer reference: "+doc.taxpayer,
		"Statement type: "+doc.statementType,
		"Effective range: "+doc.from+" to "+doc.to)
	if doc.asOf != "" {
		lines = append(lines, "As of: "+doc.asOf)
	}
	lines = append(lines, "Recording cutoff: "+doc.cutoff,
		"Opening balance: "+doc.opening, "Closing balance: "+doc.closing)
	for _, section := range doc.sections {
		lines = append(lines, "", section.heading)
		lines = append(lines, section.lines...)
	}
	if len(doc.totals) > 0 {
		lines = append(lines, "")
		lines = append(lines, doc.totals...)
	}
	return statementPDF(wrapStatementLines(lines), doc.qr)
}

func wrapStatementLines(lines []string) [][]string {
	const columns = 92
	var out [][]string
	var page []string
	for _, line := range lines {
		remaining := []rune(line)
		if len(remaining) == 0 {
			page = append(page, "")
		}
		for len(remaining) > 0 {
			end := min(columns, len(remaining))
			page = append(page, string(remaining[:end]))
			remaining = remaining[end:]
		}
		if len(page) >= 48 {
			out = append(out, page)
			page = nil
		}
	}
	if len(page) > 0 || len(out) == 0 {
		out = append(out, page)
	}
	return out
}

func statementPDF(pages [][]string, qr string) []byte {
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
	}
	resources := ""
	if qr != "" {
		objects = append(objects, qr)
		resources = " /XObject << /QR 4 0 R >>"
	}
	var kids strings.Builder
	for _, pageLines := range pages {
		pageID := len(objects) + 1
		contentID := pageID + 1
		fmt.Fprintf(&kids, "%d 0 R ", pageID)
		objects = append(objects,
			fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Resources << /Font << /F1 3 0 R >>%s >> /Contents %d 0 R >>", resources, contentID),
			statementPageStream(pageLines, qr != ""))
		qr, resources = "", ""
	}
	objects[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids.String(), len(pages))
	var file strings.Builder
	file.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	offsets := make([]int, len(objects))
	for i, object := range objects {
		offsets[i] = file.Len()
		fmt.Fprintf(&file, "%d 0 obj\n%s\nendobj\n", i+1, object)
	}
	start := file.Len()
	fmt.Fprintf(&file, "xref\n0 %d\n0000000000 65535 f \n", len(objects)+1)
	for _, offset := range offsets {
		fmt.Fprintf(&file, "%010d 00000 n \n", offset)
	}
	fmt.Fprintf(&file, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, start)
	return []byte(file.String())
}

func statementPageStream(lines []string, showQR bool) string {
	var stream strings.Builder
	if showQR {
		stream.WriteString("q 147 0 0 147 408 662 cm /QR Do Q\n")
	}
	stream.WriteString("BT\n/F1 10 Tf\n")
	y := 790
	for _, line := range lines {
		if line == "" {
			continue
		}
		fmt.Fprintf(&stream, "1 0 0 1 40 %d Tm (%s) Tj\n", y, escapeStatementPDF(line))
		y -= 14
	}
	stream.WriteString("ET\n")
	content := stream.String()
	return fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content)
}

func escapeStatementPDF(text string) string {
	var out strings.Builder
	for _, r := range text {
		if r < 32 || r > 126 {
			r = '?'
		}
		switch r {
		case '\\', '(', ')':
			out.WriteByte('\\')
		}
		out.WriteRune(r)
	}
	return out.String()
}
