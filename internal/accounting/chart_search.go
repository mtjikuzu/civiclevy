package accounting

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
)

const (
	exactCode = iota
	codePrefix
	exactWords
	nearWords
	noMatch
)

// searchChart ranks a code match ahead of a name match. Use code order for
// ties so that changing a parent or adding another level cannot reorder them.
func searchChart(accounts []ledgerAccount, query string) []ledgerAccount {
	query = strings.ToLower(query)
	terms := chartWords(query)
	var groups [noMatch][]ledgerAccount
	for _, account := range accounts {
		rank := account.matchRank(query, terms)
		if rank != noMatch {
			groups[rank] = append(groups[rank], account)
		}
	}
	hits := []ledgerAccount{}
	for _, group := range groups {
		slices.SortFunc(group, func(a, b ledgerAccount) int { return cmp.Compare(a.Code, b.Code) })
		hits = append(hits, group...)
	}
	return hits
}

func (a ledgerAccount) matchRank(query string, terms []string) int {
	code := strings.ToLower(a.Code)
	switch {
	case code == query:
		return exactCode
	case strings.HasPrefix(code, query):
		return codePrefix
	case len(terms) == 0:
		return noMatch
	}
	words := chartWords(strings.ToLower(a.Name))
	rank := exactWords
	for _, term := range terms {
		if slices.Contains(words, term) {
			continue
		}
		if !slices.ContainsFunc(words, func(word string) bool { return oneEdit(term, word) }) {
			return noMatch
		}
		rank = nearWords
	}
	return rank
}

func chartWords(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
}

// oneEdit compares two distinct words in linear time. At the first
// difference skip one inserted, deleted or substituted character.
func oneEdit(a, b string) bool {
	x, y := []rune(a), []rune(b)
	if len(x) > len(y) {
		x, y = y, x
	}
	if len(y)-len(x) > 1 {
		return false
	}
	for i := range x {
		if x[i] != y[i] {
			if len(x) == len(y) {
				return slices.Equal(x[i+1:], y[i+1:])
			}
			return slices.Equal(x[i:], y[i+1:])
		}
	}
	return len(x) != len(y)
}
