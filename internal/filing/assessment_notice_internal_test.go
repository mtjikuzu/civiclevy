package filing

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func f1wRecordRow(taxpayer string) pgx.Row {
	return f1uRow{scan: func(dest ...any) error {
		*dest[0].(*string) = "ob-1"
		*dest[1].(*string) = "vat_monthly"
		*dest[2].(*string) = "2026-12-01"
		*dest[3].(*string) = "2027-01-01"
		*dest[4].(*string) = taxpayer
		*dest[5].(*int64) = 4250000
		*dest[6].(*int64) = 4200000
		*dest[7].(*string) = "example"
		*dest[8].(*string) = "2027-02-20"
		return nil
	}}
}

func f1wNoticeNumberRow() pgx.Row {
	return f1uRow{scan: func(dest ...any) error {
		*dest[0].(*string) = "notice-000002"
		return nil
	}}
}

func f1wIntRow(value int) pgx.Row {
	return f1uRow{scan: func(dest ...any) error {
		*dest[0].(*int) = value
		return nil
	}}
}

func f1wSuccessRows() func(int) pgx.Row {
	return func(call int) pgx.Row {
		switch call {
		case 1:
			return f1wRecordRow("taxpayer-1")
		case 2:
			return f1wNoticeNumberRow()
		case 3, 4:
			return f1wIntRow(1)
		default:
			return f1uRow{scan: func(...any) error { return errors.New("unexpected query") }}
		}
	}
}

func TestF1wBuildAssessmentNoticePayloadValidatesAndFormats(t *testing.T) {
	t.Parallel()
	record := assessmentNoticeRecord{
		obligation: "ob-1", returnType: "vat_monthly",
		periodStart: "2026-12-01", periodEnd: "2027-01-01",
		taxpayerReference: "taxpayer-1",
		declaredMinor:     4250000, assessedMinor: 4200000,
		currency: "example", dueDate: "2027-02-20",
	}
	pack := &countrypack.Pack{FractionalDigits: 2}
	payload, err := buildAssessmentNoticePayload(record, pack, "notice-000002", "return-1", 1)
	if err != nil {
		t.Fatalf("buildAssessmentNoticePayload: %v", err)
	}
	if payload.NoticeNumber != "notice-000002" ||
		payload.TaxpayerReference != "taxpayer-1" ||
		payload.Obligation != "ob-1" || payload.ReturnType != "vat_monthly" ||
		payload.PeriodStart != "2026-12-01" || payload.PeriodEnd != "2027-01-01" ||
		payload.Return != "return-1" || payload.Version != 1 ||
		payload.DeclaredTaxDue != "42500.00" || payload.AssessedTaxDue != "42000.00" ||
		payload.Currency != "example" || payload.DueDate != "2027-02-20" {
		t.Fatalf("assessment notice payload = %+v", payload)
	}
	if payload.Schema().SchemaID != SchemaFilingAssessmentNotice ||
		payload.Schema().SchemaVersion != 1 {
		t.Fatalf("assessment notice schema = %+v", payload.Schema())
	}
	if _, err := buildAssessmentNoticePayload(record, nil, "notice-000002", "return-1", 1); err == nil {
		t.Fatal("nil pack accepted")
	}
	broken := *pack
	broken.FractionalDigits = 10
	if _, err := buildAssessmentNoticePayload(record, &broken, "notice-000002", "return-1", 1); err == nil {
		t.Fatal("invalid pack scale accepted")
	}
}

func TestF1wLoadAssessmentNoticeRecordRefusals(t *testing.T) {
	t.Parallel()
	failure := errors.New("scan failed")
	if _, err := loadAssessmentNoticeRecord(t.Context(), &f1uStubTx{
		queryRow: func(int) pgx.Row {
			return f1uRow{scan: func(...any) error { return failure }}
		},
	}, "return-1", 1); !errors.Is(err, failure) {
		t.Fatalf("load scan error = %v, want failure", err)
	}
	if _, err := loadAssessmentNoticeRecord(t.Context(), &f1uStubTx{
		queryRow: func(int) pgx.Row {
			return f1uRow{scan: func(...any) error { return pgx.ErrNoRows }}
		},
	}, "return-1", 1); err == nil || !strings.Contains(err.Error(), "names no assessed version") {
		t.Fatalf("load missing assessment error = %v", err)
	}
	if _, err := loadAssessmentNoticeRecord(t.Context(), &f1uStubTx{
		queryRow: func(int) pgx.Row { return f1wRecordRow("") },
	}, "return-1", 1); err == nil || !strings.Contains(err.Error(), "no taxpayer reference") {
		t.Fatalf("load missing taxpayer error = %v", err)
	}
	record, err := loadAssessmentNoticeRecord(t.Context(), &f1uStubTx{
		queryRow: func(int) pgx.Row { return f1wRecordRow("taxpayer-1") },
	}, "return-1", 1)
	if err != nil || record.obligation != "ob-1" || record.returnType != "vat_monthly" ||
		record.periodStart != "2026-12-01" || record.periodEnd != "2027-01-01" ||
		record.taxpayerReference != "taxpayer-1" ||
		record.declaredMinor != 4250000 || record.assessedMinor != 4200000 ||
		record.currency != "example" || record.dueDate != "2027-02-20" {
		t.Fatalf("load assessment notice record = %+v, %v", record, err)
	}
}

