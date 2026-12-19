package registration

import (
	"fmt"
	"sort"
)

// semanticCrosswalk maps internal canonical trader fields to the exchange
// vocabulary validated by the country pack's field grants. It is the single
// place internal fields are renamed for recipients; grant field lists decide
// which exchange names a recipient may receive.
type semanticCrosswalkTable struct {
	fields map[string]string
}

const (
	enquiryFieldTraderID         = "trader_id"
	enquiryFieldIdentifierKind   = "identifier_kind"
	enquiryFieldIssuer           = "issuer"
	enquiryFieldDisplayName      = "display_name"
	enquiryFieldOfficialName     = "official_display_name"
	enquiryFieldImportRole       = "import_role"
	enquiryFieldExportRole       = "export_role"
	enquiryFieldEligibility      = "eligibility"
	enquiryFieldPassEnd          = "pass_end"
	enquiryFieldReviewIndication = "review_indication"
	enquiryFieldSuccessor        = "successor_trader_id"
	enquiryFieldCustomsTraderID  = "customs_trader_id"
)

var enquiryCrosswalk = semanticCrosswalkTable{fields: map[string]string{
	enquiryFieldTraderID:         enquiryFieldTraderID,
	enquiryFieldIdentifierKind:   enquiryFieldIdentifierKind,
	enquiryFieldIssuer:           enquiryFieldIssuer,
	enquiryFieldDisplayName:      enquiryFieldOfficialName,
	enquiryFieldImportRole:       enquiryFieldImportRole,
	enquiryFieldExportRole:       enquiryFieldExportRole,
	enquiryFieldEligibility:      enquiryFieldEligibility,
	enquiryFieldPassEnd:          enquiryFieldPassEnd,
	enquiryFieldReviewIndication: enquiryFieldReviewIndication,
	enquiryFieldSuccessor:        enquiryFieldSuccessor,
	enquiryFieldCustomsTraderID:  enquiryFieldCustomsTraderID,
}}

// project translates canonical values to exchange field names and drops any
// field the recipient grant does not allow. An unknown canonical field is an
// error, matching the pack's rejection of unrecognised exchange fields.
func (c semanticCrosswalkTable) project(canonical map[string]string, granted []string) (map[string]string, error) {
	allowed := make(map[string]struct{}, len(granted))
	for _, field := range granted {
		allowed[field] = struct{}{}
	}
	keys := make([]string, 0, len(canonical))
	for key := range canonical {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make(map[string]string, len(canonical))
	for _, key := range keys {
		exchange, known := c.fields[key]
		if !known {
			return nil, fmt.Errorf("unknown enquiry field %q", key)
		}
		if _, ok := allowed[exchange]; !ok {
			continue
		}
		if canonical[key] == "" {
			continue
		}
		out[exchange] = canonical[key]
	}
	return out, nil
}
