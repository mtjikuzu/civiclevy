package registration

import (
	"log/slog"
	"slices"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

// CustomsParty is the authorised WCO Party subset. Address and communication
// deliberately exclude coordinates, preferences and correspondence contents.
type CustomsParty struct {
	TraderID      string            `json:"trader_id"`
	CustomsID     string            `json:"customs_trader_id,omitempty"`
	Name          string            `json:"official_display_name,omitempty"`
	ImportRole    string            `json:"import_role,omitempty"`
	ExportRole    string            `json:"export_role,omitempty"`
	Status        string            `json:"status,omitempty"`
	Address       map[string]string `json:"address,omitempty"`
	Communication map[string]string `json:"communication,omitempty"`
}

// LogValue keeps identifiers and contact details out of structured logs.
func (CustomsParty) LogValue() slog.Value { return slog.StringValue("[redacted]") }

func projectCustomsParty(target enquiryTarget, status string, grant countrypack.Grant) CustomsParty {
	out := CustomsParty{TraderID: target.traderID}
	if slices.Contains(grant.Fields, enquiryFieldCustomsTraderID) {
		out.CustomsID = target.customsCode
	}
	if slices.Contains(grant.Fields, "status") {
		out.Status = status
	}
	if status != TaxpayerStatusActive {
		return out
	}
	if slices.Contains(grant.Fields, enquiryFieldOfficialName) {
		out.Name = target.party.DisplayName
	}
	if slices.Contains(grant.Fields, enquiryFieldImportRole) {
		out.ImportRole = enquiryRole(target.profile.ImportIntent, enquiryImportRole)
	}
	if slices.Contains(grant.Fields, enquiryFieldExportRole) {
		out.ExportRole = enquiryRole(target.profile.ExportIntent, enquiryExportRole)
	}
	if address, ok := physicalAddress(target.profile); ok && slices.Contains(grant.Fields, "party_address") {
		out.Address = partyFields(map[string]*string{"first_line": address.FirstLine, "second_line": address.SecondLine, "locality": address.Locality, "region": address.Region, "postal_code": address.PostalCode, "country": address.Country})
	}
	if contact := target.profile.Contact; contact != nil && slices.Contains(grant.Fields, "party_communication") {
		out.Communication = partyFields(map[string]*string{channelEmail: contact.Email, channelPhone: contact.Phone})
	}
	return out
}

func partyFields(fields map[string]*string) map[string]string {
	out := make(map[string]string)
	for name, v := range fields {
		if value := stringValue(v); value != "" {
			out[name] = value
		}
	}
	return out
}
