// Package remittance reads verified payment references from a bank line.
// It is pure: it has no storage, clock or I/O and does not wire into any
// Payments flow.
package remittance

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/payments/payref"
)

// Errors returned when a matcher cannot be built.
var (
	ErrNoPatterns     = errors.New("remittance: matching has no patterns")
	ErrUnknownKind    = errors.New("remittance: unsupported reference kind")
	ErrInvalidPattern = errors.New("remittance: invalid reference pattern")
)

// Reference is one verified payment reference.
type Reference struct {
	Kind  string
	Value string
}

type pattern struct {
	kind string
	expr *regexp.Regexp
}

// Matcher finds verified references under the pack's matching patterns.
type Matcher struct {
	patterns []pattern
}

// New compiles matching into a reusable matcher.
func New(matching countrypack.MatchingPolicy) (*Matcher, error) {
	if len(matching.Patterns) == 0 {
		return nil, ErrNoPatterns
	}
	patterns := make([]pattern, 0, len(matching.Patterns))
	for _, raw := range matching.Patterns {
		compiled, err := compilePattern(raw)
		if err != nil {
			return nil, err
		}
		patterns = append(patterns, compiled)
	}
	return &Matcher{patterns: patterns}, nil
}

func compilePattern(raw countrypack.ReferencePattern) (pattern, error) {
	if raw.Kind != payref.KindISO11649 && raw.Kind != payref.KindDomesticMod97 {
		return pattern{}, fmt.Errorf("%w: %q", ErrUnknownKind, raw.Kind)
	}
	if strings.TrimSpace(raw.Pattern) == "" {
		return pattern{}, ErrInvalidPattern
	}
	expr, err := regexp.Compile(raw.Pattern)
	if err != nil {
		return pattern{}, fmt.Errorf("%w: %w", ErrInvalidPattern, err)
	}
	if expr.MatchString("") {
		return pattern{}, fmt.Errorf("%w: matches empty text", ErrInvalidPattern)
	}
	return pattern{kind: raw.Kind, expr: expr}, nil
}

// Read returns the verified structured reference when present. Otherwise it
// removes spaces and separators from freeText and returns every verified
// reference candidate found there. An invalid structured reference returns
// nothing and does not fall back to freeText.
func (m *Matcher) Read(structured, freeText string) []Reference {
	if m == nil {
		return nil
	}
	structuredText := normalize(structured)
	if structuredText.text != "" {
		if ref, ok := m.verifyStructured(structuredText.text); ok {
			return []Reference{ref}
		}
		return nil
	}
	return m.scan(normalize(freeText))
}

// HasCandidate reports whether the remittance text carries something shaped
// like a reference even though Read returned none. It separates a damaged
// reference from text that names no reference at all.
func (m *Matcher) HasCandidate(structured, freeText string) bool {
	if m == nil {
		return false
	}
	structuredText := normalize(structured)
	if structuredText.text != "" {
		return true
	}
	text := normalize(freeText)
	if text.text == "" {
		return false
	}
	for _, p := range m.patterns {
		if p.expr.MatchString(text.text) {
			return true
		}
	}
	return false
}

func (m *Matcher) verifyStructured(value string) (Reference, bool) {
	for _, p := range m.patterns {
		if p.matchesWhole(value) && payref.Valid(p.kind, value) {
			return Reference{Kind: p.kind, Value: value}, true
		}
	}
	return Reference{}, false
}

func (m *Matcher) scan(text normalizedText) []Reference {
	if text.text == "" {
		return nil
	}
	refs := make([]Reference, 0)
	seen := make(map[Reference]bool)
	for _, p := range m.patterns {
		for _, ref := range p.find(text) {
			if !seen[ref] {
				seen[ref] = true
				refs = append(refs, ref)
			}
		}
	}
	return refs
}

func (p pattern) matchesWhole(value string) bool {
	loc := p.expr.FindStringIndex(value)
	return loc != nil && loc[0] == 0 && loc[1] == len(value)
}

func (p pattern) find(text normalizedText) []Reference {
	var refs []Reference
	seen := make(map[Reference]bool)
	offset := 0
	for offset < len(text.text) {
		loc := p.expr.FindStringIndex(text.text[offset:])
		if loc == nil {
			break
		}
		start := offset + loc[0]
		end := offset + loc[1]
		if ref, ok := p.verifyMatch(text, start, end); ok && !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
		}
		offset = start + 1
	}
	return refs
}

func (p pattern) verifyMatch(text normalizedText, start, end int) (Reference, bool) {
	match := text.text[start:end]
	for length := len(match); length > 0; length-- {
		candidate := match[:length]
		if !p.matchesWhole(candidate) {
			continue
		}
		if length < len(match) && !text.separatedAt(start+length) {
			continue
		}
		if payref.Valid(p.kind, candidate) {
			return Reference{Kind: p.kind, Value: candidate}, true
		}
	}
	return Reference{}, false
}

type normalizedText struct {
	text string
	pos  []int
}

func normalize(input string) normalizedText {
	var b strings.Builder
	pos := make([]int, 0, len(input))
	for offset := 0; offset < len(input); {
		r, size := utf8.DecodeRuneInString(input[offset:])
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteString(input[offset : offset+size])
			for i := 0; i < size; i++ {
				pos = append(pos, offset+i)
			}
		}
		offset += size
	}
	return normalizedText{text: b.String(), pos: pos}
}

func (t normalizedText) separatedAt(index int) bool {
	return index >= len(t.text) || t.pos[index] > t.pos[index-1]+1
}
