package registration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var balancePosts atomic.Int64

// Builders for the dated snapshots the simulated Accounting module posts.
func zeroBalance() BalanceSnapshotRequest { return BalanceSnapshotRequest{} }
func debitBalance(amount string) BalanceSnapshotRequest {
	return BalanceSnapshotRequest{Debit: amount}
}
func creditBalance(amount string) BalanceSnapshotRequest {
	return BalanceSnapshotRequest{Credit: amount}
}
func unpaidDebit(amount, noticeDate string) BalanceSnapshotRequest {
	return BalanceSnapshotRequest{Debit: amount, Unpaid: true, PaymentNoticeDate: noticeDate}
}

func balanceSnapshotPath(registration string) string {
	return strings.Replace(BalanceSnapshotPath, "{registration_reference}", registration, 1)
}

// postBalance posts one snapshot through the Accounting route as the service
// principal, exactly as the shipped binary receives it. Empty components are
// zero, an empty currency is the pack's, an empty cutoff is the service
// clock's now and an empty revision is a fresh one, so each post supersedes
// the last. Set SourceRevision to replay a post.
func postBalance(t *testing.T, s *testServer, registration string, b BalanceSnapshotRequest) *httptest.ResponseRecorder {
	t.Helper()
	for _, field := range []*string{&b.Debit, &b.Credit, &b.ReservedCredit} {
		if *field == "" {
			*field = "0"
		}
	}
	if b.Currency == "" {
		b.Currency = s.pack.Currency
	}
	if b.Cutoff == "" {
		b.Cutoff = s.svc.clock.Now().In(time.UTC).Format(time.RFC3339Nano)
	}
	if b.SourceRevision == "" {
		b.SourceRevision = "acct-" + strconv.FormatInt(balancePosts.Add(1), 10)
	}
	return s.request(t, tokenService, http.MethodPost, balanceSnapshotPath(registration), mustJSON(t, b), "")
}

// seedBalance posts a snapshot that must be accepted.
func seedBalance(t *testing.T, s *testServer, registration string, b BalanceSnapshotRequest) RecordedBalanceSnapshot {
	t.Helper()
	rec := postBalance(t, s, registration, b)
	assertStatus(t, rec, http.StatusOK)
	var out RecordedBalanceSnapshot
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode balance snapshot: %v", err)
	}
	return out
}

// seedZeroBalances posts confirmed zero evidence for each registration at the
// service clock's now, as Accounting's daily feed would.
func seedZeroBalances(t *testing.T, s *testServer, registrations ...string) {
	t.Helper()
	for _, registration := range registrations {
		seedBalance(t, s, registration, zeroBalance())
	}
}

func activeReferences(active map[string]TypeRegistration) []string {
	refs := make([]string, 0, len(active))
	for _, reg := range active {
		refs = append(refs, reg.Reference)
	}
	return refs
}

// refreshBalances re-posts each registration's latest snapshot with the same
// components at the service clock's now, as Accounting's daily feed does when
// a balance has not moved. Use it after moving the clock to a later day.
func refreshBalances(t *testing.T, s *testServer, registrations ...string) {
	t.Helper()
	for _, registration := range registrations {
		latest, err := latestBalanceSnapshot(t.Context(), s.store, registration, s.pack.Currency, s.pack.FractionalDigits)
		if err != nil {
			t.Fatalf("latest balance snapshot for %s: %v", registration, err)
		}
		seedBalance(t, s, registration, BalanceSnapshotRequest{
			Debit: latest.Debit, Credit: latest.Credit, ReservedCredit: latest.ReservedCredit,
			NotYetDue: latest.NotYetDue, ActivePlan: latest.ActivePlan, Unpaid: latest.Unpaid, PaymentNoticeDate: latest.PaymentNoticeDate,
		})
	}
}
