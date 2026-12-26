package filing

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// ActionFilingCorrectionAppendix is the Filing notice family published
	// with the assessment notice when an auto-corrected version has corrected
	// lines.
	ActionFilingCorrectionAppendix = "filing_correction_appendix"
	// SchemaFilingCorrectionAppendix names the version 1 appendix payload.
	SchemaFilingCorrectionAppendix = "FilingCorrectionAppendix"
)

// CorrectionAppendixPayload is the typed payload of a
// filing_correction_appendix notice event. Corrections holds one corrected
// line per newline naming its pointer, the submitted value, the corrected
// value and the difference.
type CorrectionAppendixPayload struct {
	NoticeNumber           string `json:"notice_number"`
	AssessmentNoticeNumber string `json:"assessment_notice_number"`
	TaxpayerReference      string `json:"taxpayer_reference"`
	RegistrationReference  string `json:"registration_reference"`
	Obligation             string `json:"obligation"`
	ReturnType             string `json:"return_type"`
	PeriodStart            string `json:"period_start"`
	PeriodEnd              string `json:"period_end"`
	Return                 string `json:"return"`
	Version                int    `json:"version"`
	Corrections            string `json:"corrections"`
}

// Schema names the version 1 filing_correction_appendix payload.
func (CorrectionAppendixPayload) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaFilingCorrectionAppendix)
}

func buildCorrectionAppendixPayload(record assessmentNoticeRecord,
	pack *countrypack.Pack, noticeNumber, assessmentNoticeNumber,
	returnRef string, versionNo int, corrections string,
) (CorrectionAppendixPayload, error) {
	if pack == nil {
		return CorrectionAppendixPayload{}, errors.New("correction appendix pack unavailable")
	}
	if strings.TrimSpace(corrections) == "" {
		return CorrectionAppendixPayload{}, errors.New(
			"correction appendix requires corrected lines")
	}
	return CorrectionAppendixPayload{
		NoticeNumber:           noticeNumber,
		AssessmentNoticeNumber: assessmentNoticeNumber,
		TaxpayerReference:      record.taxpayerReference,
		Obligation:             record.obligation,
		ReturnType:             record.returnType,
		PeriodStart:            record.periodStart,
		PeriodEnd:              record.periodEnd,
		Return:                 returnRef,
		Version:                versionNo,
		Corrections:            corrections,
	}, nil
}

type correctionAppendixPublication struct {
	pack                   *countrypack.Pack
	handoff                handoffAcknowledgementRecord
	record                 assessmentNoticeRecord
	assessmentNoticeNumber string
	versionNo              int
	at                     time.Time
}

func publishFilingCorrectionAppendix(ctx context.Context, tx pgx.Tx,
	publication correctionAppendixPublication,
) error {
	pack := publication.pack
	handoff := publication.handoff
	record := publication.record
	items, err := loadCorrectionItemRecords(ctx, tx, handoff.returnRef,
		publication.versionNo)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}
	lines := make([]string, 0, len(items))
	for _, item := range items {
		line, err := formatCorrectionLine(pack, record.currency, item)
		if err != nil {
			return err
		}
		lines = append(lines, line)
	}
	noticeNumber, err := nextFilingNoticeNumber(ctx, tx)
	if err != nil {
		return err
	}
	payload, err := buildCorrectionAppendixPayload(record, pack, noticeNumber,
		publication.assessmentNoticeNumber, handoff.returnRef,
		publication.versionNo, strings.Join(lines, "\n"))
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
		fmt.Sprintf("filing-correction-appendix:%s:v%d", handoff.returnRef,
			publication.versionNo),
		ActionFilingCorrectionAppendix, handoff.registrationReference,
		revision, sequence, publication.at.UTC(), payload)
	if err != nil {
		return fmt.Errorf("build filing_correction_appendix event for %s/v%d: %w",
			handoff.returnRef, publication.versionNo, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append filing_correction_appendix event for %s/v%d: %w",
			handoff.returnRef, publication.versionNo, err)
	}
	return nil
}
