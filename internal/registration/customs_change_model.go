package registration

import (
	"slices"
	"strings"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

const (
	customsPending   = "pending"
	customsDuplicate = "duplicate"
)

type customsChange struct {
	Version int64        `json:"version"`
	Party   CustomsParty `json:"party"`
}

type customsResult struct {
	Outcome       string `json:"outcome"`
	Application   string `json:"application,omitempty"`
	StatusRequest string `json:"status_request,omitempty"`
}

func invalidCustomsField(field string) error {
	return validationError(issueList{{Pointer: "/party/" + field, Reason: reasonInvalidValue, Detail: "invalid Customs Party change"}})
}

func (p CustomsParty) authorizeFields(grant countrypack.Grant) error {
	fields := map[string]bool{enquiryFieldCustomsTraderID: p.CustomsID != "", enquiryFieldOfficialName: p.Name != "",
		enquiryFieldImportRole: p.ImportRole != "", enquiryFieldExportRole: p.ExportRole != "", "status": p.Status != "",
		fieldTier: p.AEOTier != "", fieldBrokers: p.Brokers != nil,
		"party_address": p.Address != nil, "party_communication": p.Communication != nil}
	for field, supplied := range fields {
		if supplied && !slices.Contains(grant.Fields, field) {
			return domain.ErrForbidden
		}
	}
	return nil
}

func applyPartyFields(group string, values map[string]string, fields map[string]**string) error {
	for key, value := range values {
		dest, ok := fields[key]
		if !ok || strings.TrimSpace(value) == "" {
			return invalidCustomsField(group)
		}
		*dest = &value
	}
	return nil
}

func applyPartyAddress(profile *party.Profile, values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	profile.Addresses = slices.Clone(profile.Addresses)
	for i := range profile.Addresses {
		a := &profile.Addresses[i]
		if stringValue(a.Use) == addressPhysicalUse {
			return applyPartyFields("address", values, customsAddressFields(a))
		}
	}
	return invalidCustomsField("address")
}

func (p CustomsParty) amend(profile party.Profile, current CustomsParty) (party.Profile, error) {
	if p.Name != "" && p.Name != current.Name {
		if profile.RegisteredName == nil || strings.TrimSpace(p.Name) == "" {
			return profile, invalidCustomsField(enquiryFieldOfficialName)
		}
		profile.RegisteredName = &p.Name
	}
	if p.ImportRole != "" {
		profile.ImportIntent = new(p.ImportRole == enquiryImportRole)
	}
	if p.ExportRole != "" {
		profile.ExportIntent = new(p.ExportRole == enquiryExportRole)
	}
	if len(p.Communication) > 0 {
		var contact party.Contact
		if profile.Contact != nil {
			contact = *profile.Contact
		}
		if err := applyPartyFields("communication", p.Communication, customsContactFields(&contact)); err != nil {
			return profile, err
		}
		profile.Contact = &contact
	}
	err := applyPartyAddress(&profile, p.Address)
	return profile, err
}

func (p CustomsParty) changesProfile(current CustomsParty) (bool, error) {
	if p.ImportRole != "" && p.ImportRole != enquiryImportRole && p.ImportRole != enquiryRoleNone {
		return false, invalidCustomsField(enquiryFieldImportRole)
	}
	if p.ExportRole != "" && p.ExportRole != enquiryExportRole && p.ExportRole != enquiryRoleNone {
		return false, invalidCustomsField(enquiryFieldExportRole)
	}
	return differs(p.Name, current.Name) || differs(p.ImportRole, current.ImportRole) || differs(p.ExportRole, current.ExportRole) ||
		changedPartyFields(p.Address, current.Address) || changedPartyFields(p.Communication, current.Communication), nil
}

func differs(value, current string) bool { return value != "" && value != current }

func changedPartyFields(values, current map[string]string) bool {
	for key, value := range values {
		if old, ok := current[key]; !ok || value != old {
			return true
		}
	}
	return false
}

func customsProposal(status string) (string, error) {
	switch status {
	case TypeRegistrationStateActive:
		return TypeStatusProposalReactivate, nil
	case TypeRegistrationStateSuspended:
		return TypeStatusProposalSuspended, nil
	case TypeRegistrationStateClosed, TaxpayerStatusDeregistered:
		return TypeStatusProposalClose, nil
	default:
		return "", invalidCustomsField("status")
	}
}
