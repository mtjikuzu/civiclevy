package remittance_test

import (
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments/payref"
	"github.com/mtjikuzu/civiclevy/internal/payments/remittance"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	exampleISO      = "RF61EXV00017"
	exampleDomestic = "1747"
	invalidISO      = "RF18EXV00017"
	independentISO  = "RF45EXVABCDE"
	spacedText      = "INV 77 RF61 EXV0 0017 thanks"
	plainText       = "INV RF61 EXV0 0017"
	domesticText    = "Order 1747 paid"
	paddingAlphabet = "abcdefghijklmnopqrstuvwxyz -_/.\t\n"
	isoBodyAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
)

func testMatcher(t *testing.T) *remittance.Matcher {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, time.December, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("testpack.Default: %v", err)
	}
	matcher, err := remittance.New(pack.Payments.Matching)
	if err != nil {
		t.Fatalf("remittance.New: %v", err)
	}
	return matcher
}

func isoReference(value string) remittance.Reference {
	return remittance.Reference{Kind: payref.KindISO11649, Value: value}
}

func domesticReference() remittance.Reference {
	return remittance.Reference{Kind: payref.KindDomesticMod97, Value: exampleDomestic}
}

func TestReadFindsReferenceInFreeText(t *testing.T) {
	t.Parallel()
	matcher := testMatcher(t)
	cases := []struct {
		name string
		text string
		want []remittance.Reference
	}{
		{
			name: "spaced reference in text",
			text: spacedText,
			want: []remittance.Reference{isoReference(exampleISO)},
		},
		{
			name: "hyphen padded reference",
			text: "PAY-RF61-EXV0-0017-END",
			want: []remittance.Reference{isoReference(exampleISO)},
		},
		{
			name: "uppercase padding after space",
			text: "REF RF61 EXV0 0017 PADDING",
			want: []remittance.Reference{isoReference(exampleISO)},
		},
		{
			name: "domestic reference",
			text: domesticText,
			want: []remittance.Reference{domesticReference()},
		},
		{
			name: "two references",
			text: "ref " + exampleISO + " and order " + exampleDomestic,
			want: []remittance.Reference{isoReference(exampleISO), domesticReference()},
		},
		{
			name: "duplicate reference",
			text: exampleISO + " " + exampleISO,
			want: []remittance.Reference{isoReference(exampleISO)},
		},
		{
			name: "damaged check digits",
			text: "INV 77 RF18 EXV0 0017 thanks",
		},
		{
			name: "damaged body",
			text: "INV 77 RF61 EXV0 0018 thanks",
		},
		{
			name: "damaged domestic check",
			text: "Order 1748 paid",
		},
		{
			name: "only separators",
			text: " - / . ",
		},
		{
			name: "no reference",
			text: "nothing here",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := matcher.Read("", tc.text)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("Read(%q) = %v, want %v", tc.text, got, tc.want)
			}
		})
	}
}

func TestReadPrefersStructuredReference(t *testing.T) {
	t.Parallel()
	matcher := testMatcher(t)
	cases := []struct {
		name       string
		structured string
		text       string
		want       []remittance.Reference
	}{
		{
			name:       "structured iso wins over text reference",
			structured: "RF91EXV17",
			text:       plainText,
			want:       []remittance.Reference{isoReference("RF91EXV17")},
		},
		{
			name:       "structured separators are removed",
			structured: "RF91 EXV 17",
			text:       "no reference",
			want:       []remittance.Reference{isoReference("RF91EXV17")},
		},
		{
			name:       "structured domestic wins",
			structured: "17 47",
			text:       plainText,
			want:       []remittance.Reference{domesticReference()},
		},
		{
			name:       "invalid structured does not fall back",
			structured: invalidISO,
			text:       plainText,
		},
		{
			name:       "blank structured falls back to text",
			structured: " \t ",
			text:       plainText,
			want:       []remittance.Reference{isoReference(exampleISO)},
		},
		{
			name:       "separator only structured falls back to text",
			structured: "---",
			text:       domesticText,
			want:       []remittance.Reference{domesticReference()},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := matcher.Read(tc.structured, tc.text)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("Read(%q, %q) = %v, want %v", tc.structured, tc.text, got, tc.want)
			}
		})
	}
}

func TestNilMatcherReadsNothing(t *testing.T) {
	t.Parallel()
	var matcher *remittance.Matcher
	if got := matcher.Read("", "INV "+exampleISO); got != nil {
		t.Fatalf("nil matcher Read = %v, want nil", got)
	}
	if matcher.HasCandidate("", "INV "+exampleISO) {
		t.Fatal("nil matcher found a candidate")
	}
}

func TestHasCandidateSeparatesDamagedAndMissingReferences(t *testing.T) {
	t.Parallel()
	matcher := testMatcher(t)
	cases := []struct {
		name, structured, text string
		want                   bool
	}{
		{"invalid structured", invalidISO, plainText, true},
		{"damaged iso in text", "INV 77 RF18 EXV0 0017 thanks", "", true},
		{"damaged domestic in text", "Order 1748 paid", "", true},
		{"valid reference in text", "", spacedText, true},
		{"no reference words", "", "nothing here", false},
		{"only separators", "---", " - / . ", false},
		{"empty", "", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := matcher.HasCandidate(tc.structured, tc.text); got != tc.want {
				t.Fatalf("HasCandidate(%q, %q) = %t, want %t",
					tc.structured, tc.text, got, tc.want)
			}
		})
	}
}

