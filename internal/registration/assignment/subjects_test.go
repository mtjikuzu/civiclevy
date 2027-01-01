package assignment

import (
	"context"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func TestSubjectsConcealUnknownAssignments(t *testing.T) {
	t.Parallel()
	db := storetest.NewRegistry(t)
	links := []domain.OfficeSubject{{Reference: "event", Registration: "absent"}}
	for _, office := range []string{"", "A"} {
		if ids, err := Subjects(t.Context(), db, office, links); err != nil || len(ids) != 0 {
			t.Fatalf("unknown registration: %v, %v", ids, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Subjects(ctx, db, "A", links); err == nil {
		t.Fatal("ignored lookup failure")
	}
}
