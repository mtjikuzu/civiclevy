package payments

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestPayoutStatusGroupAndTransactionCodes(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"ACCP", "ACTC", "ACSP", "ACSC", "ACWC", "PART", " accp "} {
		if !payoutStatusGroupAccepted(status) {
			t.Errorf("group status %q not accepted", status)
		}
	}
	for _, status := range []string{"PDNG", "RJCT", "RCVD", "", "other"} {
		if payoutStatusGroupAccepted(status) {
			t.Errorf("group status %q accepted", status)
		}
	}
	for _, status := range []string{"ACSC", " acsc "} {
		if !payoutStatusTransactionSettled(status) {
			t.Errorf("transaction status %q not settled", status)
		}
	}
	for _, status := range []string{"PDNG", "ACCP", "RJCT", ""} {
		if payoutStatusTransactionSettled(status) {
			t.Errorf("transaction status %q settled", status)
		}
	}
}

func TestPayoutStatusTransactionRejectedCode(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"RJCT", " rjct "} {
		if !payoutStatusTransactionRejected(status) {
			t.Errorf("transaction status %q not rejected", status)
		}
	}
	for _, status := range []string{"PDNG", "ACSC", "ACCP", ""} {
		if payoutStatusTransactionRejected(status) {
			t.Errorf("transaction status %q rejected", status)
		}
	}
}

func TestPayoutBatchStatusAfterMovesForwardOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		current       string
		groupAccepted bool
		settled       int
		total         int
		want          string
	}{
		{"prepared unchanged", PayoutBatchStatePrepared, true, 1, 2, PayoutBatchStatePrepared},
		{"withdrawn unchanged", PayoutBatchStateWithdrawn, true, 0, 1, PayoutBatchStateWithdrawn},
		{"released accepted", PayoutBatchStateReleased, true, 0, 2, PayoutBatchStateAccepted},
		{"released pending", PayoutBatchStateReleased, false, 0, 2, PayoutBatchStateReleased},
		{"released one settled", PayoutBatchStateReleased, true, 1, 2, PayoutBatchStatePartSettled},
		{"accepted one settled", PayoutBatchStateAccepted, true, 1, 2, PayoutBatchStatePartSettled},
		{"accepted all settled", PayoutBatchStateAccepted, true, 2, 2, PayoutBatchStateSettled},
		{"part settled all", PayoutBatchStatePartSettled, true, 2, 2, PayoutBatchStateSettled},
		{"settled stays", PayoutBatchStateSettled, false, 0, 2, PayoutBatchStateSettled},
		{"accepted repeated", PayoutBatchStateAccepted, true, 0, 2, PayoutBatchStateAccepted},
	} {
		if got := payoutBatchStatusAfter(tc.current, tc.groupAccepted, tc.settled, tc.total); got != tc.want {
			t.Errorf("%s: status = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestPayoutStatusFileViewAndIssues(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 15, 12, 5, 0, 0, time.UTC)
	row := storedPayoutStatusFile{
		Reference: "PSF-1", MessageID: "MSG-1", OriginalMessageID: "PBT-1",
		BatchReference: "PBT-1", FileSHA256: strings.Repeat("a", 64),
		CreatedAt: at, LoadedAt: at.Add(time.Minute), LoadedBy: "treasury", Applied: true,
	}
	view := payoutStatusFileView(row)
	if view.Reference != row.Reference || view.MessageID != row.MessageID ||
		view.OriginalMessageID != row.OriginalMessageID || view.BatchReference != row.BatchReference ||
		view.FileSHA256 != row.FileSHA256 || !view.CreatedAt.Equal(at) ||
		!view.LoadedAt.Equal(at.Add(time.Minute)) || view.LoadedBy != "treasury" || !view.Applied {
		t.Fatalf("view = %+v", view)
	}
	for _, tc := range []struct {
		reason domain.Code
		want   string
	}{
		{domain.ReasonStatusFileMalformed, payoutStatusFileMalformedDetail},
		{domain.ReasonEndToEndUnknown, payoutStatusFileEndToEndDetail},
	} {
		var validation *fieldValidationError
		err := payoutStatusFileIssue(tc.reason)
		if !errors.As(err, &validation) || len(validation.Issues) != 1 ||
			validation.Issues[0].Pointer != "/file" ||
			validation.Issues[0].Reason != string(tc.reason) ||
			validation.Issues[0].Detail != tc.want {
			t.Errorf("issue %s = %v", tc.reason, err)
		}
	}
	if err := payoutStatusFileAlreadyLoaded(); conflictReason(err) != domain.ReasonStatusFileAlreadyLoaded {
		t.Fatalf("already loaded conflict = %v", err)
	}
	if digest := payoutStatusFileDigest([]byte("x")); len(digest) != 64 ||
		digest != payoutStatusFileDigest([]byte("x")) {
		t.Fatalf("digest = %q", digest)
	}
}

func TestPayoutStatusServiceNilRoles(t *testing.T) {
	t.Parallel()
	var nilService *PayoutStatusService
	if nilService.releasePayoutRoles() != nil {
		t.Fatal("nil service returned payout roles")
	}
}

func TestPayoutBatchStatusActionAndHistoryRecord(t *testing.T) {
	t.Parallel()
	if payoutBatchStatusAction(PayoutBatchStateAccepted) != payoutBatchAcceptedAction ||
		payoutBatchStatusAction(PayoutBatchStatePartSettled) != payoutBatchPartSettledAction ||
		payoutBatchStatusAction(PayoutBatchStateSettled) != payoutBatchSettledAction {
		t.Fatal("batch status action mapping is wrong")
	}
	pack := refundReadPack(t)
	actor := auth.Principal{ID: "treasury-1", Roles: []auth.Role{"treasury_officer"}}
	at := time.Date(2026, 12, 15, 12, 5, 0, 0, time.UTC)
	for _, applied := range []bool{true, false} {
		row := storedPayoutStatusFile{
			Reference: "PSF-1", BatchReference: "PBT-1", CreatedAt: at, LoadedAt: at,
			LoadedBy: "treasury-1", Applied: applied, Revision: 1,
		}
		change := payoutStatusFileRecord(actor, pack, row, "req-1")
		wantState := "ignored"
		if applied {
			wantState = "applied"
		}
		if change.Record.Target != "PSF-1" || change.Record.TargetKind != payoutStatusFileTargetKind ||
			change.Record.Action != payoutStatusFileLoadedAction || change.Record.NextState != wantState ||
			change.Record.Actor != actor.ID || change.Record.CorrelationReference != "req-1" ||
			change.After == nil {
			t.Fatalf("applied=%t change = %+v", applied, change)
		}
	}
}
