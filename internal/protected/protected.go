// Package protected seals sensitive values at rest and redacts them whenever
// they are formatted for logs or diagnostics.
package protected

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
)

const redacted = "[REDACTED]"

// Key is a symmetric key used to seal and open protected values.
type Key struct {
	aead     cipher.AEAD
	indexKey []byte
}

// NewKey derives a 256-bit key from material. The material is hashed so any
// configured passphrase or raw key yields a fixed-size key.
func NewKey(material []byte) Key {
	sum := sha256.Sum256(material)
	// AES-256 and GCM accept this fixed key and block size, so setup cannot fail.
	block, _ := aes.NewCipher(sum[:])
	aead, _ := cipher.NewGCM(block)
	derive := hmac.New(sha256.New, material)
	derive.Write([]byte("civiclevy/contact-index/v1"))
	return Key{aead: aead, indexKey: derive.Sum(nil)}
}

// Seal encrypts plaintext with AES-256-GCM and a fresh random nonce. The
// returned bytes hold the nonce followed by the ciphertext and tag.
func (k Key) Seal(plaintext []byte) ([]byte, error) {
	if k.aead == nil {
		return nil, errors.New("seal protected value: key is not configured")
	}
	nonce := make([]byte, k.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("generate protected value nonce: %w", err)
	}
	sealed := k.aead.Seal(nonce, nonce, plaintext, nil)
	return sealed, nil
}

// Open decrypts ciphertext produced by Seal. Error messages never include the
// protected plaintext or ciphertext.
func (k Key) Open(ciphertext []byte) ([]byte, error) {
	if k.aead == nil {
		return nil, errors.New("open protected value: key is not configured")
	}
	if len(ciphertext) < k.aead.NonceSize()+k.aead.Overhead() {
		return nil, errors.New("open protected value: ciphertext is too short")
	}
	nonce := ciphertext[:k.aead.NonceSize()]
	sealed := ciphertext[k.aead.NonceSize():]
	plaintext, err := k.aead.Open(nil, nonce, sealed, nil)
	if err != nil {
		return nil, errors.New("open protected value: authentication failed")
	}
	return plaintext, nil
}

var redactedJSON = []byte(`"[REDACTED]"`)

// Value holds a protected JSON value. It marshals to the original JSON value
// for an authorized API response, while every formatting and logging surface
// redacts it completely.
type Value struct {
	raw []byte
}

// NewValue wraps raw JSON as a protected value. A nil or empty value becomes
// JSON null.
func NewValue(raw []byte) Value {
	if len(raw) == 0 {
		raw = []byte("null")
	}
	copied := make([]byte, len(raw))
	copy(copied, raw)
	return Value{raw: copied}
}

// MarshalJSON returns the protected value for an authorized JSON response.
func (v Value) MarshalJSON() ([]byte, error) {
	if len(v.raw) == 0 {
		return []byte("null"), nil
	}
	if !json.Valid(v.raw) {
		return nil, errors.New("encode protected value: invalid JSON")
	}
	out := make([]byte, len(v.raw))
	copy(out, v.raw)
	return out, nil
}

// UnmarshalJSON stores the raw JSON value without interpreting it.
func (v *Value) UnmarshalJSON(data []byte) error {
	if !json.Valid(data) {
		return errors.New("decode protected value: invalid JSON")
	}
	*v = NewValue(data)
	return nil
}

// Format redacts the value for every fmt verb, including %q and %#v.
func (v Value) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, redacted)
}

// String returns the redaction marker.
func (v Value) String() string {
	return redacted
}

// GoString returns a safe Go-syntax representation for %#v.
func (v Value) GoString() string {
	return "protected.Value(" + redacted + ")"
}

// LogValue redacts the value for slog.
func (v Value) LogValue() slog.Value {
	return slog.StringValue("REDACTED")
}

// RedactedJSON returns a JSON string containing the redaction marker. It is
// useful for redacted struct formatting helpers.
func RedactedJSON() json.RawMessage {
	out := make([]byte, len(redactedJSON))
	copy(out, redactedJSON)
	return out
}

// ProfileKey shares the profile protection configuration across draft and approval services.
func ProfileKey(material []byte) Key {
	if len(material) == 0 {
		material = []byte("civiclevy-local-protected-profile-change")
	}
	return NewKey(material)
}

// BlindIndex supports equality comparisons without exposing low-entropy contacts.
func (k Key) BlindIndex(kind, value string) string {
	mac := hmac.New(sha256.New, k.indexKey)
	mac.Write([]byte(kind + "\x00" + value))
	return hex.EncodeToString(mac.Sum(nil))
}

// EIDIndex binds registration and civil notifications to the same protected subject.
func (k Key) EIDIndex(subject string) string {
	return k.BlindIndex("national-eid", subject)
}
