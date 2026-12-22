package countrypack

import (
	"slices"
	"testing"
)

func TestE2gProfileFollowUpRulesFromPack(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	if pack.LargeTaxpayerOfficeCode() != "B" || pack.LargeTaxpayerSegmentCode() != "large" {
		t.Fatalf("configured large taxpayer target = %q/%q, want B/large",
			pack.LargeTaxpayerOfficeCode(), pack.LargeTaxpayerSegmentCode())
	}
	var nilPack *Pack
	if nilPack.LargeTaxpayerOfficeCode() != "" || nilPack.LargeTaxpayerSegmentCode() != "" {
		t.Fatal("nil pack large taxpayer target should be empty")
	}
	if !pack.LargeTaxpayerSector("4690") {
		t.Fatal("4690 is not designated as a large-taxpayer sector")
	}
	if pack.LargeTaxpayerSector("6201") {
		t.Fatal("6201 unexpectedly designated as a large-taxpayer sector")
	}
	if pack.LargeTaxpayerSector("") {
		t.Fatal("empty sector unexpectedly designated")
	}
	if pack.FinancialYearEndField() != FieldProfileFinancialYearEnd {
		t.Fatalf("financial year end field = %q", pack.FinancialYearEndField())
	}
	if pack.PrimarySectorField() != FieldProfilePrimarySector {
		t.Fatalf("primary sector field = %q", pack.PrimarySectorField())
	}
}

func TestE2gEvaluateProfileFollowUpsYearEnd(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	decision := pack.EvaluateProfileFollowUps(ProfileFollowUpFacts{
		ChangedFields:   []string{"/profile/financial_year_end"},
		PreviousYearEnd: "02-28",
		NewYearEnd:      "12-31",
	})
	if !decision.YearEndChange || decision.PreviousYearEnd != "02-28" || decision.NewYearEnd != "12-31" {
		t.Fatalf("year end decision = %+v", decision)
	}
	for name, facts := range map[string]ProfileFollowUpFacts{
		"unchanged": {ChangedFields: []string{"/profile/financial_year_end"}, PreviousYearEnd: "02-28", NewYearEnd: "02-28"},
		"field not changed": {
			ChangedFields: []string{"/profile/contact/phone"}, PreviousYearEnd: "02-28", NewYearEnd: "12-31",
		},
		"no new date": {ChangedFields: []string{"/profile/financial_year_end"}, PreviousYearEnd: "02-28"},
	} {
		if got := pack.EvaluateProfileFollowUps(facts); got.YearEndChange {
			t.Fatalf("%s year end change = true, want false", name)
		}
	}
}

func TestE2gEvaluateProfileFollowUpsSectorTransfer(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	decision := pack.EvaluateProfileFollowUps(ProfileFollowUpFacts{
		ChangedFields:  []string{"/profile/primary_sector"},
		PreviousSector: "6201",
		NewSector:      "4690",
	})
	if !decision.SectorTransfer || decision.PreviousSector != "6201" || decision.NewSector != "4690" {
		t.Fatalf("sector decision = %+v", decision)
	}
	for name, facts := range map[string]ProfileFollowUpFacts{
		"non designated": {ChangedFields: []string{"/profile/primary_sector"}, PreviousSector: "4690", NewSector: "6201"},
		"same sector":    {ChangedFields: []string{"/profile/primary_sector"}, PreviousSector: "4690", NewSector: "4690"},
		"field not changed": {
			ChangedFields: []string{"/profile/addresses/0/first_line"}, PreviousSector: "6201", NewSector: "4690",
		},
		"no new sector": {ChangedFields: []string{"/profile/primary_sector"}, PreviousSector: "4690"},
	} {
		if got := pack.EvaluateProfileFollowUps(facts); got.SectorTransfer {
			t.Fatalf("%s sector transfer = true, want false", name)
		}
	}
}

func TestE2gEvaluateProfileFollowUpsCertificateFields(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	decision := pack.EvaluateProfileFollowUps(ProfileFollowUpFacts{
		ChangedFields: []string{
			"/profile/contact/phone",
			"/profile/addresses/0/first_line",
			"/profile/legal_form",
			"/profile/addresses/0/locality",
		},
	})
	if !decision.CertificateReplacement {
		t.Fatal("certificate replacement = false, want true")
	}
	want := []string{
		"/profile/addresses/0/first_line",
		"/profile/addresses/0/locality",
		"/profile/legal_form",
	}
	if !slices.Equal(decision.CertificateFields, want) {
		t.Fatalf("certificate fields = %v, want %v", decision.CertificateFields, want)
	}
	none := pack.EvaluateProfileFollowUps(ProfileFollowUpFacts{
		ChangedFields: []string{"/profile/contact/phone"},
	})
	if none.CertificateReplacement || len(none.CertificateFields) != 0 {
		t.Fatalf("contact change certificate decision = %+v", none)
	}
}

