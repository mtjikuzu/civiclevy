package canon_test

import (
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/filing/canon"
)

func TestCanonicaliseIgnoresKeyOrderAndWhitespace(t *testing.T) {
	t.Parallel()
	compact := `{"fields":{"box_02":"2000.00","box_01":"1000.00"},"nil":false}`
	spaced := "{\n  \"nil\": false,\n  \"fields\": {\n    \"box_01\": \"1000.00\",\n    \"box_02\": \"2000.00\"\n  }\n}"
	first := decodeContent(t, compact)
	second := decodeContent(t, spaced)
	firstBytes, err := canon.Canonicalise(first)
	if err != nil {
		t.Fatalf("Canonicalise first = %v", err)
	}
	secondBytes, err := canon.Canonicalise(second)
	if err != nil {
		t.Fatalf("Canonicalise second = %v", err)
	}
	want := `{"fields":{"box_01":"1000.00","box_02":"2000.00"},"nil":false}`
	if string(firstBytes) != want {
		t.Fatalf("canonical bytes = %s, want %s", firstBytes, want)
	}
	if string(firstBytes) != string(secondBytes) {
		t.Fatalf("canonical bytes differ: %s != %s", firstBytes, secondBytes)
	}
	firstDigest, err := canon.Digest(first)
	if err != nil {
		t.Fatalf("Digest first = %v", err)
	}
	secondDigest, err := canon.Digest(second)
	if err != nil {
		t.Fatalf("Digest second = %v", err)
	}
	const wantDigest = "b1cf68f7e5e34bdd8e93bde9cdb76c8dab9d32a2eef733a5d1bfef57cb64081a"
	if firstDigest != wantDigest || secondDigest != wantDigest {
		t.Fatalf("digests = %s and %s, want %s", firstDigest, secondDigest, wantDigest)
	}
}

