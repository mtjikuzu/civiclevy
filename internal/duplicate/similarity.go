package duplicate

import (
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// Compare Soundex per word so a shared first name cannot mask different surnames.
func sameSound(a, b string) bool {
	left, right := strings.Fields(a), strings.Fields(b)
	if len(left) != len(right) {
		return false
	}
	for i, word := range left {
		if word == right[i] {
			continue
		}
		if code := soundex(word); code == "" || code != soundex(right[i]) {
			return false
		}
	}
	return true
}

// Soundex uses the first letter and three consonant groups. Non-Latin
// words and numbers fall back to the Unicode similarity comparison.
func soundex(word string) string {
	const groups = "01230120022455012623010202"
	if word == "" || strings.Trim(word, "abcdefghijklmnopqrstuvwxyz") != "" {
		return ""
	}
	code := [4]byte{word[0], '0', '0', '0'}
	prev := groups[word[0]-'a']
	next := 1
	for i := 1; i < len(word) && next < len(code); i++ {
		ch := word[i]
		if ch == 'h' || ch == 'w' {
			continue
		}
		group := groups[ch-'a']
		if group != '0' && group != prev {
			code[next] = group
			next++
		}
		prev = group
	}
	return string(code[:])
}

func corroboratingFields(r countrypack.SimilarityRules, s Subject, c Reservation) []NameFieldScore {
	var fields []NameFieldScore
	add := func(field, a, b string, weight int) {
		if a == "" || b == "" {
			return
		}
		if a != b {
			weight = 0
		}
		fields = append(fields, NameFieldScore{Field: field, ApplicationValue: a, CandidateValue: b, Score: weight})
	}
	switch s.Kind {
	case KindIndividual:
		// Keep legacy name-only scoring unless both profiles supply gender.
		if s.Gender != "" && c.Gender != "" {
			add("birth_date", s.BirthDate, c.BirthDate, r.BirthDateWeight)
			add("gender", s.Gender, c.Gender, r.GenderWeight)
		}
	case KindOrganisation:
		// Registration and trade numbers are alternative evidence, never cumulative.
		number := normalizeScreeningKey(s.Number)
		if number != "" && number == c.Key.Number {
			add(CompanyDocumentKind, number, c.Key.Number, r.NumberWeight)
		} else {
			add("trade_number", normalizeScreeningKey(s.TradeNumber), normalizeScreeningKey(c.TradeNumber), r.NumberWeight)
		}
	}
	return fields
}
