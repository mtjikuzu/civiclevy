package registration

import (
	"bytes"
	"compress/zlib"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/sfnt"
)

// Every variable string in the PDF syntax is hexadecimal. The content
// streams contain only glyph indices, never instructions from notice text.
func letterPDF(language, address, body, issuer string) ([]byte, error) {
	if strings.TrimSpace(address) == "" {
		return nil, errors.New("letter requires a postal or physical address")
	}
	font, err := sfnt.Parse(gomono.TTF)
	if err != nil {
		return nil, err
	}
	lines := append(letterLines(address), "")
	lines = append(lines, letterLines(body)...)
	footer := letterLines(issuer)
	doc := make(pdfObjects, 9)
	var pages, paragraphs, parents strings.Builder
	glyphs := make(map[sfnt.GlyphIndex]rune)
	pageCount := 0
	for chunk := range slices.Chunk(lines, 42) {
		page := pageCount
		pageCount++
		content := make([]string, 0, 46)
		content = append(content, chunk...)
		for len(content) < 43 {
			content = append(content, "")
		}
		content = append(content, footer...)
		id, kids, err := doc.page(page, content, font, glyphs)
		if err != nil {
			return nil, err
		}
		fmt.Fprintf(&pages, "%d 0 R ", id)
		fmt.Fprintf(&parents, "%d [%s] ", page, kids)
		paragraphs.WriteString(kids)
	}
	doc[0] = fmt.Sprintf("<< /Type /Catalog /Pages 2 0 R /Lang <%X> /MarkInfo << /Marked true >> /StructTreeRoot 3 0 R >>", language)
	doc[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", pages.String(), pageCount)
	doc[2] = fmt.Sprintf("<< /Type /StructTreeRoot /K 9 0 R /ParentTree << /Nums [%s] >> >>", parents.String())
	doc[8] = fmt.Sprintf("<< /Type /StructElem /S /Document /P 3 0 R /K [%s] >>", paragraphs.String())
	doc.embedFont(glyphs)
	return doc.bytes(), nil
}

func letterLines(text string) []string {
	const columns = 72
	var lines []string
	for _, paragraph := range strings.Split(text, "\n") {
		remaining := []rune(strings.Join(strings.Fields(paragraph), " "))
		for len(remaining) > columns {
			end := columns
			for end > 0 && remaining[end] != ' ' {
				end--
			}
			if end <= 0 {
				end = columns
			}
			lines = append(lines, string(remaining[:end]))
			remaining = remaining[end:]
			if remaining[0] == ' ' {
				remaining = remaining[1:]
			}
		}
		lines = append(lines, string(remaining))
	}
	return lines
}

// Object IDs are one-based. The first nine are reserved for the catalog,
// page tree, structure tree shared font objects and document element.
type pdfObjects []string

func (doc *pdfObjects) page(index int, lines []string, font *sfnt.Font, glyphs map[sfnt.GlyphIndex]rune) (int, string, error) {
	id := len(*doc) + 1
	*doc = append(*doc, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /StructParents %d /Resources << /Font << /F1 4 0 R >> >> /Contents %d 0 R >>", index, id+1), "")
	var stream, kids strings.Builder
	mcid := 0
	for i, line := range lines {
		if line == "" {
			continue
		}
		fmt.Fprintf(&stream, "/P << /MCID %d >> BDC BT /F1 11 Tf 55 %d Td <", mcid, 780-i*16)
		for _, r := range line {
			g, err := font.GlyphIndex(nil, r)
			if err != nil || g == 0 {
				return 0, "", errors.New("unsupported character in postal letter")
			}
			glyphs[g] = r
			fmt.Fprintf(&stream, "%04X", g)
		}
		stream.WriteString("> Tj ET EMC\n")
		fmt.Fprintf(&kids, "%d 0 R ", len(*doc)+1)
		*doc = append(*doc, fmt.Sprintf("<< /Type /StructElem /S /P /P 9 0 R /Pg %d 0 R /K %d >>", id, mcid))
		mcid++
	}
	(*doc)[id] = pdfStream(stream.String(), "")
	return id, kids.String(), nil
}

func pdfStream(data, attrs string) string {
	return fmt.Sprintf("<< /Length %d %s >>\nstream\n%s\nendstream", len(data), attrs, data)
}

var letterFontStream = sync.OnceValue(func() string {
	var compressed bytes.Buffer
	writer := zlib.NewWriter(&compressed)
	_, _ = writer.Write(gomono.TTF)
	_ = writer.Close()
	return pdfStream(compressed.String(), fmt.Sprintf("/Filter /FlateDecode /Length1 %d", len(gomono.TTF)))
})

func (doc pdfObjects) embedFont(glyphs map[sfnt.GlyphIndex]rune) {
	doc[3] = "<< /Type /Font /Subtype /Type0 /BaseFont /GoMono /Encoding /Identity-H /DescendantFonts [5 0 R] /ToUnicode 8 0 R >>"
	doc[4] = "<< /Type /Font /Subtype /CIDFontType2 /BaseFont /GoMono /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /FontDescriptor 6 0 R /DW 600 /CIDToGIDMap /Identity >>"
	doc[5] = "<< /Type /FontDescriptor /FontName /GoMono /Flags 33 /FontBBox [-500 -300 1200 1200] /ItalicAngle 0 /Ascent 950 /Descent -250 /CapHeight 725 /StemV 80 /FontFile2 7 0 R >>"
	doc[6] = letterFontStream()
	var cmap strings.Builder
	cmap.WriteString("/CIDInit /ProcSet findresource begin 12 dict begin begincmap\n/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def /CMapName /GoMono-UCS def /CMapType 2 def\n1 begincodespacerange <0000> <FFFF> endcodespacerange\n")
	for _, g := range slices.Sorted(maps.Keys(glyphs)) {
		fmt.Fprintf(&cmap, "1 beginbfchar <%04X> <%04X> endbfchar\n", g, glyphs[g])
	}
	cmap.WriteString("endcmap CMapName currentdict /CMap defineresource pop end end")
	doc[7] = pdfStream(cmap.String(), "")
}

func (doc pdfObjects) bytes() []byte {
	var out bytes.Buffer
	out.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	var xref strings.Builder
	fmt.Fprintf(&xref, "xref\n0 %d\n0000000000 65535 f \n", len(doc)+1)
	for i, obj := range doc {
		fmt.Fprintf(&xref, "%010d 00000 n \n", out.Len())
		fmt.Fprintf(&out, "%d 0 obj\n%s\nendobj\n", i+1, obj)
	}
	fmt.Fprintf(&out, "%strailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref.String(), len(doc)+1, out.Len())
	return out.Bytes()
}
