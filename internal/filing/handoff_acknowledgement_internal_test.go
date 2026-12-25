package filing

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

type f1uRow struct{ scan func(dest ...any) error }

func (r f1uRow) Scan(dest ...any) error {
	if r.scan == nil {
		return errors.New("unexpected scan")
	}
	return r.scan(dest...)
}

type f1uRows struct {
	rows    [][]any
	index   int
	err     error
	scanErr error
}

func (r *f1uRows) Close()                                       {}
func (r *f1uRows) Err() error                                   { return r.err }
func (r *f1uRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *f1uRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *f1uRows) Next() bool {
	if r.index >= len(r.rows) {
		return false
	}
	r.index++
	return true
}
func (r *f1uRows) Scan(dest ...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	values := r.rows[r.index-1]
	for i, value := range values {
		switch pointer := dest[i].(type) {
		case *string:
			*pointer = value.(string)
		case *int:
			*pointer = value.(int)
		case *int64:
			*pointer = value.(int64)
		default:
			return errors.New("unexpected scan destination")
		}
	}
	return nil
}
func (r *f1uRows) Values() ([]any, error) { return nil, nil }
func (r *f1uRows) RawValues() [][]byte    { return nil }
func (r *f1uRows) Conn() *pgx.Conn        { return nil }
func (r *f1uRows) TypeMap() *pgtype.Map   { return nil }

type f1uStubTx struct {
	pgx.Tx
	exec     func(int) (pgconn.CommandTag, error)
	query    func(int) (pgx.Rows, error)
	queryRow func(int) pgx.Row
	execs    int
	queries  int
	rowCalls int
}

func (t *f1uStubTx) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	t.execs++
	if t.exec != nil {
		return t.exec(t.execs)
	}
	return pgconn.NewCommandTag("UPDATE 1"), nil
}
func (t *f1uStubTx) Query(context.Context, string, ...any) (pgx.Rows, error) {
	t.queries++
	if t.query != nil {
		return t.query(t.queries)
	}
	return &f1uRows{}, nil
}
func (t *f1uStubTx) QueryRow(context.Context, string, ...any) pgx.Row {
	t.rowCalls++
	if t.queryRow != nil {
		return t.queryRow(t.rowCalls)
	}
	return f1uRow{scan: func(dest ...any) error {
		switch pointer := dest[0].(type) {
		case *int:
			*pointer = 1
		case *string:
			*pointer = "ok"
		case *time.Time:
			*pointer = time.Time{}
		}
		return nil
	}}
}

func TestF1uAcknowledgementApplyRefusesUnavailableInputs(t *testing.T) {
	t.Parallel()
	applier := NewHandoffAcknowledgements(&countrypack.Pack{FractionalDigits: 2})
	if err := applier.Apply(t.Context(), nil, Event{}); err == nil {
		t.Fatal("Apply with nil transaction succeeded")
	}
	var nilApplier *HandoffAcknowledgements
	tx := &f1uStubTx{}
	if err := nilApplier.Apply(t.Context(), tx, Event{}); err == nil {
		t.Fatal("nil applier succeeded")
	}
	if err := NewHandoffAcknowledgements(nil).Apply(t.Context(), tx, Event{}); err == nil {
		t.Fatal("Apply without pack succeeded")
	}
	if err := applier.Apply(t.Context(), tx, Event{
		Source: AccountingSource, Type: EventTypeLiabilityHandoffAcknowledged,
		Data: json.RawMessage(`{`),
	}); err == nil {
		t.Fatal("Apply with malformed payload succeeded")
	}
	if err := applier.Apply(t.Context(), tx, Event{
		Source: AccountingSource, Type: "io.civiclevy.accounting.other",
	}); err == nil {
		t.Fatal("Apply with unsupported event type succeeded")
	}
}

