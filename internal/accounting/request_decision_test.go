package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	exampleKind    = "adjustment"
	decisionPath   = "/decision"
	approveTwo     = `{"revision":2,"decision":"approve"}`
	approveThree   = `{"revision":3,"decision":"approve"}`
	supervisorRole = "accounting_supervisor"
	chiefRole      = "chief_accountant"
	pendingReview  = "pending_approval"
	firstSigner    = "first"
	lastSigner     = "chief"
	wrongLevel     = "approval_level_missing"
)

func checker(id domain.PrincipalID, role auth.Role) auth.Principal {
	return auth.Principal{ID: id, Roles: []auth.Role{role}, Office: "A", Offices: []auth.Office{"A"}}
}

func (f requestFixture) submitted(t *testing.T, minor int64) string {
	t.Helper()
	d, err := f.drafts.Create(t.Context(), f.maker, "create", Draft[examplePayload]{AmountMinor: minor, Payload: examplePayload{Note: "initial"}})
	if err != nil {
		t.Fatal(err)
	}
	path := RequestsPath + d.Reference
	f.call(t, f.maker, path+submitPath, revOne, 200, "")
	return path
}

func TestDecisionRefusesMakerAndWrongLevel(t *testing.T) {
	t.Parallel()
	f := requestSetup(t)
	path := f.submitted(t, 1000)
	vote := path + decisionPath
	f.call(t, f.maker, vote, approveTwo, 403, "maker_is_approver")
	f.call(t, checker(lastSigner, chiefRole), vote, approveTwo, 403, wrongLevel)
	p := checker(firstSigner, supervisorRole)
	f.call(t, p, vote, approveThree, 409, "revision_conflict")
	f.call(t, p, vote, `{"revision":2,"unknown":true}`, 400, "")
	f.call(t, p, vote, `{}`, 422, "invalid")
	f.call(t, f.other, vote, approveTwo, 403, wrongLevel)
	outside := p
	outside.Office = "B"
	f.call(t, outside, vote, approveTwo, 404, "")
	outside.Offices = []auth.Office{"B"}
	f.call(t, outside, vote, approveTwo, 404, "")
	f.call(t, p, vote, `{"revision":2,"decision":"other"}`, 422, "invalid")
	for _, body := range []string{`{"revision":2,"decision":"send_back"}`, `{"revision":2,"decision":"reject","reason":"  "}`} {
		response := f.call(t, p, vote, body, 422, "reason_required")
		if !strings.Contains(response, `"/reason"`) {
			t.Fatal(response)
		}
	}
	_, err := f.service.store.Exec(t.Context(), `INSERT INTO request_vote(request_id,level,actor,decision)
	SELECT id,'accounting_supervisor',maker,'approve' FROM request`)
	if e, ok := errors.AsType[*pgconn.PgError](err); !ok || e.Code != "23514" || !strings.Contains(e.Message, "maker") {
		t.Fatalf("maker insert = %v", err)
	}
	f.assertRequest(t, f.maker, path, pendingReview, 2, "10.00")
	f.call(t, p, vote, `{"revision":2,"decision":"reject","reason":"duplicate"}`, 200, "")
	f.assertRequest(t, f.maker, path, "rejected", 3, "10.00")
	f.queue(t, f.maker)
}

func TestLastDecisionPostsOnceWithPinnedLevelsOrRollsBack(t *testing.T) {
	t.Parallel()
	p := newPostingFixture(t)
	s := NewRequests(p.store, p.pack, p.clock)
	blocked := true
	f := exampleRequests(t, s, func(ctx context.Context, tx pgx.Tx, payload examplePayload) error {
		_, err := p.postJournal(ctx, tx, journalRequest{Actor: lastSigner, Correlation: "post", Entries: []postingEntry{p.entry(payload.Note)}})
		if err == nil && blocked {
			return domain.NewConflict(domain.ReasonInvalidState, "/guard", "Posting refused.")
		}
		return err
	})
	path := f.submitted(t, p.amount.MinorUnits())
	vote := path + decisionPath
	delete(p.pack.Accounting.Approvals, exampleKind)
	first := checker(firstSigner, supervisorRole)
	chief := checker(lastSigner, chiefRole)
	f.call(t, first, vote, approveTwo, 200, "")
	f.assertRequest(t, f.maker, path, pendingReview, 3, "12.34")
	f.call(t, first, vote, approveThree, 409, "already_voted")
	f.call(t, chief, vote, approveThree, 409, "invalid_state")
	f.assertRequest(t, f.maker, path, pendingReview, 3, "12.34")
	f.assertCounts(t, 1, 0)
	blocked = false
	f.key = "last-vote"
	result := f.call(t, chief, vote, approveThree, 200, "")
	if result != f.call(t, chief, vote, approveThree, 200, "") {
		t.Fatal("decision replay changed")
	}
	f.call(t, checker(lastSigner, supervisorRole), vote, approveThree, 403, wrongLevel)
	f.assertCounts(t, 2, 1)
	f.assertRequest(t, f.maker, path, "completed", 5, "12.34")
	history, err := audit.ReadHistory(t.Context(), p.store, strings.TrimPrefix(path, RequestsPath))
	if err != nil || len(history) != 5 || history[3].NextState != "approved" || history[4].NextState != "completed" {
		t.Fatalf("history = %+v, %v", history, err)
	}
}

