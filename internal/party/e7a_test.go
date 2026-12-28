package party

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func e7aPack(t *testing.T) *countrypack.Pack {
	t.Helper()
	pack, err := testpack.Default(clock.NewFixedClock(fixedInstant))
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	return pack
}

func TestE7aTradingNameValidation(t *testing.T) {
	t.Parallel()
	pack := e7aPack(t)
	cases := []struct {
		names    []string
		pointer  string
		reason   string
		require  bool
		noIssues bool
	}{
		{names: []string{"Exco"}, noIssues: true},
		{names: []string{"Exco", "exco"}, pointer: "/profile/trading_names/1", reason: "duplicate"},
		{names: []string{"   "}, pointer: "/profile/trading_names/0", reason: "blank"},
		{names: []string{"Exco\n"}, pointer: "/profile/trading_names/0", reason: "invalid_characters"},
	}
	for _, tc := range cases {
		profile := Profile{TradingNames: tc.names}
		issues := issueList{}
		validateTradingNames(&profile, &issues)
		if tc.noIssues {
			if len(issues) != 0 {
				t.Fatalf("names %v issues = %+v", tc.names, issues)
			}
			continue
		}
		if !hasIssue(issues, tc.pointer, tc.reason) {
			t.Fatalf("names %v issues = %+v, want %s/%s", tc.names, issues, tc.pointer, tc.reason)
		}
	}
	_ = pack
}

func hasIssue(issues issueList, pointer, reason string) bool {
	for _, issue := range issues {
		if issue.Pointer == pointer && issue.Reason == reason {
			return true
		}
	}
	return false
}

func e7aBranchFixture() Branch {
	use := addressPhysical
	return Branch{
		Address: &Address{
			Use: &use, FirstLine: strPtr("1 Outlet Road"), Locality: strPtr("Town"),
			Region: strPtr("NORTH"), PostalCode: strPtr("12345"), Country: strPtr("HOME"),
		},
		District: strPtr("DIST-A"), Location: strPtr("Outlet 1"), Activity: strPtr("Retail"),
		Contact: &Contact{Email: strPtr("outlet@example.test"), Phone: strPtr("+12345678")},
	}
}

func strPtr(v string) *string { return &v }

func TestE7aBranchValidation(t *testing.T) {
	t.Parallel()
	pack := e7aPack(t)
	assertE7aBranchIssuesIsolated(t, pack)
	assertE7aBranchCases(t, pack)
	assertE7aBranchAddressCases(t, pack)
}

type e7aBranchCase struct {
	name    string
	mutate  func(*Profile)
	pointer string
	reason  string
}

func assertE7aBranchIssuesIsolated(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	profile := &Profile{ResidenceStatus: strPtr(residenceResident), ResidenceCountry: strPtr(countryHome), Branches: []Branch{e7aBranchFixture()}}
	issues := ValidateProfile(kindOrganisation, purposeFull, profile, pack, "2026-12-15")
	if hasIssue(issueList(issues), "/profile/branches/0/location", "x") || len(issues) == 0 {
		return
	}
	for _, issue := range issues {
		if issue.Pointer == "/profile/branches/0" || issue.Pointer == "/profile/branches/0/location" {
			t.Fatalf("unexpected branch issue %+v", issue)
		}
	}
}

