package registration

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/outbox"
)

const noticePath = "/api/v1/owner-notices"

func noticeFixture(t *testing.T) (*testServer, int64) {
	t.Helper()
	s := newTestServer(t)
	event := e9aEvent(t, s, ActionCompleted, approveIndividual(t, s).Reference)
	if err := NewNoticeReceiver(s.store, s.clock, s.pack).Receive(t.Context(), NoticeDestination, event); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := s.store.QueryRow(t.Context(), "SELECT id FROM owner_notice WHERE channel='email'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	return s, id
}

func TestE1gOutageStopsAfterThreeAttemptsAndRemainsVisible(t *testing.T) {
	t.Parallel()
	s, id := noticeFixture(t)
	calls := 0
	s.svc.sendNotice = func(channel, recipient, body string) bool {
		calls++
		if channel != "email" || recipient != "ada@example.test" || body == "" {
			t.Fatal("incorrect message")
		}
		return false
	}
	for _, minute := range []int{0, 0, 1, 2, 3, 4, 72 * 60} {
		s.svc.clock = clock.NewFixedClock(fixedInstant.Add(time.Duration(minute) * time.Minute))
		if err := s.svc.DispatchNotices(t.Context()); err != nil {
			t.Fatal(err)
		}
		if minute == 2 && calls != 2 {
			t.Fatal("backoff ignored")
		}
	}
	rec := s.request(t, tokenSupervisor, "GET", noticePath, "", "")
	assertStatus(t, rec, 200)
	var rows []noticeStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &rows); err != nil || len(rows) != 2 || calls != 3 {
		t.Fatalf("calls %d rows %s", calls, rec.Body)
	}
	for _, row := range rows {
		if row.ID == id && (row.State != "failed" || row.Attempts != 3 || row.Retryable) {
			t.Fatal(row)
		}
	}
	assertStatus(t, s.request(t, tokenSupervisor, "POST", fmt.Sprintf("%s/%d/retry", noticePath, id), `{"expected_revision":4}`, ""), 409)
}

func TestE1gUnsendableRetryRefusedWithoutChange(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	draft := createDraft(t, s, tokenOwner, "individual", "full", map[string]any{})
	event, err := outbox.AppendTransition(t.Context(), s.store, outbox.Transition{Subject: draft.Reference, Revision: 1, Action: ActionRejected, PreviousState: StateSubmitted, NextState: StateRejected, Time: fixedInstant})
	if err != nil {
		t.Fatal(err)
	}
	if err := NewNoticeReceiver(s.store, s.clock, s.pack).Receive(t.Context(), NoticeDestination, event); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := s.store.QueryRow(t.Context(), "SELECT id FROM owner_notice WHERE state='unsendable'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s.request(t, tokenSupervisor, "POST", fmt.Sprintf("%s/%d/retry", noticePath, id), `{"expected_revision":1}`, ""), 409)
	var unchanged bool
	if err := s.store.QueryRow(t.Context(), "SELECT state='unsendable' AND revision=1 AND attempts=0 FROM owner_notice WHERE id=$1", id).Scan(&unchanged); err != nil || !unchanged {
		t.Fatalf("changed: %v", err)
	}
}

func TestE1gDeliveredCallbackTwiceOneHistoryEntry(t *testing.T) {
	t.Parallel()
	s, id := noticeFixture(t)
	if err := s.svc.DispatchNotices(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		assertStatus(t, s.request(t, tokenService, "POST", fmt.Sprintf("%s/%d/callback", noticePath, id), `{"attempt":1,"state":"delivered"}`, ""), 200)
	}
	var count int
	if err := s.store.QueryRow(t.Context(), `SELECT count(*) FROM owner_notice_history h JOIN owner_notice n ON n.id=h.notice_id WHERE n.id=$1 AND n.state='delivered' AND h.state='delivered'`, id).Scan(&count); err != nil || count != 1 {
		t.Fatalf("deliveries %d: %v", count, err)
	}
}

func TestE1gFailureReplayAndScopedRetry(t *testing.T) {
	t.Parallel()
	s, id := noticeFixture(t)
	if err := s.svc.DispatchNotices(t.Context()); err != nil {
		t.Fatal(err)
	}
	callback := fmt.Sprintf("%s/%d/callback", noticePath, id)
	retry := fmt.Sprintf("%s/%d/retry", noticePath, id)
	const failure = `{"attempt":1,"state":"failed"}`
	const revision = `{"expected_revision":3}`
	assertStatus(t, s.request(t, tokenOwner, "GET", noticePath, "", ""), 403)
	assertStatus(t, s.request(t, tokenSupervisor, "POST", callback, failure, ""), 403)
	for range 2 {
		assertStatus(t, s.request(t, tokenService, "POST", callback, failure, ""), 200)
	}
	assertStatus(t, s.request(t, tokenService, "POST", callback, `{"attempt":1,"state":"delivered"}`, ""), 409)
	assertStatus(t, s.request(t, tokenSupervisor, "POST", retry, revision, ""), 409)
	s.svc.clock = clock.NewFixedClock(fixedInstant.Add(time.Minute))
	assertStatus(t, s.request(t, tokenOwner, "POST", retry, revision, ""), 403)
	assertStatus(t, s.request(t, tokenSupervisorB, "POST", retry, revision, ""), 404)
	assertStatus(t, s.request(t, tokenSupervisor, "POST", retry, `{"expected_revision":2}`, ""), 409)
	for range 2 {
		assertStatus(t, s.request(t, tokenSupervisor, "POST", retry, revision, "retry-once"), 200)
	}
	rec := s.request(t, tokenService, "POST", callback, failure, "")
	assertStatus(t, rec, 200)
	var row noticeStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &row); err != nil || row.State != noticeSent || row.Revision != 4 || row.Attempts != 2 {
		t.Fatal(rec.Body)
	}
	assertStatus(t, s.request(t, tokenService, "POST", callback, `{"attempt":2,"state":"pending"}`, ""), 409)
}

