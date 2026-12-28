package accounting

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

func beforeBankLineReferenceColumns(t *testing.T) *Store {
	t.Helper()
	files := Migrations()
	names, err := fs.Glob(files, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	previous := fstest.MapFS{}
	for _, name := range names {
		if name >= "00098_" {
			break
		}
		sql, err := fs.ReadFile(files, name)
		if err != nil {
			t.Fatal(err)
		}
		previous[name] = &fstest.MapFile{Data: sql}
	}
	st, err := OpenStore(t.Context(), storetest.FreshModuleURL(t, Schema, previous))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

func TestBankStatementLineLoadedBeforeReferencesReadsEmpty(t *testing.T) {
	t.Parallel()
	st := beforeBankLineReferenceColumns(t)
	var statementID int64
	err := st.QueryRow(t.Context(), `INSERT INTO bank_statement
		(bank_account, kind, sequence_no, statement_on, file_sha256,
		 opening_balance_minor, closing_balance_minor)
		VALUES ('collections', 'statement', 1, '2026-02-28'::date, $1, 0, 1000)
		RETURNING id`, strings.Repeat("a", 64)).Scan(&statementID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Exec(t.Context(), `INSERT INTO bank_statement_line
		(statement_id, bank_account, sequence_no, entry_reference, value_on, amount_minor, reference_text)
		VALUES ($1, 'collections', 1, 'E-OLD', '2026-02-10'::date, 1000, 'Loaded before')`, statementID)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	var reference string
	if err := st.QueryRow(t.Context(), `SELECT statement_reference FROM bank_statement WHERE id = $1`,
		statementID).Scan(&reference); err != nil {
		t.Fatal(err)
	}
	fixtures := acctest.New(t)
	f := bankFixture{
		handler: NewBankStatementHandler(st, fixtures.Pack, fixtures.Clock),
		store:   st,
		actor: auth.Principal{
			ID: "treasury-a", Roles: []auth.Role{"treasury_officer"},
			Office: "A", Offices: []auth.Office{"A"},
		},
	}
	body := f.get(t, f.actor, reference, http.StatusOK, "")
	var statement BankStatement
	if err := json.Unmarshal([]byte(body), &statement); err != nil {
		t.Fatal(err)
	}
	if len(statement.Lines) != 1 {
		t.Fatalf("lines = %+v", statement.Lines)
	}
	line := statement.Lines[0]
	if line.EntryReference != "E-OLD" || line.Amount != "10.00" || line.ReferenceText != "Loaded before" ||
		line.CreditorReference != "" || line.ReturnReasonCode != "" ||
		line.OriginalEntryReference != "" || line.OriginalEndToEndReference != "" {
		t.Fatalf("old line = %+v", line)
	}
}
