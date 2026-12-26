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
	// ActionFilingAssessmentNotice is the Filing event published when a
	// return version is posted and its assessment notice becomes due.
	ActionFilingAssessmentNotice = "filing_assessment_notice"
	// SchemaFilingAssessmentNotice names the version 1 assessment notice payload.
	SchemaFilingAssessmentNotice = "FilingAssessmentNotice"
)

// AssessmentNoticePayload is the typed payload of a filing_assessment_notice
// notice event. It states the declared and assessed tax due, the period, the
// version and the due date, and carries no recipient contact details.
type AssessmentNoticePayload struct {
	NoticeNumber          string `json:"notice_number"`
	TaxpayerReference     string `json:"taxpayer_reference"`
	RegistrationReference string `json:"registration_reference"`
	Obligation            string `json:"obligation"`
	ReturnType            string `json:"return_type"`
	PeriodStart           string `json:"period_start"`
	PeriodEnd             string `json:"period_end"`
	Return                string `json:"return"`
	Version               int    `json:"version"`
	DeclaredTaxDue        string `json:"declared_tax_due"`
	AssessedTaxDue        string `json:"assessed_tax_due"`
	Currency              string `json:"currency"`
	DueDate               string `json:"due_date"`
}

// Schema names the version 1 filing_assessment_notice payload.
func (AssessmentNoticePayload) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaFilingAssessmentNotice)
}

type assessmentNoticeRecord struct {
	obligation        string
	returnType        string
	periodStart       string
	periodEnd         string
	taxpayerReference string
	declaredMinor     int64
	assessedMinor     int64
	currency          string
	dueDate           string
}

func loadAssessmentNoticeRecord(ctx context.Context, tx pgx.Tx, returnRef string,
	versionNo int,
) (assessmentNoticeRecord, error) {
	var record assessmentNoticeRecord
	err := tx.QueryRow(ctx,
		`SELECT o.reference, tr.return_type, o.period_start, o.period_end,
		        COALESCE(rv.taxpayer_reference, ''), a.declared_tax_due,
		        a.assessed_tax_due, a.currency, a.due_date
		 FROM tax_return tr
		 JOIN obligation o ON o.reference = tr.obligation
		 JOIN assessment a ON a."return" = tr.reference AND a.version_no = $2
		 LEFT JOIN registration_view rv
		   ON rv.registration_reference = tr.registration_reference
		 WHERE tr.reference = $1`, returnRef, versionNo).
		Scan(&record.obligation, &record.returnType, &record.periodStart,
			&record.periodEnd, &record.taxpayerReference, &record.declaredMinor,
			&record.assessedMinor, &record.currency, &record.dueDate)
	if errors.Is(err, pgx.ErrNoRows) {
		return assessmentNoticeRecord{}, fmt.Errorf(
			"assessment notice for %s/v%d names no assessed version", returnRef, versionNo)
	}
	if err != nil {
		return assessmentNoticeRecord{}, fmt.Errorf(
			"load assessment notice record for %s/v%d: %w", returnRef, versionNo, err)
	}
	if record.taxpayerReference == "" {
		return assessmentNoticeRecord{}, fmt.Errorf(
			"assessment notice for %s/v%d has no taxpayer reference", returnRef, versionNo)
	}
	return record, nil
}

func buildAssessmentNoticePayload(record assessmentNoticeRecord, pack *countrypack.Pack,
	noticeNumber, returnRef string, versionNo int,
) (AssessmentNoticePayload, error) {
	if pack == nil {
		return AssessmentNoticePayload{}, errors.New("assessment notice pack unavailable")
	}
	declared, err := domain.NewMoney(record.currency, pack.FractionalDigits, record.declaredMinor)
	if err != nil {
		return AssessmentNoticePayload{}, fmt.Errorf(
			"format declared tax due for assessment notice %s/v%d: %w",
			returnRef, versionNo, err)
	}
	assessed, err := domain.NewMoney(record.currency, pack.FractionalDigits, record.assessedMinor)
	if err != nil {
		return AssessmentNoticePayload{}, fmt.Errorf(
			"format assessed tax due for assessment notice %s/v%d: %w",
			returnRef, versionNo, err)
	}
	return AssessmentNoticePayload{
		NoticeNumber:      noticeNumber,
		TaxpayerReference: record.taxpayerReference,
		Obligation:        record.obligation,
		ReturnType:        record.returnType,
		PeriodStart:       record.periodStart,
		PeriodEnd:         record.periodEnd,
		Return:            returnRef,
		Version:           versionNo,
		DeclaredTaxDue:    declared.String(),
		AssessedTaxDue:    assessed.String(),
		Currency:          record.currency,
		DueDate:           record.dueDate,
	}, nil
}

func publishFilingAssessmentNotice(ctx context.Context, tx pgx.Tx,
	pack *countrypack.Pack, handoff handoffAcknowledgementRecord, versionNo int,
	at time.Time,
) error {
	record, err := loadAssessmentNoticeRecord(ctx, tx, handoff.returnRef, versionNo)
	if err != nil {
		return err
	}
	noticeNumber, err := nextFilingNoticeNumber(ctx, tx)
	if err != nil {
		return err
	}
	payload, err := buildAssessmentNoticePayload(record, pack, noticeNumber,
		handoff.returnRef, versionNo)
	if err != nil {
		return err
	}
	payload.RegistrationReference = handoff.registrationReference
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
		fmt.Sprintf("filing-assessment-notice:%s:v%d", handoff.returnRef, versionNo),
		ActionFilingAssessmentNotice, handoff.registrationReference,
		revision, sequence, at.UTC(), payload)
	if err != nil {
		return fmt.Errorf("build filing_assessment_notice event for %s/v%d: %w",
			handoff.returnRef, versionNo, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append filing_assessment_notice event for %s/v%d: %w",
			handoff.returnRef, versionNo, err)
	}
	return publishFilingCorrectionAppendix(ctx, tx, correctionAppendixPublication{
		pack: pack, handoff: handoff, record: record,
		assessmentNoticeNumber: noticeNumber, versionNo: versionNo, at: at,
	})
}
