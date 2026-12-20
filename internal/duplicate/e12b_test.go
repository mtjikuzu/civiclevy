package duplicate

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/mtjikuzu/civiclevy/internal/store"
)

type e12bQueryErrDB e12bErrRow

func (d e12bQueryErrDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, d.err
}

func (d e12bQueryErrDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return nil, d.err
}

func (d e12bQueryErrDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return e12bErrRow(d)
}

type e12bErrRow struct {
	err error
}

func (r e12bErrRow) Scan(...any) error { return r.err }

type e12bRowsDB struct {
	rows pgx.Rows
}

func (d e12bRowsDB) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func (d e12bRowsDB) Query(context.Context, string, ...any) (pgx.Rows, error) {
	return d.rows, nil
}

func (d e12bRowsDB) QueryRow(context.Context, string, ...any) pgx.Row {
	return e12bErrRow{err: errors.New("unexpected QueryRow")}
}

type e12bRows struct {
	remaining int
	scanErr   error
	err       error
}

func (r *e12bRows) Close()                                       {}
func (r *e12bRows) Err() error                                   { return r.err }
func (r *e12bRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r *e12bRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r *e12bRows) RawValues() [][]byte                          { return nil }
func (r *e12bRows) Conn() *pgx.Conn                              { return nil }
func (r *e12bRows) TypeMap() *pgtype.Map                         { return nil }
func (r *e12bRows) Values() ([]any, error)                       { return nil, nil }

func (r *e12bRows) Next() bool {
	if r.remaining <= 0 {
		return false
	}
	r.remaining--
	return true
}

func (r *e12bRows) Scan(...any) error {
	if r.scanErr != nil {
		return r.scanErr
	}
	return errors.New("unexpected Scan")
}

func TestE12bNormalizeProfileKeys(t *testing.T) {
	t.Parallel()
	if got := NormalizeBankReference(" bank-ref 12345 "); got != "BANKREF12345" {
		t.Fatalf("NormalizeBankReference = %q, want BANKREF12345", got)
	}
	if got := NormalizeBankReference("bad/ref"); got != "" {
		t.Fatalf("NormalizeBankReference invalid = %q, want empty", got)
	}
	if got := NormalizeLEI(" 5493001kjt-iigc 8y1r35 "); got != "5493001KJTIIGC8Y1R35" {
		t.Fatalf("NormalizeLEI = %q, want canonical LEI", got)
	}
	if got := NormalizeLEI("bad/lei"); got != "" {
		t.Fatalf("NormalizeLEI invalid = %q, want empty", got)
	}
}

func TestE12bBuildKeyCandidateListSkipsEmptyAndOwnApplication(t *testing.T) {
	t.Parallel()
	cmd := screeningCommand("application-self", 1, individualSubject("000000002", "Other"))
	matches := []keyMatch{
		{Reference: "", State: StateActive, Application: "application-other"},
		{Reference: "identity-self", State: StateActive, Application: "application-self"},
		{Reference: "identity-match", State: StateArchived, Application: "application-holder"},
	}
	got := buildKeyCandidateList(cmd, matches, CriterionBankReference, "same bank", "EXAMPLE-1", "A", fixedInstant)
	if len(got) != 1 {
		t.Fatalf("key candidates = %+v, want only one", got)
	}
	candidate := got[0]
	if candidate.CandidateReference != "identity-match" || candidate.CandidateKind != StateArchived ||
		candidate.CandidateApplication != "application-holder" || candidate.Criterion != CriterionBankReference ||
		candidate.Resolution != ResolutionOpen || candidate.Office != "A" || len(candidate.Corroboration) != 0 {
		t.Fatalf("key candidate = %+v", candidate)
	}
}

func TestE12bScreenPropagatesProfileKeyQueryFailure(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	if _, err := st.Exec(t.Context(), `ALTER TABLE party_profile_version RENAME TO party_profile_version_unavailable`); err != nil {
		t.Fatalf("rename profile table: %v", err)
	}
	subject := individualSubject("000000002", "Other Name")
	subject.BankReference = "BANKREF12345"
	if _, err := svc.Screen(t.Context(), screeningCommand("application-key-error", 1, subject)); err == nil {
		t.Fatal("Screen with unavailable profile table = nil, want propagation of profile key lookup error")
	}
}

func TestE12bKeyMatchQueriesAndErrors(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	if matches, err := listBankKeyMatches(t.Context(), e12bQueryErrDB{err: boom}, "", ""); err != nil || len(matches) != 0 {
		t.Fatalf("empty bank key matches = %+v/%v, want none", matches, err)
	}
	if _, err := listBankKeyMatches(t.Context(), e12bQueryErrDB{err: boom}, "BANK1", ""); err == nil {
		t.Fatal("listBankKeyMatches query error = nil")
	}
	if _, err := listLEIKeyMatches(t.Context(), e12bQueryErrDB{err: boom}, "LEI1", ""); err == nil {
		t.Fatal("listLEIKeyMatches query error = nil")
	}
	if _, err := listLEIKeyMatches(t.Context(), e12bRowsDB{rows: &e12bRows{remaining: 1, scanErr: boom}}, "LEI1", ""); err == nil {
		t.Fatal("listLEIKeyMatches scan error = nil")
	}
	if _, err := listBankKeyMatches(t.Context(), e12bRowsDB{rows: &e12bRows{remaining: 0, err: boom}}, "BANK1", ""); err == nil {
		t.Fatal("listBankKeyMatches iterate error = nil")
	}
	svc, _, _ := newTestService(t)
	cmd := screeningCommand("application-bank-error", 1, individualSubject("000000003", "Other"))
	cmd.Subject.BankReference = "BANK1"
	if _, err := svc.buildKeyCandidates(t.Context(), e12bQueryErrDB{err: boom}, cmd, "A", fixedInstant); err == nil {
		t.Fatal("buildKeyCandidates bank error = nil")
	}
	cmd.Subject.BankReference = ""
	cmd.Subject.LEI = "LEI1"
	if _, err := svc.buildKeyCandidates(t.Context(), e12bQueryErrDB{err: boom}, cmd, "A", fixedInstant); err == nil {
		t.Fatal("buildKeyCandidates lei error = nil")
	}
}