func TestNewRejectsInvalidMatching(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		matching countrypack.MatchingPolicy
		want     error
	}{
		{name: "no patterns", want: remittance.ErrNoPatterns},
		{
			name: "unknown kind",
			matching: countrypack.MatchingPolicy{Patterns: []countrypack.ReferencePattern{
				{Kind: "other", Pattern: "[0-9]+"},
			}},
			want: remittance.ErrUnknownKind,
		},
		{
			name: "empty pattern",
			matching: countrypack.MatchingPolicy{Patterns: []countrypack.ReferencePattern{
				{Kind: payref.KindISO11649, Pattern: "  "},
			}},
			want: remittance.ErrInvalidPattern,
		},
		{
			name: "invalid expression",
			matching: countrypack.MatchingPolicy{Patterns: []countrypack.ReferencePattern{
				{Kind: payref.KindISO11649, Pattern: "["},
			}},
			want: remittance.ErrInvalidPattern,
		},
		{
			name: "matches empty text",
			matching: countrypack.MatchingPolicy{Patterns: []countrypack.ReferencePattern{
				{Kind: payref.KindDomesticMod97, Pattern: "[0-9]*"},
			}},
			want: remittance.ErrInvalidPattern,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := remittance.New(tc.matching)
			if !errors.Is(err, tc.want) {
				t.Fatalf("New error = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestValidReferenceFoundInAnyPadding(t *testing.T) {
	t.Parallel()
	matcher := testMatcher(t)
	rng := rand.New(rand.NewPCG(20_261_229, 1))
	cases := []struct {
		kind string
		body string
	}{
		{kind: payref.KindISO11649, body: "EXV17"},
		{kind: payref.KindDomesticMod97, body: "17"},
	}
	for _, tc := range cases {
		ref, err := payref.BuildBody(tc.kind, tc.body)
		if err != nil {
			t.Fatalf("BuildBody(%s, %q): %v", tc.kind, tc.body, err)
		}
		for trial := range 80 {
			prefix := randomPadding(rng)
			suffix := randomPadding(rng)
			text := prefix + " " + ref + " " + suffix
			want := remittance.Reference{Kind: tc.kind, Value: ref}
			got := matcher.Read("", text)
			if !slices.Contains(got, want) {
				t.Fatalf("trial %d: Read(%q) = %v, want %v", trial, text, got, want)
			}
		}
	}
}

func TestRandomValidReferencesFoundInPadding(t *testing.T) {
	t.Parallel()
	matcher := testMatcher(t)
	rng := rand.New(rand.NewPCG(20_261_230, 1))
	for trial := range 100 {
		kind := payref.KindISO11649
		if trial%2 == 1 {
			kind = payref.KindDomesticMod97
		}
		body := randomReferenceBody(rng, kind)
		ref, err := payref.BuildBody(kind, body)
		if err != nil {
			t.Fatalf("trial %d: BuildBody(%s, %q): %v", trial, kind, body, err)
		}
		text := randomPadding(rng) + " " + ref + " " + randomPadding(rng)
		want := remittance.Reference{Kind: kind, Value: ref}
		if got := matcher.Read("", text); !slices.Contains(got, want) {
			t.Fatalf("trial %d: Read(%q) = %v, want %v", trial, text, got, want)
		}
	}
}

func TestDamagedReferenceIsNotFound(t *testing.T) {
	t.Parallel()
	matcher := testMatcher(t)
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	damaged := independentISO
	if !payref.Valid(payref.KindISO11649, damaged) {
		t.Fatalf("test reference %q does not verify", damaged)
	}
	for pos := 0; pos < len(damaged); pos++ {
		for i := 0; i < len(alphabet); i++ {
			if alphabet[i] == damaged[pos] {
				continue
			}
			changed := []byte(damaged)
			changed[pos] = alphabet[i]
			text := "note " + string(changed) + " thanks"
			if got := matcher.Read("", text); len(got) != 0 {
				t.Fatalf("damaged %q at %d to %q found %v", damaged, pos, alphabet[i], got)
			}
		}
	}
	for _, value := range []string{"1748", "1746", "2747", "1707"} {
		if got := matcher.Read("", "order "+value+" paid"); len(got) != 0 {
			t.Fatalf("damaged domestic %q found %v", value, got)
		}
	}
}

func randomPadding(rng *rand.Rand) string {
	length := rng.IntN(20)
	b := make([]byte, length)
	for i := range b {
		b[i] = paddingAlphabet[rng.IntN(len(paddingAlphabet))]
	}
	return string(b)
}

func randomReferenceBody(rng *rand.Rand, kind string) string {
	alphabet := isoBodyAlphabet
	maxLength := payref.MaxISO11649Body
	if kind == payref.KindDomesticMod97 {
		alphabet = "0123456789"
		maxLength = 22
	}
	length := 1 + rng.IntN(maxLength)
	var b strings.Builder
	for range length {
		b.WriteByte(alphabet[rng.IntN(len(alphabet))])
	}
	return b.String()
}
