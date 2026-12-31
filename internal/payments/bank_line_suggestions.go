package payments

import (
	"sort"
	"strings"
	"unicode"
)

// Suggestion kinds and bases shown on the unmatched bank line queue.
const (
	suggestionKindOrder                = "order"
	suggestionKindTaxpayer             = "taxpayer"
	suggestionBasisReference           = "reference"
	suggestionBasisTaxpayerNumber      = "taxpayer_number"
	suggestionBasisSameAmount          = "same_amount"
	bankReferenceEditDistanceLimit     = 1
	bankReferenceSuggestionWindowDelta = 1
)

// BankLineSuggestion is one likely order or taxpayer for an unmatched line.
type BankLineSuggestion struct {
	Kind                  string `json:"kind"`
	Basis                 string `json:"basis"`
	Reference             string `json:"reference"`
	TaxpayerReference     string `json:"taxpayer_reference,omitempty"`
	TIN                   string `json:"tin,omitempty"`
	RegistrationReference string `json:"registration_reference,omitempty"`
	AccountReference      string `json:"account_reference,omitempty"`
	Amount                string `json:"amount,omitempty"`
	State                 string `json:"state,omitempty"`
}

type bankOrderCandidate struct {
	Reference             string
	Kind                  string
	State                 string
	Currency              string
	AmountMinor           int64
	RegistrationReference string
	AccountReference      string
}

type bankOrderMatch struct {
	order    bankOrderCandidate
	distance int
}

// normalizeBankText keeps only letters and digits in upper case so separated
// reference text and formatted taxpayer numbers compare cleanly.
func normalizeBankText(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range strings.ToUpper(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// editDistanceAtMostOne returns zero for equal text, one for one inserted,
// removed or substituted character, and two for anything further apart.
func editDistanceAtMostOne(left, right string) int {
	if left == right {
		return 0
	}
	diff := len(left) - len(right)
	if diff < -1 || diff > 1 {
		return bankReferenceEditDistanceLimit + 1
	}
	i, j, changes := 0, 0, 0
	for i < len(left) && j < len(right) {
		if left[i] == right[j] {
			i++
			j++
			continue
		}
		changes++
		if changes > bankReferenceEditDistanceLimit {
			return bankReferenceEditDistanceLimit + 1
		}
		switch {
		case len(left) == len(right):
			i++
			j++
		case len(left) > len(right):
			i++
		default:
			j++
		}
	}
	if i < len(left) || j < len(right) {
		changes++
	}
	if changes <= bankReferenceEditDistanceLimit {
		return changes
	}
	return bankReferenceEditDistanceLimit + 1
}

// referenceSimilarity measures how close reference is to a reference-shaped
// substring of normalized text. It returns 0 for an exact substring, 1 for one
// character away and 2 otherwise.
func referenceSimilarity(normalizedText, reference string) int {
	normalizedReference := normalizeBankText(reference)
	if normalizedText == "" || normalizedReference == "" {
		return bankReferenceEditDistanceLimit + 1
	}
	best := bankReferenceEditDistanceLimit + 1
	for delta := -bankReferenceSuggestionWindowDelta; delta <= bankReferenceSuggestionWindowDelta; delta++ {
		size := len(normalizedReference) + delta
		if size <= 0 || size > len(normalizedText) {
			continue
		}
		for start := 0; start+size <= len(normalizedText); start++ {
			distance := editDistanceAtMostOne(normalizedReference,
				normalizedText[start:start+size])
			if distance < best {
				best = distance
				if best == 0 {
					return 0
				}
			}
		}
	}
	return best
}

func rankReferenceOrders(text string, orders []bankOrderCandidate) []bankOrderMatch {
	normalized := normalizeBankText(text)
	if normalized == "" {
		return nil
	}
	matches := make([]bankOrderMatch, 0)
	for _, order := range orders {
		distance := referenceSimilarity(normalized, order.Reference)
		if distance <= bankReferenceEditDistanceLimit {
			matches = append(matches, bankOrderMatch{order: order, distance: distance})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].distance != matches[j].distance {
			return matches[i].distance < matches[j].distance
		}
		return matches[i].order.Reference < matches[j].order.Reference
	})
	return matches
}

func openSameAmountOrders(orders []bankOrderCandidate, amountMinor int64,
	seen map[string]bool,
) []bankOrderCandidate {
	out := make([]bankOrderCandidate, 0)
	for _, order := range orders {
		if seen[order.Reference] || !paymentOrderOpen(order.State) ||
			order.AmountMinor != amountMinor {
			continue
		}
		out = append(out, order)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Reference < out[j].Reference })
	return out
}

func sortTaxpayerMatches(matches []TaxpayerNumberMatch) []TaxpayerNumberMatch {
	out := append([]TaxpayerNumberMatch(nil), matches...)
	sort.Slice(out, func(i, j int) bool {
		return out[i].TaxpayerReference < out[j].TaxpayerReference
	})
	return out
}
