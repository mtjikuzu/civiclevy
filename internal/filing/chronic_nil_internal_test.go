package filing

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func TestTrailingNilPeriodsStopsAtFirstNonNilAndReturnsChronological(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		rows []chronicNilStandingPeriod
		want []ChronicNilDetectedPeriod
	}{
		{"empty", nil, []ChronicNilDetectedPeriod{}},
		{
			"stops at latest non-nil",
			[]chronicNilStandingPeriod{
				{periodStart: "2027-03-01", periodEnd: "2027-04-01", nil: false},
				{periodStart: "2027-02-01", periodEnd: "2027-03-01", nil: true},
			},
			[]ChronicNilDetectedPeriod{},
		},
		{
			"reverses the trailing run",
			[]chronicNilStandingPeriod{
				{periodStart: "2027-03-01", periodEnd: "2027-04-01", nil: true},
				{periodStart: "2027-02-01", periodEnd: "2027-03-01", nil: true},
				{periodStart: "2027-01-01", periodEnd: "2027-02-01", nil: false},
				{periodStart: "2026-12-01", periodEnd: "2027-01-01", nil: true},
			},
			[]ChronicNilDetectedPeriod{
				{PeriodStart: "2027-02-01", PeriodEnd: "2027-03-01"},
				{PeriodStart: "2027-03-01", PeriodEnd: "2027-04-01"},
			},
		},
		{
			"breaks at an unfiled gap",
			[]chronicNilStandingPeriod{
				{periodStart: "2027-03-01", periodEnd: "2027-04-01", nil: true},
				{periodStart: "2027-02-01", periodEnd: "2027-03-01", nil: false},
				{periodStart: "2027-01-01", periodEnd: "2027-02-01", nil: true},
			},
			[]ChronicNilDetectedPeriod{
				{PeriodStart: "2027-03-01", PeriodEnd: "2027-04-01"},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := trailingNilPeriods(tc.rows)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("trailingNilPeriods = %+v, want %+v", got, tc.want)
			}
		})
	}
}

type f4oFakeTx struct {
	pgx.Tx
	queryFn func(sql string) (pgx.Rows, error)
	rowFn   func(sql string, dest ...any) error
	execFn  func(sql string, args ...any) (pgconn.CommandTag, error)
}

func (f *f4oFakeTx) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	return f.queryFn(sql)
}

func (f *f4oFakeTx) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	return f4oFakeRow{tx: f, sql: sql}
}

func (f *f4oFakeTx) Exec(_ context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if f.execFn == nil {
		return pgconn.NewCommandTag("INSERT 0 1"), nil
	}
	return f.execFn(sql, args...)
}

type f4oFakeRow struct {
	tx  *f4oFakeTx
	sql string
}

func (r f4oFakeRow) Scan(dest ...any) error {
	return r.tx.rowFn(r.sql, dest...)
}

type f4oFakeRows struct {
	pgx.Rows
	rows    []chronicNilStandingPeriod
	pos     int
	scanErr error
	err     error
}

func (r *f4oFakeRows) Next() bool {
	if r.pos >= len(r.rows) {
		return false
	}
	r.pos++
	return true
}

func (r *f4oFakeRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	row := r.rows[r.pos-1]
	*(dest[0].(*string)) = row.periodStart
	*(dest[1].(*string)) = row.periodEnd
	*(dest[2].(*bool)) = row.nil
	return nil
}

func (r *f4oFakeRows) Err() error { return r.err }

func (r *f4oFakeRows) Close() {}

var f4oTestNow = time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)

func f4oTestRecord() assessmentVersionRecord {
	return assessmentVersionRecord{
		registrationReference: "typereg-1",
		returnType:            "vat_monthly",
		periodStart:           "2027-06-01",
		subjectRevision:       1,
		nil:                   true,
	}
}

func f4oTestRun() []ChronicNilDetectedPeriod {
	return []ChronicNilDetectedPeriod{{
		PeriodStart: "2026-12-01", PeriodEnd: "2027-01-01",
	}}
}

