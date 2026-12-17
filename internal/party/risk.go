package party

import "github.com/mtjikuzu/civiclevy/internal/countrypack"

// RiskFacts maps a profile snapshot onto the explicit trade and financial
// inputs the pack's risk rules evaluate. Missing fields stay empty or nil so
// they are never treated as zero.
func RiskFacts(kind string, profile Profile, firstImportIntentOn, assessedOn string) countrypack.RiskFacts {
	refund := ""
	if profile.ExpectedRefund != nil {
		refund = profile.ExpectedRefund.String()
	}
	incorporation := ""
	if profile.IncorporationDate != nil {
		incorporation = *profile.IncorporationDate
	}
	turnover := ""
	if profile.AnnualTurnover != nil {
		turnover = profile.AnnualTurnover.String()
	}
	return countrypack.RiskFacts{
		Kind:                kind,
		ImportIntent:        ImportIntentDeclared(profile),
		FirstImportIntentOn: firstImportIntentOn,
		ExpectedRefund:      refund,
		IncorporationDate:   incorporation,
		EmployeeCount:       profile.EmployeeCount,
		AnnualTurnover:      turnover,
		AssessedOn:          assessedOn,
	}
}

// EvaluateRisk applies the pack risk rules to a profile snapshot.
func EvaluateRisk(kind string, profile Profile, pack *countrypack.Pack, firstImportIntentOn, assessedOn string) countrypack.RiskDecision {
	return pack.EvaluateRisk(RiskFacts(kind, profile, firstImportIntentOn, assessedOn))
}

// ImportIntentDeclared reports whether the profile explicitly declares import
// intent.
func ImportIntentDeclared(profile Profile) bool {
	return profile.ImportIntent != nil && *profile.ImportIntent
}
