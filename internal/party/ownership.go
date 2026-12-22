package party

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/protected"
)

// OwnershipParty is one natural person's declared interest or statutory office.
type OwnershipParty struct {
	ProfitPercent           string `json:"profit_percent,omitempty"`
	IdentifierAbsenceReason string `json:"identifier_absence_reason,omitempty"`
	Role                    string `json:"role"`
	FullName                string `json:"full_name"`
	Identifier              string `json:"identifier,omitempty"`
	OwnershipPercent        string `json:"ownership_percent,omitempty"`
	VotingPercent           string `json:"voting_percent,omitempty"`
	EffectiveControl        bool   `json:"effective_control,omitempty"`
	PEP                     bool   `json:"pep,omitempty"`
	EffectiveStart          string `json:"effective_start,omitempty"`
	EffectiveEnd            string `json:"effective_end,omitempty"`
}

// SetOwnershipKey configures draft protection before serving requests.
func (s *Service) SetOwnershipKey(key protected.Key) { s.ownershipKey = key }

// ProtectOwnership retains omitted declarations and reuses an unchanged encrypted
// snapshot so a new nonce cannot turn a contact change into an ownership edit.
func (p *Profile) ProtectOwnership(key protected.Key, prior []byte) error {
	p.OwnershipCipher = prior
	if p.ownership == nil {
		return nil
	}
	for i := range p.ownership {
		person := &p.ownership[i]
		person.Identifier = strings.TrimSpace(person.Identifier)
		person.FullName = strings.TrimSpace(person.FullName)
		person.EffectiveStart = strings.TrimSpace(person.EffectiveStart)
		person.EffectiveEnd = strings.TrimSpace(person.EffectiveEnd)
	}
	raw, err := json.Marshal(p.ownership)
	p.ownership = nil
	if err != nil {
		return err
	}
	if len(prior) > 0 {
		old, err := key.Open(prior)
		if err != nil {
			return err
		}
		if bytes.Equal(raw, old) {
			return nil
		}
	}
	p.OwnershipCipher, err = key.Seal(raw)
	return err
}

type storedProfile Profile
type profileSnapshot struct {
	EIDHash string `json:"eid_hash,omitempty"`
	storedProfile
	Ownership []byte `json:"ownership,omitempty"`
}

// StoredJSON includes the encrypted declaration only for storage and change capture.
func (p Profile) StoredJSON() ([]byte, error) {
	return json.Marshal(profileSnapshot{p.eidHash, storedProfile(p), p.OwnershipCipher})
}

// UnmarshalJSON restores a stored snapshot. Public requests use profileInput.
func (p *Profile) UnmarshalJSON(data []byte) error {
	var snapshot profileSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return err
	}
	*p = Profile(snapshot.storedProfile)
	p.eidHash = snapshot.EIDHash
	p.OwnershipCipher = snapshot.Ownership
	return nil
}
