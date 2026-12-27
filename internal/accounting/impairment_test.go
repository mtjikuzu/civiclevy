package accounting

import (
	"errors"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	impairmentTestDay = "2026-01-31"
	impairmentHalf    = "0.50"
)

func impairmentDecimal(t *testing.T, value string) domain.Decimal {
	t.Helper()
	d, err := domain.ParseDecimal(value, 9)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func impairmentPack(bands []countrypack.ImpairmentBand) *countrypack.Pack {
	p := &countrypack.Pack{Currency: "XXX", FractionalDigits: 2, Rounding: domain.HalfUp}
	p.Accounting.Impairment.AgeBands = bands
	return p
}

func TestImpairmentBandAndAgeDays(t *testing.T) {
	t.Parallel()
	bands := []countrypack.ImpairmentBand{
		{FromDays: 0, Rate: impairmentDecimal(t, "0.00")},
		{FromDays: 366, Rate: impairmentDecimal(t, impairmentHalf)},
	}
	for _, tc := range []struct{ age, want int }{{0, 0}, {365, 0}, {366, 1}, {8000, 1}} {
		got, err := impairmentBandIndex(bands, tc.age)
		if err != nil || got != tc.want {
			t.Errorf("band for age %d = %d, %v, want %d", tc.age, got, err, tc.want)
		}
	}
	if _, err := impairmentBandIndex(nil, 0); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("empty bands = %v", err)
	}
	for _, tc := range []struct {
		asOf, dated string
		want        int
	}{
		{impairmentTestDay, "", 0},
		{impairmentTestDay, impairmentTestDay, 0},
		{impairmentTestDay, "2026-03-01", 0},
		{impairmentTestDay, "2024-12-31", 396},
	} {
		got, err := impairmentAgeDays(tc.asOf, tc.dated)
		if err != nil || got != tc.want {
			t.Errorf("age %s to %s = %d, %v, want %d", tc.dated, tc.asOf, got, err, tc.want)
		}
	}
	for _, tc := range [][2]string{{"bad", impairmentTestDay}, {impairmentTestDay, "bad"}} {
		if _, err := impairmentAgeDays(tc[0], tc[1]); err == nil {
			t.Errorf("invalid dates %v accepted", tc)
		}
	}
}

func TestImpairmentAllowanceRoundsOnceByPackPolicy(t *testing.T) {
	t.Parallel()
	p := impairmentPack([]countrypack.ImpairmentBand{
		{FromDays: 0, Rate: impairmentDecimal(t, "0.00")},
		{FromDays: 366, Rate: impairmentDecimal(t, impairmentHalf)},
	})
	got, err := impairmentAllowanceMinor(p, []int64{10_000_000, 10_000_000})
	if err != nil || got != 5_000_000 {
		t.Fatalf("allowance = %d, %v, want 5000000", got, err)
	}
	half := impairmentPack([]countrypack.ImpairmentBand{
		{FromDays: 0, Rate: impairmentDecimal(t, impairmentHalf)},
	})
	if got, err := impairmentAllowanceMinor(half, []int64{5}); err != nil || got != 3 {
		t.Fatalf("half_up allowance = %d, %v, want 3", got, err)
	}
	half.Rounding = domain.HalfEven
	if got, err := impairmentAllowanceMinor(half, []int64{5}); err != nil || got != 2 {
		t.Fatalf("half_even allowance = %d, %v, want 2", got, err)
	}
	half.Rounding = "banker"
	if _, err := impairmentAllowanceMinor(half, []int64{5}); err == nil {
		t.Fatal("unsupported rounding accepted")
	}
	if _, err := impairmentAllowanceMinor(p, []int64{1}); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("band count mismatch = %v", err)
	}
	if _, err := impairmentAllowanceMinor(p, []int64{1, -1}); err == nil {
		t.Fatal("negative arrears accepted")
	}
	missing := impairmentPack([]countrypack.ImpairmentBand{{FromDays: 0}})
	if _, err := impairmentAllowanceMinor(missing, []int64{10}); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("missing rate = %v", err)
	}
	if _, err := impairmentAllowanceMinor(impairmentPack(nil), nil); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("missing bands = %v", err)
	}
}

func TestImpairmentHandlersValidateInstructions(t *testing.T) {
	t.Parallel()
	if got := len(ImpairmentHandlers()); got != 2 {
		t.Fatalf("impairment handlers = %d, want 2", got)
	}
	service, err := NewService(func(string) bool { return true }, ImpairmentHandlers()...)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		in   MovementInstruction
		want error
	}{
		{MovementInstruction{Kind: impairmentKind, Source: accountingSource}, domain.ErrMalformedPayload},
		{MovementInstruction{Kind: impairmentKind, Source: testFiling}, ErrSourceNotAuthorised},
		{MovementInstruction{Kind: impairmentKind, Source: accountingSource, impairment: &impairmentPosting{}}, domain.ErrMalformedPayload},
		{MovementInstruction{Kind: impairmentReversalKind, Source: accountingSource, impairment: &impairmentPosting{}}, domain.ErrMalformedPayload},
	} {
		if err := service.DispatchMovement(t.Context(), tc.in); !errors.Is(err, tc.want) {
			t.Errorf("dispatch %+v = %v, want %v", tc.in, err, tc.want)
		}
	}
	if _, err := impairmentService(&countrypack.Pack{}); err == nil || !strings.Contains(err.Error(), "missing posting rule") {
		t.Fatalf("service without rules = %v", err)
	}
}
