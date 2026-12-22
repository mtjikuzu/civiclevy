package party

import (
	"io/fs"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

const companyRecord = `{"company_number":"00001234","verified":true,"legal_name":"Example Holdings Ltd","incorporation_date":"2020-01-01","status":"active","directors":["Ada Example"]}`

func companyFiles() fstest.MapFS {
	return fstest.MapFS{"00001234.json": {Data: []byte(companyRecord)}}
}

func assertCompanyFacts(t *testing.T, d Draft) {
	t.Helper()
	c := d.CompanyCheck
	if c == nil || c.Outcome != "verified" || c.Facts == nil {
		t.Fatalf("missing verification: %+v", c)
	}
	f := c.Facts
	if f.LegalName != "Example Holdings Ltd" || f.IncorporationDate != "2020-01-01" || f.Status != "active" || !slices.Equal(f.Directors, []string{"Ada Example"}) {
		t.Fatalf("wrong facts: %+v", f)
	}
}

func TestE13mEntryReturnsFourVerifiedFactsWithinThreeSeconds(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.svc.SetCompanyRegistry(companyFiles())
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	d := createDraft(t, s, tokenOwner, kindOrganisation, purposeFull, map[string]any{"company_number": "0000-1234"})
	select {
	case <-timer.C:
		t.Fatal("missed entry deadline")
	default:
	}
	assertCompanyFacts(t, d)
	if d.Profile.RegisteredName != nil {
		t.Fatal("overwrote capture")
	}
}

type delayedRegistry struct{ release chan struct{} }

func (r delayedRegistry) Open(name string) (fs.File, error) {
	<-r.release
	return companyFiles().Open(name)
}

func TestE13mDeadlineLeavesOneCorrelatedRetryAndCaptureContinues(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	r := delayedRegistry{make(chan struct{})}
	s.svc.SetCompanyRegistry(r)
	d := createDraft(t, s, tokenOwner, kindOrganisation, purposeFull, map[string]any{})
	path := "/api/v1/parties/drafts/" + d.Reference
	body := reviseBody(t, d.Revision, validOrganisation())
	start := clock.RealClock{}.Now()
	fallback := time.AfterFunc(6*time.Second, func() { close(r.release) })
	rec := s.request(t, tokenOwner, http.MethodPut, path, body, "company-entry")
	if fallback.Stop() {
		close(r.release)
	}
	elapsed := clock.RealClock{}.Now().Sub(start)
	assertStatus(t, rec, http.StatusOK)
	updated := decodeDraft(t, rec)
	if elapsed < 3*time.Second || elapsed > 4*time.Second || updated.Revision != 2 || updated.CompanyCheck == nil || updated.CompanyCheck.Outcome != "pending" {
		t.Fatalf("deadline %v, draft %+v", elapsed, updated)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPut, path, body, "company-entry"), http.StatusOK)
	if scalarInt(t, s.store, "SELECT count(*) FROM company_entry_attempt WHERE retry_at IS NOT NULL") != 1 {
		t.Fatal("expected one retry")
	}
	s.svc.clock = clock.NewFixedClock(fixedInstant.Add(time.Hour))
	for range 2 {
		if err := s.svc.RetryCompanyEntry(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	read := decodeDraft(t, s.request(t, tokenOwner, http.MethodGet, path, "", ""))
	assertCompanyFacts(t, read)
	if read.CompanyCheck.Correlation != updated.CompanyCheck.Correlation || scalarInt(t, s.store, "SELECT count(*) FROM company_entry_attempt") != 2 {
		t.Fatal("retry correlation or count")
	}
}

func TestE13mRejectsIncompleteAndMismatchedFacts(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	files := companyFiles()
	s.svc.SetCompanyRegistry(files)
	for _, bad := range []string{`{`,
		strings.Replace(companyRecord, "00001234", "00009999", 1),
		strings.Replace(companyRecord, "Ada Example", " ", 1),
		strings.Replace(companyRecord, "active", "", 1),
		strings.Replace(companyRecord, "2020", "2099", 1),
		strings.Replace(companyRecord, "true", "false", 1),
		strings.Replace(companyRecord, "Holdings", "Other", 1)} {
		files["00001234.json"].Data = []byte(bad)
		d := createDraft(t, s, tokenMakerA, kindOrganisation, purposeFull, validOrganisation())
		if d.CompanyCheck.Outcome != "unverified" || d.CompanyCheck.Facts != nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestE13mRetryRechecksGrantAndSkipsCorrectedRevision(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.svc.SetCompanyRegistry(fstest.MapFS{})
	d := createDraft(t, s, tokenOwner, kindOrganisation, purposeFull, validOrganisation())
	path := "/api/v1/parties/drafts/" + d.Reference
	profile := validOrganisation()
	profile["company_number"] = "00005678"
	rec := s.request(t, tokenOwner, http.MethodPut, path, reviseBody(t, 1, profile), "")
	assertStatus(t, rec, http.StatusOK)
	for i, g := range s.svc.pack.Grants {
		if g.Recipient == companyRecipient {
			s.svc.pack.Grants[i].Enabled = false
		}
	}
	s.svc.clock = clock.NewFixedClock(fixedInstant.Add(time.Hour))
	if err := s.svc.RetryCompanyEntry(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := decodeDraft(t, s.request(t, tokenOwner, http.MethodGet, path, "", ""))
	if got.CompanyCheck.Outcome != "blocked" || scalarInt(t, s.store, "SELECT count(*) FROM company_entry_attempt WHERE revision=1") != 1 {
		t.Fatal("stale or unauthorised retry")
	}
}
