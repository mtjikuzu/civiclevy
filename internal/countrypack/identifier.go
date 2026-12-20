package countrypack

import (
	"fmt"
	"strings"
)

const (
	segmentKindDigits  = "digits"
	segmentKindLetters = "letters"
	segmentKindAlnum   = "alnum"
	segmentKindLiteral = "literal"
)

// NormalizeIdentifier canonicalises an identifier value under the pack rule:
// Latin letters are uppercased, spaces and hyphens are removed and other
// characters are rejected. Leading zeros are preserved.
func NormalizeIdentifier(s string) (string, error) {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == ' ' || r == '-':
		case r >= 'a' && r <= 'z':
			b.WriteRune(r - 'a' + 'A')
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			return "", fmt.Errorf("invalid identifier character")
		}
	}
	return b.String(), nil
}

// ParseLicenceFormat converts a representative licence format such as
// "PR-######" into ordered format segments. Runs of '#' become one digits
// segment and every other character is a literal.
func ParseLicenceFormat(raw string) (FormatSpec, error) {
	if raw == "" {
		return FormatSpec{}, fmt.Errorf("empty licence format")
	}
	var segments []Segment
	literal := ""
	digits := 0
	flushLiteral := func() {
		if literal != "" {
			segments = append(segments, Segment{Kind: segmentKindLiteral, Literal: literal})
			literal = ""
		}
	}
	flushDigits := func() {
		if digits > 0 {
			flushLiteral()
			segments = append(segments, Segment{Kind: segmentKindDigits, Length: digits})
			digits = 0
		}
	}
	for _, r := range raw {
		switch {
		case r == '#':
			flushLiteral()
			digits++
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-':
			flushDigits()
			literal += string(r)
		default:
			return FormatSpec{}, fmt.Errorf("unsupported licence format character")
		}
	}
	flushDigits()
	flushLiteral()
	return FormatSpec{Segments: segments}, nil
}

// Matches reports whether value matches the ordered format segments exactly.
func (format FormatSpec) Matches(value string) bool {
	pos := 0
	for _, seg := range format.Segments {
		next, ok := matchFormatSegment(seg, value, pos)
		if !ok {
			return false
		}
		pos = next
	}
	return pos == len(value)
}

func matchFormatSegment(seg Segment, value string, pos int) (int, bool) {
	switch seg.Kind {
	case "literal":
		if !strings.HasPrefix(value[pos:], seg.Literal) {
			return 0, false
		}
		return pos + len(seg.Literal), true
	case segmentKindDigits, segmentKindLetters, segmentKindAlnum:
		end := pos + seg.Length
		if end > len(value) {
			return 0, false
		}
		for i := pos; i < end; i++ {
			if !matchesFormatChar(seg.Kind, value[i]) {
				return 0, false
			}
		}
		return end, true
	default:
		return 0, false
	}
}

func matchesFormatChar(kind string, c byte) bool {
	switch kind {
	case segmentKindDigits:
		return c >= '0' && c <= '9'
	case segmentKindLetters:
		return c >= 'A' && c <= 'Z'
	case segmentKindAlnum:
		return (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
	default:
		return false
	}
}