func TestLoadChronicNilStandingPeriodsPropagatesErrors(t *testing.T) {
	t.Parallel()
	record := f4oTestRecord()
	cases := []struct {
		name string
		tx   *f4oFakeTx
		want string
	}{
		{
			"query error",
			&f4oFakeTx{queryFn: func(string) (pgx.Rows, error) {
				return nil, errors.New("query failed")
			}},
			"load chronic nil standing periods",
		},
		{
			"scan error",
			&f4oFakeTx{queryFn: func(string) (pgx.Rows, error) {
				return &f4oFakeRows{
					rows:    []chronicNilStandingPeriod{{periodStart: "2027-05-01", nil: true}},
					scanErr: errors.New("scan failed"),
				}, nil
			}},
			"scan chronic nil standing period",
		},
		{
			"rows error",
			&f4oFakeTx{queryFn: func(string) (pgx.Rows, error) {
				return &f4oFakeRows{err: errors.New("rows failed")}, nil
			}},
			"iterate chronic nil standing periods",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := loadChronicNilStandingPeriods(t.Context(), tc.tx, record); err == nil ||
				!strings.Contains(err.Error(), tc.want) {
				t.Fatalf("loadChronicNilStandingPeriods error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestAppendChronicNilEventDedupeAndErrorPaths(t *testing.T) {
	t.Parallel()
	record := f4oTestRecord()
	run := f4oTestRun()
	cases := []struct {
		name string
		edit func(*assessmentVersionRecord)
		row  func(sql string, dest ...any) error
		exe  func(sql string, args ...any) (pgconn.CommandTag, error)
		want string
	}{
		{
			name: "existing run is silent",
			row: func(_ string, dest ...any) error {
				*(dest[0].(*bool)) = true
				return nil
			},
		},
		{
			name: "exists query error",
			row: func(string, ...any) error {
				return errors.New("exists failed")
			},
			want: "check Filing outbox event",
		},
		{
			name: "sequence query error",
			row: func(sql string, dest ...any) error {
				if strings.Contains(sql, "EXISTS") {
					*(dest[0].(*bool)) = false
					return nil
				}
				return errors.New("sequence failed")
			},
			want: "next obligation event sequence",
		},
		{
			name: "event build error",
			edit: func(r *assessmentVersionRecord) { r.registrationReference = "" },
			row: func(sql string, dest ...any) error {
				if strings.Contains(sql, "EXISTS") {
					*(dest[0].(*bool)) = false
					return nil
				}
				*(dest[0].(*int)) = 2
				return nil
			},
			want: "build chronic_nil_detected event",
		},
		{
			name: "append error",
			row: func(sql string, dest ...any) error {
				if strings.Contains(sql, "EXISTS") {
					*(dest[0].(*bool)) = false
					return nil
				}
				*(dest[0].(*int)) = 2
				return nil
			},
			exe: func(string, ...any) (pgconn.CommandTag, error) {
				return pgconn.CommandTag{}, errors.New("insert failed")
			},
			want: "append chronic_nil_detected event",
		},
		{
			name: "appends once",
			row: func(sql string, dest ...any) error {
				if strings.Contains(sql, "EXISTS") {
					*(dest[0].(*bool)) = false
					return nil
				}
				*(dest[0].(*int)) = 2
				return nil
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := record
			if tc.edit != nil {
				tc.edit(&rec)
			}
			tx := &f4oFakeTx{rowFn: tc.row, execFn: tc.exe}
			err := appendChronicNilEvent(t.Context(), tx, rec, run, f4oTestNow)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("appendChronicNilEvent error = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("appendChronicNilEvent error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestPublishChronicNilRunPropagatesLoadError(t *testing.T) {
	t.Parallel()
	pack, err := countrypack.Default(clock.NewFixedClock(time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatalf("load reference pack: %v", err)
	}
	tx := &f4oFakeTx{queryFn: func(string) (pgx.Rows, error) {
		return nil, errors.New("query failed")
	}}
	service := &AssessmentService{pack: pack}
	if err := service.publishChronicNilRun(t.Context(), tx, f4oTestRecord(), f4oTestNow); err == nil ||
		!strings.Contains(err.Error(), "load chronic nil standing periods") {
		t.Fatalf("publishChronicNilRun error = %v, want load error", err)
	}
}
