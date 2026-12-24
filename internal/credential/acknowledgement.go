package credential

import (
	"crypto/ed25519"
	"encoding/json"
	"time"
)

// Acknowledgement binds an application and its verified evidence to the first submission.
type Acknowledgement struct {
	Issuer      string `json:"issuer"`
	KeyID       string `json:"key_id"`
	Reference   string `json:"reference"`
	Revision    int    `json:"revision"`
	SubmittedAt string `json:"submitted_at"`
	Digest      string `json:"sha256"`
	Watermark   string `json:"watermark,omitempty"`
	Signature   []byte `json:"signature,omitempty"`
}

// signingInput separates receipts from the signer's other document formats.
func (a Acknowledgement) signingInput() []byte {
	a.Signature = nil
	payload, _ := json.Marshal(a) // Only strings and an integer.
	return append([]byte("CivicLevy acknowledgement v1\n"), payload...)
}

// Verify checks the signed fields, including the presence or absence of a watermark.
func (a Acknowledgement) Verify(key ed25519.PublicKey) bool {
	return len(key) == ed25519.PublicKeySize && ed25519.Verify(key, a.signingInput(), a.Signature)
}

// Acknowledge signs the original submission, without disclosing the profile.
func (s *Signer) Acknowledge(reference string, revision int, submitted time.Time, digest string) Acknowledgement {
	a := Acknowledgement{Issuer: s.issuer, KeyID: s.keyID, Reference: reference, Revision: revision, SubmittedAt: submitted.In(time.UTC).Format(time.RFC3339Nano), Digest: digest}
	a.Signature = ed25519.Sign(s.privateKey, a.signingInput())
	return a
}

// Duplicate signs the copy separately so removing the watermark invalidates it.
func (s *Signer) Duplicate(original Acknowledgement) Acknowledgement {
	original.Watermark = "DUPLICATE COPY"
	original.KeyID = s.keyID
	original.Signature = ed25519.Sign(s.privateKey, original.signingInput())
	return original
}
