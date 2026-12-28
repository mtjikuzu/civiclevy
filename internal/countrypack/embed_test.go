package countrypack

import (
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func TestDefaultClonesPackAndChecksClock(t *testing.T) {
	t.Parallel()
	first, err := Default(testClock())
	if err != nil {
		t.Fatalf("Default = %v", err)
	}
	first.Edition = "MUTATED"
	first.Sectors = append(first.Sectors, Sector{Code: "9999", Label: "Mutated"})
	first.Notices["mutated"] = NoticeFamily{}

	second, err := Default(testClock())
	if err != nil {
		t.Fatalf("second Default = %v", err)
	}
	if second.Edition == "MUTATED" {
		t.Fatal("Default returned a shared pack")
	}
	for _, sector := range second.Sectors {
		if sector.Code == "9999" {
			t.Fatal("Default shared the sectors slice")
		}
	}
	if _, ok := second.Notices["mutated"]; ok {
		t.Fatal("Default shared the notices map")
	}

	future := clock.NewFixedClock(time.Date(2036, time.January, 1, 12, 0, 0, 0, time.UTC))
	if _, err := Default(future); err == nil || !strings.Contains(err.Error(), "edition") {
		t.Fatalf("Default with inactive clock error = %v, want edition failure", err)
	}
}
