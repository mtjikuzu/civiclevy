package party

import "github.com/mtjikuzu/civiclevy/internal/external"

// SetEID configures the local assertion source before serving requests.
func (s *Service) SetEID(adapter external.LocalEID) { s.eid = adapter }

func (s *Service) bindEID(p *Profile, handle, owner, kind, purpose string, out *issueList) {
	c, ok := s.eid.Verify(handle, owner)
	if !ok || s.pack.Identity.EIDReference != "hmac-sha256" || kind != kindIndividual || purpose != purposeFull {
		out.add("/eid_assertion", "unverified", "a verified assertion for this applicant and registration is required")
		return
	}
	status, country := residenceResident, countryHome
	verified := Profile{
		eidHash:    s.ownershipKey.BlindIndex("national-eid", c.Subject),
		GivenNames: &c.GivenNames, FamilyName: &c.FamilyName, BirthDate: &c.BirthDate,
		Gender: &c.Gender, Nationality: &c.Citizenship, VitalStatus: &c.VitalStatus,
		ResidenceStatus: &status, ResidenceCountry: &country,
		Identity: &Identity{DocumentKind: &c.DocumentKind, IssuingCountry: &c.IssuingCountry, DocumentNumber: &c.DocumentNumber},
		Evidence: &Evidence{Reference: &c.EvidenceToken},
	}
	*out = append(*out, p.PreserveEID(verified)...)
}

// VerifiedEID reports whether the stored profile carries a verified binding.
func (p Profile) VerifiedEID() bool { return p.eidHash != "" }

type lockedClaim struct {
	pointer string
	target  **string
	value   *string
}

func (p *Profile) lockedClaims(bound Profile) []lockedClaim {
	if p.Identity == nil {
		p.Identity = &Identity{}
	}
	if p.Evidence == nil {
		p.Evidence = &Evidence{}
	}
	return []lockedClaim{
		{pointerGivenNames, &p.GivenNames, bound.GivenNames},
		{pointerFamilyName, &p.FamilyName, bound.FamilyName},
		{pointerBirthDate, &p.BirthDate, bound.BirthDate},
		{pointerGender, &p.Gender, bound.Gender},
		{pointerNationality, &p.Nationality, bound.Nationality},
		{pointerVitalStatus, &p.VitalStatus, bound.VitalStatus},
		{pointerResidenceStatus, &p.ResidenceStatus, bound.ResidenceStatus},
		{pointerResidenceCountry, &p.ResidenceCountry, bound.ResidenceCountry},
		{pointerDocumentKind, &p.Identity.DocumentKind, bound.Identity.DocumentKind},
		{pointerIssuingCountry, &p.Identity.IssuingCountry, bound.Identity.IssuingCountry},
		{pointerDocumentNumber, &p.Identity.DocumentNumber, bound.Identity.DocumentNumber},
		{pointerEvidenceReference, &p.Evidence.Reference, bound.Evidence.Reference},
	}
}

// PreserveEID restores omitted fields and rejects substitutions on both revision paths.
func (p *Profile) PreserveEID(bound Profile) []FieldIssue {
	if !bound.VerifiedEID() {
		return nil
	}
	var issues issueList
	for _, field := range p.lockedClaims(bound) {
		if supplied := *field.target; supplied != nil && *supplied != *field.value {
			issues.add(field.pointer, "read_only", "verified identity fields cannot be changed")
		}
		*field.target = field.value
	}
	p.eidHash = bound.eidHash
	return issues
}
