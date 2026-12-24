package external

import (
	"testing"
	"testing/fstest"
)

const (
	practiceTestKind   = "tax_practitioner"
	practiceTestNumber = "PR-000001"
)

func practiceMapFS(record string) fstest.MapFS {
	return fstest.MapFS{
		practiceTestKind + "/" + practiceTestNumber + ".json": &fstest.MapFile{Data: []byte(record)},
	}
}

func TestLocalPracticeRegisterReadsVerifiedRecords(t *testing.T) {
	t.Parallel()
	if verified, err := (LocalPracticeRegister{}).CheckPractice(t.Context(), practiceTestKind, practiceTestNumber); err != nil || verified {
		t.Fatalf("nil filesystem verified = %v, err = %v; want false, nil", verified, err)
	}
	cases := []struct {
		name     string
		files    fstest.MapFS
		kind     string
		number   string
		verified bool
	}{
		{"verified record", practiceMapFS(`{"kind":"tax_practitioner","practice_number":"PR-000001","verified":true}`), practiceTestKind, practiceTestNumber, true},
		{"unverified record", practiceMapFS(`{"kind":"tax_practitioner","practice_number":"PR-000001","verified":false}`), practiceTestKind, practiceTestNumber, false},
		{"missing record", practiceMapFS(`{}`), practiceTestKind, "PR-000002", false},
		{"malformed record", practiceMapFS(`{`), practiceTestKind, practiceTestNumber, false},
		{"wrong kind", practiceMapFS(`{"kind":"accounting_officer","practice_number":"PR-000001","verified":true}`), practiceTestKind, practiceTestNumber, false},
		{"wrong number", practiceMapFS(`{"kind":"tax_practitioner","practice_number":"PR-000002","verified":true}`), practiceTestKind, practiceTestNumber, false},
		{"missing filesystem", nil, practiceTestKind, practiceTestNumber, false},
		{"empty kind", practiceMapFS(`{}`), "", practiceTestNumber, false},
		{"path in kind", practiceMapFS(`{}`), "../tax_practitioner", practiceTestNumber, false},
		{"path in number", practiceMapFS(`{}`), practiceTestKind, "../PR-000001", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			register := LocalPracticeRegister{Files: tc.files}
			verified, err := register.CheckPractice(t.Context(), tc.kind, tc.number)
			if err != nil {
				t.Fatalf("CheckPractice error = %v, want nil", err)
			}
			if verified != tc.verified {
				t.Fatalf("CheckPractice verified = %v, want %v", verified, tc.verified)
			}
		})
	}
}
