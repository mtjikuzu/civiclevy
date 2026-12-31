package payments

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// ReportKindElectronicShare is the cleared payment channel share report.
	ReportKindElectronicShare = "electronic_share"
	electronicSharePageSize   = 500
)

var electronicShareKindOrder = []string{
	countrypack.PaymentChannelBankTransfer,
	countrypack.PaymentChannelMobileMoney,
	countrypack.PaymentChannelOpenBanking,
	countrypack.PaymentChannelCard,
	countrypack.PaymentChannelCash,
	countrypack.PaymentChannelCheque,
}

type electronicShareRow struct {
	Period               string `json:"period"`
	ChannelKind          string `json:"channel_kind"`
	Electronic           bool   `json:"electronic"`
	Count                int    `json:"count"`
	Value                string `json:"value"`
	ShareCount           string `json:"share_count"`
	ShareValue           string `json:"share_value"`
	ElectronicShareCount string `json:"electronic_share_count"`
	ElectronicShareValue string `json:"electronic_share_value"`
}

type electronicSharePayment struct {
	Reference      string
	Channel        string
	BankAccount    string
	Day            string
	AmountMinor    int64
	PartReferences []string
}

type electronicShareTotals struct {
	count int
	value int64
}

func (r ReportBuild) electronicShareRows(ctx context.Context, tx pgx.Tx,
	day string,
) (json.RawMessage, error) {
	if r.Pack == nil {
		return nil, domain.ErrUnavailable
	}
	if err := validateReportDay(day); err != nil {
		return nil, err
	}
	if r.Ledger == nil {
		return json.RawMessage(reportEmptyRows), nil
	}
	entries, err := loadElectronicSharePayments(ctx, tx, r.Pack, day)
	if err != nil {
		return nil, err
	}
	if len(entries) == 0 {
		return json.RawMessage(reportEmptyRows), nil
	}
	reversed, err := electronicShareReversals(ctx, r.Ledger, day,
		electronicShareAccounts(entries))
	if err != nil {
		return nil, err
	}
	rows, err := buildElectronicShareRows(r.Pack, day, entries, reversed)
	if err != nil {
		return nil, err
	}
	return json.Marshal(rows)
}

func electronicShareAccounts(entries []electronicSharePayment) []string {
	seen := make(map[string]bool)
	accounts := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !seen[entry.BankAccount] {
			seen[entry.BankAccount] = true
			accounts = append(accounts, entry.BankAccount)
		}
	}
	sort.Strings(accounts)
	return accounts
}

func electronicShareReversals(ctx context.Context, ledger LedgerFacts, day string,
	accounts []string,
) (map[string]bool, error) {
	reversed := make(map[string]bool)
	for _, account := range accounts {
		err := collectReversedReceipts(ctx, ledger, day, account, reversed)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return nil, err
		}
	}
	return reversed, nil
}

func collectReversedReceipts(ctx context.Context, ledger LedgerFacts, day, account string,
	reversed map[string]bool,
) error {
	cursor := ""
	for {
		page, err := ledger.ReceiptReferences(ctx, ReceiptDayQuery{
			Source: Source, BankAccount: account, Day: day,
			Cursor: cursor, Limit: electronicSharePageSize,
		})
		if err != nil {
			return err
		}
		for _, reference := range page.References {
			if reference.Kind == ReceiptEvidenceKindReversal {
				reversed[reference.Reference] = true
			}
		}
		if page.NextCursor == "" {
			return nil
		}
		if page.NextCursor == cursor {
			return errors.New("electronic share reversal page did not advance")
		}
		cursor = page.NextCursor
	}
}

const electronicSharePaymentsSQL = `SELECT p.reference, p.channel, p.bank_account, p.amount_minor,
	p.currency, p.fractional_digits,
	coalesce(array_agg(o.reference ORDER BY o.part_number)
		FILTER (WHERE o.reference IS NOT NULL), '{}')
	FROM payments.payment p
	LEFT JOIN payments.payment_part_outcome o ON o.payment_reference = p.reference
	WHERE p.state = $2 AND p.value_on = $1::date
	GROUP BY p.reference
	ORDER BY p.reference`

