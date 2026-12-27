package countrypack

import (
	"slices"
	"strings"
	"testing"
)

func TestStatementDeliveryChannelsValidate(t *testing.T) {
	t.Parallel()
	p, err := Default(testClock())
	if err != nil {
		t.Fatal(err)
	}
	for _, channel := range []string{"portal", "email", "post", "print"} {
		if !slices.Contains(p.Accounting.Statements.DeliveryChannels, channel) {
			t.Fatalf("missing reference statement channel %q", channel)
		}
	}
	for _, channels := range [][]string{{}, {"fax"}, {"post", "post"}} {
		_, err := loadMutated(t, func(m map[string]any) {
			obj(obj(m, "accounting"), "statements")["deliveryChannels"] = channels
		})
		if err == nil || !strings.Contains(err.Error(), "accounting.statements.deliveryChannels") {
			t.Fatalf("channels %v: got %v", channels, err)
		}
	}
}
