package party

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func TestReviewPreservesOriginalAndScopesEachDownload(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.svc.SetEvidenceScanner(func(context.Context, []byte) (string, error) { return cleanScan, nil })
	d := createDraft(t, s, tokenMakerA, kindIndividual, purposeFull, map[string]any{})
	path := "/api/v1/parties/drafts/" + d.Reference + "/evidence"
	file := uploadRequest{Revision: 1, Reference: "BANKLETTER", MediaType: "application/pdf", Content: []byte("%PDF-old")}
	item := path + "/" + file.Reference
	upload := func(want int) {
		t.Helper()
		assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path, mustJSON(t, file), ""), want)
	}
	act := func(actor, action, reason string, version, want int) evidenceResult {
		t.Helper()
		body := mustJSON(t, evidenceRequest{Revision: 1, Version: version, Action: action, Reason: reason})
		rec := s.request(t, actor, http.MethodPost, item, body, "")
		assertStatus(t, rec, want)
		var result evidenceResult
		if want == 200 {
			if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
				t.Fatal(err)
			}
		}
		return result
	}
	upload(201)
	act(tokenMakerA, "verify", "", 1, 403)
	act(tokenMakerB, actionLink, "", 1, 404)
	act(tokenCheckerA, "reject", " ", 1, 422)
	rejected := act(tokenCheckerA, "reject", "blurred", 1, 200)
	if rejected.ReviewState != ReviewRejected || rejected.RejectionReason != "blurred" {
		t.Fatal(rejected)
	}
	act(tokenCheckerA, "verify", "", 1, 409)
	file.Replaces = 1
	file.Content = []byte("%PDF-new")
	s.svc.SetEvidenceScanner(func(context.Context, []byte) (string, error) { return "infected", nil })
	upload(422)
	s.svc.SetEvidenceScanner(func(context.Context, []byte) (string, error) { return cleanScan, nil })
	upload(201)
	upload(409)
	act(tokenCheckerA, "verify", "", 1, 409)
	act(tokenCheckerA, "verify", "", 3, 404)
	act(tokenCheckerA, "unknown", "", 2, 409)
	if act(tokenCheckerA, "verify", "", 2, 200).ReviewState != ReviewVerified {
		t.Fatal("new item not verified")
	}
	receipt := act(tokenCheckerA, actionReceipt, "", 2, 200)
	if receipt.PaperReceivedAt == nil || receipt.ReviewState != ReviewVerified {
		t.Fatal("receipt changed decision")
	}
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodDelete, item, "", ""), 405)
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, item, "{", ""), 400)
	link := act(tokenCheckerA, actionLink, "", 1, 200)
	for _, url := range []string{item, item + "?link=!", link.URL + "x"} {
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, url, "", ""), 403)
	}
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, link.URL, "", ""), 403)
	rec := s.request(t, tokenCheckerA, http.MethodGet, link.URL, "", "")
	assertStatus(t, rec, 200)
	if rec.Body.String() != "%PDF-old" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("superseded bytes not retained")
	}
	s.svc.clock = clock.NewFixedClock(link.Expires.Add(time.Second))
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodGet, link.URL, "", ""), 403)
}

func TestContributorCannotReviewEvidence(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	s.svc.SetEvidenceScanner(func(context.Context, []byte) (string, error) { return cleanScan, nil })
	d := createDraft(t, s, tokenMakerA, kindIndividual, purposeFull, map[string]any{})
	path := "/api/v1/parties/drafts/" + d.Reference + "/evidence"
	u := uploadRequest{Revision: 1, Reference: "BANKLETTER", MediaType: "application/pdf", Content: []byte("%PDF-sample")}
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path, mustJSON(t, u), ""), 201)
	if err := addContributor(t.Context(), s.store, d.Reference, "principal-checker-a"); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"verify", "reject"} {
		body := mustJSON(t, evidenceRequest{Revision: 1, Version: 1, Action: action, Reason: "blurred"})
		assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path+"/"+u.Reference, body, ""), 403)
	}
	if _, err := s.store.Exec(t.Context(), `UPDATE application_evidence SET reviewed_by='principal-checker-a',review_state='verified'`); err == nil {
		t.Fatal("database accepted contributor")
	}
}
