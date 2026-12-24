package external

import (
	"context"
	"encoding/json"
	"io/fs"
	"regexp"
)

// LocalPracticeRegister reads trusted professional register records from a
// local directory. Each kind has a subdirectory of records keyed by practice
// number, for example tax_practitioner/PR-000001.json.
type LocalPracticeRegister struct{ Files fs.FS }

type practiceRecord struct {
	Kind           string `json:"kind"`
	PracticeNumber string `json:"practice_number"`
	Verified       bool   `json:"verified"`
}

var practiceKey = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// CheckPractice reports whether a complete verified record matches the kind
// and practice number. Missing, unreadable or mismatched records fail closed.
func (r LocalPracticeRegister) CheckPractice(_ context.Context, kind, practiceNumber string) (bool, error) {
	if r.Files == nil || !practiceKey.MatchString(kind) || !practiceKey.MatchString(practiceNumber) {
		return false, nil
	}
	record, ok := r.readPracticeRecord(kind, practiceNumber)
	return ok && record.Verified && record.Kind == kind && record.PracticeNumber == practiceNumber, nil
}

func (r LocalPracticeRegister) readPracticeRecord(kind, practiceNumber string) (practiceRecord, bool) {
	data, err := fs.ReadFile(r.Files, kind+"/"+practiceNumber+".json")
	if err != nil {
		return practiceRecord{}, false
	}
	var record practiceRecord
	if json.Unmarshal(data, &record) != nil {
		return practiceRecord{}, false
	}
	return record, true
}
