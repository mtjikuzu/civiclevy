package credential

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"strings"
)

func credentialPDF(doc Document, serial, link, title string, symbol image.Image) []byte {
	return documentPDF(certificateLines(doc, serial, link, title), link, title, symbol)
}

// A single tagged page with a fixed object layout. Content order, MCIDs and
// structure children follow the same sequence, including the link annotation.
func documentPDF(lines []certificateLine, link, title string, symbol image.Image) []byte {
	var content strings.Builder
	content.WriteString("/Artifact BMC 0.02 0.36 0.34 rg 54 784 487 5 re f 54 423 487 1 re f EMC\n")
	var children strings.Builder
	var elements []string
	add := func(tag, extra, attributes string) {
		i := len(elements)
		ref := fmt.Sprintf("%d 0 R ", 11+i)
		children.WriteString(ref)

		elements = append(elements, fmt.Sprintf("<< /Type /StructElem /S /%s /P 10 0 R /Pg 3 0 R /K [%d %s] %s >>", tag, i, extra, attributes))
	}
	for i, line := range lines {
		extra, color := "", "0.08 0.15 0.22"
		if line.tag == pdfLinkTag {
			extra = "<< /Type /OBJR /Obj 8 0 R >>"
			color = "0.02 0.32 0.55"
		}
		add(line.tag, extra, "")
		fmt.Fprintf(&content, "/%s <</MCID %d>> BDC BT %s rg /F1 %d Tf 54 %d Td (%s) Tj ET EMC\n", line.tag, i, color, line.size, line.y, pdfEscape(line.text))
	}
	fmt.Fprintf(&content, "/Figure <</MCID %d>> BDC q 205 0 0 205 34 70 cm /QR Do Q EMC\n", len(lines))
	add("Figure", "", "/Alt (QR code for the verification link above)")
	objects := []string{
		"<< /Type /Catalog /Pages 2 0 R /Lang (en) /MarkInfo << /Marked true >> /StructTreeRoot 9 0 R /ViewerPreferences << /DisplayDocTitle true >> >>",
		"<< /Type /Pages /Count 1 /Kids [3 0 R] >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /StructParents 0 /Tabs /S /Resources << /Font << /F1 4 0 R >> /XObject << /QR 5 0 R >> >> /Contents 6 0 R /Annots [8 0 R] >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
		pdfImage(symbol),
		pdfStream("", content.String()),
		"<< /Title (" + title + ") >>",
		"<< /Type /Annot /Subtype /Link /StructParent 1 /Rect [54 311 541 330] /Border [0 0 0] /Contents (Verify this document) /A << /S /URI /URI (" + pdfEscape(link) + ") >> >>",
		fmt.Sprintf("<< /Type /StructTreeRoot /K [10 0 R] /ParentTree << /Nums [0 [%s] 1 %d 0 R] >> >>", children.String(), 10+len(lines)),
		"<< /Type /StructElem /S /Document /P 9 0 R /K [" + children.String() + "] >>",
	}
	return pdfFile(append(objects, elements...))
}

type certificateLine struct {
	tag, text string
	size, y   int
}

const (
	pdfLinkTag            = "Link"
	verifyDocumentHeading = "Verify this document"
)

func certificateLines(doc Document, serial, link, title string) []certificateLine {
	subject := doc.CredentialSubject
	// Make space for longer destinations above the verification rule.
	address := []rune(subject.PhysicalAddress)
	first, step, size, width := 623, 42, 11, 44
	if len(address) > 88 {
		first, step, size, width = 650, 30, 8, 60
	}
	lines := []certificateLine{
		{"H1", title, 28, 731},
		{"P", "Issuer: " + doc.Issuer, 12, 694},
		{"P", "Taxpayer identification number: " + subject.TIN, 14, first},
		{"P", "Serial: " + serial, 14, first - step},
		{"P", "Effective date: " + subject.EffectiveDate, 14, first - 2*step},
	}
	if terms := subject.Refund; terms != nil {
		until, _, _ := strings.Cut(doc.ValidUntil, "T")
		lines = append(lines, certificateLine{"P", "Valid until: " + until, 14, first - 3*step})
		// Credentials predating period selection signed only the amount.
		if terms.Period != "" {
			lines = append(lines, certificateLine{"P", "Ceiling period: " + terms.Period, 14, first - 4*step})
		}
		lines = append(lines, certificateLine{"P", "Refund ceiling: " + terms.Ceiling, 14, first - 4*step - 24})
	} else {
		lines = append(lines, certificateLine{"P", "Issued: " + doc.ValidFrom, 14, first - 3*step})
	}
	if subject.Status == subjectDeregistered {
		scope := "Taxpayer"
		if subject.TaxType != "" {
			scope = "Tax type " + subject.TaxType
		}
		lines = append(lines, certificateLine{"P", "Closure scope: " + scope, 14, first - 4*step})
	}
	if len(address) > 0 {
		y := first - 3*step - 22
		lines = append(lines, certificateLine{"P", "Physical address", 11, y})
		for len(address) > 0 {
			y -= size + 2
			n := min(width, len(address))
			lines = append(lines, certificateLine{"P", string(address[:n]), size, y})
			address = address[n:]
		}
	}
	return append(lines,
		certificateLine{"H2", verifyDocumentHeading, 19, 381},
		certificateLine{"P", "Scan the QR code or open the link to check the signature and current status.", 12, 352},
		certificateLine{pdfLinkTag, link, 12, 316})
}

func pdfEscape(text string) string {
	return strings.NewReplacer(`\`, `\\`, "(", `\(`, ")", `\)`, "\r", `\r`, "\n", `\n`).Replace(text)
}

func pdfStream(attributes, data string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", attributes, len(data), data)
}

func pdfFile(objects []string) []byte {
	var file bytes.Buffer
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
	fmt.Fprintf(&file, "trailer\n<< /Size %d /Root 1 0 R /Info 7 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objects)+1, start)
	return file.Bytes()
}

func pdfImage(symbol image.Image) string {
	gray := image.NewGray(symbol.Bounds())
	draw.Draw(gray, gray.Bounds(), symbol, symbol.Bounds().Min, draw.Src)
	return pdfStream(fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceGray /BitsPerComponent 8", gray.Rect.Dx(), gray.Rect.Dy()), string(gray.Pix))
}
