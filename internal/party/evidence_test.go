package party

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/protected"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type evidenceErrRows struct {
	pgx.Rows
	err error
}

func (r evidenceErrRows) Close()     {}
func (r evidenceErrRows) Next() bool { return false }
func (r evidenceErrRows) Err() error { return r.err }

type evidenceRowsDB struct {
	store.DBTX
	rows pgx.Rows
}

func (d evidenceRowsDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return d.rows, nil
}

func TestReadEvidenceMapsRowsErrorToUnavailable(t *testing.T) {
	t.Parallel()
	boom := errors.New("row read failed")
	got, err := ReadEvidence(t.Context(), evidenceRowsDB{rows: evidenceErrRows{err: boom}},
		"app", 1, protected.Key{}, countrypack.EvidenceRules{}, fixedInstant)
	if !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("ReadEvidence rows error = %v, want ErrUnavailable", err)
	}
	if got != nil {
		t.Fatalf("ReadEvidence returned %d attachments on rows error, want nil", len(got))
	}
}

func TestEvidenceDateBoundariesAndSignatures(t *testing.T) {
	t.Parallel()
	rules := countrypack.EvidenceRules{MaxAgeDays: 2, ExpiryDays: 4}
	for _, tc := range []struct {
		issued, end string
		want        bool
	}{
		{"2026-12-13", "2026-12-16", true}, {"2026-12-12", "", false}, {"2026-12-16", "", false}, {"", "2026-12-15", false}, {"invalid", "", false}, {"", "invalid", false},
	} {
		if (Attachment{IssuedOn: tc.issued, ExpiresOn: tc.end}).current(rules, fixedInstant) != tc.want {
			t.Error(tc)
		}
	}
	rules.ExpiryDays = 2
	if (Attachment{IssuedOn: "2026-12-13"}).current(rules, fixedInstant) {
		t.Fatal("exclusive expiry")
	}
	for typ, data := range map[string]string{"image/png": "\x89PNG\r\n\x1a\n", "image/jpeg": "\xff\xd8\xff", "application/pdf": "%PDF-1.7"} {
		u := uploadRequest{MediaType: typ, Content: []byte(data)}
		if !u.matchesSignature() {
			t.Error(typ)
		}
	}
}

func TestEvidenceProtectedScopedReplayAndExpiry(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	d := createDraft(t, s, tokenOwner, kindIndividual, purposeFull, map[string]any{})
	path := "/api/v1/parties/drafts/" + d.Reference
	u := uploadRequest{Revision: 1, Reference: "FILE00001", MediaType: "application/pdf", Content: []byte("%PDF-1.7 private"), IssuedOn: "2026-12-15", ExpiresOn: "2026-12-16"}
	send := func(token, key string, want int) {
		t.Helper()
		rec := s.request(t, token, http.MethodPost, path+"/evidence", mustJSON(t, u), key)
		assertStatus(t, rec, want)
		if strings.Contains(rec.Body.String(), "private") {
			t.Fatal("content disclosed")
		}
	}
	send(tokenOther, "", 404)
	send(tokenMakerB, "", 404)
	u.Revision = 2
	send(tokenOwner, "", 409)
	u.Revision = 1
	verdict := "infected"
	s.svc.SetEvidenceScanner(func(context.Context, []byte) (string, error) { return verdict, nil })
	send(tokenOwner, "", 422)
	verdict = "clean"
	send(tokenOwner, "retry", 201)
	send(tokenOwner, "retry", 201)
	send(tokenOwner, "", 409)
	var protected bool
	if err := s.store.QueryRow(t.Context(), `SELECT position($1::bytea in sealed_content)=0 FROM application_evidence WHERE application=$2`, u.Content, d.Reference).Scan(&protected); err != nil || !protected {
		t.Fatal("unprotected", err)
	}
	read := func() Attachment {
		t.Helper()
		rec := s.request(t, tokenOwner, http.MethodGet, path, "", "")
		assertStatus(t, rec, 200)
		return decodeDraft(t, rec).Evidence[0]
	}
	if !read().Verified {
		t.Fatal("clean upload missing")
	}
	s.svc.clock = clock.NewFixedClock(fixedInstant.Add(24 * time.Hour))
	if read().Verified {
		t.Fatal("expired proof")
	}
	check := decodeCompleteness(t, s.request(t, tokenOwner, http.MethodGet, path+"/completeness", "", ""))
	for _, issue := range check.Missing {
		if issue.Reason == "unverified_evidence" {
			return
		}
	}
	t.Fatal("missing attachment not reported")
}

func TestEvidenceStorageUnavailable(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	d := createDraft(t, s, tokenOwner, kindIndividual, purposeFull, map[string]any{})
	if _, err := s.store.Exec(t.Context(), "ALTER TABLE application_evidence RENAME TO unavailable"); err != nil {
		t.Fatal(err)
	}
	s.svc.SetEvidenceScanner(func(context.Context, []byte) (string, error) { return "clean", nil })
	u := uploadRequest{Revision: 1, Reference: "FILE00001", MediaType: "application/pdf", Content: []byte("%PDF-1.7")}
	path := "/api/v1/parties/drafts/" + d.Reference
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path+"/evidence", mustJSON(t, u), ""), 503)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, path, "", ""), 503)
}

func TestEvidenceRejectsInvalidMetadataBeforeScan(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	d := createDraft(t, s, tokenOwner, kindIndividual, purposeFull, map[string]any{})
	s.svc.SetEvidenceScanner(func(context.Context, []byte) (string, error) { t.Error("unexpected scan"); return "", nil })
	path := "/api/v1/parties/drafts/" + d.Reference + "/evidence"
	for _, u := range []uploadRequest{
		{Revision: 1, Reference: "BAD"},
		{Revision: 1, Reference: "FILE00001", MediaType: "text/plain"},
		{Revision: 1, Reference: "FILE00001", MediaType: "application/pdf"},
		{Revision: 1, Reference: "FILE00001", MediaType: "image/jpeg", Content: []byte("wrong")},
		{Revision: 1, Reference: "FILE00001", MediaType: "application/pdf", Content: []byte("%PDF-1.7"), IssuedOn: "2020-01-01"},
	} {
		assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path, mustJSON(t, u), ""), 422)
	}
	assertStatus(t, s.request(t, tokenOwner, http.MethodPost, path, "{", ""), 400)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, path, "", ""), 405)
}
