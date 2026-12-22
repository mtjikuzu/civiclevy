package party

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/micro"
)

// SetFieldKeys pins officer public keys from trusted server configuration.
func (s *Service) SetFieldKeys(config string) error {
	var keys map[string][]byte
	if config != "" && json.Unmarshal([]byte(config), &keys) != nil {
		return errors.New("invalid field key configuration")
	}
	for officer, key := range keys {
		if strings.TrimSpace(officer) == "" || len(key) != ed25519.PublicKeySize {
			return errors.New("invalid officer public key")
		}
	}
	s.fieldKeys = keys
	return nil
}

func invalidPacket(reason string) error {
	return &ValidationError{Issues: []FieldIssue{{Pointer: "/signed", Reason: reason, Detail: "Check the packet and current form version."}}}
}

func (s *Service) verifyPacket(actor auth.Principal, signed []byte, key string) (micro.Packet, error) {
	var p micro.Packet
	source, _, err := s.createAuthority(actor)
	pub := s.fieldKeys[string(actor.ID)]
	if err != nil || source != sourceAssisted || len(pub) != ed25519.PublicKeySize {
		return p, domain.ErrForbidden
	}
	if len(signed) <= ed25519.SignatureSize || !ed25519.Verify(pub, signed[ed25519.SignatureSize:], signed[:ed25519.SignatureSize]) {
		return p, invalidPacket("invalid_signature")
	}
	raw := signed[ed25519.SignatureSize:]
	if json.Unmarshal(raw, &p) != nil {
		return p, invalidPacket("invalid_packet")
	}
	if p.Officer != string(actor.ID) || p.Office != string(actor.Office) {
		return p, domain.ErrForbidden
	}
	canonical, _ := json.Marshal(p)
	if !bytes.Equal(raw, canonical) || p.ID == "" || p.ID != key {
		return p, invalidPacket("invalid_packet")
	}
	return p, nil
}

func (s *Service) fieldDraft(actor auth.Principal, p micro.Packet, ref string, now time.Time) (Draft, error) {
	if p.Edition != s.pack.Edition {
		return Draft{}, invalidPacket("stale_schema")
	}
	if p.Captured.IsZero() || p.Captured.After(now) || !p.MatchesForm(s.pack) {
		return Draft{}, invalidPacket("invalid_packet")
	}
	raw, _ := json.Marshal(p.Draft)
	var req createRequest
	if json.Unmarshal(raw, &req) != nil {
		return Draft{}, invalidPacket("invalid_packet")
	}
	draft, err := s.newDraftWithReference(actor, req, now, ref)
	if err != nil {
		return Draft{}, err
	}
	missing, invalid := CheckCompleteness(draft.Kind, draft.Purpose, draft.Profile, s.pack, now.Format(time.DateOnly))
	if len(missing)+len(invalid) > 0 {
		return Draft{}, invalidPacket("incomplete")
	}
	return draft, nil
}

func (s *Service) syncPacket(ctx context.Context, actor auth.Principal, requestID, key string, signed []byte) (string, error) {
	var ref string
	err := s.store.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		p, err := s.verifyPacket(actor, signed, key)
		if err != nil {
			return err
		}
		digest := sha256.Sum256(signed)
		// A committed receipt survives a pack change, but still requires the current officer and signature.
		candidate := newDraftReference()
		ref, err = claimPacket(ctx, tx, key, digest[:], candidate)
		if err != nil || ref != candidate {
			return err
		}
		draft, err := s.fieldDraft(actor, p, ref, s.clock.Now().UTC())
		if err != nil {
			return err
		}
		return s.saveDraft(ctx, tx, actor, requestID, &draft)
	})
	if err != nil && isRefusal(err) {
		if auditErr := s.recordRefusal(ctx, actor, requestID, targetKindNewDraft, refusalReason(err)); auditErr != nil {
			return "", auditErr
		}
	}
	return ref, err
}