func TestE1gWindowExclusiveEvenWithAttemptsRemaining(t *testing.T) {
	t.Parallel()
	s, id := noticeFixture(t)
	s.svc.sendNotice = func(_, _, _ string) bool { return false }
	if err := s.svc.DispatchNotices(t.Context()); err != nil {
		t.Fatal(err)
	}
	s.svc.clock = clock.NewFixedClock(fixedInstant.Add(72 * time.Hour))
	if err := s.svc.DispatchNotices(t.Context()); err != nil {
		t.Fatal(err)
	}
	assertStatus(t, s.request(t, tokenSupervisor, "POST", fmt.Sprintf("%s/%d/retry", noticePath, id), `{"expected_revision":2}`, ""), 409)
	var attempts int
	if err := s.store.QueryRow(t.Context(), "SELECT attempts FROM owner_notice WHERE id=$1", id).Scan(&attempts); err != nil || attempts != 1 {
		t.Fatalf("attempts %d: %v", attempts, err)
	}
}

func TestE1gPortalDeliveredOnCommitOnlySMSDispatched(t *testing.T) {
	t.Parallel()
	s := newTestServer(t)
	event := e9aEvent(t, s, ActionCompleted, approveIndividual(t, s).Reference)
	family := s.pack.Notices[ActionCompleted]
	family.Templates = family.Templates[:2]
	family.Templates[0].Channel = "portal"
	family.Templates[1].Channel = "sms"
	s.pack.Notices[ActionCompleted] = family
	if err := NewNoticeReceiver(s.store, s.clock, s.pack).Receive(t.Context(), NoticeDestination, event); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.store.QueryRow(t.Context(), "SELECT count(*) FROM owner_notice WHERE channel='portal' AND state='delivered' AND attempts=0").Scan(&count); err != nil || count != 1 {
		t.Fatalf("portal rows %d: %v", count, err)
	}
	if err := s.svc.DispatchNotices(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := s.store.QueryRow(t.Context(), "SELECT count(*) FROM owner_notice WHERE channel='sms' AND state='sent' AND attempts=1").Scan(&count); err != nil || count != 1 {
		t.Fatalf("SMS rows %d: %v", count, err)
	}
}

func TestE1gTransitionGuards(t *testing.T) {
	t.Parallel()
	policy := countrypack.NoticeDeliveryPolicy{MaxAttempts: 3, WindowHours: 1, BackoffMinutes: 20}
	n := noticeDelivery{noticeStatus: noticeStatus{State: noticePending, Channel: channelSMS}}
	first, err := n.transition(noticeFailed, fixedInstant, policy)
	if err != nil || first.Next == nil || !first.Next.Equal(fixedInstant.Add(20*time.Minute)) {
		t.Fatalf("first failure %+v: %v", first, err)
	}
	if _, err := first.transition(noticeSent, fixedInstant, policy); err == nil {
		t.Fatal("retry before backoff")
	}
	second, err := first.transition(noticeFailed, *first.Next, policy)
	if err != nil || second.Next != nil {
		t.Fatalf("retry scheduled on window boundary: %+v %v", second, err)
	}
	if _, err := second.transition(noticeSent, fixedInstant.Add(time.Hour), policy); err == nil {
		t.Fatal("expired failure retried")
	}
	if _, err := n.transition(noticeDelivered, fixedInstant, policy); err == nil {
		t.Fatal("delivery without send")
	}
}

func TestE1gHistoryFailureRollsBackAttempt(t *testing.T) {
	t.Parallel()
	s, id := noticeFixture(t)
	e5aExec(t, s, "ALTER TABLE owner_notice_history ADD CONSTRAINT reject_send CHECK (state <> 'sent')")
	if err := s.svc.DispatchNotices(t.Context()); err == nil {
		t.Fatal("expected history write failure")
	}
	var pending bool
	if err := s.store.QueryRow(t.Context(), "SELECT state='pending' AND attempts=0 AND revision=1 FROM owner_notice WHERE id=$1", id).Scan(&pending); err != nil || !pending {
		t.Fatalf("attempt survived rollback: %v", err)
	}
}
