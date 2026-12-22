package external

import (
	"encoding/json"
	"io/fs"
	"log/slog"
	"regexp"
	"strings"
)

// LocalEID reads trusted, locally provisioned assertions. Only a handle comes from HTTP.
type LocalEID struct{ Files fs.FS }

// EIDClaims contains the verified resident attributes and proof for bank matching.
type EIDClaims struct {
	Verified       bool   `json:"verified"`
	Principal      string `json:"principal"`
	Subject        string `json:"subject"`
	GivenNames     string `json:"given_names"`
	FamilyName     string `json:"family_name"`
	BirthDate      string `json:"birth_date"`
	Gender         string `json:"gender"`
	Citizenship    string `json:"citizenship"`
	VitalStatus    string `json:"vital_status"`
	DocumentKind   string `json:"document_kind"`
	IssuingCountry string `json:"issuing_country"`
	DocumentNumber string `json:"document_number"`
	EvidenceToken  string `json:"evidence_token"`
}

// LogValue keeps personal data out of structured logs.
func (EIDClaims) LogValue() slog.Value { return slog.StringValue("[redacted]") }

var assertionHandle = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// Verify requires a complete assertion issued to the authenticated principal.
func (d LocalEID) Verify(handle, principal string) (EIDClaims, bool) {
	if d.Files == nil || !assertionHandle.MatchString(handle) || principal == "" {
		return EIDClaims{}, false
	}
	data, err := fs.ReadFile(d.Files, handle+".json")
	var c EIDClaims
	if err != nil || json.Unmarshal(data, &c) != nil || !c.Verified || c.Principal != principal {
		return EIDClaims{}, false
	}
	for _, v := range []string{c.Subject, c.GivenNames, c.FamilyName, c.BirthDate, c.Gender, c.Citizenship, c.VitalStatus, c.DocumentKind, c.IssuingCountry, c.DocumentNumber, c.EvidenceToken} {
		if strings.TrimSpace(v) == "" || strings.ContainsRune(v, 0) {
			return EIDClaims{}, false
		}
	}
	return c, true
}
