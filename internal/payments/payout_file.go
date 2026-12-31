package payments

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/iso20022"
)

const (
	payoutFileContentType      = "application/xml; charset=utf-8"
	payoutFileDigestHeader     = "X-Content-SHA256"
	payoutFileCountHeader      = "X-Instruction-Count"
	payoutFileControlSumHeader = "X-Control-Sum"
	payoutFileClaimsPointer    = "/claims"
	payoutBatchTooLargeDetail  = "The batch exceeds the pack's payout file limits."
)

// PayoutFile is the frozen payment file stored when a batch is prepared.
type PayoutFile struct {
	Reference        string
	Bytes            []byte
	SHA256           string
	InstructionCount int
	ControlSum       string
}

type payoutFileInstruction struct {
	EndToEndID      string
	AmountMinor     int64
	CreditorName    string
	CreditorAccount string
	RemittanceText  string
}

type payoutFileSpec struct {
	MessageID     string
	CreatedAt     time.Time
	PayingAccount string
	Currency      string
	Scale         int
	Instructions  []payoutFileInstruction
}

type payoutAccountFile struct {
	HolderName string
	Identifier string
}

func buildPayoutFile(spec payoutFileSpec) (PayoutFile, error) {
	instructions := make([]iso20022.Instruction, 0, len(spec.Instructions))
	total := int64(0)
	for _, instruction := range spec.Instructions {
		instructions = append(instructions, iso20022.Instruction{
			EndToEndID:      instruction.EndToEndID,
			Amount:          iso20022.Amount{Currency: spec.Currency, Minor: instruction.AmountMinor, Scale: spec.Scale},
			CreditorName:    instruction.CreditorName,
			CreditorAccount: instruction.CreditorAccount,
			RemittanceText:  instruction.RemittanceText,
		})
		total += instruction.AmountMinor
	}
	money, err := domain.NewMoney(spec.Currency, spec.Scale, total)
	if err != nil {
		return PayoutFile{}, domain.ErrUnavailable
	}
	data, err := iso20022.Write(iso20022.Batch{
		MessageID:     spec.MessageID,
		CreatedAt:     spec.CreatedAt,
		PayingAccount: spec.PayingAccount,
		Instructions:  instructions,
	})
	if err != nil {
		return PayoutFile{}, err
	}
	digest := sha256.Sum256(data)
	return PayoutFile{
		Bytes: data, SHA256: hex.EncodeToString(digest[:]),
		InstructionCount: len(instructions), ControlSum: money.String(),
	}, nil
}

func payoutFileSpecForBatch(policy countrypack.PayoutsPolicy, row storedPayoutBatch,
	instructions []storedPayoutInstruction, accounts []payoutAccountFile,
) (payoutFileSpec, error) {
	if len(instructions) == 0 || len(instructions) != len(accounts) {
		return payoutFileSpec{}, domain.ErrUnavailable
	}
	items := make([]payoutFileInstruction, 0, len(instructions))
	for i, instruction := range instructions {
		account := accounts[i]
		if account.HolderName == "" || account.Identifier == "" ||
			(instruction.VerificationDepositReference != "" &&
				strings.TrimSpace(instruction.RemittanceText) == "") {
			return payoutFileSpec{}, domain.ErrUnavailable
		}
		items = append(items, payoutFileInstruction{
			EndToEndID: instruction.EndToEndID, AmountMinor: instruction.AmountMinor,
			CreditorName: account.HolderName, CreditorAccount: account.Identifier,
			RemittanceText: payoutFileRemittanceText(instruction),
		})
	}
	return payoutFileSpec{
		MessageID: row.Reference, CreatedAt: row.PreparedAt,
		PayingAccount: policy.PayingAccount, Currency: policy.FileCurrency,
		Scale: row.FractionalDigits, Instructions: items,
	}, nil
}

func payoutFileRemittanceText(instruction storedPayoutInstruction) string {
	if strings.TrimSpace(instruction.VerificationDepositReference) != "" {
		return instruction.RemittanceText
	}
	if strings.TrimSpace(instruction.OperatorReimbursementReference) != "" {
		return "Operator reimbursement " + instruction.OperatorReimbursementReference
	}
	if strings.TrimSpace(instruction.TouristClaimReference) != "" {
		return "Tourist refund " + instruction.TouristClaimReference
	}
	return "Refund claim " + instruction.ClaimReference
}

func payoutBatchExceedsLimits(pack *countrypack.Pack, count int, totalMinor int64) (bool, error) {
	if pack == nil || pack.Payments.Payouts.MaxInstructions <= 0 {
		return false, domain.ErrUnavailable
	}
	maxMinor, err := pack.MoneyMinor(pack.Payments.Payouts.MaxAmount)
	if err != nil || maxMinor <= 0 {
		return false, domain.ErrUnavailable
	}
	return count > pack.Payments.Payouts.MaxInstructions || totalMinor > maxMinor, nil
}

func payoutBatchTooLargeError() error {
	return newFieldValidationError(api.FieldError{
		Pointer: payoutFileClaimsPointer, Reason: string(domain.ReasonBatchTooLarge),
		Detail: payoutBatchTooLargeDetail,
	})
}

func payoutBatchFileValid(row storedPayoutBatch) error {
	if len(row.FileBytes) == 0 || len(row.FileSHA256) != sha256.Size*2 ||
		row.InstructionCount <= 0 || row.ControlSumMinor <= 0 ||
		row.ControlSumMinor != row.TotalMinor {
		return domain.ErrUnavailable
	}
	if _, err := hex.DecodeString(row.FileSHA256); err != nil {
		return domain.ErrUnavailable
	}
	return nil
}

func payoutFileView(row storedPayoutBatch) (PayoutFile, error) {
	if err := payoutBatchFileValid(row); err != nil {
		return PayoutFile{}, err
	}
	control, err := domain.NewMoney(row.Currency, row.FractionalDigits, row.ControlSumMinor)
	if err != nil {
		return PayoutFile{}, domain.ErrUnavailable
	}
	return PayoutFile{
		Reference: row.Reference, Bytes: row.FileBytes, SHA256: row.FileSHA256,
		InstructionCount: row.InstructionCount, ControlSum: control.String(),
	}, nil
}
