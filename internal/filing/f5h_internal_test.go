package filing

import (
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func f5hCorrectionRows() pgx.Rows {
	return &f1uRows{rows: [][]any{{
		"/fields/box_05_net_tax_due", "", int64(1499950), int64(1500000), int64(-50),
	}}}
}

func f5hAppendixRecord() assessmentNoticeRecord {
	return assessmentNoticeRecord{
		obligation: "ob-1", returnType: "vat_monthly",
		periodStart: "2026-12-01", periodEnd: "2027-01-01",
		taxpayerReference: "taxpayer-1", currency: "example",
	}
}

func f5hAppendixHandoff() handoffAcknowledgementRecord {
	return handoffAcknowledgementRecord{
		reference: "handoff-1", returnRef: "return-1",
		registrationReference: "typereg-1", state: HandoffStateRequested,
	}
}

func f5hAppendixRows() func(int) pgx.Row {
	return func(call int) pgx.Row {
		switch call {
		case 1:
			return f1wNoticeNumberRow()
		case 2, 3:
			return f1wIntRow(1)
		default:
			return f1uRow{scan: func(...any) error { return errors.New("unexpected query") }}
		}
	}
}

func TestF5hCorrectionHelpersValidateAndFormat(t *testing.T) {
	t.Parallel()
	item := correctionItemRecord{
		pointer:  "/fields/box_05_net_tax_due",
		original: 1499950, corrected: 1500000, difference: -50,
	}
	view, err := correctionItemView(&countrypack.Pack{FractionalDigits: 2}, "example", item)
	if err != nil {
		t.Fatalf("correctionItemView: %v", err)
	}
	want := CorrectionItemView{
		Pointer: item.pointer, Original: "14999.50",
		Corrected: "15000.00", Difference: "-0.50",
	}
	if view != want {
		t.Fatalf("correction item view = %+v, want %+v", view, want)
	}
	if _, err := correctionItemView(nil, "example", item); err == nil {
		t.Fatal("correctionItemView with nil pack succeeded")
	}
	broken := &countrypack.Pack{FractionalDigits: 10}
	if _, err := correctionItemView(broken, "example", item); err == nil {
		t.Fatal("correctionItemView with invalid pack scale succeeded")
	}
	line, err := formatCorrectionLine(&countrypack.Pack{FractionalDigits: 2}, "example", item)
	if err != nil {
		t.Fatalf("formatCorrectionLine: %v", err)
	}
	if line != f5hLineForTest(item) {
		t.Fatalf("correction line = %q, want %q", line, f5hLineForTest(item))
	}
	if _, err := formatCorrectionLine(broken, "example", item); err == nil {
		t.Fatal("formatCorrectionLine with invalid pack scale succeeded")
	}
}

func f5hLineForTest(item correctionItemRecord) string {
	return item.pointer +
		": original 14999.50, corrected 15000.00, difference -0.50"
}

func TestF5hLoadCorrectionItemsRefusesUnusableInputsAndQueryErrors(t *testing.T) {
	t.Parallel()
	if err := requireReturnVersion(t.Context(), nil, "return-1", 1); err == nil {
		t.Fatal("requireReturnVersion without queryer succeeded")
	}
	if _, err := loadCorrectionItemRecords(t.Context(), nil, "return-1", 1); err == nil {
		t.Fatal("loadCorrectionItemRecords without queryer succeeded")
	}
	failure := errors.New("query failed")
	if err := requireReturnVersion(t.Context(), &f1uStubTx{
		queryRow: func(int) pgx.Row {
			return f1uRow{scan: func(...any) error { return failure }}
		},
	}, "return-1", 1); !errors.Is(err, failure) {
		t.Fatalf("requireReturnVersion scan error = %v, want failure", err)
	}
	for _, tc := range []struct {
		name  string
		query func(int) (pgx.Rows, error)
	}{
		{"query error", func(int) (pgx.Rows, error) { return nil, failure }},
		{"rows error", func(int) (pgx.Rows, error) { return &f1uRows{err: failure}, nil }},
		{"scan error", func(int) (pgx.Rows, error) {
			return &f1uRows{
				rows:    [][]any{{"p", "", int64(1), int64(2), int64(1)}},
				scanErr: failure,
			}, nil
		}},
	} {
		_, err := loadCorrectionItemRecords(t.Context(),
			&f1uStubTx{query: tc.query}, "return-1", 1)
		if err == nil {
			t.Fatalf("%s succeeded", tc.name)
		}
	}
	items, err := loadCorrectionItemRecords(t.Context(),
		&f1uStubTx{query: func(int) (pgx.Rows, error) { return f5hCorrectionRows(), nil }},
		"return-1", 1)
	if err != nil || len(items) != 1 || items[0].pointer != "/fields/box_05_net_tax_due" {
		t.Fatalf("loadCorrectionItemRecords = %+v, %v", items, err)
	}
}

func TestF5hBuildCorrectionAppendixPayloadRefusesEmptyInputs(t *testing.T) {
	t.Parallel()
	record := f5hAppendixRecord()
	pack := &countrypack.Pack{FractionalDigits: 2}
	if _, err := buildCorrectionAppendixPayload(record, nil,
		"notice-000003", "notice-000002", "return-1", 2, "line"); err == nil {
		t.Fatal("nil pack accepted")
	}
	if _, err := buildCorrectionAppendixPayload(record, pack,
		"notice-000003", "notice-000002", "return-1", 2, " "); err == nil {
		t.Fatal("empty corrections accepted")
	}
	payload, err := buildCorrectionAppendixPayload(record, pack,
		"notice-000003", "notice-000002", "return-1", 2, "line")
	if err != nil {
		t.Fatalf("buildCorrectionAppendixPayload: %v", err)
	}
	if payload.NoticeNumber != "notice-000003" ||
		payload.AssessmentNoticeNumber != "notice-000002" ||
		payload.TaxpayerReference != "taxpayer-1" ||
		payload.Obligation != "ob-1" || payload.ReturnType != "vat_monthly" ||
		payload.PeriodStart != "2026-12-01" || payload.PeriodEnd != "2027-01-01" ||
		payload.Return != "return-1" || payload.Version != 2 ||
		payload.Corrections != "line" {
		t.Fatalf("correction appendix payload = %+v", payload)
	}
	if payload.Schema().SchemaID != SchemaFilingCorrectionAppendix ||
		payload.Schema().SchemaVersion != 1 {
		t.Fatalf("correction appendix schema = %+v", payload.Schema())
	}
}

func f5hPublication(pack *countrypack.Pack, handoff handoffAcknowledgementRecord,
	record assessmentNoticeRecord, at time.Time,
) correctionAppendixPublication {
	return correctionAppendixPublication{
		pack: pack, handoff: handoff, record: record,
		assessmentNoticeNumber: "notice-000002", versionNo: 2, at: at,
	}
}

func TestF5hPublishCorrectionAppendixSkipsAndPropagatesFailures(t *testing.T) {
	t.Parallel()
	pack := &countrypack.Pack{FractionalDigits: 2}
	handoff := f5hAppendixHandoff()
	record := f5hAppendixRecord()
	at := time.Date(2027, 1, 5, 9, 0, 5, 0, time.UTC)
	failure := errors.New("publish failed")

	empty := &f1uStubTx{}
	if err := publishFilingCorrectionAppendix(t.Context(), empty,
		f5hPublication(pack, handoff, record, at)); err != nil {
		t.Fatalf("publish without corrections = %v, want nil", err)
	}
	if empty.execs != 0 || empty.rowCalls != 0 {
		t.Fatalf("publish without corrections calls = execs %d rows %d, want 0 and 0",
			empty.execs, empty.rowCalls)
	}
	success := &f1uStubTx{
		query:    func(int) (pgx.Rows, error) { return f5hCorrectionRows(), nil },
		queryRow: f5hAppendixRows(),
	}
	if err := publishFilingCorrectionAppendix(t.Context(), success,
		f5hPublication(pack, handoff, record, at)); err != nil {
		t.Fatalf("publish correction appendix = %v", err)
	}
	if success.execs != 1 || success.rowCalls != 3 {
		t.Fatalf("publish success calls = execs %d rows %d, want 1 and 3",
			success.execs, success.rowCalls)
	}
	for _, tc := range []struct {
		name string
		tx   *f1uStubTx
		pack *countrypack.Pack
		at   time.Time
	}{
		{"load error", &f1uStubTx{query: func(int) (pgx.Rows, error) {
			return nil, failure
		}}, pack, at},
		{"broken pack", &f1uStubTx{query: func(int) (pgx.Rows, error) {
			return f5hCorrectionRows(), nil
		}}, &countrypack.Pack{FractionalDigits: 10}, at},
		{"notice number failure", &f1uStubTx{
			query: func(int) (pgx.Rows, error) { return f5hCorrectionRows(), nil },
			queryRow: func(int) pgx.Row {
				return f1uRow{scan: func(...any) error { return failure }}
			},
		}, pack, at},
		{"revision failure", &f1uStubTx{
			query: func(int) (pgx.Rows, error) { return f5hCorrectionRows(), nil },
			queryRow: func(call int) pgx.Row {
				if call == 1 {
					return f1wNoticeNumberRow()
				}
				return f1uRow{scan: func(...any) error { return failure }}
			},
		}, pack, at},
		{"sequence failure", &f1uStubTx{
			query: func(int) (pgx.Rows, error) { return f5hCorrectionRows(), nil },
			queryRow: func(call int) pgx.Row {
				if call <= 2 {
					return f5hAppendixRows()(call)
				}
				return f1uRow{scan: func(...any) error { return failure }}
			},
		}, pack, at},
		{"zero event time", &f1uStubTx{
			query:    func(int) (pgx.Rows, error) { return f5hCorrectionRows(), nil },
			queryRow: f5hAppendixRows(),
		}, pack, time.Time{}},
		{"append failure", &f1uStubTx{
			query:    func(int) (pgx.Rows, error) { return f5hCorrectionRows(), nil },
			queryRow: f5hAppendixRows(),
			exec: func(int) (pgconn.CommandTag, error) {
				return pgconn.CommandTag{}, failure
			},
		}, pack, at},
	} {
		if err := publishFilingCorrectionAppendix(t.Context(), tc.tx,
			f5hPublication(tc.pack, handoff, record, tc.at)); err == nil {
			t.Fatalf("%s succeeded", tc.name)
		}
	}
}
