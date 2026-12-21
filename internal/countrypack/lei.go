package countrypack

// ValidLEI reports whether s is a 20-character ISO 17442 Legal Entity
// Identifier whose check digits satisfy ISO 7064 Mod 97-10. Letters map to 10-35 in their original order.
func ValidLEI(s string) bool {
	if len(s) != 20 || s[18:] < "02" || s[18:] > "98" || s[19] < '0' || s[19] > '9' {
		return false
	}
	r := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			r = (r*10 + int(c-'0')) % 97
		case c >= 'A' && c <= 'Z':
			r = (r*100 + int(c-'A') + 10) % 97
		default:
			return false
		}
	}
	return r == 1
}
