package countrypack

import "testing"

func TestE12eFormatLiteralAndAlnumSegments(t *testing.T) {
	t.Parallel()
	format := FormatSpec{Segments: []Segment{
		{Kind: "literal", Literal: "CC-"},
		{Kind: segmentKindAlnum, Length: 3},
		{Kind: segmentKindDigits, Length: 2},
		{Kind: segmentKindLetters, Length: 1},
	}}
	if !format.Matches("CC-ABC12Z") {
		t.Fatal("literal and alnum format did not match valid value")
	}
	assertE12eFormatRejections(t, format)
	assertE12eSegmentKinds(t)
	assertE12eMatchFormatSegment(t)
}

func assertE12eFormatRejections(t *testing.T, format FormatSpec) {
	t.Helper()
	for _, value := range []string{"CX-ABC12Z", "CC-ABC12", "CC-AB/12Z", "CC-ABC12z"} {
		if format.Matches(value) {
			t.Fatalf("format unexpectedly matched %q", value)
		}
	}
	if (FormatSpec{Segments: []Segment{{Kind: "digits", Length: 2}}}).Matches("1A") {
		t.Fatal("digits segment matched non-digit")
	}
	if (FormatSpec{Segments: []Segment{{Kind: segmentKindLetters, Length: 2}}}).Matches("A1") {
		t.Fatal("letters segment matched digit")
	}
}

func assertE12eSegmentKinds(t *testing.T) {
	t.Helper()
	if matchFormatSegmentHelper("digits", '9') != true || matchFormatSegmentHelper("digits", 'a') {
		t.Fatal("digit classifier mismatch")
	}
	if !matchFormatSegmentHelper(segmentKindLetters, 'Z') || matchFormatSegmentHelper(segmentKindLetters, '1') {
		t.Fatal("letter classifier mismatch")
	}
	if !matchFormatSegmentHelper(segmentKindAlnum, '7') || !matchFormatSegmentHelper(segmentKindAlnum, 'Q') ||
		matchFormatSegmentHelper(segmentKindAlnum, '-') {
		t.Fatal("alnum classifier mismatch")
	}
	if matchFormatSegmentHelper("bogus", '1') {
		t.Fatal("unknown kind unexpectedly matched")
	}
}

func assertE12eMatchFormatSegment(t *testing.T) {
	t.Helper()
	if _, ok := matchFormatSegment(Segment{Kind: "bogus", Length: 1}, "X", 0); ok {
		t.Fatal("unsupported segment kind unexpectedly matched")
	}
	if _, ok := matchFormatSegment(Segment{Kind: segmentKindDigits, Length: 4}, "12", 0); ok {
		t.Fatal("short digit segment unexpectedly matched")
	}
	if _, ok := matchFormatSegment(Segment{Kind: segmentKindAlnum, Length: 2}, "A-", 0); ok {
		t.Fatal("invalid alnum character unexpectedly matched")
	}
}

func matchFormatSegmentHelper(kind string, c byte) bool {
	return matchesFormatChar(kind, c)
}
