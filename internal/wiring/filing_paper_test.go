package wiring

import (
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func TestFilingPaperCaptureOfficersFollowsSyntheticTable(t *testing.T) {
	t.Parallel()
	if got := filingPaperCaptureOfficers(func(string) string { return "" }); len(got) != 0 {
		t.Fatalf("disabled synthetic capture officers = %+v, want empty", got)
	}
	getenv := func(key string) string {
		if key == SyntheticPrincipalsEnv {
			return "enabled"
		}
		return ""
	}
	officers := filingPaperCaptureOfficers(getenv)
	var ids []string
	for _, officer := range officers {
		if !officer.HasRole(auth.Role("capture_officer")) {
			t.Fatalf("capture officers include non-capture role: %+v", officer)
		}
		ids = append(ids, string(officer.ID))
	}
	slices.Sort(ids)
	want := []string{"principal-capture-a", "principal-capture-b"}
	if !slices.Equal(ids, want) {
		t.Fatalf("synthetic capture officers = %v, want %v", ids, want)
	}
	if newFilingPaperBatches(nil, nil, nil, officers) != nil {
		t.Fatal("nil store produced a paper batch service")
	}
}