type profileKeyHolder struct {
	reference string
	profile   string
}

func seedProfileKeyHolders(t *testing.T, st *store.Store) []profileKeyHolder {
	t.Helper()
	holders := []profileKeyHolder{
		{reference: "party-bank-holder", profile: `{"bank_reference":"bank-ref 12345"}`},
		{reference: "party-lei-holder", profile: `{"lei":"5493001kjt-iigc 8y1r35"}`},
	}
	for index, holder := range holders {
		seedProfileKeyHolder(t, st, holder, index)
	}
	return holders
}

func seedProfileKeyHolder(t *testing.T, st *store.Store, holder profileKeyHolder, index int) {
	t.Helper()
	application := "application-" + holder.reference
	identity := "identity-" + holder.reference
	taxpayer := "taxpayer-" + holder.reference
	number := "00000000" + string(rune('1'+index))
	tin := "TIN-KEY-HOLDER-" + string(rune('1'+index))
	if _, err := st.Exec(t.Context(),
		`INSERT INTO party_application
		 (reference, kind, purpose, state, owner, source, maker, office,
		  pack_version, revision, lineage, party_ref, created_at, updated_at)
		 VALUES ($1, 'individual', 'full', 'completed', '', 'self_service', 'principal-maker', 'A',
		         'EXAMPLE-1', 1, $1, $2, $3, $3)`, application, holder.reference, fixedInstant); err != nil {
		t.Fatalf("insert holder application: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO party
		 (reference, application, kind, owner, office, pack_version, revision,
		  display_name, created_at, updated_at)
		 VALUES ($1, $2, 'individual', '', 'A', 'EXAMPLE-1', 1, 'Key Holder', $3, $3)`,
		holder.reference, application, fixedInstant); err != nil {
		t.Fatalf("insert holder party: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO party_profile_version (party, revision, profile, recorded_at)
		 VALUES ($1, 1, $2::jsonb, $3)`, holder.reference, holder.profile, fixedInstant); err != nil {
		t.Fatalf("insert holder profile: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		 VALUES ($1, $2, $3, '2026-12-15', 'active', $4)`, taxpayer, holder.reference, tin, fixedInstant); err != nil {
		t.Fatalf("insert holder taxpayer: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO identity_record
		 (reference, kind, issuer, document_kind, number, official_name, alias, birth_date,
		  locality, application, revision, lineage, party, office, state, pack_version,
		  created_at, updated_at)
		 VALUES ($1, 'individual', 'HOME', 'card', $2, 'Key Holder', '', '',
		         '', $3, 1, $3, $4, 'A', 'active', 'EXAMPLE-1', $5, $5)`,
		identity, number, application, holder.reference, fixedInstant); err != nil {
		t.Fatalf("insert holder identity: %v", err)
	}
}

func TestE12bScreenFindsProfileBankAndLEIKeys(t *testing.T) {
	t.Parallel()
	svc, st, _ := newTestService(t)
	seedProfileKeyHolders(t, st)
	subject := individualSubject("000000002", "Other Name")
	subject.BankReference = "BANK-REF 12345"
	subject.LEI = "5493001KJTIIGC8Y1R35"
	result, err := svc.Screen(t.Context(), screeningCommand("application-key-applicant", 1, subject))
	if err != nil {
		t.Fatalf("Screen error = %v", err)
	}
	criterionByRef := make(map[string]string)
	for _, candidate := range result.Candidates {
		criterionByRef[candidate.CandidateReference] = candidate.Criterion
	}
	if criterionByRef["identity-party-bank-holder"] != CriterionBankReference {
		t.Fatalf("candidate criteria = %+v, want bank key candidate", criterionByRef)
	}
	if criterionByRef["identity-party-lei-holder"] != CriterionLEI {
		t.Fatalf("candidate criteria = %+v, want lei key candidate", criterionByRef)
	}
	second, err := svc.Screen(t.Context(), screeningCommand("application-key-applicant-2", 1, subject))
	if err != nil {
		t.Fatalf("second Screen error = %v", err)
	}
	if second.NewCandidates != 2 {
		t.Fatalf("second screen new candidates = %d, want 2", second.NewCandidates)
	}
	self, err := svc.Screen(t.Context(), screeningCommand("application-party-bank-holder", 1, subject))
	if err != nil {
		t.Fatalf("self Screen error = %v", err)
	}
	for _, candidate := range self.Candidates {
		if candidate.CandidateApplication == "application-party-bank-holder" && candidate.CandidateReference == "identity-party-bank-holder" {
			t.Fatalf("self application saw its own profile key candidate: %+v", candidate)
		}
	}
}