func (f requestFixture) assertCounts(t *testing.T, votes, journals int) {
	t.Helper()
	var v, j int
	err := f.service.store.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM request_vote),count(*) FROM ledger_journal`).Scan(&v, &j)
	if err != nil || v != votes || j != journals {
		t.Fatalf("votes=%d journals=%d: %v", v, j, err)
	}
}

func TestCorrectionReturnsToMakerAndStartsFreshReview(t *testing.T) {
	t.Parallel()
	f := requestSetupWithPost(t, func(_ context.Context, _ pgx.Tx, p examplePayload) error {
		if p.Note != "corrected" {
			t.Errorf("posted %+v", p)
		}
		return nil
	})
	path := f.submitted(t, 1000)
	ref := strings.TrimPrefix(path, RequestsPath)
	original := readVoucher(t, f.call(t, f.maker, path, "", 200, ""))
	if original != firstVoucher {
		t.Fatalf("submission voucher = %q", original)
	}
	vote := path + decisionPath
	f.call(t, checker(firstSigner, supervisorRole), vote, approveTwo, 200, "")
	f.call(t, checker(lastSigner, chiefRole), vote, `{"revision":3,"decision":"send_back","reason":"fix note"}`, 200, "")
	f.queue(t, f.other)
	f.queue(t, f.maker, ref)
	var item Request
	body := f.call(t, f.maker, path, "", 200, "")
	if err := json.Unmarshal([]byte(body), &item); err != nil || item.State != "sent_back" || item.Reason != "fix note" {
		t.Fatal(body)
	}
	edit := Draft[examplePayload]{AmountMinor: 999, Payload: examplePayload{Note: "corrected"}}
	if _, err := f.drafts.Edit(t.Context(), f.maker, "correct", ref, item.Revision, edit); err != nil {
		t.Fatal(err)
	}
	f.call(t, f.maker, path+submitPath, `{"revision":5}`, 200, "")
	completion := f.call(t, checker("second", supervisorRole), vote, `{"revision":6,"decision":"approve"}`, 200, "")
	if got := readVoucher(t, completion); got != original {
		t.Fatalf("completion voucher = %q, want %q", got, original)
	}
	f.assertRequest(t, f.maker, path, "completed", 8, "9.99")
}

func TestDecisionRejectsUnreadablePolicyAndCannotReviveCancelledWork(t *testing.T) {
	t.Parallel()
	f := requestSetup(t)
	path := f.submitted(t, 999)
	actor := checker(firstSigner, supervisorRole)
	vote := path + decisionPath
	st := f.service.store
	if _, err := st.Exec(t.Context(), `UPDATE request SET pinned_schedule=pinned_schedule-'chain'`); err != nil {
		t.Fatal(err)
	}
	f.call(t, actor, vote, approveTwo, 500, "")
	f.assertCounts(t, 0, 0)
	other := f.submitted(t, 999)
	f.call(t, actor, other+decisionPath, `{"revision":2,"decision":"send_back","reason":"incorrect"}`, 200, "")
	f.call(t, f.other, other+cancelPath, `{"revision":3}`, 404, "")
	f.call(t, f.maker, other+cancelPath, `{"revision":3}`, 200, "")
	f.call(t, f.maker, other+submitPath, `{"revision":4}`, 409, "invalid_state")
	if _, err := st.Exec(t.Context(), `DELETE FROM request_vote`); err == nil {
		t.Fatal("deleted an immutable vote")
	}
}

func TestSchedulePinRequiresAKnownKindAndCoveredAmount(t *testing.T) {
	t.Parallel()
	s := NewRequests(nil, acctest.New(t).Pack, nil)
	for _, r := range []Request{{Kind: "unknown"}, {Kind: exampleKind, Amount: "-1.00"}} {
		if _, err := s.pinApproval(r); err == nil {
			t.Fatalf("pinned invalid request %+v", r)
		}
	}
	r := Request{Kind: exampleKind, Amount: "1.00", Maker: "maker"}
	policy := s.pack.Accounting.Approvals[r.Kind]
	policy.Bands[0].From = "2"
	if _, err := s.pinApproval(r); err == nil {
		t.Fatal("routed a gap in the schedule")
	}
	if _, _, err := s.evaluate(pinnedApproval{}, r, requestChange{}, nil); err == nil {
		t.Fatal("accepted a missing pin")
	}
}
