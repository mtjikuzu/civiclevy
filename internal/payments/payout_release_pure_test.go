package payments

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	payoutReleaseTestKeyID     = "payout-key-1"
	payoutReleaseTestSignature = "7369676e6174757265"
)

func releasedPayoutBatchForTest() storedPayoutBatch {
	at := time.Date(2026, 12, 15, 12, 5, 0, 0, time.UTC)
	row := payoutBatchRowForTest()
	row.State = PayoutBatchStateReleased
	row.ReleasedBy = "treasury-2"
	row.ReleasedAt = &at
	row.Signature = payoutReleaseTestSignature
	row.SigningKeyID = payoutReleaseTestKeyID
	row.Revision = 2
	return row
}

func cancelledPayoutBatchForTest() storedPayoutBatch {
	at := time.Date(2026, 12, 15, 12, 5, 0, 0, time.UTC)
	row := payoutBatchRowForTest()
	row.State = PayoutBatchStateCancelled
	row.CancelledBy = "treasury-2"
	row.CancelledAt = &at
	row.Revision = 2
	return row
}

func TestPayoutBatchDigestMatchesStoredDigest(t *testing.T) {
	t.Parallel()
	row := payoutBatchRowForTest()
	sum := sha256.Sum256(row.FileBytes)
	row.FileSHA256 = hex.EncodeToString(sum[:])
	if !payoutBatchDigestMatches(row) {
		t.Fatal("stored digest did not match its file bytes")
	}
	for _, tc := range []struct {
		name   string
		change func(*storedPayoutBatch)
	}{
		{"changed bytes", func(r *storedPayoutBatch) { r.FileBytes = []byte("<tampered/>") }},
		{"changed digest", func(r *storedPayoutBatch) { r.FileSHA256 = strings.Repeat("b", 64) }},
	} {
		bad := row
		tc.change(&bad)
		if payoutBatchDigestMatches(bad) {
			t.Errorf("%s: digest matched", tc.name)
		}
	}
}

func TestPayoutBatchStateTransitionsAndErrors(t *testing.T) {
	t.Parallel()
	released := releasedPayoutBatchForTest()
	withdrawn := payoutBatchRowForTest()
	withdrawn.State = PayoutBatchStateWithdrawn
	at := withdrawn.PreparedAt
	withdrawn.WithdrawnBy = "treasury-1"
	withdrawn.WithdrawnAt = &at
	for _, tc := range []struct {
		name   string
		row    storedPayoutBatch
		reason domain.Code
	}{
		{"prepared releases", payoutBatchRowForTest(), ""},
		{"released repeats", released, domain.ReasonBatchAlreadyReleased},
		{"withdrawn refuses release", withdrawn, domain.ReasonInvalidState},
		{"cancelled refuses release", cancelledPayoutBatchForTest(), domain.ReasonInvalidState},
	} {
		err := payoutBatchReleaseStateError(tc.row)
		if tc.reason == "" {
			if err != nil {
				t.Errorf("%s: err = %v", tc.name, err)
			}
			continue
		}
		if conflictReason(err) != tc.reason {
			t.Errorf("%s: reason = %v, want %s", tc.name, conflictReason(err), tc.reason)
		}
	}
	if err := payoutBatchCancelStateError(PayoutBatchStatePrepared); err != nil {
		t.Fatalf("prepared cancel = %v", err)
	}
	for _, tc := range []struct {
		state  string
		reason domain.Code
	}{
		{PayoutBatchStateReleased, domain.ReasonBatchAlreadyReleased},
		{PayoutBatchStateWithdrawn, domain.ReasonInvalidState},
		{PayoutBatchStateCancelled, domain.ReasonInvalidState},
		{"other", domain.ReasonInvalidState},
	} {
		if got := conflictReason(payoutBatchCancelStateError(tc.state)); got != tc.reason {
			t.Errorf("cancel %s reason = %s, want %s", tc.state, got, tc.reason)
		}
	}
}

func TestPayoutBatchReleaseForbiddenOfficers(t *testing.T) {
	t.Parallel()
	actor := auth.Principal{ID: "treasury-1"}
	if err := payoutBatchReleaseForbidden(actor, "treasury-1"); conflictReason(err) != domain.ReasonPreparerIsReleaser {
		t.Fatalf("preparer error = %v", err)
	}
	if err := payoutBatchReleaseForbidden(actor, "treasury-2"); err != nil {
		t.Fatalf("second officer error = %v", err)
	}
	if conflictReason(payoutBatchApproverReleased()) != domain.ReasonApproverIsReleaser {
		t.Fatal("approver reason did not match")
	}
	if conflictReason(payoutBatchDigestMismatch()) != domain.ReasonDigestMismatch {
		t.Fatal("digest reason did not match")
	}
	if conflictReason(payoutBatchAlreadyReleased()) != domain.ReasonBatchAlreadyReleased {
		t.Fatal("already released reason did not match")
	}
}

