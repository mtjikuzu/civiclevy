package countrypack

// ValidLEI reports whether s is a 20-character ISO 17442 Legal Entity
// Identifier whose check digits satisfy ISO 7064 Mod 97-10. The first four
// characters move to the end and letters map to 10-35 before the modulus.
func ValidLEI(s string) bool {
	if len(s) != 20 {
		return false
	}
	r := 0
	rearranged := s[4:] + s[:4]
	for i := 0; i < len(rearranged); i++ {
		c := rearranged[i]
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