func TestF1uAcknowledgementStoreQueriesPropagateFailures(t *testing.T) {
	t.Parallel()
	failure := errors.New("query failed")
	if _, err := lockHandoffAcknowledgement(t.Context(), &f1uStubTx{
		queryRow: func(int) pgx.Row { return f1uRow{scan: func(...any) error { return failure }} },
	}, "handoff-1"); !errors.Is(err, failure) {
		t.Fatalf("lock query error = %v, want failure", err)
	}
	if _, err := lockHandoffAcknowledgement(t.Context(), &f1uStubTx{
		queryRow: func(int) pgx.Row { return f1uRow{scan: func(...any) error { return pgx.ErrNoRows }} },
	}, "handoff-1"); err == nil {
		t.Fatal("lock missing handoff error = nil")
	}
	if _, err := loadHandoffAcknowledgementEntries(t.Context(), &f1uStubTx{
		query: func(int) (pgx.Rows, error) { return nil, failure },
	}, "handoff-1"); !errors.Is(err, failure) {
		t.Fatalf("load entries query error = %v, want failure", err)
	}
	if _, err := loadHandoffAcknowledgementEntries(t.Context(), &f1uStubTx{
		query: func(int) (pgx.Rows, error) {
			return &f1uRows{rows: [][]any{{"post", "r/v1/post/1", 1, int64(1), "example"}},
				scanErr: failure}, nil
		},
	}, "handoff-1"); !errors.Is(err, failure) {
		t.Fatalf("load entries scan error = %v, want failure", err)
	}
	if _, err := loadHandoffAcknowledgementEntries(t.Context(), &f1uStubTx{
		query: func(int) (pgx.Rows, error) { return &f1uRows{err: failure}, nil },
	}, "handoff-1"); !errors.Is(err, failure) {
		t.Fatalf("load entries rows error = %v, want failure", err)
	}
	entries, err := loadHandoffAcknowledgementEntries(t.Context(), &f1uStubTx{
		query: func(int) (pgx.Rows, error) {
			return &f1uRows{rows: [][]any{{"post", "r/v1/post/1", 1, int64(1), "example"}}}, nil
		},
	}, "handoff-1")
	if err != nil || len(entries) != 1 || entries[0].businessReference != "r/v1/post/1" ||
		entries[0].kind != HandoffEntryPost || entries[0].versionNo != 1 ||
		entries[0].amount != 1 || entries[0].currency != "example" {
		t.Fatalf("load entries = %+v, %v", entries, err)
	}
	if _, err := handoffEventRevision(t.Context(), &f1uStubTx{
		queryRow: func(int) pgx.Row { return f1uRow{scan: func(...any) error { return failure }} },
	}, "typereg-1"); !errors.Is(err, failure) {
		t.Fatalf("handoff event revision error = %v, want failure", err)
	}
}

func TestF1uAcknowledgementStateWritesPropagateFailures(t *testing.T) {
	t.Parallel()
	failure := errors.New("write failed")
	at := time.Date(2027, 1, 5, 9, 0, 5, 0, time.UTC)
	handoff := handoffAcknowledgementRecord{
		reference: "handoff-1", returnRef: "return-1",
		registrationReference: "typereg-1", state: HandoffStateRequested,
	}
	payload := LiabilityHandoffAcknowledged{
		SchemaID: SchemaLiabilityHandoffAcknowledged, SchemaVersion: 1,
		HandoffReference: "handoff-1", BusinessReferences: []string{"return-1/v1/post/1"},
		JournalReference: "JRN-1", AcknowledgedAt: at,
	}

	if err := markReturnVersionPosted(t.Context(), &f1uStubTx{
		exec: func(int) (pgconn.CommandTag, error) { return pgconn.CommandTag{}, failure },
	}, handoff, 1, at); !errors.Is(err, failure) {
		t.Fatalf("mark version exec error = %v, want failure", err)
	}
	if err := markReturnVersionPosted(t.Context(), &f1uStubTx{
		exec: func(int) (pgconn.CommandTag, error) {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		},
		queryRow: func(int) pgx.Row { return f1uRow{scan: func(...any) error { return failure }} },
	}, handoff, 1, at); !errors.Is(err, failure) {
		t.Fatalf("mark version state lookup error = %v, want failure", err)
	}
	if err := markReturnVersionPosted(t.Context(), &f1uStubTx{
		exec: func(int) (pgconn.CommandTag, error) {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		},
		queryRow: func(int) pgx.Row {
			return f1uRow{scan: func(dest ...any) error {
				*dest[0].(*string) = ReturnStateSubmitted
				return nil
			}}
		},
	}, handoff, 1, at); err == nil {
		t.Fatal("mark version from wrong state error = nil")
	}
	if err := markReturnVersionPosted(t.Context(), &f1uStubTx{
		exec: func(int) (pgconn.CommandTag, error) {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		},
		queryRow: func(int) pgx.Row {
			return f1uRow{scan: func(dest ...any) error {
				*dest[0].(*string) = ReturnStatePosted
				return nil
			}}
		},
	}, handoff, 1, at); err != nil {
		t.Fatalf("mark already posted version = %v, want nil", err)
	}
	if err := markReturnVersionPosted(t.Context(), &f1uStubTx{
		exec: func(call int) (pgconn.CommandTag, error) {
			if call == 1 {
				return pgconn.NewCommandTag("UPDATE 1"), nil
			}
			return pgconn.CommandTag{}, failure
		},
		queryRow: func(int) pgx.Row { return f1uRow{scan: func(...any) error { return failure }} },
	}, handoff, 1, at); !errors.Is(err, failure) {
		t.Fatalf("append posted history query error = %v, want failure", err)
	}
	if err := markReturnVersionPosted(t.Context(), &f1uStubTx{
		exec: func(call int) (pgconn.CommandTag, error) {
			if call == 1 {
				return pgconn.NewCommandTag("UPDATE 1"), nil
			}
			return pgconn.CommandTag{}, failure
		},
	}, handoff, 1, at); !errors.Is(err, failure) {
		t.Fatalf("append posted history insert error = %v, want failure", err)
	}
	if err := markHandoffAcknowledged(t.Context(), &f1uStubTx{
		exec: func(int) (pgconn.CommandTag, error) { return pgconn.CommandTag{}, failure },
	}, payload); !errors.Is(err, failure) {
		t.Fatalf("mark handoff exec error = %v, want failure", err)
	}
	if err := markHandoffAcknowledged(t.Context(), &f1uStubTx{
		exec: func(int) (pgconn.CommandTag, error) {
			return pgconn.NewCommandTag("UPDATE 0"), nil
		},
	}, payload); err == nil {
		t.Fatal("mark handoff concurrent update error = nil")
	}
}

