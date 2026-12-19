package registration

import (
	"context"
	"strings"
)

const exampleCivilProof = "PROOF12345"

// A simulation is scoped to one dispatch. Only Receive sees the fields that
// passed the sharing guard. No mutable result is shared between submissions.
type simulation struct {
	match   func(map[string]string) bool
	outcome string
	proof   string
	fault   string
}

func (s *simulation) Receive(_ context.Context, _ string, fields map[string]string) error {
	switch s.fault {
	case "pending":
		return ErrCheckPending
	case "unavailable":
		return ErrProviderUnavailable
	case CheckOutcomeTimeout:
		return ErrProviderTimeout
	case "malformed":
		return ErrMalformedCheckReply
	case "empty":
		s.outcome = ""
		return nil
	case "unreadable":
		s.outcome = "not-a-valid-outcome"
		return nil
	}
	switch {
	case s.match == nil:
		s.outcome = blocked
	case s.match(fields):
		s.outcome = passed
	default:
		s.outcome = failed
	}
	return nil
}

// The example registries are closed sets: unknown records never match.
func exampleSimulations() map[string]simulation {
	return map[string]simulation{
		civil: {proof: exampleCivilProof, match: func(f map[string]string) bool {
			if f["birth_date"] != "1990-01-01" || f["official_name"] != "Ada Lovelace" {
				return false
			}
			switch f["document_kind"] {
			case "card":
				return f["issuer"] == "HOME" && f["document_number"] == "000000001"
			case "passport":
				return f["issuer"] == "AWAY" && f["document_number"] == "AB123456"
			}
			return false
		}},
		company: {proof: "COMPANY12345", match: func(f map[string]string) bool {
			// The second company is registered but inactive.
			active := map[string]bool{"00001234": true, "00001235": false}
			return active[f["company_number"]] && (f["incorporation_country"] == "HOME" || f["incorporation_country"] == "AWAY") &&
				f["registered_name"] == "Example Holdings Ltd" && f["incorporation_date"] == "2020-01-01"
		}},
		bank: {match: func(f map[string]string) bool {
			holders := map[string]string{"BANKREF12345": exampleCivilProof, "BANK00000002": "OTHER12345", "BANK00000003": "COMPANY12345"}
			if proof, known := holders[f["bank_token"]]; known {
				return proof == f["subject_evidence_token"]
			}
			return strings.HasPrefix(f["bank_token"], "BANKU") && f["subject_evidence_token"] == exampleCivilProof
		}},
		registryProvider: {match: func(map[string]string) bool { return true }},
	}
}
