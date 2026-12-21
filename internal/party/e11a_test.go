package party

import (
	"strings"
	"testing"
)

func TestE11aTaxResidencyValidationTable(t *testing.T) {
	t.Parallel()
	pack := e7aPack(t)
	base := func() TaxResidency {
		return TaxResidency{Country: "NA", TIN: "AWAYTIN0001", EffectiveStart: "2026-01-01"}
	}
	cases := []struct {
		name        string
		residencies []TaxResidency
		pointer     string
		reason      string
		noIssues    bool
	}{
		{name: "valid with end", residencies: []TaxResidency{{
			Country: "NA", TIN: "AWAYTIN0001", EffectiveStart: "2026-01-01", EffectiveEnd: "2026-06-01",
		}}, noIssues: true},
		{name: "blank country", residencies: []TaxResidency{func() TaxResidency {
			r := base()
			r.Country = ""
			return r
		}()}, pointer: "/profile/tax_residencies/0/country", reason: "missing"},
		{name: "unknown country", residencies: []TaxResidency{func() TaxResidency {
			r := base()
			r.Country = "ZZ"
			return r
		}()}, pointer: "/profile/tax_residencies/0/country", reason: "unknown_code"},
		{name: "home country", residencies: []TaxResidency{func() TaxResidency {
			r := base()
			r.Country = "HOME"
			return r
		}()}, pointer: "/profile/tax_residencies/0/country", reason: "not_allowed"},
		{name: "blank tin", residencies: []TaxResidency{func() TaxResidency {
			r := base()
			r.TIN = "   "
			return r
		}()}, pointer: "/profile/tax_residencies/0/tin", reason: "blank"},
		{name: "invalid tin character", residencies: []TaxResidency{func() TaxResidency {
			r := base()
			r.TIN = "BAD/TIN"
			return r
		}()}, pointer: "/profile/tax_residencies/0/tin", reason: "invalid_format"},
		{name: "too long tin", residencies: []TaxResidency{func() TaxResidency {
			r := base()
			r.TIN = strings.Repeat("A", 41)
			return r
		}()}, pointer: "/profile/tax_residencies/0/tin", reason: "too_long"},
		{name: "invalid start", residencies: []TaxResidency{func() TaxResidency {
			r := base()
			r.EffectiveStart = "2026-02-30"
			return r
		}()}, pointer: "/profile/tax_residencies/0/effective_start", reason: "invalid_date"},
		{name: "invalid end format", residencies: []TaxResidency{func() TaxResidency {
			r := base()
			r.EffectiveEnd = "not-a-date"
			return r
		}()}, pointer: "/profile/tax_residencies/0/effective_end", reason: "invalid_date"},
		{name: "end before start", residencies: []TaxResidency{func() TaxResidency {
			r := base()
			r.EffectiveEnd = "2025-12-31"
			return r
		}()}, pointer: "/profile/tax_residencies/0/effective_end", reason: "invalid_date"},
		{name: "duplicate", residencies: []TaxResidency{base(), base()},
			pointer: "/profile/tax_residencies/1", reason: "duplicate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			profile := Profile{TaxResidencies: tc.residencies}
			issues := issueList{}
			validateTaxResidencies(&profile, pack, &issues)
			if tc.noIssues {
				if len(issues) != 0 {
					t.Fatalf("issues = %+v, want none", issues)
				}
				return
			}
			if !hasIssue(issues, tc.pointer, tc.reason) {
				t.Fatalf("issues = %+v, want %s/%s", issues, tc.pointer, tc.reason)
			}
		})
	}
}

func TestE11aTaxResidencyValidationNormalisesValues(t *testing.T) {
	t.Parallel()
	pack := e7aPack(t)
	profile := Profile{TaxResidencies: []TaxResidency{{
		Country: " NA ", TIN: "away-tin 0001", EffectiveStart: "2026-01-01",
	}}}
	issues := issueList{}
	validateTaxResidencies(&profile, pack, &issues)
	if len(issues) != 0 {
		t.Fatalf("issues = %+v, want none", issues)
	}
	r := profile.TaxResidencies[0]
	if r.Country != "NA" || r.TIN != "AWAYTIN0001" {
		t.Fatalf("normalised residency = %+v", r)
	}
}

func TestE11aCRSClassificationValidationTable(t *testing.T) {
	t.Parallel()
	pack := e7aPack(t)
	cases := []struct {
		name     string
		kind     string
		value    *string
		pointer  string
		reason   string
		noIssues bool
	}{
		{name: "absent", kind: kindOrganisation, noIssues: true},
		{name: "blank", kind: kindOrganisation, value: stringPtrForTest("   "),
			pointer: "/profile/crs_classification", reason: "blank"},
		{name: "individual not allowed", kind: kindIndividual, value: stringPtrForTest("active_nfe"),
			pointer: "/profile/crs_classification", reason: "not_allowed"},
		{name: "unknown code", kind: kindOrganisation, value: stringPtrForTest("unknown_crs"),
			pointer: "/profile/crs_classification", reason: "unknown_code"},
		{name: "financial institution", kind: kindOrganisation, value: stringPtrForTest("financial_institution"), noIssues: true},
		{name: "passive NFE", kind: kindOrganisation, value: stringPtrForTest("passive_nfe"), noIssues: true},
		{name: "configured code", kind: kindOrganisation, value: stringPtrForTest("active_nfe"), noIssues: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			profile := Profile{CRSClassification: tc.value}
			issues := issueList{}
			validateCRSClassification(&profile, tc.kind, pack, &issues)
			if tc.noIssues {
				if len(issues) != 0 {
					t.Fatalf("issues = %+v, want none", issues)
				}
				return
			}
			if !hasIssue(issues, tc.pointer, tc.reason) {
				t.Fatalf("issues = %+v, want %s/%s", issues, tc.pointer, tc.reason)
			}
		})
	}
}

func TestE11aProfileLEIValidationChecksDigits(t *testing.T) {
	t.Parallel()
	pack := e7aPack(t)
	profile := Profile{LEI: stringPtrForTest("TEST00SYNTHETICAAA23")}
	issues := issueList{}
	validateLEI(&profile, pack, &issues)
	if !hasIssue(issues, "/profile/lei", "invalid_checksum") {
		t.Fatalf("issues = %+v, want invalid_checksum at /profile/lei", issues)
	}
	valid := Profile{LEI: stringPtrForTest("TEST00SYNTHETICAAA22")}
	issues = issueList{}
	validateLEI(&valid, pack, &issues)
	if len(issues) != 0 {
		t.Fatalf("valid LEI issues = %+v, want none", issues)
	}
}
