package registration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

const queuePath = "/api/v1/print-queue"

func rejectionLetter(t *testing.T, s *testServer, token string) string {
	t.Helper()
	draft := createDraft(t, s, token, "individual", "full", validIndividual())
	event, err := outbox.AppendTransition(t.Context(), s.store, outbox.Transition{Subject: draft.Reference, Revision: 1, Action: ActionRejected, PreviousState: StateSubmitted, NextState: StateRejected, Time: fixedInstant})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := NewNoticeReceiver(s.store, s.clock, s.pack).Receive(t.Context(), NoticeDestination, event); err != nil {
			t.Fatal(err)
		}
	}
	return scalarString(t, s.store, "SELECT id::text FROM owner_notice WHERE event_id=$1 AND channel='letter'", event.ID)
}

func TestE1hOfficerListsOnlyTwoLocalLettersAndCannotReadThird(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	first := rejectionLetter(t, s, tokenMakerA)
	second := rejectionLetter(t, s, tokenMakerA)
	other := queuePath + "/" + rejectionLetter(t, s, tokenMakerB)
	rec := s.request(t, tokenMakerA, http.MethodGet, queuePath, "", "")
	assertStatus(t, rec, http.StatusOK)
	var entries []struct{ Reference string }
	if err := json.Unmarshal(rec.Body.Bytes(), &entries); err != nil || len(entries) != 2 || entries[0].Reference != first || entries[1].Reference != second {
		t.Fatalf("queue %s: %v", rec.Body, err)
	}
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, other, "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, other+"/printed", `{"batch_reference":"A"}`, ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenOwner, http.MethodGet, queuePath, "", ""), http.StatusForbidden)
	pdf := s.request(t, tokenMakerB, http.MethodGet, other, "", "")
	assertStatus(t, pdf, http.StatusOK)
	if pdf.Header().Get("Content-Type") != "application/pdf" || !strings.HasPrefix(pdf.Body.String(), "%PDF-") {
		t.Fatal("expected PDF")
	}
}

func TestE1hRepeatedPrintKeepsFirstBatchAndOneHistoryEntry(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := rejectionLetter(t, s, tokenMakerA)
	path := queuePath + "/" + ref + "/printed"
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path, `{"batch_reference":" "}`, ""), http.StatusUnprocessableEntity)
	for _, batch := range []string{"original", "replacement"} {
		rec := s.request(t, tokenMakerA, http.MethodPost, path, mustJSON(t, map[string]string{"batch_reference": batch}), batch)
		assertStatus(t, rec, http.StatusOK)
		if !strings.Contains(rec.Body.String(), `"batch_reference":"original"`) {
			t.Fatal(rec.Body)
		}
	}
	if scalarInt(t, s.store, "SELECT count(*) FROM history_record WHERE action='letter_printed' AND actor='principal-maker-a'") != 1 {
		t.Fatal("expected one print by the maker")
	}
	if rec := s.request(t, tokenMakerA, http.MethodGet, queuePath, "", ""); strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatal(rec.Body)
	}
}

func TestE1hPrintRollsBackWithHistoryAndConcurrentBatchesAgree(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	ref := rejectionLetter(t, s, tokenMakerA)
	path := queuePath + "/" + ref + "/printed"
	installTriggerFailure(t, s.store, "reject_print", "letter_printed")
	assertStatus(t, s.request(t, tokenCheckerA, http.MethodPost, path, `{"batch_reference":"failed"}`, ""), http.StatusInternalServerError)
	e5aExec(t, s, "DROP TRIGGER reject_print ON history_record")
	results := make(chan string, 2)
	for _, token := range []string{tokenMakerA, tokenCheckerA} {
		go func() {
			r := s.request(t, token, http.MethodPost, path, `{"batch_reference":"`+token+`"}`, "")
			results <- r.Body.String()
		}()
	}
	first, second := <-results, <-results
	var receipt printItem
	if first != second || json.Unmarshal([]byte(first), &receipt) != nil || (receipt.Batch != tokenMakerA && receipt.Batch != tokenCheckerA) {
		t.Fatalf("receipts %s and %s", first, second)
	}
	if scalarInt(t, s.store, "SELECT count(*) FROM history_record WHERE action='letter_printed'") != 1 {
		t.Fatal("expected one committed print")
	}
}

func TestE1hPDFRequiresAddressEscapesTextAndTagsAllPages(t *testing.T) {
	t.Parallel()
	if _, err := letterPDF("en", "  ", "body", "issuer"); err == nil {
		t.Fatal("accepted empty address")
	}
	const unsafeText = `(École) \ ) Tj /JavaScript`
	pdf, err := letterPDF("en", unsafeText, strings.Repeat("word ", 750)+strings.Repeat("a", 80), "issuer")
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"/Count 2", "/S /Document", "/Lang <656E>", "/ToUnicode", "/Marked true", "<00C9>"} {
		if !strings.Contains(string(pdf), field) {
			t.Errorf("missing %s", field)
		}
	}
	if strings.Contains(string(pdf), "/JavaScript") {
		t.Fatal("raw address in PDF")
	}
}

func TestE1hProtectedRoutesRejectInvalidRequests(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	path := queuePath + "/invalid"
	assertStatus(t, s.request(t, tokenMakerA, http.MethodGet, path, "", ""), http.StatusNotFound)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPut, path, "", ""), http.StatusMethodNotAllowed)
	assertStatus(t, s.request(t, tokenMakerA, http.MethodPost, path+"/printed", "{", ""), http.StatusBadRequest)
	assertStatus(t, s.request(t, tokenAuditorA, http.MethodPost, path+"/printed", `{"batch_reference":"b"}`, ""), http.StatusForbidden)
}