func TestPayoutSignedFileValidity(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		signed SignedPayoutFile
		valid  bool
	}{
		{"valid", SignedPayoutFile{KeyID: " key ", Signature: []byte{1}}, true},
		{"blank key", SignedPayoutFile{KeyID: " ", Signature: []byte{1}}, false},
		{"empty signature", SignedPayoutFile{KeyID: "key"}, false},
	} {
		if got := signedPayoutValid(tc.signed); got != tc.valid {
			t.Errorf("%s: valid = %t, want %t", tc.name, got, tc.valid)
		}
	}
}

func TestPayoutBatchTerminalFieldsAndViews(t *testing.T) {
	t.Parallel()
	released := releasedPayoutBatchForTest()
	sent := payoutInstructionRowForTest()
	sent.State = PayoutInstructionStateSent
	view, err := payoutBatchView(released, []storedPayoutInstruction{sent})
	if err != nil || view.State != PayoutBatchStateReleased ||
		view.ReleasedBy != "treasury-2" || view.ReleasedAt == nil ||
		view.Signature != payoutReleaseTestSignature ||
		view.SigningKeyID != payoutReleaseTestKeyID || view.Revision != 2 ||
		view.Instructions[0].State != PayoutInstructionStateSent {
		t.Fatalf("released view = %+v, err %v", view, err)
	}
	cancelled := cancelledPayoutBatchForTest()
	withdrawnInstruction := payoutInstructionRowForTest()
	withdrawnInstruction.State = PayoutInstructionStateWithdrawn
	cancelView, err := payoutBatchView(cancelled, []storedPayoutInstruction{withdrawnInstruction})
	if err != nil || cancelView.State != PayoutBatchStateCancelled ||
		cancelView.CancelledBy != "treasury-2" || cancelView.CancelledAt == nil ||
		cancelView.Revision != 2 {
		t.Fatalf("cancelled view = %+v, err %v", cancelView, err)
	}
	for _, tc := range []struct {
		name     string
		row      storedPayoutBatch
		tempered func(*storedPayoutBatch)
	}{
		{"released missing signature", released, func(r *storedPayoutBatch) { r.Signature = "" }},
		{"released missing key", released, func(r *storedPayoutBatch) { r.SigningKeyID = " " }},
		{"released missing time", released, func(r *storedPayoutBatch) { r.ReleasedAt = nil }},
		{"prepared with release", payoutBatchRowForTest(), func(r *storedPayoutBatch) {
			r.ReleasedBy = "treasury-2"
		}},
		{"withdrawn with release", func() storedPayoutBatch {
			row := payoutBatchRowForTest()
			row.State = PayoutBatchStateWithdrawn
			at := row.PreparedAt
			row.WithdrawnBy, row.WithdrawnAt = "treasury-1", &at
			return row
		}(), func(r *storedPayoutBatch) { r.Signature = payoutReleaseTestSignature }},
		{"cancelled missing time", cancelled, func(r *storedPayoutBatch) { r.CancelledAt = nil }},
		{"released with cancellation", released, func(r *storedPayoutBatch) { r.CancelledBy = "treasury-1" }},
	} {
		row := tc.row
		tc.tempered(&row)
		if payoutBatchTerminalFieldsValid(row) {
			t.Errorf("%s: terminal fields accepted", tc.name)
		}
		if err := payoutBatchRowValid(row, 1); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("%s: row error = %v, want unavailable", tc.name, err)
		}
	}
	releasedForged := released
	releasedForged.Signature = ""
	releasedForged.State = "other"
	if payoutBatchStateKnown(releasedForged.State) || payoutBatchTerminalFieldsValid(releasedForged) {
		t.Fatal("unknown state accepted")
	}
}

func TestPayoutInstructionStateListAndClaims(t *testing.T) {
	t.Parallel()
	first := payoutInstructionRowForTest()
	second := first
	second.ClaimReference = "RFC-2"
	second.State = PayoutInstructionStateSent
	claims := payoutInstructionClaims([]storedPayoutInstruction{first, second})
	if len(claims) != 2 || claims[0] != "RFC-1" || claims[1] != "RFC-2" {
		t.Fatalf("claims = %v", claims)
	}
	sent := payoutInstructionsInState([]storedPayoutInstruction{first, second}, PayoutInstructionStateSent)
	if len(sent) != 2 || sent[0].State != PayoutInstructionStateSent ||
		sent[1].State != PayoutInstructionStateSent || first.State != PayoutInstructionStateQueued {
		t.Fatalf("sent instructions = %+v", sent)
	}
}