func e7aBranchCases() []e7aBranchCase {
	return []e7aBranchCase{
		{name: "missing address", mutate: func(p *Profile) { p.Branches[0].Address = nil }, pointer: "/profile/branches/0/address", reason: "missing"},
		{name: "duplicate address", mutate: func(p *Profile) { p.Branches = append(p.Branches, e7aBranchFixture()) }, pointer: "/profile/branches/1/address", reason: "duplicate"},
		{name: "unknown district", mutate: func(p *Profile) { p.Branches[0].District = strPtr("ZZZ") }, pointer: "/profile/branches/0/district", reason: "unknown_code"},
		{name: "blank district", mutate: func(p *Profile) { p.Branches[0].District = strPtr(" ") }, pointer: "/profile/branches/0/district", reason: "blank"},
		{name: "blank location", mutate: func(p *Profile) { p.Branches[0].Location = strPtr(" ") }, pointer: "/profile/branches/0/location", reason: "blank"},
		{name: "blank activity", mutate: func(p *Profile) { p.Branches[0].Activity = strPtr(" ") }, pointer: "/profile/branches/0/activity", reason: "blank"},
		{name: "missing contact", mutate: func(p *Profile) { p.Branches[0].Contact = nil }, pointer: "/profile/branches/0/contact", reason: "missing"},
		{name: "contact no channel", mutate: func(p *Profile) { p.Branches[0].Contact = &Contact{} }, pointer: "/profile/branches/0/contact", reason: "missing"},
		{name: "bad email", mutate: func(p *Profile) { p.Branches[0].Contact.Email = strPtr("not-email") }, pointer: "/profile/branches/0/contact/email", reason: "invalid_format"},
		{name: "bad phone", mutate: func(p *Profile) { p.Branches[0].Contact.Phone = strPtr("123") }, pointer: "/profile/branches/0/contact/phone", reason: "invalid_format"},
		{name: "unknown type", mutate: func(p *Profile) { p.Branches[0].TypeReference = strPtr("unknown") }, pointer: "/profile/branches/0/type_reference", reason: "unknown_code"},
		{name: "blank type", mutate: func(p *Profile) { p.Branches[0].TypeReference = strPtr(" ") }, pointer: "/profile/branches/0/type_reference", reason: "blank"},
		{name: "valid type", mutate: func(p *Profile) { p.Branches[0].TypeReference = strPtr("vat") }, pointer: "", reason: ""},
	}
}

func assertE7aBranchCases(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	for _, tc := range e7aBranchCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertE7aBranchCase(t, pack, tc)
		})
	}
}

func assertE7aBranchCase(t *testing.T, pack *countrypack.Pack, tc e7aBranchCase) {
	t.Helper()
	profile := Profile{Branches: []Branch{e7aBranchFixture()}}
	tc.mutate(&profile)
	issues := issueList{}
	validateBranches(&profile, pack, &issues)
	if tc.pointer == "" {
		if len(issues) != 0 {
			t.Fatalf("issues = %+v, want none", issues)
		}
		return
	}
	if !hasIssue(issues, tc.pointer, tc.reason) {
		t.Fatalf("issues = %+v, want %s/%s", issues, tc.pointer, tc.reason)
	}
}

func assertE7aBranchAddressCases(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	cases := []struct {
		name   string
		mutate func(*Address)
	}{
		{name: "nil use defaults to physical", mutate: func(a *Address) { a.Use = nil }},
		{name: "invalid address reports issue", mutate: func(a *Address) { a.Locality = strPtr(" ") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assertE7aBranchAddressCase(t, pack, tc.name, tc.mutate)
		})
	}
}

func assertE7aBranchAddressCase(t *testing.T, pack *countrypack.Pack, name string, mutate func(*Address)) {
	t.Helper()
	branch := e7aBranchFixture()
	mutate(branch.Address)
	profile := Profile{Branches: []Branch{branch}}
	issues := issueList{}
	validateBranches(&profile, pack, &issues)
	if name == "nil use defaults to physical" {
		if len(issues) != 0 {
			t.Fatalf("issues = %+v, want none", issues)
		}
		if branch.Address.Use == nil || *branch.Address.Use != addressPhysical {
			t.Fatalf("use = %v, want %q", branch.Address.Use, addressPhysical)
		}
		return
	}
	if !hasIssue(issues, "/profile/branches/0/address/first_line", "blank") && len(issues) == 0 {
		t.Fatalf("issues = %+v, want address issue", issues)
	}
}