func TestF1uPublishLiabilityPostedPropagatesFailures(t *testing.T) {
	t.Parallel()
	failure := errors.New("publish failed")
	at := time.Date(2027, 1, 5, 9, 0, 5, 0, time.UTC)
	handoff := handoffAcknowledgementRecord{
		reference: "handoff-1", returnRef: "return-1",
		registrationReference: "typereg-1", state: HandoffStateRequested,
	}
	payload := LiabilityHandoffAcknowledged{
		SchemaID: SchemaLiabilityHandoffAcknowledged, SchemaVersion: 1,
		HandoffReference: "handoff-1", BusinessReferences: []string{"return-1/v1/post/1"},
		JournalReference: "JRN-1", AcknowledgedAt: at,
	}
	posting := handoffAcknowledgementEntry{
		kind: HandoffEntryPost, businessReference: "return-1/v1/post/1",
		versionNo: 1, amount: 15000, currency: "example",
	}
	if err := publishLiabilityPosted(t.Context(), &f1uStubTx{},
		&countrypack.Pack{FractionalDigits: 10}, handoff, posting, payload); err == nil {
		t.Fatal("publish with invalid money scale error = nil")
	}
	if err := publishLiabilityPosted(t.Context(), &f1uStubTx{
		queryRow: func(int) pgx.Row { return f1uRow{scan: func(...any) error { return failure }} },
	}, &countrypack.Pack{FractionalDigits: 2}, handoff, posting, payload); !errors.Is(err, failure) {
		t.Fatalf("publish revision error = %v, want failure", err)
	}
	if err := publishLiabilityPosted(t.Context(), &f1uStubTx{
		queryRow: func(call int) pgx.Row {
			if call == 1 {
				return f1uRow{scan: func(dest ...any) error {
					*dest[0].(*int) = 1
					return nil
				}}
			}
			return f1uRow{scan: func(...any) error { return failure }}
		},
	}, &countrypack.Pack{FractionalDigits: 2}, handoff, posting, payload); !errors.Is(err, failure) {
		t.Fatalf("publish sequence error = %v, want failure", err)
	}
	zeroPayload := payload
	zeroPayload.AcknowledgedAt = time.Time{}
	if err := publishLiabilityPosted(t.Context(), &f1uStubTx{
		queryRow: func(call int) pgx.Row {
			return f1uRow{scan: func(dest ...any) error {
				*dest[0].(*int) = 1
				return nil
			}}
		},
	}, &countrypack.Pack{FractionalDigits: 2}, handoff, posting, zeroPayload); err == nil {
		t.Fatal("publish with zero event time error = nil")
	}
	if err := publishLiabilityPosted(t.Context(), &f1uStubTx{
		queryRow: func(call int) pgx.Row {
			return f1uRow{scan: func(dest ...any) error {
				*dest[0].(*int) = 1
				return nil
			}}
		},
		exec: func(int) (pgconn.CommandTag, error) { return pgconn.CommandTag{}, failure },
	}, &countrypack.Pack{FractionalDigits: 2}, handoff, posting, payload); !errors.Is(err, failure) {
		t.Fatalf("publish append error = %v, want failure", err)
	}
	success := &f1uStubTx{
		queryRow: func(call int) pgx.Row {
			return f1uRow{scan: func(dest ...any) error {
				*dest[0].(*int) = 1
				return nil
			}}
		},
	}
	if err := publishLiabilityPosted(t.Context(), success,
		&countrypack.Pack{FractionalDigits: 2}, handoff, posting, payload); err != nil {
		t.Fatalf("publish success = %v, want nil", err)
	}
	if success.execs != 1 || success.rowCalls != 2 {
		t.Fatalf("publish success calls = execs %d rows %d, want 1 and 2",
			success.execs, success.rowCalls)
	}
}