func TestCanonicaliseMatchesRFC8785StringVectors(t *testing.T) {
	t.Parallel()
	sample := "\u20ac$\u000f\nA'B\"\\\\\"/"
	wantSample := `"€$\u000f\nA'B\"\\\\\"/"`
	controls := string([]rune{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31})
	wantControls := `"\u0000\u0001\u0002\u0003\u0004\u0005\u0006\u0007\b\t\n\u000b\f\r\u000e\u000f\u0010\u0011\u0012\u0013\u0014\u0015\u0016\u0017\u0018\u0019\u001a\u001b\u001c\u001d\u001e\u001f"`
	unicode := string([]rune{0x7f, 0x80, 0xf6, 0x20ac, 0x1f600, 0x2028, 0x2029})
	wantUnicode := `"` + unicode + `"`
	tests := []struct {
		name  string
		value string
		want  string
	}{
		{name: "section 3.2.2 sample", value: sample, want: wantSample},
		{name: "ascii controls", value: controls, want: wantControls},
		{name: "non-control unicode stays literal", value: unicode, want: wantUnicode},
		{name: "empty", value: "", want: `""`},
		{name: "quote and backslash", value: "\"\\", want: `"\"\\"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := canon.Canonicalise(tt.value)
			if err != nil {
				t.Fatalf("Canonicalise = %v", err)
			}
			if string(got) != tt.want {
				t.Fatalf("canonical string = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestCanonicaliseRFC8785ObjectVector(t *testing.T) {
	t.Parallel()
	content := map[string]any{
		"\u20ac":     "Euro Sign",
		"\r":         "Carriage Return",
		"\ufb33":     "Hebrew Letter Dalet With Dagesh",
		"1":          "One",
		"\U0001f600": "Emoji: Grinning Face",
		"\u0080":     "Control",
		"\u00f6":     "Latin Small Letter O With Diaeresis",
	}
	got, err := canon.Canonicalise(content)
	if err != nil {
		t.Fatalf("Canonicalise = %v", err)
	}
	want := `{"\r":"Carriage Return","1":"One","` + "\u0080" + `":"Control","` +
		"\u00f6" + `":"Latin Small Letter O With Diaeresis","` +
		"\u20ac" + `":"Euro Sign","` +
		"\U0001f600" + `":"Emoji: Grinning Face","` +
		"\ufb33" + `":"Hebrew Letter Dalet With Dagesh"}`
	if string(got) != want {
		t.Fatalf("canonical object = %s, want %s", got, want)
	}
}

func TestCanonicaliseRFC8785LiteralsAndStringObject(t *testing.T) {
	t.Parallel()
	sample := "\u20ac$\u000f\nA'B\"\\\\\"/"
	content := map[string]any{
		"string":   sample,
		"literals": []any{nil, true, false},
	}
	got, err := canon.Canonicalise(content)
	if err != nil {
		t.Fatalf("Canonicalise = %v", err)
	}
	want := `{"literals":[null,true,false],"string":"€$\u000f\nA'B\"\\\\\"/"}`
	if string(got) != want {
		t.Fatalf("canonical object = %s, want %s", got, want)
	}
}

func TestCanonicaliseEncodesSupportedScalarsAndCollections(t *testing.T) {
	t.Parallel()
	money, err := domain.NewMoney("USD", 2, 4250000)
	if err != nil {
		t.Fatal(err)
	}
	debit, err := domain.NewMoney("USD", 2, -1250)
	if err != nil {
		t.Fatal(err)
	}
	zero, err := domain.NewMoney("USD", 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	shared := map[string]any{"shared": true}
	content := map[string]any{
		"array":   [2]int{1, 2},
		"bools":   []any{true, false},
		"debit":   debit,
		"empty":   map[string]any{},
		"ints":    []any{int8(-8), int16(-16), int32(-32), int(-1), uint8(8), uint16(16), uint32(32), uint(1)},
		"max":     int64(canon.MaxSafeInteger),
		"min":     -canon.MaxSafeInteger,
		"money":   money,
		"nested":  []any{shared, shared},
		"nil":     nil,
		"strings": []string{"a", "b"},
		"u64":     uint64(canon.MaxSafeInteger),
		"zero":    zero,
	}
	got, err := canon.Canonicalise(content)
	if err != nil {
		t.Fatalf("Canonicalise = %v", err)
	}
	want := `{"array":[1,2],"bools":[true,false],"debit":-1250,"empty":{},` +
		`"ints":[-8,-16,-32,-1,8,16,32,1],"max":9007199254740991,"min":-9007199254740991,` +
		`"money":4250000,"nested":[{"shared":true},{"shared":true}],"nil":null,` +
		`"strings":["a","b"],"u64":9007199254740991,"zero":0}`
	if string(got) != want {
		t.Fatalf("canonical value = %s, want %s", got, want)
	}
}

func TestCanonicaliseEncodesNilContainersAsNull(t *testing.T) {
	t.Parallel()
	var object map[string]any
	var rows []any
	got, err := canon.Canonicalise(map[string]any{"object": object, "rows": rows})
	if err != nil {
		t.Fatalf("Canonicalise = %v", err)
	}
	if string(got) != `{"object":null,"rows":null}` {
		t.Fatalf("canonical nil containers = %s", got)
	}
}

func TestCanonicaliseRefusesValuesOutsideTheSupportedSpace(t *testing.T) {
	t.Parallel()
	cycleMap := map[string]any{}
	cycleMap["self"] = cycleMap
	cycleSlice := make([]any, 1)
	cycleSlice[0] = cycleSlice
	tooLargeMoney, err := domain.NewMoney("USD", 2, canon.MaxSafeInteger+1)
	if err != nil {
		t.Fatal(err)
	}
	tooSmallMoney, err := domain.NewMoney("USD", 2, -canon.MaxSafeInteger-1)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		value any
		want  error
	}{
		{name: "float64 fraction", value: 1.5, want: canon.ErrUnsupportedValue},
		{name: "float64 whole", value: 1.0, want: canon.ErrUnsupportedValue},
		{name: "float32", value: float32(2), want: canon.ErrUnsupportedValue},
		{name: "nan", value: math.NaN(), want: canon.ErrUnsupportedValue},
		{name: "positive infinity", value: math.Inf(1), want: canon.ErrUnsupportedValue},
		{name: "nested float", value: map[string]any{"fields": []any{1.25}}, want: canon.ErrUnsupportedValue},
		{name: "int64 above safe range", value: canon.MaxSafeInteger + 1, want: canon.ErrIntegerOutOfRange},
		{name: "int64 below safe range", value: -canon.MaxSafeInteger - 1, want: canon.ErrIntegerOutOfRange},
		{name: "uint64 above safe range", value: uint64(math.MaxUint64), want: canon.ErrIntegerOutOfRange},
		{name: "max int", value: int64(math.MaxInt64), want: canon.ErrIntegerOutOfRange},
		{name: "min int", value: int64(math.MinInt64), want: canon.ErrIntegerOutOfRange},
		{name: "money above safe range", value: tooLargeMoney, want: canon.ErrIntegerOutOfRange},
		{name: "money below safe range", value: tooSmallMoney, want: canon.ErrIntegerOutOfRange},
		{name: "invalid utf8", value: string([]byte{0xff}), want: canon.ErrInvalidString},
		{name: "lone surrogate", value: string([]byte{0xed, 0xa0, 0x80}), want: canon.ErrInvalidString},
		{name: "invalid map key", value: map[string]any{string([]byte{0xff}): 1}, want: canon.ErrInvalidString},
		{name: "struct", value: struct{}{}, want: canon.ErrUnsupportedValue},
		{name: "complex", value: complex(1, 2), want: canon.ErrUnsupportedValue},
		{name: "byte slice", value: []byte{1, 2}, want: canon.ErrUnsupportedValue},
		{name: "pointer", value: new(int), want: canon.ErrUnsupportedValue},
		{name: "function", value: func() {}, want: canon.ErrUnsupportedValue},
		{name: "channel", value: make(chan int), want: canon.ErrUnsupportedValue},
		{name: "non string map key", value: map[int]string{1: "a"}, want: canon.ErrUnsupportedValue},
		{name: "json number", value: json.Number("1"), want: canon.ErrUnsupportedValue},
		{name: "cyclic map", value: cycleMap, want: canon.ErrCyclicValue},
		{name: "cyclic slice", value: cycleSlice, want: canon.ErrCyclicValue},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := canon.Canonicalise(tt.value)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Canonicalise error = %v, want %v", err, tt.want)
			}
			if got != nil {
				t.Fatalf("Canonicalise bytes = %q, want nil", got)
			}
			digest, err := canon.Digest(tt.value)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Digest error = %v, want %v", err, tt.want)
			}
			if digest != "" {
				t.Fatalf("Digest = %q, want empty", digest)
			}
		})
	}
}

