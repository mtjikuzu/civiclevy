package payments

import (
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/payments/iso20022"
)

// PayoutStatusHold identifies a transaction retained for reconciliation.
// LineNumber is one-based across all payment groups in the report.
type PayoutStatusHold struct {
	LineNumber int    `json:"line_number"`
	EndToEndID string `json:"end_to_end_id"`
	Reason     string `json:"reason"`
}

type payoutStatusLine struct {
	iso20022.TransactionStatus
	minor *int64
	hold  string
}

// Inspect the whole report against the same locked snapshot. In particular,
// neither occurrence of a repeated ID can decide the outcome of the other.
func (a *statusApplication) inspectLines() error {
	report := a.in.report
	counts := make(map[string]int, len(a.instructions))
	for _, line := range report.Transactions {
		counts[line.EndToEndID]++
	}
	currency, err := iso20022.FileCurrency(a.batch.FileBytes)
	if err != nil {
		return domain.ErrUnavailable
	}
	for i, item := range report.Transactions {
		before := a.instructions[a.byEndToEnd[item.EndToEndID]]
		line := payoutStatusLine{TransactionStatus: item}
		line.checkAmount(currency, a.batch.FractionalDigits, before.AmountMinor)
		switch {
		case item.Status == payoutStatusSettledCode && before.State == PayoutInstructionStateFailed:
			line.hold = "settlement_after_failure"
		case counts[item.EndToEndID] > 1:
			line.hold = "duplicate_end_to_end_id"
		case terminalStatus(report.GroupStatus) && report.GroupStatus != item.Status:
			line.hold = "group_status_conflict"
		case item.Status == payoutStatusRejectedCode && before.State == PayoutInstructionStateSettled:
			line.hold = "rejection_after_settlement"
		}
		if line.hold != "" {
			a.holds = append(a.holds, PayoutStatusHold{LineNumber: i + 1, EndToEndID: item.EndToEndID, Reason: line.hold})
		}
		a.lines = append(a.lines, line)
	}
	return nil
}

func terminalStatus(code string) bool {
	return code == payoutStatusSettledCode || code == payoutStatusRejectedCode
}

func (l *payoutStatusLine) checkAmount(currency string, scale int, expected int64) {
	if l.Amount == nil {
		return
	}
	_, minor, err := domain.ParseMoneyInput(l.Amount.Value, scale)
	if err != nil {
		l.hold = "invalid_amount"
		return
	}
	l.minor = &minor
	switch {
	case l.Amount.Currency != currency:
		l.hold = bankCurrencyMismatch
	case minor != expected:
		l.hold = bankAmountDiffers
	}
}
