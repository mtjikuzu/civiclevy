package registration

import (
	"context"
	"encoding/json"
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
			return active[f[fieldCompanyNumber]] && exampleCountry(f[fieldIncorporationCountry]) &&
				f["registered_name"] == "Example Holdings Ltd" && f["incorporation_date"] == "2020-01-01"
		}},
		bank: {match: func(f map[string]string) bool {
			holders := map[string]string{"BANKREF12345": exampleCivilProof, "BANK00000002": "OTHER12345", "BANK00000003": "COMPANY12345"}
			if proof, known := holders[f["bank_token"]]; known {
				return proof == f["subject_evidence_token"]
			}
			return strings.HasPrefix(f["bank_token"], "BANKU") && f["subject_evidence_token"] == exampleCivilProof
		}},
		ownershipProvider: {match: exampleOwnershipMatch},
		telecomProvider: {match: func(f map[string]string) bool {
			switch f[channelPhone] {
			case "+12345678", "+12345679", "+19876543":
				return true
			}
			return false
		}},
		utilityProvider:  {match: exampleUtilityMatch},
		registryProvider: {match: func(map[string]string) bool { return true }},
	}
}

func exampleCountry(country string) bool {
	return country == "HOME" || country == "AWAY"
}

func exampleUtilityMatch(f map[string]string) bool {
	if !exampleCountry(f["country"]) || f["locality"] != "Town" {
		return false
	}
	switch f["first_line"] {
	case "1 Main St", "2 Corrected St", "3 North Road", "1 Subsidiary Road", "1 Group Road", "1 Default Date Road",
		"1 Company Road", "1 Exchange Road", "2 Shared Road", "2 Other Road", "2 Holder Road":
		return true
	}
	return false
}

func exampleOwnershipMatch(f map[string]string) bool {
	if !exampleCountry(f[fieldIncorporationCountry]) {
		return false
	}
	switch f[fieldCompanyNumber] {
	case "00001234", "00001239", "00004321", "00005555", "00009999":
		if matchesExampleOfficers(f[fieldOwnershipDigest]) {
			return true
		}
		if f[fieldCompanyNumber] != "00001234" {
			return false
		}
		trust := []OwnershipParty{
			{Role: "settlor", FullName: "Synthetic Settlor", Identifier: "SET", ProfitPercent: "25", PEP: true},
			{Role: "protector", FullName: "Synthetic Protector", Identifier: "PRO", EffectiveControl: true},
			{Role: "beneficiary", FullName: "Synthetic Beneficiary", Identifier: "BEN", OwnershipPercent: "24.99"},
			{Role: "trustee", FullName: "Synthetic Trustee", IdentifierAbsenceReason: "Pending issue"},
		}
		return matchesDeclaration(f[fieldOwnershipDigest], trust)
	}
	return false
}

func matchesExampleOfficers(digest string) bool {
	return matchesDeclaration(digest, []OwnershipParty{
		{Role: "senior_managing_official", FullName: "Example Manager", Identifier: "M01"},
		{Role: "public_officer", FullName: "Example Officer", Identifier: "P01"},
	})
}

func matchesDeclaration(digest string, people []OwnershipParty) bool {
	raw, err := json.Marshal(people)
	return err == nil && digest == declarationDigest(raw)
}
