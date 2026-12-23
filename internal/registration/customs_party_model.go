package registration

import (
	"log/slog"
	"slices"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/party"
)

// CustomsParty is the authorised WCO Party subset. Address and communication
// deliberately exclude coordinates, preferences and correspondence contents.
type CustomsParty struct {
	AEOTier       string            `json:"aeo_tier,omitempty"`
	Brokers       []CustomsBroker   `json:"broker_mandates,omitempty"`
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
		out.Address = partyFields(customsAddressFields(&address))
	}
	if contact := target.profile.Contact; contact != nil && slices.Contains(grant.Fields, "party_communication") {
		out.Communication = partyFields(customsContactFields(contact))
	}
	return out
}

func partyFields(fields map[string]**string) map[string]string {
	out := make(map[string]string)
	for name, v := range fields {
		if value := stringValue(*v); value != "" {
			out[name] = value
		}
	}
	return out
}

// Share the WCO field allowlist between projection and partial updates.
func customsAddressFields(a *party.Address) map[string]**string {
	return map[string]**string{
		"first_line": &a.FirstLine, "second_line": &a.SecondLine,
		"locality": &a.Locality, "region": &a.Region,
		"postal_code": &a.PostalCode, "country": &a.Country,
	}
}

func customsContactFields(c *party.Contact) map[string]**string {
	return map[string]**string{channelEmail: &c.Email, channelPhone: &c.Phone}
}