func TestE2gPackWithoutFollowUpDesignationsQueuesNothing(t *testing.T) {
	t.Parallel()
	pack, err := Load(validPackBytes(t), testClock())
	if err != nil {
		t.Fatalf("load pack: %v", err)
	}
	custom := *pack
	custom.ProfileFollowUp = ProfileFollowUpRules{}
	decision := custom.EvaluateProfileFollowUps(ProfileFollowUpFacts{
		ChangedFields:  []string{"/profile/primary_sector", "/profile/addresses/0/first_line"},
		PreviousSector: "6201",
		NewSector:      "4690",
	})
	if decision.SectorTransfer || decision.CertificateReplacement {
		t.Fatalf("empty designation decision = %+v, want no transfer/certificate", decision)
	}
	// Default year-end path still works without explicit configuration.
	yearEnd := custom.EvaluateProfileFollowUps(ProfileFollowUpFacts{
		ChangedFields:   []string{"/profile/financial_year_end"},
		PreviousYearEnd: "02-28",
		NewYearEnd:      "12-31",
	})
	if !yearEnd.YearEndChange {
		t.Fatalf("default year end decision = %+v", yearEnd)
	}
	custom.ProfileFollowUp = ProfileFollowUpRules{
		FinancialYearEndField: "/profile/custom_fye",
		PrimarySectorField:    "/profile/sector",
		LargeTaxpayerSectors:  []string{"6201"},
		CertificateFields:     []string{"/profile/contact"},
	}
	customDecision := custom.EvaluateProfileFollowUps(ProfileFollowUpFacts{
		ChangedFields:  []string{"/profile/sector", "/profile/contact/email"},
		PreviousSector: "4690",
		NewSector:      "6201",
	})
	if !customDecision.SectorTransfer || !customDecision.CertificateReplacement {
		t.Fatalf("custom designation decision = %+v", customDecision)
	}
	if custom.FinancialYearEndField() != "/profile/custom_fye" ||
		custom.PrimarySectorField() != "/profile/sector" {
		t.Fatalf("custom field paths = %q/%q", custom.FinancialYearEndField(), custom.PrimarySectorField())
	}
}

func TestE2gNilPackFollowUpMethods(t *testing.T) {
	t.Parallel()
	var pack *Pack
	if pack.LargeTaxpayerSector("4690") || pack.FinancialYearEndField() != FieldProfileFinancialYearEnd ||
		pack.PrimarySectorField() != FieldProfilePrimarySector {
		t.Fatal("nil pack follow-up helpers returned unexpected values")
	}
	if got := pack.EvaluateProfileFollowUps(ProfileFollowUpFacts{
		ChangedFields:  []string{"/profile/primary_sector"},
		PreviousSector: "6201",
		NewSector:      "4690",
	}); got.YearEndChange || got.SectorTransfer || got.CertificateReplacement || len(got.CertificateFields) != 0 {
		t.Fatalf("nil pack decision = %+v", got)
	}
}

func TestE2gProfileFollowUpValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		set  func(m map[string]any)
		want string
	}{
		{name: "unknown large taxpayer sector", set: func(m map[string]any) {
			set(obj(m, "profileFollowUp"), "largeTaxpayerSectors", []any{"9999"})
		}, want: "profileFollowUp.largeTaxpayerSectors"},
		{name: "duplicate large taxpayer sector", set: func(m map[string]any) {
			set(obj(m, "profileFollowUp"), "largeTaxpayerSectors", []any{"4690", "4690"})
		}, want: "profileFollowUp.largeTaxpayerSectors"},
		{name: "unknown large taxpayer office", set: func(m map[string]any) {
			set(obj(m, "profileFollowUp"), "largeTaxpayerOffice", "Z")
		}, want: "profileFollowUp.largeTaxpayerOffice"},
		{name: "invalid large taxpayer segment", set: func(m map[string]any) {
			set(obj(m, "profileFollowUp"), "largeTaxpayerSegment", "large segment")
		}, want: "profileFollowUp.largeTaxpayerSegment"},
		{name: "invalid certificate path", set: func(m map[string]any) {
			set(obj(m, "profileFollowUp"), "certificateFields", []any{"addresses"})
		}, want: "profileFollowUp.certificateFields"},
		{name: "duplicate certificate path", set: func(m map[string]any) {
			set(obj(m, "profileFollowUp"), "certificateFields", []any{"/profile/addresses", "/profile/addresses"})
		}, want: "profileFollowUp.certificateFields"},
		{name: "invalid standard year", set: func(m map[string]any) {
			set(obj(m, "profileFollowUp"), "standardYearMonths", 0)
		}, want: "profileFollowUp.standardYearMonths"},
		{name: "invalid transition limit", set: func(m map[string]any) {
			set(obj(m, "profileFollowUp"), "maxTransitionalMonths", 0)
		}, want: "profileFollowUp.maxTransitionalMonths"},
		{name: "invalid year end path", set: func(m map[string]any) {
			set(obj(m, "profileFollowUp"), "financialYearEndField", "/profile/ ")
		}, want: "profileFollowUp.financialYearEndField"},
		{name: "invalid sector path", set: func(m map[string]any) {
			set(obj(m, "profileFollowUp"), "primarySectorField", "primary_sector")
		}, want: "profileFollowUp.primarySectorField"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadMutated(t, tc.set)
			assertNamedFailure(t, err, tc.want, "9999")
		})
	}
}
