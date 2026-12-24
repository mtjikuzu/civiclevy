package filing

import (
	"errors"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestF5aListWorkServiceGuards(t *testing.T) {
	t.Parallel()
	checker := auth.Principal{ID: "checker", Roles: []auth.Role{auth.RoleChecker}}
	applicant := auth.Principal{ID: "applicant", Roles: []auth.Role{auth.RoleApplicant}}
	if _, err := (&RequestService{}).ListWork(t.Context(), applicant, ""); err == nil {
		t.Fatal("applicant work list accepted")
	}
	if _, err := (&RequestService{}).ListWork(t.Context(), checker, ""); err == nil {
		t.Fatal("missing store accepted")
	}
	if _, err := (&RequestService{store: &store.Store{}}).ListWork(
		t.Context(), checker, ""); err == nil {
		t.Fatal("missing pack accepted")
	}
	pack := f2gInternalPack(t)
	for _, tc := range []struct {
		kind string
		ok   bool
	}{
		{"", true},
		{"extension", true},
		{"missing", false},
	} {
		if err := validateWorkKind(pack, tc.kind); (err == nil) != tc.ok {
			t.Fatalf("validateWorkKind(%q) = %v, want ok=%v", tc.kind, err, tc.ok)
		}
	}
}

func TestF5aWorkAgeAndBuildErrors(t *testing.T) {
	t.Parallel()
	pack := f2gInternalPack(t)
	now := time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	age, err := workAgeDays(now, now.Add(-72*time.Hour), pack)
	if err != nil || age != 3 {
		t.Fatalf("workAgeDays = %d, %v; want 3", age, err)
	}
	age, err = workAgeDays(now, now.Add(24*time.Hour), pack)
	if err != nil || age != 0 {
		t.Fatalf("future workAgeDays = %d, %v; want 0", age, err)
	}
	badPack := &countrypack.Pack{Timezone: "Invalid/Zone"}
	if _, err := workAgeDays(now, now, badPack); err == nil {
		t.Fatal("invalid timezone accepted")
	}
	row := workRequestRow{req: Request{Reference: "request-1", Kind: "extension",
		SubjectKind: "obligation", SubjectReference: "ob-1", SubjectRevision: 1,
		ProposedBy: "maker", Office: "A"}}
	checker := auth.Principal{ID: "checker", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"}}
	if _, err := buildWorkItem(checker, row, nil, now, badPack); err == nil {
		t.Fatal("buildWorkItem accepted invalid timezone")
	}
	if _, err := buildWorkItem(checker, row, nil, now, pack); err == nil {
		t.Fatal("buildWorkItem accepted malformed schedule")
	}
}

func TestF5aWorkMayDecideBranches(t *testing.T) {
	t.Parallel()
	pack := f2gInternalPack(t)
	checker := auth.Principal{ID: "checker", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"}}
	row := workRequestRow{
		req: Request{Reference: "request-1", Kind: "extension", SubjectKind: "obligation",
			SubjectReference: "ob-1", SubjectRevision: 1, ProposedBy: "maker", Office: "A",
			Schedule: []byte(`{"chain":[{"role":"checker","minimum":1}]}`)},
		subjectOffice: "A", subjectSegment: "small",
	}
	may, reason, err := workMayDecide(checker, row, nil, pack)
	if err != nil || !may || reason != "" {
		t.Fatalf("baseline may_decide = %v %q %v", may, reason, err)
	}
	outOfScope := checker
	outOfScope.Office = "B"
	may, reason, err = workMayDecide(outOfScope, row, nil, pack)
	if err != nil || may || reason != string(domain.ReasonOfficeScope) {
		t.Fatalf("out-of-scope may_decide = %v %q %v", may, reason, err)
	}
	badSchedule := row
	badSchedule.req.Schedule = []byte("{")
	if _, _, err := workMayDecide(checker, badSchedule, nil, pack); err == nil {
		t.Fatal("bad schedule accepted")
	}
	if _, _, err := workMayDecide(checker, row,
		[]storedVote{{level: 1, voter: "other", decision: "reject"}}, pack); err == nil {
		t.Fatal("rejected vote accepted")
	}
	if _, _, err := workMayDecide(checker, row,
		[]storedVote{{level: 1, voter: "maker", decision: "approve"}}, pack); err == nil {
		t.Fatal("maker vote accepted")
	}
	may, reason, err = workMayDecide(checker, row,
		[]storedVote{{level: 1, voter: "other", decision: "approve"}}, pack)
	if err != nil || may || reason != string(domain.ReasonInvalidState) {
		t.Fatalf("complete chain may_decide = %v %q %v", may, reason, err)
	}
	twoVotes := row
	twoVotes.req.Schedule = []byte(`{"chain":[{"role":"checker","minimum":2}]}`)
	may, reason, err = workMayDecide(checker, twoVotes,
		[]storedVote{{level: 1, voter: "checker", decision: "approve"}}, pack)
	if err != nil || may || reason != string(domain.ReasonInvalidState) {
		t.Fatalf("repeat voter may_decide = %v %q %v", may, reason, err)
	}
}

func TestF5aWorkMayDecideRejectsCorruptVotes(t *testing.T) {
	t.Parallel()
	pack := f2gInternalPack(t)
	checker := auth.Principal{ID: "checker", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"}}
	row := workRequestRow{
		req: Request{Reference: "request-1", Kind: "extension", SubjectKind: "obligation",
			SubjectReference: "ob-1", SubjectRevision: 1, ProposedBy: "maker", Office: "A",
			Schedule: []byte(`{"chain":[{"role":"checker","minimum":1}]}`)},
		subjectOffice: "A", subjectSegment: "small",
	}
	_, _, err := workMayDecide(checker, row,
		[]storedVote{{level: 2, voter: "other", decision: "approve"}}, pack)
	if err == nil || errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("corrupt vote error = %v", err)
	}
}
