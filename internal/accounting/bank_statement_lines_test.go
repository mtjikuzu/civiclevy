package accounting

import (
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestOldestLoadedLineAfterReturnsNextReportTime(t *testing.T) {
	t.Parallel()
	st := accountStore(t)
	pack := acctest.New(t).Pack
	query := BankStatementLinesQuery{Store: st, Pack: pack}
	firstLoad := time.Date(2026, 2, 16, 9, 0, 0, 0, time.UTC)
	secondLoad := time.Date(2026, 2, 16, 10, 0, 0, 0, time.UTC)
	firstLine := insertLoadedStatementLine(t, st, 1, "E-1", firstLoad, nil)
	secondLine := insertLoadedStatementLine(t, st, 2, "E-2", secondLoad,
		[]int64{firstLine + 10})
	loaded, found, err := query.OldestLoadedLineAfter(t.Context(), "collections", 0)
	if err != nil || !found || !loaded.Equal(firstLoad) {
		t.Fatalf("oldest load = %v/%t, %v; want %v", loaded, found, err, firstLoad)
	}
	loaded, found, err = query.OldestLoadedLineAfter(t.Context(), "collections", firstLine)
	if err != nil || !found || !loaded.Equal(secondLoad) {
		t.Fatalf("next load = %v/%t, %v; want %v", loaded, found, err, secondLoad)
	}
	loaded, found, err = query.OldestLoadedLineAfter(t.Context(), "collections", secondLine)
	if err != nil || !found || !loaded.Equal(secondLoad) {
		t.Fatalf("repeated load = %v/%t, %v; want %v", loaded, found, err, secondLoad)
	}
	loaded, found, err = query.OldestLoadedLineAfter(t.Context(), "collections", secondLine+10)
	if err != nil || found || !loaded.IsZero() {
		t.Fatalf("drained load = %v/%t, %v; want none", loaded, found, err)
	}
}

func insertLoadedStatementLine(t *testing.T, st *Store, sequence int, entry string,
	loadedAt time.Time, repeatedIDs []int64,
) int64 {
	t.Helper()
	var statementID int64
	var reference string
	err := st.QueryRow(t.Context(), `INSERT INTO bank_statement
		(bank_account, kind, sequence_no, statement_on, file_sha256,
		 opening_balance_minor, closing_balance_minor)
		VALUES ('collections', 'statement', $1, '2026-02-16'::date, $2, 0, 100)
		RETURNING id, statement_reference`, sequence, fmt.Sprintf("%064d", sequence)).
		Scan(&statementID, &reference)
	if err != nil {
		t.Fatal(err)
	}
	repeated := "[]"
	if len(repeatedIDs) > 0 {
		repeated = `[`
		for i, id := range repeatedIDs {
			if i > 0 {
				repeated += `,`
			}
			repeated += `{"id":` + strconv.FormatInt(id, 10) +
				`,"line_id":1,"value_on":"2026-02-10","amount_minor":100}`
		}
		repeated += `]`
	}
	if _, err := st.Exec(t.Context(), `INSERT INTO outbox
		(event_id, specversion, event_type, source, subject, revision, sequence,
		 event_time, data, envelope)
		VALUES ($1, '1.0', 'io.civiclevy.accounting.bank_statement_loaded',
		 'urn:civiclevy:accounting', $2, 1, nextval('outbox_sequence_seq'), $3,
		 jsonb_build_object('repeated_lines', $4::jsonb), '{}'::jsonb)`,
		"bank-statement-loaded:"+reference, reference, loadedAt, repeated); err != nil {
		t.Fatal(err)
	}
	var lineID int64
	err = st.QueryRow(t.Context(), `INSERT INTO bank_statement_line
		(statement_id, bank_account, sequence_no, entry_reference, value_on, amount_minor)
		VALUES ($1, 'collections', $2, $3, '2026-02-10'::date, 100)
		RETURNING id`, statementID, sequence, entry).Scan(&lineID)
	if err != nil {
		t.Fatal(err)
	}
	return lineID
}

func TestOldestLoadedLineAfterValidatesInput(t *testing.T) {
	t.Parallel()
	facts := BankStatementLinesQuery{Store: accountStore(t), Pack: acctest.New(t).Pack}
	if _, _, err := facts.OldestLoadedLineAfter(t.Context(), "unknown", 0); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("unknown account = %v, want not found", err)
	}
	if _, _, err := facts.OldestLoadedLineAfter(t.Context(), "collections", -1); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("negative cursor = %v, want unavailable", err)
	}
	unavailable := BankStatementLinesQuery{}
	if _, _, err := unavailable.OldestLoadedLineAfter(t.Context(), "collections", 0); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("nil store = %v", err)
	}
}
