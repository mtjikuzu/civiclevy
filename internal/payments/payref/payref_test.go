package payref

import (
	"errors"
	"math/rand/v2"
	"strings"
	"testing"
)

const (
	testPrefix          = "EX"
	testHint            = "V"
	testOrder           = "17"
	exampleISO          = "RF91EXV17"
	exampleDomestic     = "1747"
	isoAlphabet         = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	domesticAlphabet    = "0123456789"
	buildFailureFormat  = "Build(%s, %q, %q, %q): %v"
	validFailureFormat  = "Valid(%s, %q) = false, want true"
	bodyFailureFormat   = "BuildBody(%s, %q): %v"
	invalidFailureFmt   = "Valid(%s, %q) = true, want false"
	changedFailureFmt   = "%s: changing position %d to %q still verifies: %s"
	maxISOBodyLengthVal = MaxISO11649Body
)

func TestBuildISO11649FromParts(t *testing.T) {
	t.Parallel()
	first := buildOK(t, KindISO11649, testPrefix, testHint, testOrder)
	second := buildOK(t, KindISO11649, testPrefix, testHint, testOrder)
	if first != second {
		t.Fatalf("Build twice = %q and %q, want equal", first, second)
	}
	if first != exampleISO {
		t.Fatalf("Build = %q, want %q", first, exampleISO)
	}
	if !strings.HasPrefix(first, isoPrefix) {
		t.Fatalf("Build = %q, want RF prefix", first)
	}
	requireValid(t, KindISO11649, first)
}

func TestISO11649Vectors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want string
	}{
		{name: "prefix hint order", body: "EXV17", want: exampleISO},
		{name: "numeric body", body: "2348231", want: "RF182348231"},
		{name: "long body", body: "539007547034", want: "RF29539007547034"},
		{
			name: "maximum body",
			body: strings.Repeat("A", maxISOBodyLengthVal),
			want: "RF47" + strings.Repeat("A", maxISOBodyLengthVal),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := BuildBody(KindISO11649, tc.body)
			if err != nil {
				t.Fatalf(bodyFailureFormat, KindISO11649, tc.body, err)
			}
			if got != tc.want {
				t.Fatalf("BuildBody(%q) = %q, want %q", tc.body, got, tc.want)
			}
			requireValid(t, KindISO11649, got)
		})
	}
}

func TestISO11649RejectsBodyOverLimit(t *testing.T) {
	t.Parallel()
	tooLong := strings.Repeat("A", maxISOBodyLengthVal+1)
	_, err := BuildBody(KindISO11649, tooLong)
	requireLimitError(t, err)
	_, err = Build(KindISO11649, tooLong, "", "")
	requireLimitError(t, err)
	_, err = Build(KindISO11649, testPrefix, testHint, strings.Repeat("9", maxISOBodyLengthVal))
	requireLimitError(t, err)
}

func TestBuildRejectsInvalidInputs(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		kind    string
		prefix  string
		hint    string
		order   string
		wantErr error
	}{
		{
			name: "unknown kind", kind: "other",
			prefix: testPrefix, hint: testHint, order: testOrder,
			wantErr: ErrUnknownKind,
		},
		{
			name: "empty iso body", kind: KindISO11649,
			wantErr: ErrEmptyBody,
		},
		{
			name: "lowercase iso body", kind: KindISO11649,
			prefix: "ex", hint: testHint, order: testOrder,
			wantErr: ErrInvalidISO11649Body,
		},
		{
			name: "punctuation in iso body", kind: KindISO11649,
			prefix: testPrefix, hint: "-", order: testOrder,
			wantErr: ErrInvalidISO11649Body,
		},
		{
			name: "empty domestic body", kind: KindDomesticMod97,
			wantErr: ErrEmptyBody,
		},
		{
			name: "letters in domestic body", kind: KindDomesticMod97,
			prefix: testPrefix, hint: testHint, order: testOrder,
			wantErr: ErrInvalidDomesticBody,
		},
		{
			name: "punctuation in domestic body", kind: KindDomesticMod97,
			prefix: "1", hint: "-", order: "2",
			wantErr: ErrInvalidDomesticBody,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := Build(tc.kind, tc.prefix, tc.hint, tc.order)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Build(%s, %q, %q, %q) error = %v, want %v",
					tc.kind, tc.prefix, tc.hint, tc.order, err, tc.wantErr)
			}
		})
	}
}

func TestDomesticMod97Vectors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		body string
		want string
	}{
		{name: "zero", body: "0", want: "098"},
		{name: "one", body: "1", want: "195"},
		{name: "order", body: testOrder, want: exampleDomestic},
		{name: "longer", body: "123456789", want: "12345678978"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := BuildBody(KindDomesticMod97, tc.body)
			if err != nil {
				t.Fatalf(bodyFailureFormat, KindDomesticMod97, tc.body, err)
			}
			if got != tc.want {
				t.Fatalf("BuildBody(%q) = %q, want %q", tc.body, got, tc.want)
			}
			requireValid(t, KindDomesticMod97, got)
		})
	}
	fromParts := buildOK(t, KindDomesticMod97, "01", "02", testOrder)
	if fromParts != "01021702" {
		t.Fatalf("Build from numeric parts = %q, want 01021702", fromParts)
	}
	requireValid(t, KindDomesticMod97, fromParts)
}