func f1wPublishFixture() (*countrypack.Pack, handoffAcknowledgementRecord, time.Time) {
	return &countrypack.Pack{FractionalDigits: 2},
		handoffAcknowledgementRecord{
			reference: "handoff-1", returnRef: "return-1",
			registrationReference: "typereg-1", state: HandoffStateRequested,
		},
		time.Date(2027, 1, 5, 9, 0, 5, 0, time.UTC)
}

func f1wRowsWithFailureAfter(successes int, failure error) func(int) pgx.Row {
	return func(call int) pgx.Row {
		if call > successes {
			return f1uRow{scan: func(...any) error { return failure }}
		}
		switch call {
		case 1:
			return f1wRecordRow("taxpayer-1")
		case 2:
			return f1wNoticeNumberRow()
		default:
			return f1wIntRow(1)
		}
	}
}

func TestF1wPublishAssessmentNoticePropagatesLoadAndNumberFailures(t *testing.T) {
	t.Parallel()
	failure := errors.New("publish failed")
	pack, handoff, at := f1wPublishFixture()
	loadFailure := &f1uStubTx{queryRow: func(int) pgx.Row {
		return f1uRow{scan: func(...any) error { return failure }}
	}}
	if err := publishFilingAssessmentNotice(t.Context(), loadFailure, pack, handoff, 1, at); !errors.Is(err, failure) {
		t.Fatalf("load failure = %v, want failure", err)
	}
	numberFailure := &f1uStubTx{queryRow: f1wRowsWithFailureAfter(1, failure)}
	if err := publishFilingAssessmentNotice(t.Context(), numberFailure, pack, handoff, 1, at); !errors.Is(err, failure) {
		t.Fatalf("notice number failure = %v, want failure", err)
	}
}

func TestF1wPublishAssessmentNoticePropagatesPackAndRevisionFailures(t *testing.T) {
	t.Parallel()
	failure := errors.New("publish failed")
	pack, handoff, at := f1wPublishFixture()
	brokenPack := *pack
	brokenPack.FractionalDigits = 10
	packFailure := &f1uStubTx{queryRow: f1wRowsWithFailureAfter(2, failure)}
	if err := publishFilingAssessmentNotice(t.Context(), packFailure, &brokenPack, handoff, 1, at); err == nil {
		t.Fatal("invalid pack scale succeeded")
	}
	revisionFailure := &f1uStubTx{queryRow: f1wRowsWithFailureAfter(2, failure)}
	if err := publishFilingAssessmentNotice(t.Context(), revisionFailure, pack, handoff, 1, at); !errors.Is(err, failure) {
		t.Fatalf("revision failure = %v, want failure", err)
	}
}

func TestF1wPublishAssessmentNoticePropagatesSequenceAndAppendFailures(t *testing.T) {
	t.Parallel()
	failure := errors.New("publish failed")
	pack, handoff, at := f1wPublishFixture()
	sequenceFailure := &f1uStubTx{queryRow: f1wRowsWithFailureAfter(3, failure)}
	if err := publishFilingAssessmentNotice(t.Context(), sequenceFailure, pack, handoff, 1, at); !errors.Is(err, failure) {
		t.Fatalf("sequence failure = %v, want failure", err)
	}
	zeroTime := &f1uStubTx{queryRow: f1wSuccessRows()}
	if err := publishFilingAssessmentNotice(t.Context(), zeroTime, pack, handoff, 1, time.Time{}); err == nil {
		t.Fatal("zero event time succeeded")
	}
	if zeroTime.execs != 0 {
		t.Fatalf("zero event time execs = %d, want 0", zeroTime.execs)
	}
	appendFailure := &f1uStubTx{
		queryRow: f1wSuccessRows(),
		exec: func(int) (pgconn.CommandTag, error) {
			return pgconn.CommandTag{}, failure
		},
	}
	if err := publishFilingAssessmentNotice(t.Context(), appendFailure, pack, handoff, 1, at); !errors.Is(err, failure) {
		t.Fatalf("append failure = %v, want failure", err)
	}
}

func TestF1wPublishAssessmentNoticeSucceeds(t *testing.T) {
	t.Parallel()
	pack, handoff, at := f1wPublishFixture()
	success := &f1uStubTx{queryRow: f1wSuccessRows()}
	if err := publishFilingAssessmentNotice(t.Context(), success, pack, handoff, 1, at); err != nil {
		t.Fatalf("publish success = %v, want nil", err)
	}
	if success.execs != 1 || success.rowCalls != 4 {
		t.Fatalf("publish success calls = execs %d rows %d, want 1 and 4",
			success.execs, success.rowCalls)
	}
}