func TestDigestMatchesSHA256OfCanonicalBytes(t *testing.T) {
	t.Parallel()
	content := map[string]any{"b": true, "a": "x"}
	digest, err := canon.Digest(content)
	if err != nil {
		t.Fatalf("Digest = %v", err)
	}
	const want = "92f770af21072f89a908e7f233469b01c9c52af3e3bc8078efa1e41f655369e1"
	if digest != want {
		t.Fatalf("digest = %s, want %s", digest, want)
	}
	single, err := canon.Digest(map[string]any{"a": 1})
	if err != nil {
		t.Fatalf("Digest = %v", err)
	}
	const wantSingle = "015abd7f5cc57a2dd94b7590f04ad8084273905ee33ec5cebeae62276a97f862"
	if single != wantSingle {
		t.Fatalf("digest = %s, want %s", single, wantSingle)
	}
}

func decodeContent(t *testing.T, raw string) any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var content any
	if err := decoder.Decode(&content); err != nil {
		t.Fatalf("decode content: %v", err)
	}
	return normalizeContent(t, content)
}

func normalizeContent(t *testing.T, content any) any {
	t.Helper()
	switch value := content.(type) {
	case map[string]any:
		for key, item := range value {
			value[key] = normalizeContent(t, item)
		}
		return value
	case []any:
		for i, item := range value {
			value[i] = normalizeContent(t, item)
		}
		return value
	case json.Number:
		number, err := strconv.ParseInt(string(value), 10, 64)
		if err != nil {
			t.Fatalf("parse integer %q: %v", value, err)
		}
		return number
	default:
		return content
	}
}
