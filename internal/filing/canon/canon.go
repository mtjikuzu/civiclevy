package canon

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// MaxSafeInteger is the largest integer an IEEE 754 double represents
// exactly. Values outside the symmetric range around zero cannot be
// canonicalised under RFC 8785.
const MaxSafeInteger int64 = 1<<53 - 1

// Refusals returned when a value falls outside the canonical value space.
var (
	// ErrUnsupportedValue rejects a value that is not a string, boolean,
	// integer, money, null, array or string-keyed object.
	ErrUnsupportedValue = errors.New("canon: unsupported value")
	// ErrIntegerOutOfRange rejects an integer beyond the safe range.
	ErrIntegerOutOfRange = errors.New("canon: integer outside safe range")
	// ErrInvalidString rejects a string that is not valid Unicode.
	ErrInvalidString = errors.New("canon: invalid UTF-8 string")
	// ErrCyclicValue rejects an object or array that contains itself.
	ErrCyclicValue = errors.New("canon: cyclic value")
)

type visit struct {
	pointer uintptr
	kind    reflect.Kind
}

type objectMember struct {
	name  string
	units []uint16
	value any
}

// Canonicalise encodes typed return content as RFC 8785 canonical JSON. The
// supported value space is null, booleans, strings, integers in the safe
// range, domain.Money as its signed integer minor units, arrays and objects
// with string keys. Floating point numbers and other values are refused.
func Canonicalise(content any) ([]byte, error) {
	buf := new(bytes.Buffer)
	if err := writeValue(buf, content, "$", map[visit]bool{}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Digest returns the lowercase hexadecimal SHA-256 digest of the canonical
// bytes of content.
func Digest(content any) (string, error) {
	canonical, err := Canonicalise(content)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}

func writeValue(buf *bytes.Buffer, content any, path string, active map[visit]bool) error {
	if content == nil {
		buf.WriteString("null")
		return nil
	}
	if money, ok := content.(domain.Money); ok {
		return writeInteger(buf, money.MinorUnits(), path)
	}
	if _, ok := content.(json.Number); ok {
		return fmt.Errorf("%w at %s: json.Number", ErrUnsupportedValue, path)
	}
	value := reflect.ValueOf(content)
	switch value.Kind() {
	case reflect.Bool:
		writeBool(buf, value.Bool())
		return nil
	case reflect.String:
		return writeString(buf, value.String(), path)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return writeInteger(buf, value.Int(), path)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return writeUnsigned(buf, value.Uint(), path)
	case reflect.Float32, reflect.Float64:
		return fmt.Errorf("%w at %s: floating point number", ErrUnsupportedValue, path)
	case reflect.Slice:
		return writeSlice(buf, value, path, active)
	case reflect.Array:
		return writeArray(buf, value, path, active)
	case reflect.Map:
		return writeMap(buf, value, path, active)
	default:
		return fmt.Errorf("%w at %s: %s", ErrUnsupportedValue, path, value.Kind())
	}
}

func writeBool(buf *bytes.Buffer, value bool) {
	if value {
		buf.WriteString("true")
		return
	}
	buf.WriteString("false")
}

func writeInteger(buf *bytes.Buffer, value int64, path string) error {
	if value > MaxSafeInteger || value < -MaxSafeInteger {
		return fmt.Errorf("%w at %s: %d", ErrIntegerOutOfRange, path, value)
	}
	buf.WriteString(strconv.FormatInt(value, 10))
	return nil
}

func writeUnsigned(buf *bytes.Buffer, value uint64, path string) error {
	if value > uint64(MaxSafeInteger) {
		return fmt.Errorf("%w at %s: %d", ErrIntegerOutOfRange, path, value)
	}
	buf.WriteString(strconv.FormatUint(value, 10))
	return nil
}

func writeString(buf *bytes.Buffer, value, path string) error {
	if !utf8.ValidString(value) {
		return fmt.Errorf("%w at %s", ErrInvalidString, path)
	}
	buf.WriteByte('"')
	for _, r := range value {
		writeStringRune(buf, r)
	}
	buf.WriteByte('"')
	return nil
}

func writeStringRune(buf *bytes.Buffer, r rune) {
	switch r {
	case '"':
		buf.WriteString(`\"`)
	case '\\':
		buf.WriteString(`\\`)
	case '\b':
		buf.WriteString(`\b`)
	case '\t':
		buf.WriteString(`\t`)
	case '\n':
		buf.WriteString(`\n`)
	case '\f':
		buf.WriteString(`\f`)
	case '\r':
		buf.WriteString(`\r`)
	default:
		if r < 0x20 {
			const hexDigits = "0123456789abcdef"
			buf.WriteString(`\u00`)
			buf.WriteByte(hexDigits[r>>4])
			buf.WriteByte(hexDigits[r&0x0f])
			return
		}
		buf.WriteRune(r)
	}
}

func writeSlice(buf *bytes.Buffer, value reflect.Value, path string, active map[visit]bool) error {
	if value.Type().Elem().Kind() == reflect.Uint8 {
		return fmt.Errorf("%w at %s: byte slice", ErrUnsupportedValue, path)
	}
	if value.IsNil() {
		buf.WriteString("null")
		return nil
	}
	if value.Len() > 0 {
		key := visit{pointer: value.Pointer(), kind: value.Kind()}
		if active[key] {
			return fmt.Errorf("%w at %s", ErrCyclicValue, path)
		}
		active[key] = true
		defer delete(active, key)
	}
	return writeArray(buf, value, path, active)
}

func writeArray(buf *bytes.Buffer, value reflect.Value, path string, active map[visit]bool) error {
	buf.WriteByte('[')
	for i := range value.Len() {
		if i > 0 {
			buf.WriteByte(',')
		}
		elementPath := fmt.Sprintf("%s[%d]", path, i)
		if err := writeValue(buf, value.Index(i).Interface(), elementPath, active); err != nil {
			return err
		}
	}
	buf.WriteByte(']')
	return nil
}

func writeMap(buf *bytes.Buffer, value reflect.Value, path string, active map[visit]bool) error {
	if value.Type().Key().Kind() != reflect.String {
		return fmt.Errorf("%w at %s: map key %s", ErrUnsupportedValue, path, value.Type().Key())
	}
	if value.IsNil() {
		buf.WriteString("null")
		return nil
	}
	key := visit{pointer: value.Pointer(), kind: value.Kind()}
	if active[key] {
		return fmt.Errorf("%w at %s", ErrCyclicValue, path)
	}
	active[key] = true
	defer delete(active, key)
	members := make([]objectMember, 0, value.Len())
	iter := value.MapRange()
	for iter.Next() {
		name := iter.Key().String()
		members = append(members, objectMember{
			name:  name,
			units: utf16.Encode([]rune(name)),
			value: iter.Value().Interface(),
		})
	}
	slices.SortFunc(members, func(a, b objectMember) int {
		return slices.Compare(a.units, b.units)
	})
	buf.WriteByte('{')
	for i, member := range members {
		if i > 0 {
			buf.WriteByte(',')
		}
		memberPath := fmt.Sprintf("%s.%s", path, member.name)
		if err := writeString(buf, member.name, memberPath); err != nil {
			return err
		}
		buf.WriteByte(':')
		if err := writeValue(buf, member.value, memberPath, active); err != nil {
			return err
		}
	}
	buf.WriteByte('}')
	return nil
}
