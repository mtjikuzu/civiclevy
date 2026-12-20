package party

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestValidateAddressAcceptsAndRejectsProposedAddress(t *testing.T) {
	t.Parallel()
	pack, err := countrypack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	valid := Address{
		Use:        transferTestPtr("physical"),
		FirstLine:  transferTestPtr("9 South Road"),
		Locality:   transferTestPtr("Town"),
		Region:     transferTestPtr("SOUTH"),
		PostalCode: transferTestPtr("54321"),
		Country:    transferTestPtr("HOME"),
	}
	if issues := ValidateAddress(valid, pack); len(issues) != 0 {
		t.Fatalf("valid address issues = %+v, want none", issues)
	}
	bad := valid
	bad.Country = transferTestPtr("ZZ")
	issues := ValidateAddress(bad, pack)
	if len(issues) == 0 {
		t.Fatal("address with unknown country returned no issues")
	}
	if issues[0].Pointer != "/profile/addresses/0/country" {
		t.Fatalf("unknown country pointer = %q", issues[0].Pointer)
	}
	badPostcode := valid
	badPostcode.PostalCode = transferTestPtr("bad")
	if issues := ValidateAddress(badPostcode, pack); len(issues) == 0 {
		t.Fatal("address with invalid postcode returned no issues")
	}
}

func transferTestPtr(value string) *string { return &value }
