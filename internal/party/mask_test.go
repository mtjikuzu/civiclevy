package party

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/external"
)

func TestMaskDraftIncludesNestedStaffFields(t *testing.T) {
	t.Parallel()
	draft := Draft{Owner: "owner", CompanyCheck: &CompanyCheck{Facts: &external.CompanyFacts{
		LegalName: "Example Holdings", Directors: []string{"Grace Hopper"},
	}}, Profile: Profile{
		TradingNames: []string{"Another Alias"},
		Branches:     []Branch{{Name: "First Branch", Contact: &Contact{Email: strPtr("branch@example.test"), Phone: strPtr("123456789")}}},
		DigitalVAT:   &DigitalVAT{SettlementBankReference: strPtr("BANKREF12345")},
	}}
	draft.maskStaffRead("owner")
	if *draft.Profile.Branches[0].Contact.Phone != "123456789" {
		t.Fatal("owner profile was masked")
	}
	draft.maskStaffRead("staff")
	branch := draft.Profile.Branches[0]
	if branch.Name != "First B." || *branch.Contact.Email != "b***@example.test" || *branch.Contact.Phone != "*****6789" {
		t.Fatal("branch projection")
	}
	if draft.Profile.TradingNames[0] != "Another A." || *draft.Profile.DigitalVAT.SettlementBankReference != "********2345" {
		t.Fatal("profile projection")
	}
	if facts := draft.CompanyCheck.Facts; facts.LegalName != "Example H." || facts.Directors[0] != "Grace H." {
		t.Fatal("company projection")
	}
}