func loadElectronicSharePayments(ctx context.Context, tx pgx.Tx, pack *countrypack.Pack,
	day string,
) ([]electronicSharePayment, error) {
	rows, err := tx.Query(ctx, electronicSharePaymentsSQL, day, PaymentStateCleared)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var entries []electronicSharePayment
	for rows.Next() {
		var entry electronicSharePayment
		var currency string
		var fractionalDigits int
		if err := rows.Scan(&entry.Reference, &entry.Channel, &entry.BankAccount,
			&entry.AmountMinor, &currency, &fractionalDigits,
			&entry.PartReferences); err != nil {
			return nil, err
		}
		if currency != pack.Currency || fractionalDigits != pack.FractionalDigits {
			return nil, domain.ErrUnavailable
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func buildElectronicShareRows(pack *countrypack.Pack, period string,
	payments []electronicSharePayment, reversed map[string]bool,
) ([]electronicShareRow, error) {
	if pack == nil {
		return nil, domain.ErrUnavailable
	}
	parsed, err := time.Parse(time.DateOnly, period)
	if err != nil || parsed.Format(time.DateOnly) != period {
		return nil, errors.New("electronic share period must use YYYY-MM-DD")
	}
	totals, err := electronicShareTotalsByKind(pack, payments, reversed)
	if err != nil {
		return nil, err
	}
	return electronicShareRowsForTotals(pack, period, totals)
}

func electronicShareTotalsByKind(pack *countrypack.Pack,
	payments []electronicSharePayment, reversed map[string]bool,
) (map[string]electronicShareTotals, error) {
	totals := make(map[string]electronicShareTotals)
	for _, payment := range payments {
		if electronicShareReversed(payment, reversed) {
			continue
		}
		kind, err := paymentChannelKind(pack, strings.TrimSpace(payment.Channel))
		if err != nil {
			return nil, err
		}
		if payment.AmountMinor <= 0 {
			return nil, domain.ErrUnavailable
		}
		cell := totals[kind]
		if cell.value > math.MaxInt64-payment.AmountMinor {
			return nil, domain.ErrUnavailable
		}
		cell.count++
		cell.value += payment.AmountMinor
		totals[kind] = cell
	}
	return totals, nil
}

func electronicShareReversed(payment electronicSharePayment, reversed map[string]bool) bool {
	if len(reversed) == 0 {
		return false
	}
	references := payment.PartReferences
	if len(references) == 0 {
		references = []string{partEvidenceReference(payment.Reference, 1)}
	}
	for _, reference := range references {
		if reversed[reference] {
			return true
		}
	}
	return false
}

func electronicShareRowsForTotals(pack *countrypack.Pack, period string,
	totals map[string]electronicShareTotals,
) ([]electronicShareRow, error) {
	var whole, electronic electronicShareTotals
	for kind, cell := range totals {
		if whole.value > math.MaxInt64-cell.value {
			return nil, domain.ErrUnavailable
		}
		whole.count += cell.count
		whole.value += cell.value
		if electronicShareKind(kind) {
			electronic.count += cell.count
			electronic.value += cell.value
		}
	}
	rows := make([]electronicShareRow, 0, len(totals))
	for _, kind := range electronicShareKindOrder {
		cell, ok := totals[kind]
		if !ok {
			continue
		}
		value, err := domain.NewMoney(pack.Currency, pack.FractionalDigits, cell.value)
		if err != nil {
			return nil, err
		}
		rows = append(rows, electronicShareRow{
			Period: period, ChannelKind: kind, Electronic: electronicShareKind(kind),
			Count: cell.count, Value: value.String(),
			ShareCount:           reportShare(int64(cell.count), int64(whole.count)),
			ShareValue:           reportShare(cell.value, whole.value),
			ElectronicShareCount: reportShare(int64(electronic.count), int64(whole.count)),
			ElectronicShareValue: reportShare(electronic.value, whole.value),
		})
	}
	return rows, nil
}

func paymentChannelKind(pack *countrypack.Pack, code string) (string, error) {
	if pack == nil {
		return "", domain.ErrUnavailable
	}
	if code == "" {
		return "", errors.New("electronic share payment has no channel")
	}
	for _, channel := range pack.Payments.Channels {
		if channel.Code != code {
			continue
		}
		if !isPaymentChannelKind(channel.Kind) {
			return "", fmt.Errorf("payment channel %q has unknown kind %q", code, channel.Kind)
		}
		return channel.Kind, nil
	}
	if isPaymentChannelKind(code) {
		return code, nil
	}
	return "", fmt.Errorf("payment channel %q has no configured kind", code)
}

func isPaymentChannelKind(kind string) bool {
	switch kind {
	case countrypack.PaymentChannelBankTransfer, countrypack.PaymentChannelMobileMoney,
		countrypack.PaymentChannelOpenBanking, countrypack.PaymentChannelCard,
		countrypack.PaymentChannelCash, countrypack.PaymentChannelCheque:
		return true
	default:
		return false
	}
}

// electronicShareKind treats every channel kind except cash and cheque as
// electronic.
func electronicShareKind(kind string) bool {
	return kind != countrypack.PaymentChannelCash &&
		kind != countrypack.PaymentChannelCheque
}
