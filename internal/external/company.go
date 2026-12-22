package external

import (
	"context"
	"encoding/json"
	"io/fs"
	"strings"
	"time"
)

// CompanyFacts is the complete registry snapshot, separate from declared data.
type CompanyFacts struct {
	LegalName         string   `json:"legal_name"`
	IncorporationDate string   `json:"incorporation_date"`
	Status            string   `json:"status"`
	Directors         []string `json:"directors"`
}

type companyRecord struct {
	CompanyFacts
	Number   string `json:"company_number"`
	Verified bool   `json:"verified"`
}

func (r companyRecord) valid(number string, today time.Time) bool {
	date, err := time.Parse(time.DateOnly, r.IncorporationDate)
	if err != nil || date.After(today) || !r.Verified || r.Number != number || len(r.Directors) == 0 {
		return false
	}
	for _, v := range append([]string{r.LegalName, r.Status}, r.Directors...) {
		if strings.TrimSpace(v) == "" || strings.ContainsRune(v, 0) {
			return false
		}
	}
	return true
}

// LocalCompany receives one authorised lookup. Each dispatch owns its receiver.
type LocalCompany struct {
	Files fs.FS
	Today time.Time
	Facts *CompanyFacts
}

// Receive bounds even a filesystem that cannot cancel an in-flight read.
// A late read can only deliver to its private buffered channel.
func (c *LocalCompany) Receive(ctx context.Context, _ string, fields map[string]string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	number := fields["company_number"]
	files := c.Files
	type reply struct {
		record companyRecord
		err    error
	}
	result := make(chan reply, 1)
	go func() {
		data, err := fs.ReadFile(files, number+".json")
		var record companyRecord
		if err == nil && json.Unmarshal(data, &record) != nil {
			record = companyRecord{}
		}
		result <- reply{record, err}
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case r := <-result:
		if r.record.valid(number, c.Today) {
			c.Facts = &r.record.CompanyFacts
		}
		return r.err
	}
}
