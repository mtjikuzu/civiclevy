package payments

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// PayoutStatusFilesPath loads bank pain.002 status reports for payout batches.
	PayoutStatusFilesPath = "/api/v1/payout-status-files"

	payoutStatusFileTargetKind        = "payout_status_file"
	payoutStatusFilePurpose           = "payout_status_file"
	payoutStatusFileLoadedAction      = "payout_status_file_loaded"
	payoutBatchAcceptedAction         = "payout_batch_accepted"
	payoutBatchPartSettledAction      = "payout_batch_part_settled"
	payoutBatchSettledAction          = "payout_batch_settled"
	payoutInstructionSettledAction    = "payout_instruction_settled"
	payoutStatusFilePointer           = "/file"
	payoutStatusFileAccessDescription = "A treasury officer with release_payout loads bank payout status files."

	payoutStatusFileMalformedDetail = "Upload a well formed pain.002 status file."
	payoutStatusFileEndToEndDetail  = "The status file names an instruction the batch does not hold."
	payoutStatusFileLoadedDetail    = "The payout status file has already been loaded."

	payoutStatusGroupAcceptedCustomerProfile     = "ACCP"
	payoutStatusGroupAcceptedTechnicalValidation = "ACTC"
	payoutStatusGroupAcceptedSettlementProcess   = "ACSP"
	payoutStatusGroupAcceptedSettlementCompleted = "ACSC"
	payoutStatusGroupAcceptedWithChange          = "ACWC"
	payoutStatusGroupPartiallyAccepted           = "PART"
	payoutStatusSettledCode                      = "ACSC"
	payoutStatusRejectedCode                     = "RJCT"
)

// PayoutStatusFile is one loaded bank pain.002 status report for a batch.
type PayoutStatusFile struct {
	Reference         string             `json:"reference"`
	MessageID         string             `json:"message_id"`
	OriginalMessageID string             `json:"original_message_id"`
	BatchReference    string             `json:"batch_reference"`
	FileSHA256        string             `json:"file_sha256"`
	CreatedAt         time.Time          `json:"created_at"`
	LoadedAt          time.Time          `json:"loaded_at"`
	LoadedBy          string             `json:"loaded_by"`
	Applied           bool               `json:"applied"`
	Holds             []PayoutStatusHold `json:"holds,omitempty"`
}

type storedPayoutStatusFile struct {
	Reference         string
	MessageID         string
	OriginalMessageID string
	BatchReference    string
	FileSHA256        string
	CreatedAt         time.Time
	LoadedAt          time.Time
	LoadedBy          string
	Applied           bool
	GroupStatus       string
	Holds             []PayoutStatusHold
	Revision          int
}

func payoutStatusFileDigest(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func payoutStatusFileIssue(reason domain.Code) error {
	return newFieldValidationError(api.FieldError{
		Pointer: payoutStatusFilePointer, Reason: string(reason),
		Detail: payoutStatusFileIssueDetail(reason),
	})
}

func payoutStatusFileIssueDetail(reason domain.Code) string {
	if reason == domain.ReasonEndToEndUnknown {
		return payoutStatusFileEndToEndDetail
	}
	return payoutStatusFileMalformedDetail
}

func payoutStatusFileAlreadyLoaded() error {
	return domain.NewConflict(domain.ReasonStatusFileAlreadyLoaded, payoutStatusFilePointer,
		payoutStatusFileLoadedDetail)
}

func payoutStatusFileView(row storedPayoutStatusFile) PayoutStatusFile {
	return PayoutStatusFile{
		Reference: row.Reference, MessageID: row.MessageID,
		OriginalMessageID: row.OriginalMessageID, BatchReference: row.BatchReference,
		FileSHA256: row.FileSHA256,
		CreatedAt:  row.CreatedAt.UTC().Truncate(time.Microsecond),
		LoadedAt:   row.LoadedAt.UTC().Truncate(time.Microsecond),
		LoadedBy:   row.LoadedBy, Applied: row.Applied, Holds: row.Holds,
	}
}

func payoutStatusGroupAccepted(status string) bool {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case payoutStatusGroupAcceptedCustomerProfile, payoutStatusGroupAcceptedTechnicalValidation,
		payoutStatusGroupAcceptedSettlementProcess, payoutStatusGroupAcceptedSettlementCompleted,
		payoutStatusGroupAcceptedWithChange, payoutStatusGroupPartiallyAccepted:
		return true
	default:
		return false
	}
}

func payoutStatusTransactionSettled(status string) bool {
	return strings.ToUpper(strings.TrimSpace(status)) == payoutStatusSettledCode
}

func payoutStatusTransactionRejected(status string) bool {
	return strings.ToUpper(strings.TrimSpace(status)) == payoutStatusRejectedCode
}

func payoutBatchStatusRank(state string) int {
	switch state {
	case PayoutBatchStateReleased:
		return 0
	case PayoutBatchStateAccepted:
		return 1
	case PayoutBatchStatePartSettled:
		return 2
	case PayoutBatchStateSettled:
		return 3
	default:
		return -1
	}
}

func payoutBatchStatusAfter(current string, groupAccepted bool, settled, total int) string {
	currentRank := payoutBatchStatusRank(current)
	if currentRank < 0 {
		return current
	}
	target := current
	if groupAccepted && payoutBatchStatusRank(PayoutBatchStateAccepted) > payoutBatchStatusRank(target) {
		target = PayoutBatchStateAccepted
	}
	if total > 0 && settled > 0 {
		candidate := PayoutBatchStatePartSettled
		if settled == total {
			candidate = PayoutBatchStateSettled
		}
		if payoutBatchStatusRank(candidate) > payoutBatchStatusRank(target) {
			target = candidate
		}
	}
	return target
}

func payoutBatchStatusAction(state string) string {
	switch state {
	case PayoutBatchStateAccepted:
		return payoutBatchAcceptedAction
	case PayoutBatchStatePartSettled:
		return payoutBatchPartSettledAction
	default:
		return payoutBatchSettledAction
	}
}

func payoutStatusFileRecord(actor auth.Principal, pack *countrypack.Pack,
	row storedPayoutStatusFile, requestID string,
) HistoryChange {
	state := "ignored"
	if len(row.Holds) > 0 {
		state = "held"
	} else if row.Applied {
		state = "applied"
	}
	return HistoryChange{
		Record: audit.HistoryRecord{
			Target: row.Reference, TargetKind: payoutStatusFileTargetKind, TargetRevision: row.Revision,
			Action: payoutStatusFileLoadedAction, Actor: actor.ID, Office: string(actor.Office),
			Outcome: audit.OutcomeSuccess, NextState: state,
			ChangedFields: []string{"file_sha256", "batch_reference", "applied"},
			Purpose:       payoutStatusFilePurpose, BasisReference: pack.Edition,
			Channel: channelForPaymentActor(actor), CorrelationReference: requestID,
		},
		After: row,
	}
}
