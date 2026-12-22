// Package micro defines the shared mobile, USSD and field registration form.
package micro

import "github.com/mtjikuzu/civiclevy/internal/countrypack"

// Shared micro registration prompts and field names.
const (
	Declaration   = "Resident informal trader with a local identity card and physical address, no imports, exports or expected refund."
	EmployeeCount = "employee_count"
	addressKey    = "addresses"
	home          = "HOME"
)

// Field describes one required answer in the micro form.
type Field struct {
	group, Key  string
	Label, Type string
	Choices     []countrypack.Choice
}

// Fields builds the ordered form for this pack edition.
func Fields(pack *countrypack.Pack) []Field {
	fields := []Field{
		{Key: "given_names", Label: "Given names"},
		{Key: "family_name", Label: "Family name"},
		{Key: "birth_date", Label: "Birth date (YYYY-MM-DD)", Type: "date"},
		{group: "identity", Key: "document_number", Label: "Identity card number"},
		{group: "evidence", Key: "reference", Label: "Evidence reference"},
		{group: addressKey, Key: "first_line", Label: "Street address"},
		{group: addressKey, Key: "locality", Label: "Town or locality"},
	}
	format := pack.AddressFormats[home]
	for _, j := range pack.Jurisdictions {
		if j.Code == home && format.RequireRegion && len(j.Subdivisions) > 0 {
			region := Field{group: addressKey, Key: "region", Label: "Region"}
			for _, sub := range j.Subdivisions {
				region.Choices = append(region.Choices, countrypack.Choice{Code: sub.Code, Label: sub.Name})
			}
			fields = append(fields, region)
		}
	}
	if format.Postcode.Length > 0 {
		fields = append(fields, Field{group: addressKey, Key: "postal_code", Label: "Postal code"})
	}
	if pack.Contact.Required != countrypack.ContactEmail {
		fields = append(fields, Field{group: "contact", Key: "phone", Label: "Phone with country code", Type: "tel"})
	}
	if pack.Contact.Required == countrypack.ContactBoth || pack.Contact.Required == countrypack.ContactEmail {
		fields = append(fields, Field{group: "contact", Key: "email", Label: "Email address", Type: "email"})
	}
	return append(fields, Field{Key: "primary_sector", Label: "Business sector", Choices: pack.Public().Sectors},
		Field{Key: "annual_turnover", Label: "Annual turnover"}, Field{Key: EmployeeCount, Label: "Number of employees", Type: "number"})
}

// NewDraft applies the facts confirmed by the declaration.
func NewDraft() map[string]any {
	return map[string]any{"kind": "individual", "purpose": "full", "profile": map[string]any{
		"economic_activity": true, "informal_activity": true, "import_intent": false, "export_intent": false, "expected_refund": "0",
		"residence_status": "resident", "residence_country": home,
		"identity": map[string]any{"document_kind": "card", "issuing_country": home},
		addressKey: []any{map[string]any{"use": "physical", "country": home}},
	}}
}

// Target returns the profile object containing this answer.
func (f Field) Target(p map[string]any) map[string]any {
	switch f.group {
	case "":
		return p
	case addressKey:
		addresses, _ := p[addressKey].([]any)
		if len(addresses) != 1 {
			return nil
		}
		address, _ := addresses[0].(map[string]any)
		return address
	default:
		if p[f.group] == nil {
			p[f.group] = map[string]any{}
		}
		group, _ := p[f.group].(map[string]any)
		return group
	}
}
