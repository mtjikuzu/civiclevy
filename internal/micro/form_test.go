package micro

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestFormMapsPackFieldsToDraftWithoutLosingAnswers(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	pack.Contact.Required = countrypack.ContactBoth
	profile := NewDraft()["profile"].(map[string]any)
	for _, f := range Fields(pack) {
		if f.Label == "" {
			t.Fatalf("missing label for %s", f.Key)
		}
		if (f.Key == "region" || f.Key == "primary_sector") && len(f.Choices) == 0 {
			t.Fatalf("no choices for %s", f.Key)
		}
		f.Target(profile)[f.Key] = f.Label
	}
	contact := profile["contact"].(map[string]any)
	address := profile[addressKey].([]any)[0].(map[string]any)
	identity := profile["identity"].(map[string]any)
	if contact["phone"] == nil || contact["email"] == nil || identity["document_number"] == nil || identity["document_kind"] != "card" || address["region"] == nil || address["postal_code"] == nil || profile[EmployeeCount] == nil {
		t.Fatal("missing pack fields or declaration defaults")
	}
	delete(profile, addressKey)
	for _, f := range Fields(pack) {
		if f.group == addressKey && f.Target(profile) != nil {
			t.Fatal("accepted missing address")
		}
	}
}
