package party

import "testing"

func TestE7gBranchSnapshot(t *testing.T) {
	t.Parallel()
	pack := e7aPack(t)
	valid := Branch{Reference: "BR1", Name: "Shop", OpeningDate: "2025-03-01", Main: true, EstablishmentCategory: strPtr("outlet")}
	for _, tc := range []struct {
		edit          func(*Branch)
		field, reason string
	}{
		{func(b *Branch) { b.Name = " " }, "/name", "blank"},
		{func(b *Branch) { b.Reference = " BR1" }, "/reference", "invalid_format"},
		{func(b *Branch) { b.EstablishmentCategory = strPtr("unknown") }, "/establishment_category", "unknown_code"},
		{func(b *Branch) { b.OpeningDate = "2025-02-29" }, openingPath, "invalid_date"},
		{func(b *Branch) { b.ClosingReason = "Moved" }, closingPath, "missing"},
		{func(b *Branch) { b.ClosingDate = b.OpeningDate }, closingPath, "invalid_date"},
		{func(b *Branch) { b.ClosingDate = "2025-03-02" }, "/main", "not_allowed"},
		{func(b *Branch) { b.ClosingDate = "2025-03-02"; b.ReopeningReason = "Open" }, reopenPath, "not_allowed"},
		{func(b *Branch) { b.ReopeningReason = "Open" }, "", "not_allowed"},
	} {
		b := valid
		tc.edit(&b)
		var issues issueList
		validateEstablishments([]Branch{b}, purposeFull, pack, &issues)
		if !hasIssue(issues, branchPath(0)+tc.field, tc.reason) {
			t.Errorf("%s: %+v", tc.field, issues)
		}
	}
	var issues issueList
	validateEstablishments([]Branch{valid, valid}, purposeFull, pack, &issues)
	if !hasIssue(issues, branchesPath, "invalid_main") || !hasIssue(issues, branchPath(1)+"/reference", "duplicate") {
		t.Fatalf("duplicates: %+v", issues)
	}
}

func TestE7gBranchTransitions(t *testing.T) {
	t.Parallel()
	open := Branch{Reference: "BR1", OpeningDate: "2025-03-01"}
	closed := open
	closed.ClosingDate, closed.ClosingReason = "2025-03-02", "Moved"
	reopened := open
	reopened.ReopeningReason = "Returned"
	changed := closed
	changed.ClosingReason = "Other"
	redated := open
	redated.OpeningDate = "2025-01-01"
	for _, tc := range []struct {
		base, next []Branch
		valid      bool
	}{
		{nil, []Branch{open}, true},
		{nil, []Branch{closed}, false},
		{[]Branch{open}, nil, false},
		{[]Branch{open}, []Branch{redated}, false},
		{[]Branch{open}, []Branch{closed}, true},
		{[]Branch{closed}, []Branch{closed}, true},
		{[]Branch{closed}, []Branch{changed}, false},
		{[]Branch{closed}, []Branch{open}, false},
		{[]Branch{closed}, []Branch{reopened}, true},
		{[]Branch{open}, []Branch{reopened}, false},
		{[]Branch{reopened}, []Branch{reopened}, true},
	} {
		var issues issueList
		validateBranchChanges(tc.base, tc.next, &issues)
		if (len(issues) == 0) != tc.valid {
			t.Errorf("from %+v to %+v: %+v", tc.base, tc.next, issues)
		}
	}
}

func TestE7gBranchHistoryIsScopedToParty(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	const ref = "party-branch"
	seedApprovedParty(t, s, ref)
	_, err := s.store.Exec(t.Context(), `INSERT INTO party_profile_version (party,revision,profile,recorded_at)
 VALUES ($1,2,'{"branches":[{"reference":"BR1"}]}',$2)`, ref, fixedInstant)
	if err != nil {
		t.Fatal(err)
	}
	proposed := Profile{Branches: []Branch{{Reference: "BR1"}}}
	if err := CheckAmendmentHistory(t.Context(), s.store, ref, Profile{}, proposed); err == nil {
		t.Fatal("retired reference accepted")
	}
	if err := CheckAmendmentHistory(t.Context(), s.store, ref, proposed, proposed); err != nil {
		t.Fatal(err)
	}
	if err := CheckAmendmentHistory(t.Context(), s.store, "another-party", Profile{}, proposed); err != nil {
		t.Fatal(err)
	}
}
