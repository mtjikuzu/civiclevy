package protected

import (
	"bytes"
	"encoding/json"
	"strings"
)

// LastFour never returns a complete short identifier.
func LastFour(value string) string {
	r := []rune(value)
	if len(r) <= 4 {
		return strings.Repeat("*", len(r))
	}
	return strings.Repeat("*", len(r)-4) + string(r[len(r)-4:])
}

// Name retains the first given name and initials of subsequent names.
func Name(value string) string {
	parts := strings.Fields(value)
	if len(parts) == 0 {
		return ""
	}
	return strings.TrimSpace(parts[0] + " " + Initials(strings.Join(parts[1:], " ")))
}

// Initials masks a family name stored separately from given names.
func Initials(value string) string {
	parts := strings.Fields(value)
	for i, part := range parts {
		parts[i] = string([]rune(part)[0]) + "."
	}
	return strings.Join(parts, " ")
}

// Email retains one character and the domain.
func Email(value string) string {
	if value == "" {
		return ""
	}
	local, domain, ok := strings.Cut(value, "@")
	if !ok || local == "" || strings.Contains(domain, "@") {
		return "***"
	}
	return string([]rune(local)[0]) + "***@" + domain
}

// MaskField handles profile paths and duplicate comparison labels.
func MaskField(path, value string) string {
	for _, key := range strings.Split(path, "/") {
		switch key {
		case "family_name":
			return Initials(value)
		case "name", "official_name", "full_name", "given_names", "registered_name", "trading_name", "trading_names", "spouse_name", "trustee", "beneficiary":
			return Name(value)
		case "email":
			return Email(value)
		case "phone", "identifier", "document_number", "company_number", "trade_number", "bank_reference", "settlement_bank_reference":
			return LastFour(value)
		}
	}
	return value
}

// MaskChange covers both scalar changes and whole replaced objects or lists.
func MaskChange(path string, raw []byte) (Value, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var data any
	if err := dec.Decode(&data); err != nil {
		return Value{}, err
	}
	masked, err := json.Marshal(maskTree(path, data))
	return NewValue(masked), err
}

func maskTree(path string, v any) any {
	switch item := v.(type) {
	case string:
		return MaskField(path, item)
	case []any:
		for i, child := range item {
			item[i] = maskTree(path, child)
		}
	case map[string]any:
		for k, child := range item {
			item[k] = maskTree(k, child)
		}
	}
	return v
}
