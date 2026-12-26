package filing

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// ActionFilingDeemedAssessmentNotice is the Filing event published when
	// Accounting acknowledges a deemed version.
	ActionFilingDeemedAssessmentNotice = "filing_deemed_assessment_notice"
	// SchemaFilingDeemedAssessmentNotice names the deemed notice payload.
	SchemaFilingDeemedAssessmentNotice = "FilingDeemedAssessmentNotice"
)

// DeemedAssessmentNoticePayload is the typed payload of a
// filing_deemed_assessment_notice notice event. It states the amount due and
// carries no recipient contact details.
type DeemedAssessmentNoticePayload struct {
	NoticeNumber          string `json:"notice_number"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	RegistrationReference string `json:"registration_reference"`
	Obligation            string `json:"obligation"`
	ReturnType            string `json:"return_type"`
	PeriodStart           string `json:"period_start"`
	PeriodEnd             string `json:"period_end"`
	Return                string `json:"return"`
	Version               int    `json:"version"`
	AssessedTaxDue        string `json:"assessed_tax_due"`
	Currency              string `json:"currency"`
	DueDate               string `json:"due_date"`
}

// Schema names the version 1 filing_deemed_assessment_notice payload.
func (DeemedAssessmentNoticePayload) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaFilingDeemedAssessmentNotice)
}

func returnVersionKind(ctx context.Context, tx pgx.Tx,
	returnRef string, versionNo int,
) (string, error) {
	var kind string
	err := tx.QueryRow(ctx,
		`SELECT kind FROM return_version
		 WHERE "return" = $1 AND version_no = $2`, returnRef, versionNo).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("return version %s/v%d names no version", returnRef, versionNo)
	}
	if err != nil {
		return "", fmt.Errorf("load return version %s/v%d kind: %w", returnRef, versionNo, err)
	}
	return kind, nil
}

func publishFilingDeemedAssessmentNotice(ctx context.Context, tx pgx.Tx,
	pack *countrypack.Pack, handoff handoffAcknowledgementRecord, versionNo int,
	at time.Time,
) error {
	record, err := loadAssessmentNoticeRecord(ctx, tx, handoff.returnRef, versionNo)
	if err != nil {
		return err
	}
	assessed, err := domain.NewMoney(record.currency, pack.FractionalDigits, record.assessedMinor)
	if err != nil {
		return fmt.Errorf("format deemed amount due for %s/v%d: %w",
			handoff.returnRef, versionNo, err)
	}
	noticeNumber, err := nextFilingNoticeNumber(ctx, tx)
	if err != nil {
		return err
	}
	payload := DeemedAssessmentNoticePayload{
		NoticeNumber:          noticeNumber,
		TaxpayerReference:     record.taxpayerReference,
		RegistrationReference: handoff.registrationReference,
		Obligation:            record.obligation,
		ReturnType:            record.returnType,
		PeriodStart:           record.periodStart,
		PeriodEnd:             record.periodEnd,
		Return:                handoff.returnRef,
		Version:               versionNo,
		AssessedTaxDue:        assessed.String(),
		Currency:              record.currency,
		DueDate:               record.dueDate,
	}
	revision, err := handoffEventRevision(ctx, tx, handoff.registrationReference)
	if err != nil {
		return err
	}
	sequence, err := nextObligationEventSequence(ctx, tx,
		handoff.registrationReference, revision)
	if err != nil {
		return err
	}
	event, err := NewEvent(
		fmt.Sprintf("filing-deemed-assessment-notice:%s:v%d", handoff.returnRef, versionNo),
		ActionFilingDeemedAssessmentNotice, handoff.registrationReference,
		revision, sequence, at.UTC(), payload)
	if err != nil {
		return fmt.Errorf("build filing_deemed_assessment_notice event for %s/v%d: %w",
			handoff.returnRef, versionNo, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append filing_deemed_assessment_notice event for %s/v%d: %w",
			handoff.returnRef, versionNo, err)
	}
	return nil
}
