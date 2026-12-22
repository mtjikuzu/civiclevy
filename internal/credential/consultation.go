package credential

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const consultationType = "civiclevy-consultation+jws"

type consultationPayload struct {
	domain.Consultation
	Nonce string `json:"nonce"`
}

// SignConsultation issues a distinct reference even for simultaneous identical answers.
func (s *Signer) SignConsultation(answer domain.Consultation) (string, error) {
	return s.signCompact(consultationType, consultationPayload{answer, rand.Text()})
}

// VerifyConsultation checks the supplied number, timestamp and every disclosed
// field against the signed answer using a trusted issuer key.
func VerifyConsultation(token string, pub ed25519.PublicKey, answer domain.Consultation) bool {
	parts := strings.SplitN(token, ".", 3)
	if len(parts) != 3 || len(pub) != ed25519.PublicKeySize {
		return false
	}
	data, err := verifyCompactType(parts, pub, consultationType)
	if err != nil {
		return false
	}
	var payload consultationPayload
	return json.Unmarshal(data, &payload) == nil && payload.Nonce != "" && payload.Consultation == answer
}
