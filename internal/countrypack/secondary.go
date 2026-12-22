package countrypack

import "strings"

// SecondaryKind describes either a reviewed identifier or an automatically
// numbered account for one tax type.
type SecondaryKind struct {
	Format         FormatSpec `json:"format"`
	ActivationType string     `json:"activationType,omitempty"`
}

// CustomsKind identifies the original one-to-one customs namespace.
const CustomsKind = "customs"

// SecondaryRule also exposes enabled legacy customs links in typed history.
func (p *Pack) SecondaryRule(kind string) (SecondaryKind, bool) {
	if kind == CustomsKind {
		return SecondaryKind{Format: p.CustomsTraderCodes.Format}, p.CustomsTraderCodesEnabled()
	}
	rule, ok := p.SecondaryIdentifiers[kind]
	return rule, ok
}

func (p *Pack) checkSecondaryIdentifiers() error {
	const setting = "secondaryIdentifiers"
	seen := map[string]bool{}
	for kind, rule := range p.SecondaryIdentifiers {
		if kind == "" || strings.TrimSpace(kind) != kind || kind == CustomsKind {
			return invalid(setting, "invalid or reserved kind")
		}
		if err := checkFormat(setting, rule.Format, ""); err != nil {
			return err
		}
		if err := checkSecondarySegments(rule); err != nil {
			return err
		}
		if rule.ActivationType == "" {
			continue
		}
		if seen[rule.ActivationType] || !p.HasTaxType(rule.ActivationType) {
			return invalid(setting, "unknown or duplicate activation type")
		}
		seen[rule.ActivationType] = true
	}
	return nil
}

func checkSecondarySegments(rule SecondaryKind) error {
	segments := rule.Format.Segments
	// The sequence is stored in a PostgreSQL bigint.
	if rule.ActivationType != "" && (len(segments) != 1 || segments[0].Kind != segmentKindDigits || segments[0].Length > 19) {
		return invalid("secondaryIdentifiers.activationType", "expected a single bigint digit field")
	}
	for _, seg := range segments {
		if seg.Kind == segmentKindLiteral {
			v, err := NormalizeIdentifier(seg.Literal)
			if err != nil || v != seg.Literal {
				return invalid("secondaryIdentifiers.format", "literal must be canonical")
			}
		}
	}
	return nil
}

func checkDisplayPattern(cfg TIN) error {
	pattern := cfg.DisplayPattern
	if pattern == "" {
		return nil
	}
	checks, _ := checkDigitCount(cfg.Algorithm)
	if strings.Count(pattern, "#") != cfg.SerialDigits+checks || strings.Trim(pattern, "#-") != "" ||
		strings.HasPrefix(pattern, "-") || strings.HasSuffix(pattern, "-") || strings.Contains(pattern, "--") {
		return invalid("tin.displayPattern", "expected digit groups matching TIN width")
	}
	return nil
}

// Display groups a canonical TIN for screens and print only.
func (r TINRule) Display(tin string) string {
	pattern := r.cfg.DisplayPattern
	if pattern == "" || strings.Count(pattern, "#") != len(tin) {
		return tin
	}
	grouped := []byte(pattern)
	pos := 0
	for i, c := range grouped {
		if c == '#' {
			grouped[i] = tin[pos]
			pos++
		}
	}
	return string(grouped)
}

// SearchTIN accepts the exact displayed grouping as well as a raw TIN.
// Callers still validate the canonical checksum.
func (r TINRule) SearchTIN(input string) string {
	raw := strings.ReplaceAll(input, "-", "")
	if r.Display(raw) == input {
		return raw
	}
	return input
}
