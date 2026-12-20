package party

import (
	"strings"
	"testing"
)

func e7bRelationshipFixture() Relationship {
	return Relationship{
		Kind:           "parent",
		Country:        "AWAY",
		TIN:            "FOREIGN123456789",
		LEI:            "5493001KJTIIGC8Y1R12",
		EffectiveStart: "2026-01-01",
	}
}

func TestE7bRelationshipValidationTable(t *testing.T) {
	t.Parallel()
	pack := e7aPack(t)
	cases := []struct {
		name    string
		mutate  func(*Profile)
		pointer string
		reason  string
	}{
		{name: "valid foreign parent", mutate: func(*Profile) {}},
		{name: "valid with end date", mutate: func(p *Profile) {
			p.Relationships[0].EffectiveEnd = "2026-05-01"
		}},
		{name: "trims kind and country", mutate: func(p *Profile) {
			p.Relationships[0].Kind = "  parent "
			p.Relationships[0].Country = " AWAY "
		}},
		{name: "normalises tin", mutate: func(p *Profile) {
			p.Relationships[0].TIN = "foreign 123-456 789"
		}},
		{name: "normalises lei", mutate: func(p *Profile) {
			p.Relationships[0].LEI = "5493001kjt-iigc8y1r12"
		}},
		{name: "empty lei allowed", mutate: func(p *Profile) {
			p.Relationships[0].LEI = ""
		}},
		{name: "unknown kind", mutate: func(p *Profile) {
			p.Relationships[0].Kind = "supplier"
		}, pointer: "/profile/relationships/0/kind", reason: "unknown_code"},
		{name: "unknown country", mutate: func(p *Profile) {
			p.Relationships[0].Country = "ZZ"
		}, pointer: "/profile/relationships/0/country", reason: "unknown_code"},
		{name: "blank tin", mutate: func(p *Profile) {
			p.Relationships[0].TIN = "   "
		}, pointer: "/profile/relationships/0/tin", reason: "blank"},
		{name: "tin invalid character", mutate: func(p *Profile) {
			p.Relationships[0].TIN = "ABC/123"
		}, pointer: "/profile/relationships/0/tin", reason: "invalid_format"},
		{name: "tin too long", mutate: func(p *Profile) {
			p.Relationships[0].TIN = strings.Repeat("A", 41)
		}, pointer: "/profile/relationships/0/tin", reason: "too_long"},
		{name: "blank lei rejected", mutate: func(p *Profile) {
			p.Relationships[0].LEI = "   "
		}, pointer: "/profile/relationships/0/lei", reason: "blank"},
		{name: "lei invalid character", mutate: func(p *Profile) {
			p.Relationships[0].LEI = "ABC/123"
		}, pointer: "/profile/relationships/0/lei", reason: "invalid_format"},
		{name: "lei wrong format", mutate: func(p *Profile) {
			p.Relationships[0].LEI = "SHORTLEI"
		}, pointer: "/profile/relationships/0/lei", reason: "invalid_format"},
		{name: "missing effective start", mutate: func(p *Profile) {
			p.Relationships[0].EffectiveStart = ""
		}, pointer: "/profile/relationships/0/effective_start", reason: "invalid_date"},
		{name: "invalid effective start", mutate: func(p *Profile) {
			p.Relationships[0].EffectiveStart = "2026-02-30"
		}, pointer: "/profile/relationships/0/effective_start", reason: "invalid_date"},
		{name: "invalid effective end", mutate: func(p *Profile) {
			p.Relationships[0].EffectiveEnd = "2026-13-01"
		}, pointer: "/profile/relationships/0/effective_end", reason: "invalid_date"},
		{name: "effective end equals start", mutate: func(p *Profile) {
			p.Relationships[0].EffectiveEnd = "2026-01-01"
		}, pointer: "/profile/relationships/0/effective_end", reason: "invalid_date"},
		{name: "effective end before start", mutate: func(p *Profile) {
			p.Relationships[0].EffectiveEnd = "2025-12-31"
		}, pointer: "/profile/relationships/0/effective_end", reason: "invalid_date"},
		{name: "duplicate relationship", mutate: func(p *Profile) {
			p.Relationships = append(p.Relationships, e7bRelationshipFixture())
		}, pointer: "/profile/relationships/1", reason: "duplicate"},
		{name: "distinct kinds share counterparty", mutate: func(p *Profile) {
			second := e7bRelationshipFixture()
			second.Kind = "subsidiary"
			p.Relationships = append(p.Relationships, second)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			profile := Profile{Relationships: []Relationship{e7bRelationshipFixture()}}
			tc.mutate(&profile)
			issues := issueList{}
			validateRelationships(&profile, pack, &issues)
			if tc.pointer == "" {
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

func TestE7bRelationshipValidationNormalisesValues(t *testing.T) {
	t.Parallel()
	pack := e7aPack(t)
	profile := Profile{Relationships: []Relationship{{
		Kind:           "  vat_group ",
		Country:        " HOME ",
		TIN:            "00000001 1",
		LEI:            "5493001kjt-iigc8y1r12",
		EffectiveStart: "2026-01-01",
	}}}
	issues := issueList{}
	validateRelationships(&profile, pack, &issues)
	if len(issues) != 0 {
		t.Fatalf("issues = %+v, want none", issues)
	}
	rel := profile.Relationships[0]
	if rel.Kind != "vat_group" || rel.Country != "HOME" || rel.TIN != "000000011" || rel.LEI != "5493001KJTIIGC8Y1R12" {
		t.Fatalf("normalised relationship = %+v", rel)
	}
}

func TestE7bRelationshipValidationMultipleErrors(t *testing.T) {
	t.Parallel()
	pack := e7aPack(t)
	profile := Profile{Relationships: []Relationship{{
		Kind:           "unknown",
		Country:        "ZZ",
		TIN:            "",
		LEI:            "BAD/LEI",
		EffectiveStart: "not-a-date",
		EffectiveEnd:   "also-not-a-date",
	}}}
	issues := issueList{}
	validateRelationships(&profile, pack, &issues)
	for _, want := range []struct{ pointer, reason string }{
		{"/profile/relationships/0/kind", "unknown_code"},
		{"/profile/relationships/0/country", "unknown_code"},
		{"/profile/relationships/0/tin", "blank"},
		{"/profile/relationships/0/lei", "invalid_format"},
		{"/profile/relationships/0/effective_start", "invalid_date"},
		{"/profile/relationships/0/effective_end", "invalid_date"},
	} {
		if !hasIssue(issues, want.pointer, want.reason) {
			t.Fatalf("issues = %+v, want %s/%s", issues, want.pointer, want.reason)
		}
	}
}
