package domain

// OfficeSubject links a source record to its taxpayer, registration or both.
// Reference is an opaque source key, never an authority in its own right.
type OfficeSubject struct {
	Reference, Registration, Taxpayer, TaxType string
}
