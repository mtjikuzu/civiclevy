package credential

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

// Bundle holds private signed credentials by exact QR link and one signed
// snapshot of the issuer's revocation list. Trust anchors are kept separately.
type Bundle struct {
	Credentials map[string]string `json:"credentials"`
	StatusList  string            `json:"status_list"`
}

// RegistrationBundle exports the same locked credential used for the PDF.
func (s *Signer) RegistrationBundle(ctx context.Context, tx store.DBTX, taxpayer string, now time.Time) (string, []byte, error) {
	serial, compact, doc, err := s.registrationDocument(ctx, tx, taxpayer, now)
	if err != nil {
		return "", nil, err
	}
	if !s.validSerial(serial) || doc.CredentialStatus == nil {
		return "", nil, errors.New("missing registration status binding")
	}
	list, err := s.StatusList(ctx, tx, now)
	if err != nil {
		return "", nil, err
	}
	data, err := json.Marshal(Bundle{Credentials: map[string]string{s.verificationBase + serial: compact}, StatusList: list})
	return serial, data, err
}

// Observation describes a revocation bit at the signed list timestamp.
type Observation struct {
	AsOf    time.Time `json:"as_of"`
	Revoked bool      `json:"revoked"`
}

// ScanResult never infers current validity from a cached observation.
type ScanResult struct {
	SignatureValid bool         `json:"signature_valid"`
	LastKnown      *Observation `json:"last_known,omitempty"`
	Live           *Observation `json:"live,omitempty"`
}

// Verify authenticates the scanned credential and each observation separately.
// Pass an empty liveList offline, or a newly fetched issuer list on reconnect.
func (b Bundle) Verify(link string, pin countrypack.CredentialPolicy, liveList string) (ScanResult, error) {
	var result ScanResult
	key, err := decodeKey(pin.PublicKey, ed25519.PublicKeySize)
	if err != nil {
		return result, err
	}
	compact, ok := b.Credentials[link]
	if !ok {
		return result, errors.New("link absent from bundle")
	}
	doc, err := VerifyCredential(compact, key)
	if err != nil {
		return result, err
	}
	serial, ok := strings.CutPrefix(link, pin.VerificationBaseURL())
	if !ok || serial == "" || doc.ID != "urn:civiclevy:credential:"+serial || doc.Issuer != pin.Issuer {
		return result, errors.New("credential does not match scanned link or issuer")
	}
	result.SignatureValid = true
	reader, err := newStatusReader(doc, pin.StatusListURL, key)
	if err != nil {
		return result, err
	}
	result.LastKnown, err = reader.read(b.StatusList)
	if err == nil && liveList != "" {
		result.Live, err = reader.read(liveList)
	}
	return result, err
}

type statusReader struct {
	issuer, url string
	key         ed25519.PublicKey
	index       int64
	issued      time.Time
}

func newStatusReader(doc Document, url string, key ed25519.PublicKey) (statusReader, error) {
	entry := doc.CredentialStatus
	if entry == nil || entry.StatusListCredential != url || entry.StatusPurpose != revocation || entry.Type != "BitstringStatusListEntry" || entry.ID != url+"#"+entry.StatusListIndex {
		return statusReader{}, errors.New("invalid credential status entry")
	}
	index, err := strconv.ParseInt(entry.StatusListIndex, 10, 64)
	if err != nil || index < 0 {
		return statusReader{}, errors.New("invalid status index")
	}
	issued, _ := time.Parse(time.RFC3339, doc.ValidFrom) // Already validated by VerifyCredential.
	return statusReader{doc.Issuer, url, key, index, issued}, nil
}

func (r statusReader) read(compact string) (*Observation, error) {
	parts := strings.Split(compact, ".")
	if len(parts) != 3 {
		return nil, errors.New("malformed status proof")
	}
	payload, err := verifyCompactParts(parts, r.key)
	if err != nil {
		return nil, err
	}
	var list listDocument
	if err := json.Unmarshal(payload, &list); err != nil {
		return nil, err
	}
	if list.Issuer != r.issuer || list.ID != r.url || list.Subject.ID != r.url+"#list" || list.Subject.Type != "BitstringStatusList" || list.Subject.StatusPurpose != revocation {
		return nil, errors.New("unexpected status list")
	}
	asOf, err := time.Parse(time.RFC3339, list.ValidFrom)
	if err != nil || asOf.Before(r.issued) {
		return nil, errors.New("invalid status timestamp")
	}
	revoked, err := revocationBit(list.Subject.EncodedList, r.index)
	if err != nil {
		return nil, err
	}
	return &Observation{AsOf: asOf, Revoked: revoked}, nil
}

func revocationBit(encoded string, index int64) (bool, error) {
	data, ok := strings.CutPrefix(encoded, "u")
	if !ok {
		return false, errors.New("unsupported status encoding")
	}
	compressed, err := base64.RawURLEncoding.DecodeString(data)
	if err != nil {
		return false, err
	}
	bits, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return false, err
	}
	defer func() { _ = bits.Close() }()
	if _, err := io.CopyN(io.Discard, bits, index/8); err != nil {
		return false, err
	}
	var buf [1]byte
	_, err = io.ReadFull(bits, buf[:])
	value := buf[0]
	return value&(0x80>>(index%8)) != 0, err
}
