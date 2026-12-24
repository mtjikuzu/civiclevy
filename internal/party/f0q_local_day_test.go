package party

import (
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestF0qCaptureDueDateUsesLocalDay(t *testing.T) {
	t.Parallel()

	pack := &countrypack.Pack{Timezone: "Etc/GMT-2"}
	pack.Processing.CaptureDays = 2
	created := time.Date(2027, time.January, 20, 22, 0, 1, 0, time.UTC)
	if got := CaptureDueDate("", created, pack); got != "2027-01-23" {
		t.Fatalf("CaptureDueDate = %q, want 2027-01-23", got)
	}
	if got := CaptureDueDate("2027-01-30", created, pack); got != "2027-01-30" {
		t.Fatalf("stored CaptureDueDate = %q, want 2027-01-30", got)
	}
}
