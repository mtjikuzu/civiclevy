// Package payref builds and checks payment reference numbers.
// It is pure: it has no storage, clock or I/O and does not wire into any
// Payments flow.
package payref

import (
	"errors"
	"fmt"
)

// Supported reference kinds.
const (
	KindISO11649      = "iso11649"
	KindDomesticMod97 = "domestic_mod97"
)

// MaxISO11649Body is the largest ISO 11649 creditor reference body accepted,
// not counting the RF prefix and the two check digits.
const MaxISO11649Body = 21

const (
	isoPrefix        = "RF"
	checkPlaceholder = "00"
	checkFormat      = "%02d"
	checkLen         = 2
)

// Errors returned when a reference cannot be built.
var (
	ErrUnknownKind         = errors.New("payref: unknown reference kind")
	ErrEmptyBody           = errors.New("payref: body must not be empty")
	ErrInvalidISO11649Body = errors.New("payref: iso11649 body must contain only A-Z and 0-9")
	ErrInvalidDomesticBody = errors.New("payref: domestic_mod97 body must contain only 0-9")
	ErrBodyTooLong         = fmt.Errorf("payref: iso11649 body exceeds the %d character limit", MaxISO11649Body)
)

// Build builds a reference of kind from the authority prefix, tax type hint
// and order number, joined in that order to form the body.
func Build(kind, prefix, hint, order string) (string, error) {
	return BuildBody(kind, prefix+hint+order)
}

// BuildBody builds a reference of kind from an already composed body.
// An iso11649 body is one to 21 upper-case ASCII letters and digits; a
// domestic_mod97 body is one or more ASCII digits.
//
// Both kinds use the MOD 97-10 check. The iso11649 check encodes every body
// character with the same two-digit width (digits 00-09, letters 10-35) so
// that changing any single character always changes the check digits. The
// variable-width ISO 11649 letter conversion can let a digit-to-letter change
// keep the same remainder, so it cannot meet the single-change guarantee.
func BuildBody(kind, body string) (string, error) {
	switch kind {
	case KindISO11649:
		return buildISO11649(body)
	case KindDomesticMod97:
		return buildDomesticMod97(body)
	default:
		return "", fmt.Errorf("%w: %q", ErrUnknownKind, kind)
	}
}

// Valid reports whether reference is a canonical reference of kind.
func Valid(kind, reference string) bool {
	switch kind {
	case KindISO11649:
		return validISO11649(reference)
	case KindDomesticMod97:
		return validDomesticMod97(reference)
	default:
		return false
	}
}

func buildISO11649(body string) (string, error) {
	if len(body) > MaxISO11649Body {
		return "", fmt.Errorf("%w: got %d", ErrBodyTooLong, len(body))
	}
	if body == "" {
		return "", ErrEmptyBody
	}
	if !validISO11649Body(body) {
		return "", ErrInvalidISO11649Body
	}
	return isoPrefix + iso11649Check(body) + body, nil
}

func buildDomesticMod97(body string) (string, error) {
	if body == "" {
		return "", ErrEmptyBody
	}
	if !validDigits(body) {
		return "", ErrInvalidDomesticBody
	}
	return body + domesticCheck(body), nil
}

func validISO11649Body(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !isDigit(c) && (c < 'A' || c > 'Z') {
			return false
		}
	}
	return true
}

func validDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return true
}

func isDigit(c byte) bool {
	return c >= '0' && c <= '9'
}

func iso11649Check(body string) string {
	remainder := 0
	for i := 0; i < len(body); i++ {
		remainder = (remainder*100 + isoCode(body[i])) % 97
	}
	for i := 0; i < len(isoPrefix); i++ {
		remainder = (remainder*100 + isoCode(isoPrefix[i])) % 97
	}
	for i := 0; i < len(checkPlaceholder); i++ {
		remainder = (remainder*10 + int(checkPlaceholder[i]-'0')) % 97
	}
	return fmt.Sprintf(checkFormat, 98-remainder)
}

func domesticCheck(body string) string {
	remainder := mod97Digits(body + checkPlaceholder)
	return fmt.Sprintf(checkFormat, 98-remainder)
}

// isoCode maps a body character to a fixed two-digit code: digits 00-09 and
// upper-case letters 10-35.
func isoCode(c byte) int {
	if isDigit(c) {
		return int(c - '0')
	}
	return int(c-'A') + 10
}

// mod97Digits returns the remainder modulo 97 of a numeric string.
func mod97Digits(s string) int {
	remainder := 0
	for i := 0; i < len(s); i++ {
		remainder = (remainder*10 + int(s[i]-'0')) % 97
	}
	return remainder
}

func validISO11649(reference string) bool {
	headerLen := len(isoPrefix) + checkLen
	if len(reference) < headerLen+1 || reference[:len(isoPrefix)] != isoPrefix {
		return false
	}
	body := reference[headerLen:]
	if len(body) > MaxISO11649Body || !validISO11649Body(body) {
		return false
	}
	return reference[len(isoPrefix):headerLen] == iso11649Check(body)
}

func validDomesticMod97(reference string) bool {
	if len(reference) < 1+checkLen {
		return false
	}
	bodyLen := len(reference) - checkLen
	body := reference[:bodyLen]
	if !validDigits(body) {
		return false
	}
	return reference[bodyLen:] == domesticCheck(body)
}
