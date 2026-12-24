package credential

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"strconv"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

// StatusEntry binds the signed serial to one position on the issuer's list.
type StatusEntry struct {
	ID                   string `json:"id"`
	Type                 string `json:"type"`
	StatusPurpose        string `json:"statusPurpose"`
	StatusListIndex      string `json:"statusListIndex"`
	StatusListCredential string `json:"statusListCredential"`
}

const revocation = "revocation"

func (s *Signer) entry(index int64) *StatusEntry {
	pos := strconv.FormatInt(index, 10)
	return &StatusEntry{ID: s.statusURL + "#" + pos, Type: "BitstringStatusListEntry", StatusPurpose: revocation, StatusListIndex: pos, StatusListCredential: s.statusURL}
}

type listDocument struct {
	Context   []string    `json:"@context"`
	ID        string      `json:"id"`
	Type      []string    `json:"type"`
	Issuer    string      `json:"issuer"`
	ValidFrom string      `json:"validFrom"`
	Subject   listSubject `json:"credentialSubject"`
}

type listSubject struct {
	ID            string `json:"id"`
	Type          string `json:"type"`
	StatusPurpose string `json:"statusPurpose"`
	EncodedList   string `json:"encodedList"`
}

// StatusList signs a single committed snapshot. No projection or delivery
// checkpoint can lag a terminal transaction.
func (s *Signer) StatusList(ctx context.Context, db store.DBTX, now time.Time) (string, error) {
	rows, err := db.Query(ctx, `SELECT status_index, status = 'invalid' FROM issued_credential
 WHERE status_index IS NOT NULL AND (status = 'invalid' OR status_index = (SELECT max(status_index) FROM issued_credential))`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	// Bitstring Status List 1.0 requires at least 131072 bits, MSB first.
	bits := make([]byte, 16384)
	for rows.Next() {
		var index int64
		var revoked bool
		if err := rows.Scan(&index, &revoked); err != nil {
			return "", err
		}
		if n := index/8 + 1; n > int64(len(bits)) {
			bits = append(bits, make([]byte, n-int64(len(bits)))...)
		}
		if revoked {
			bits[index/8] |= 0x80 >> (index % 8)
		}
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	var buf bytes.Buffer
	writer := gzip.NewWriter(&buf)
	if _, err := writer.Write(bits); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	return s.signDocument(listDocument{
		Context: s.contexts, ID: s.statusURL, Type: []string{"VerifiableCredential", "BitstringStatusListCredential"},
		Issuer: s.issuer, ValidFrom: now.In(time.UTC).Format(time.RFC3339),
		Subject: listSubject{ID: s.statusURL + "#list", Type: "BitstringStatusList", StatusPurpose: revocation,
			EncodedList: "u" + base64.RawURLEncoding.EncodeToString(buf.Bytes())},
	})
}
