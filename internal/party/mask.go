package party

import "github.com/mtjikuzu/civiclevy/internal/protected"

// MaskForStaff projects a freshly loaded response after all business rules
// have run. Never use this projection for persistence or duplicate matching.
func (p *Profile) MaskForStaff() {
	maskString(&p.GivenNames, protected.Name)
	maskString(&p.FamilyName, protected.Initials)
	for _, name := range []**string{&p.SpouseName, &p.RegisteredName, &p.TradingName, &p.Trustee, &p.Beneficiary} {
		maskString(name, protected.Name)
	}
	for i, v := range p.TradingNames {
		p.TradingNames[i] = protected.Name(v)
	}
	for _, id := range []**string{&p.BankReference, &p.TradeNumber, &p.CompanyNumber} {
		maskString(id, protected.LastFour)
	}
	if p.Identity != nil {
		maskString(&p.Identity.DocumentNumber, protected.LastFour)
	}
	if p.DigitalVAT != nil {
		maskString(&p.DigitalVAT.SettlementBankReference, protected.LastFour)
	}
	maskContact(p.Contact)
	for i := range p.Branches {
		b := &p.Branches[i]
		b.Name = protected.Name(b.Name)
		maskContact(b.Contact)
	}
}

func maskContact(c *Contact) {
	if c != nil {
		maskString(&c.Phone, protected.LastFour)
		maskString(&c.Email, protected.Email)
	}
}

func maskString(field **string, mask func(string) string) {
	if *field != nil {
		v := mask(**field)
		*field = &v
	}
}

func (d *Draft) maskStaffRead(reader string) {
	if d.Owner != "" && reader == d.Owner {
		return
	}
	d.Profile.MaskForStaff()
	if d.CompanyCheck != nil && d.CompanyCheck.Facts != nil {
		facts := d.CompanyCheck.Facts
		facts.LegalName = protected.Name(facts.LegalName)
		for i, v := range facts.Directors {
			facts.Directors[i] = protected.Name(v)
		}
	}
}