func TestValidRejectsMalformedReferences(t *testing.T) {
	t.Parallel()
	tooLong := isoPrefix + "47" + strings.Repeat("A", maxISOBodyLengthVal+1)
	cases := []struct {
		name      string
		kind      string
		reference string
	}{
		{name: "empty iso", kind: KindISO11649},
		{name: "truncated iso", kind: KindISO11649, reference: "RF"},
		{name: "missing rf prefix", kind: KindISO11649, reference: "52EXV17"},
		{name: "wrong rf prefix", kind: KindISO11649, reference: "RX52EXV17"},
		{name: "lowercase prefix", kind: KindISO11649, reference: "rf52exv17"},
		{name: "lowercase body", kind: KindISO11649, reference: "RF52exv17"},
		{name: "space in body", kind: KindISO11649, reference: "RF52EXV17 "},
		{name: "letter check digits", kind: KindISO11649, reference: "RFXXEXV17"},
		{name: "zero check digits", kind: KindISO11649, reference: "RF00EXV17"},
		{name: "wrong check digits", kind: KindISO11649, reference: "RF53EXV17"},
		{name: "changed body", kind: KindISO11649, reference: "RF91EXV18"},
		{name: "body over limit", kind: KindISO11649, reference: tooLong},
		{name: "empty domestic", kind: KindDomesticMod97},
		{name: "truncated domestic", kind: KindDomesticMod97, reference: "17"},
		{name: "letters in domestic body", kind: KindDomesticMod97, reference: "1A47"},
		{name: "punctuation in domestic body", kind: KindDomesticMod97, reference: "17-7"},
		{name: "letter domestic check", kind: KindDomesticMod97, reference: "17A7"},
		{name: "wrong domestic check", kind: KindDomesticMod97, reference: "1748"},
		{name: "domestic trailing space", kind: KindDomesticMod97, reference: "1747 "},
		{name: "unknown kind", kind: "other", reference: exampleISO},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if Valid(tc.kind, tc.reference) {
				t.Fatalf(invalidFailureFmt, tc.kind, tc.reference)
			}
		})
	}
}

func TestBuiltReferencesVerify(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(20_261_228, 1))
	for trial := range 120 {
		kind, alphabet, maxLen := randomKind(trial)
		body := randomBody(rng, alphabet, maxLen)
		prefix, hint, order := splitParts(rng, body)
		fromBody, err := BuildBody(kind, body)
		if err != nil {
			t.Fatalf("trial %d: %s", trial, err)
		}
		fromParts, err := Build(kind, prefix, hint, order)
		if err != nil {
			t.Fatalf(buildFailureFormat, kind, prefix, hint, order, err)
		}
		if fromParts != fromBody {
			t.Fatalf("trial %d: Build = %q, BuildBody = %q", trial, fromParts, fromBody)
		}
		requireValid(t, kind, fromParts)
	}
}

func TestSingleCharacterChangeFails(t *testing.T) {
	t.Parallel()
	requireEveryChangeFails(t, KindISO11649, exampleISO, isoAlphabet)
	requireEveryChangeFails(t, KindISO11649, "RF182348231", isoAlphabet)
	requireEveryChangeFails(t, KindDomesticMod97, exampleDomestic, domesticAlphabet)
	rng := rand.New(rand.NewPCG(20_261_229, 1))
	for trial := range 30 {
		kind, alphabet, maxLen := randomKind(trial)
		body := randomBody(rng, alphabet, maxLen)
		built, err := BuildBody(kind, body)
		if err != nil {
			t.Fatalf("trial %d: %s", trial, err)
		}
		requireEveryChangeFails(t, kind, built, alphabet)
	}
}

func buildOK(t *testing.T, kind, prefix, hint, order string) string {
	t.Helper()
	ref, err := Build(kind, prefix, hint, order)
	if err != nil {
		t.Fatalf(buildFailureFormat, kind, prefix, hint, order, err)
	}
	return ref
}

func requireValid(t *testing.T, kind, reference string) {
	t.Helper()
	if !Valid(kind, reference) {
		t.Fatalf(validFailureFormat, kind, reference)
	}
}

func requireLimitError(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrBodyTooLong) {
		t.Fatalf("Build error = %v, want %v", err, ErrBodyTooLong)
	}
	if !strings.Contains(err.Error(), "21") {
		t.Fatalf("Build error = %q, want it to name the limit 21", err)
	}
}

func requireEveryChangeFails(t *testing.T, kind, reference, alphabet string) {
	t.Helper()
	for pos := 0; pos < len(reference); pos++ {
		for idx := 0; idx < len(alphabet); idx++ {
			replacement := alphabet[idx]
			if replacement == reference[pos] {
				continue
			}
			changed := []byte(reference)
			changed[pos] = replacement
			if Valid(kind, string(changed)) {
				t.Fatalf(changedFailureFmt, kind, pos, replacement, changed)
			}
		}
	}
}

func randomKind(trial int) (string, string, int) {
	if trial%2 == 0 {
		return KindISO11649, isoAlphabet, maxISOBodyLengthVal
	}
	return KindDomesticMod97, domesticAlphabet, 24
}

func randomBody(rng *rand.Rand, alphabet string, maxLen int) string {
	length := 1 + rng.IntN(maxLen)
	body := make([]byte, length)
	for i := range body {
		body[i] = alphabet[rng.IntN(len(alphabet))]
	}
	return string(body)
}

func splitParts(rng *rand.Rand, body string) (string, string, string) {
	first := rng.IntN(len(body) + 1)
	second := rng.IntN(len(body) + 1)
	if first > second {
		first, second = second, first
	}
	return body[:first], body[first:second], body[second:]
}
