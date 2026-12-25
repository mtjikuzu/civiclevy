package filing

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

// ActionFilingReceipt is the Filing event published when an electronic filing
// receipt is issued. The shared notice receiver renders it as a notice.
const ActionFilingReceipt = "filing_receipt"

// ReceiptPayload is the typed payload of a filing_receipt notice event.
// It carries identifiers and filing facts only; recipient contact details are
// resolved by the shared notice receiver from the taxpayer's profile.
type ReceiptPayload struct {
	NoticeNumber          string    `json:"notice_number"`
	TaxpayerReference     string    `json:"taxpayer_reference"`
	RegistrationReference string    `json:"registration_reference"`
	Obligation            string    `json:"obligation"`
	ReturnType            string    `json:"return_type"`
	PeriodStart           string    `json:"period_start"`
	PeriodEnd             string    `json:"period_end"`
	ReceiptReference      string    `json:"receipt_reference"`
	Return                string    `json:"return"`
	Version               int       `json:"version"`
	Kind                  string    `json:"kind"`
	Digest                string    `json:"digest"`
	FiledAt               time.Time `json:"filed_at"`
	FiledOn               string    `json:"filed_on"`
}

// Schema names the version 1 filing_receipt payload.
func (ReceiptPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne("FilingReceipt")
}

func nextFilingNoticeNumber(ctx context.Context, tx pgx.Tx) (string, error) {
	var number string
	if err := tx.QueryRow(ctx,
		`SELECT 'notice-' || lpad(nextval('filing.filing_notice_number_seq')::text, 6, '0')`).
		Scan(&number); err != nil {
		return "", fmt.Errorf("next Filing notice number: %w", err)
	}
	return number, nil
}

func publishFilingReceiptNotice(ctx context.Context, tx pgx.Tx,
	record returnSubmissionRecord, versionNo int, receipt ReturnReceiptView,
	now time.Time,
) error {
	revision := record.viewRevision
	if revision < 1 {
		revision = 1
	}
	sequence, err := nextObligationEventSequence(ctx, tx,
		record.taxReturn.RegistrationReference, revision)
	if err != nil {
		return err
	}
	noticeNumber, err := nextFilingNoticeNumber(ctx, tx)
	if err != nil {
		return err
	}
	payload := ReceiptPayload{
		NoticeNumber:          noticeNumber,
		TaxpayerReference:     record.taxpayerReference,
		RegistrationReference: record.taxReturn.RegistrationReference,
		Obligation:            record.obligation.Reference,
		ReturnType:            record.taxReturn.ReturnType,
		PeriodStart:           record.obligation.PeriodStart,
		PeriodEnd:             record.obligation.PeriodEnd,
		ReceiptReference:      receipt.Reference,
		Return:                record.taxReturn.Reference,
		Version:               versionNo,
		Kind:                  receipt.Kind,
		Digest:                receipt.Digest,
		FiledAt:               receipt.FiledAt.UTC(),
		FiledOn:               receipt.FiledOn,
	}
	event, err := NewEvent(
		fmt.Sprintf("filing-receipt:%s:v%d", record.taxReturn.Reference, versionNo),
		ActionFilingReceipt, record.taxReturn.RegistrationReference,
		revision, sequence, now, payload)
	if err != nil {
		return fmt.Errorf("build filing_receipt event for %s/v%d: %w",
			record.taxReturn.Reference, versionNo, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append filing_receipt event for %s/v%d: %w",
			record.taxReturn.Reference, versionNo, err)
	}
	return nil
}
