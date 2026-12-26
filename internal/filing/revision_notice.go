package filing

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	// ActionFilingRevisionNotice is the Filing event published when an officer
	// revision version is posted and its differences are sent to the taxpayer.
	ActionFilingRevisionNotice = "filing_revision_notice"
	// SchemaFilingRevisionNotice names the version 1 revision notice payload.
	SchemaFilingRevisionNotice = "FilingRevisionNotice"
)

// RevisionNoticePayload is the typed payload of a filing_revision_notice
// notice event. It carries the changed boxes and schedule cells between the
// prior version and the officer revision, and no recipient contact details.
type RevisionNoticePayload struct {
	NoticeNumber          string         `json:"notice_number"`
	TaxpayerReference     string         `json:"taxpayer_reference"`
	RegistrationReference string         `json:"registration_reference"`
	Obligation            string         `json:"obligation"`
	ReturnType            string         `json:"return_type"`
	PeriodStart           string         `json:"period_start"`
	PeriodEnd             string         `json:"period_end"`
	Return                string         `json:"return"`
	Version               int            `json:"version"`
	PriorVersion          int            `json:"prior_version"`
	Currency              string         `json:"currency"`
	TaxDueChange          string         `json:"tax_due_change,omitempty"`
	ChangeSummary         string         `json:"change_summary"`
	Changes               []ReturnChange `json:"changes"`
}

// Schema names the version 1 filing_revision_notice payload.
func (RevisionNoticePayload) Schema() domain.PayloadSchema {
	return domain.VersionOne(SchemaFilingRevisionNotice)
}

func publishFilingRevisionNoticeIfNeeded(ctx context.Context, tx pgx.Tx,
	pack *countrypack.Pack, handoff handoffAcknowledgementRecord, versionNo int,
	at time.Time,
) error {
	kind, priorVersion, err := loadPostedVersionFacts(ctx, tx, handoff.returnRef, versionNo)
	if err != nil {
		return err
	}
	if kind != ReturnKindOfficerRevision {
		return nil
	}
	changes, taxDueChange, err := revisionVersionChanges(ctx, tx, pack,
		handoff.returnRef, priorVersion, versionNo)
	if err != nil {
		return err
	}
	record, err := loadAssessmentNoticeRecord(ctx, tx, handoff.returnRef, versionNo)
	if err != nil {
		return err
	}
	noticeNumber, err := nextFilingNoticeNumber(ctx, tx)
	if err != nil {
		return err
	}
	payload := RevisionNoticePayload{
		NoticeNumber:          noticeNumber,
		TaxpayerReference:     record.taxpayerReference,
		RegistrationReference: handoff.registrationReference,
		Obligation:            record.obligation,
		ReturnType:            record.returnType,
		PeriodStart:           record.periodStart,
		PeriodEnd:             record.periodEnd,
		Return:                handoff.returnRef,
		Version:               versionNo,
		PriorVersion:          priorVersion,
		Currency:              record.currency,
		TaxDueChange:          taxDueChange,
		ChangeSummary:         revisionNoticeSummary(changes, taxDueChange, record.currency),
		Changes:               changes,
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
		fmt.Sprintf("filing-revision-notice:%s:v%d", handoff.returnRef, versionNo),
		ActionFilingRevisionNotice, handoff.registrationReference,
		revision, sequence, at.UTC(), payload)
	if err != nil {
		return fmt.Errorf("build filing_revision_notice event for %s/v%d: %w",
			handoff.returnRef, versionNo, err)
	}
	if _, err := Append(ctx, tx, event); err != nil {
		return fmt.Errorf("append filing_revision_notice event for %s/v%d: %w",
			handoff.returnRef, versionNo, err)
	}
	return nil
}

func loadPostedVersionFacts(ctx context.Context, q ViewQueryer,
	returnRef string, versionNo int,
) (string, int, error) {
	var kind string
	var priorVersion int
	err := q.QueryRow(ctx,
		`SELECT kind, prior_version FROM return_version
		 WHERE "return" = $1 AND version_no = $2`,
		returnRef, versionNo).Scan(&kind, &priorVersion)
	if err != nil {
		return "", 0, fmt.Errorf("load posted version %s/v%d facts: %w",
			returnRef, versionNo, err)
	}
	return kind, priorVersion, nil
}

func revisionVersionChanges(ctx context.Context, q ViewQueryer, pack *countrypack.Pack,
	returnRef string, priorVersion, versionNo int,
) ([]ReturnChange, string, error) {
	if priorVersion < 1 {
		return nil, "", fmt.Errorf(
			"officer revision %s/v%d has no prior version", returnRef, versionNo)
	}
	prior, priorDef, err := loadComparisonVersionContent(ctx, q, pack,
		returnRef, priorVersion)
	if err != nil {
		return nil, "", err
	}
	current, currentDef, err := loadComparisonVersionContent(ctx, q, pack,
		returnRef, versionNo)
	if err != nil {
		return nil, "", err
	}
	changes, taxDueChange, err := CompareReturnContent(pack, prior, current,
		priorDef, currentDef)
	if err != nil {
		return nil, "", fmt.Errorf(
			"compare officer revision %s/v%d with v%d: %w",
			returnRef, versionNo, priorVersion, err)
	}
	return changes, taxDueChange, nil
}

func revisionNoticeSummary(changes []ReturnChange, taxDueChange, currency string) string {
	parts := make([]string, 0, len(changes)+1)
	for _, change := range changes {
		parts = append(parts, fmt.Sprintf("%s %s -> %s", change.Pointer,
			revisionWireText(change.Original), revisionWireText(change.Revised)))
	}
	if taxDueChange != "" {
		parts = append(parts, "tax due change "+taxDueChange+" "+currency)
	}
	return strings.Join(parts, "; ")
}

func revisionWireText(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "null"
	}
	var text string
	if err := json.Unmarshal(trimmed, &text); err == nil {
		return text
	}
	return string(trimmed)
}
