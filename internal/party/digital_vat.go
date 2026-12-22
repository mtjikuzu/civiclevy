package party

import (
	"log/slog"
	"slices"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// PurposeDigitalVAT identifies online cross-border consumer service applications.
const PurposeDigitalVAT = "digital_vat"

const (
	digitalPath           = "/profile/digital_vat"
	rolePath              = digitalPath + "/role"
	servicePath           = digitalPath + "/service"
	tinPath               = digitalPath + "/home_tin"
	settlementCountryPath = digitalPath + "/settlement_country"
	settlementBankPath    = digitalPath + "/settlement_bank_reference"
	fiscalRepPath         = digitalPath + "/fiscal_representative_reference"
)

// DigitalVAT records the non-resident's B2C supply and foreign settlement token.
type DigitalVAT struct {
	Role                          *string `json:"role,omitempty"`
	Service                       *string `json:"service,omitempty"`
	HomeTIN                       *string `json:"home_tin,omitempty"`
	SettlementCountry             *string `json:"settlement_country,omitempty"`
	SettlementBankReference       *string `json:"settlement_bank_reference,omitempty"`
	FiscalRepresentativeReference *string `json:"fiscal_representative_reference,omitempty"`
}

// LogValue keeps tax and settlement identifiers out of logs.
func (DigitalVAT) LogValue() slog.Value { return slog.StringValue("[redacted]") }

func validateDigitalVAT(p *Profile, kind, purpose string, pack *countrypack.Pack, out *issueList) {
	if purpose != PurposeDigitalVAT {
		if p.DigitalVAT != nil {
			out.add(digitalPath, "not_allowed", "only valid for simplified digital VAT")
		}
		return
	}
	if kind != kindOrganisation {
		out.add("/kind", "not_allowed", "digital VAT requires an organisation")
	}
	if p.ResidenceStatus != nil && *p.ResidenceStatus != residenceNonResident {
		out.add(pointerResidenceStatus, "invalid_residence", "digital VAT requires non-residence")
	}
	if d := p.DigitalVAT; d != nil {
		d.validate(pack, out)
	}
}

func (d DigitalVAT) validate(pack *countrypack.Pack, out *issueList) {
	if d.Role != nil {
		choiceValue(d.Role, rolePath, []string{"supplier", "deemed_marketplace"}, out)
	}
	if d.Service != nil {
		choiceValue(d.Service, servicePath, []string{"digital", "remote"}, out)
	}
	if d.HomeTIN != nil {
		validateResidencyTIN(d.HomeTIN, tinPath, out)
	}
	if d.SettlementCountry != nil {
		country := *d.SettlementCountry
		if country == countryHome || !hasJurisdiction(pack, country) {
			out.add(settlementCountryPath, "invalid_country", "a foreign settlement jurisdiction is required")
		}
	}
	validateBankReference(d.SettlementBankReference, settlementBankPath, pack, out)
	if ref := d.FiscalRepresentativeReference; ref != nil && !validEvidenceToken(*ref, pack.Identity.EvidenceToken) {
		out.add(fiscalRepPath, "invalid_format", "invalid local representative evidence reference")
	}
}

func (r *fieldRequirements) digitalVAT(p *Profile, pack *countrypack.Pack) {
	d := p.DigitalVAT
	if d == nil {
		d = &DigitalVAT{}
	}
	r.require(rolePath, "supplier or deemed marketplace role is required", missingText(d.Role))
	r.require(servicePath, "cross-border consumer service type is required", missingText(d.Service))
	if missingText(p.LEI) {
		r.require(tinPath, "home TIN or LEI is required", missingText(d.HomeTIN))
	}
	r.require(settlementCountryPath, "foreign settlement country is required", missingText(d.SettlementCountry))
	r.require(settlementBankPath, "foreign settlement bank token is required", missingText(d.SettlementBankReference))
	for _, field := range pack.DigitalVATDomesticRequirements {
		switch field {
		case "address":
			domestic := slices.ContainsFunc(p.Addresses, func(a Address) bool {
				return a.Use != nil && *a.Use == addressPhysical && a.Country != nil && *a.Country == countryHome
			})
			r.require("/profile/addresses", "domestic physical address is required", !domestic)
		case "bank":
			r.require(pointerBankReference, "domestic bank token is required", missingText(p.BankReference))
		case "fiscal_representative":
			r.require(fiscalRepPath, "local fiscal representative evidence is required", missingText(d.FiscalRepresentativeReference))
		}
	}
}
