package payments

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	payoutHandoffStatePending   = "pending"
	payoutHandoffStateConfirmed = "confirmed"
	payoutHandoffTable          = "payments.payout_handoff"
	payoutHandoffColumns        = `batch_reference,message_id,state,attempts,
	last_error,last_attempt_at,confirmed_at,created_at`
)

// PayoutSigner signs one frozen payout payment file. It returns the
// signature and the key identifier callers store beside it.
type PayoutSigner interface {
	SignPayoutFile(ctx context.Context, file []byte) (SignedPayoutFile, error)
}

// SignedPayoutFile is the signature and key identifier produced by a signer.
type SignedPayoutFile struct {
	KeyID     string
	Signature []byte
}

// PayoutHandoff is the released file and its proof handed to the channel.
type PayoutHandoff struct {
	MessageID      string
	BatchReference string
	File           []byte
	FileSHA256     string
	KeyID          string
	Signature      string
}

// PayoutChannel hands one released payout file to the payment channel. The
// message id identifies the file: handing over a message the channel already
// holds confirms it without producing a second copy.
type PayoutChannel interface {
	HandOff(ctx context.Context, handoff PayoutHandoff) error
}

type storedPayoutHandoff struct {
	BatchReference string
	MessageID      string
	State          string
	Attempts       int
	LastError      string
	LastAttemptAt  *time.Time
	ConfirmedAt    *time.Time
	CreatedAt      time.Time
}

func payoutBatchDigestMatches(row storedPayoutBatch) bool {
	sum := sha256.Sum256(row.FileBytes)
	return hex.EncodeToString(sum[:]) == row.FileSHA256
}

func payoutBatchReleaseStateError(row storedPayoutBatch) error {
	switch row.State {
	case PayoutBatchStatePrepared:
		return nil
	case PayoutBatchStateReleased, PayoutBatchStateAccepted,
		PayoutBatchStatePartSettled, PayoutBatchStateSettled:
		return payoutBatchAlreadyReleased()
	default:
		return domain.NewConflict(domain.ReasonInvalidState, payoutBatchStatePointer,
			payoutBatchReleaseDetail)
	}
}

func payoutBatchCancelStateError(state string) error {
	switch state {
	case PayoutBatchStatePrepared:
		return nil
	case PayoutBatchStateReleased, PayoutBatchStateAccepted,
		PayoutBatchStatePartSettled, PayoutBatchStateSettled:
		return payoutBatchAlreadyReleased()
	default:
		return domain.NewConflict(domain.ReasonInvalidState, payoutBatchStatePointer,
			payoutBatchCancelDetail)
	}
}

func payoutBatchReleaseForbidden(actor auth.Principal, preparedBy string) error {
	if actor.ID == domain.PrincipalID(preparedBy) {
		return payoutBatchPreparerReleased()
	}
	return nil
}

func payoutBatchPreparerReleased() error {
	return domain.NewForbidden(domain.ReasonPreparerIsReleaser, payoutBatchReleasePointer,
		payoutBatchPreparerReleaseDetail)
}

func payoutBatchApproverReleased() error {
	return domain.NewForbidden(domain.ReasonApproverIsReleaser, payoutBatchClaimsPointer,
		payoutBatchApproverDetail)
}

func payoutBatchDigestMismatch() error {
	return domain.NewConflict(domain.ReasonDigestMismatch, payoutBatchFilePointer,
		payoutBatchDigestDetail)
}

func payoutBatchAlreadyReleased() error {
	return domain.NewConflict(domain.ReasonBatchAlreadyReleased, payoutBatchStatePointer,
		payoutBatchAlreadyReleasedDetail)
}

func signedPayoutValid(signed SignedPayoutFile) bool {
	return strings.TrimSpace(signed.KeyID) != "" && len(signed.Signature) > 0
}

const payoutBatchFilePointer = "/file"
