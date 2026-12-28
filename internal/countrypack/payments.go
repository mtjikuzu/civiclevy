package countrypack

// PaymentsPolicy is the Payments section of a country pack. Feature settings
// are added by the items that own them.
type PaymentsPolicy struct{}

func (PaymentsPolicy) validate() error {
	return nil
}
