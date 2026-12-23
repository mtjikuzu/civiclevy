package migration

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
)

func e6cRow(tin, number, name, source, worth string) RowInput {
	row := validInput(tin, number, name)
	row.Source = strPtr(source)
	row.Worth = strPtr(worth)
	return row
}

func e6cInput(row RowInput, source, worth string) RowInput {
	row.Source = strPtr(source)
	row.Worth = strPtr(worth)
	return row
}

// e6cScreen screens an operator batch through the screen-operators route as
// maker A, the way civiclevy-migrate screen-operators sends it.
func e6cScreen(t *testing.T, env *testEnv, batch, threshold string, rows []RowInput) OperatorScreenResult {
	t.Helper()
	rec := e6bPost(t, env, pathScreenOperators, tokenMakerA, "application/json", "req-e6c",
		mustJSON(t, OperatorScreenRequest{Batch: batch, Threshold: threshold, Rows: rows}))
	assertStatus(t, rec, http.StatusOK)
	return e6bDecode[OperatorScreenResult](t, rec)
}

func e6cSeedRegistered(t *testing.T, env *testEnv, suffix, tin, number string) {
	t.Helper()
	if _, err := env.store.Exec(t.Context(),
		`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		 VALUES ($1, $2, $3, '2026-12-15', 'active', $4)`,
		"taxpayer-e6c-"+suffix, "party-e6c-"+suffix, tin, fixedInstant,
	); err != nil {
		t.Fatalf("seed e6c taxpayer: %v", err)
	}
	if _, err := env.store.Exec(t.Context(),
		`INSERT INTO identity_record
		 (reference, kind, issuer, document_kind, number, official_name, alias, birth_date,
		  locality, application, revision, lineage, party, office, state, pack_version,
		  created_at, updated_at)
		 VALUES ($1, 'individual', 'HOME', 'card', $2, 'Registered Operator', '', '', '',
		         $3, 1, $3, $4, 'A', 'active', $5, $6, $6)`,
		"identity-e6c-"+suffix, number, "taxpayer-e6c-"+suffix, "party-e6c-"+suffix,
		env.pack.Edition, fixedInstant,
	); err != nil {
		t.Fatalf("seed e6c identity: %v", err)
	}
}

func e6cQuarantineCount(t *testing.T, env *testEnv, source string) int64 {
	t.Helper()
	return scalarInt(t, env.store, `SELECT count(*) FROM quarantine_record WHERE source = $1`, source)
}

// Case 1: Given a threshold of 10,000 and unmatched rows worth 9,999,
// 12,000 and 30,000, when screened, then 2 leads appear with 30,000 first.
func TestE6cCase1ThresholdRanksUnmatchedLeadsDescending(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	rows := []RowInput{
		e6cRow(testTIN(t, env.pack, 701), e6bNumber(701), "Below Threshold", "vendor", "9999"),
		e6cRow(testTIN(t, env.pack, 702), e6bNumber(702), "Middle Operator", "vendor", "12000"),
		e6cRow(testTIN(t, env.pack, 703), e6bNumber(703), "Top Operator", "importer", "30000"),
	}
	result := e6cScreen(t, env, "batch-case-1", "10000", rows)
	if len(result.Leads) != 2 {
		t.Fatalf("leads = %d (%+v), want 2", len(result.Leads), result.Leads)
	}
	if result.Leads[0].Materiality.String() != "30000" || result.Leads[1].Materiality.String() != "12000" {
		t.Fatalf("lead materialities = %q, %q; want 30000 then 12000",
			result.Leads[0].Materiality.String(), result.Leads[1].Materiality.String())
	}
	if result.Leads[0].Identity == result.Leads[1].Identity {
		t.Fatalf("leads share identity: %+v", result.Leads)
	}
	for _, lead := range result.Leads {
		if lead.DocumentNumber == e6bNumber(701) {
			t.Fatalf("below-threshold row leaked into leads: %+v", lead)
		}
	}
	if result.Screened != 1 || result.Rows[0].Status != StatusScreened {
		t.Fatalf("screened count/status = %d/%q, want 1/screened", result.Screened, result.Rows[0].Status)
	}
}

// Case 2: Given 1 known importer and 1 invalid migrated identity, when the
// batch is replayed, then neither becomes a new lead and only 1 quarantine
// record exists.
func TestE6cCase2ReplayKnownImporterAndInvalidIdentity(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	knownTIN := testTIN(t, env.pack, 711)
	knownNumber := e6bNumber(711)
	e6cSeedRegistered(t, env, "known", knownTIN, knownNumber)
	invalidTIN := testTIN(t, env.pack, 712)
	rows := []RowInput{
		e6cRow(knownTIN, knownNumber, "Known Importer", "importer", "25000"),
		e6cInput(e6bRowMissingDocument(e6bPartialRow(invalidTIN, "Invalid Migrant")), "importer", "25000"),
	}
	var quarantineRef string
	for _, step := range []string{"first", "replay"} {
		t.Logf("%s screening", step)
		result := e6cScreen(t, env, "batch-case-2", "10000", rows)
		requireE6b(t, step+" leads/matched/quarantined",
			fmt.Sprint(len(result.Leads), result.Matched, result.Quarantined), "0 1 1")
		requireE6b(t, step+" row statuses", result.Rows[0].Status+","+result.Rows[1].Status, StatusMatched+","+StatusQuarantined)
		if quarantineRef == "" {
			quarantineRef = result.Rows[1].QuarantineReference
		}
		requireE6b(t, step+" quarantine reference", result.Rows[1].QuarantineReference, quarantineRef)
		for _, check := range []struct {
			what, query string
			want        int64
		}{
			{"quarantine records", `SELECT count(*) FROM quarantine_record WHERE source = 'batch-case-2' AND state = 'quarantined' AND NOT verified AND dormant`, 1},
			{"quarantine history", `SELECT count(*) FROM history_record WHERE action = 'migration_quarantined'`, 1},
			{"lead history", `SELECT count(*) FROM history_record WHERE action = 'operator_lead_recorded'`, 0},
			{"invalid TIN admitted", `SELECT count(*) FROM taxpayer WHERE tin = '` + invalidTIN + `'`, 0},
		} {
			requireE6b(t, step+" "+check.what, fmt.Sprint(scalarInt(t, env.store, check.query)), fmt.Sprint(check.want))
		}
	}
	requireE6b(t, "discovery audit rows", fmt.Sprint(scalarInt(t, env.store,
		`SELECT count(*) FROM audit_record WHERE target = 'migration-screening' AND request_id = 'req-e6c' AND reason = 'operator_discovery'`)), "2")
}

// TestE6cRouteRefusals covers the screen-operators refusal paths: none of
// them records a lead or quarantine record.
func TestE6cRouteRefusals(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	row := e6cRow(testTIN(t, env.pack, 781), e6bNumber(781), "Refused Operator", "vendor", "25000")
	invalid := e6cInput(e6bRowMissingDocument(e6bPartialRow(testTIN(t, env.pack, 782), "Refused Migrant")), "vendor", "25000")
	request := func(threshold string, rows ...RowInput) string {
		return mustJSON(t, OperatorScreenRequest{Batch: "batch-refused", Threshold: threshold, Rows: rows})
	}
	badWorth := row
	badWorth.Worth = strPtr("not-a-number")
	noWorth := row
	noWorth.Worth = nil
	for i, tc := range []struct {
		name, token, body string
		status            int
		refused           bool
	}{
		{"without principal", "", request("10000", row), http.StatusUnauthorized, false},
		{"by applicant", tokenOwner, request("10000", row, invalid), http.StatusForbidden, true},
		{"by auditor", tokenAuditor, request("bad", row), http.StatusForbidden, true},
		{"from unknown office", tokenMakerUnknownOffice, request("10000", row), http.StatusForbidden, true},
		{"malformed body", tokenMakerA, "{", http.StatusBadRequest, false},
		{"unknown field", tokenMakerA, `{"batch":"b","threshold":"1","rows":[],"extra":1}`, http.StatusBadRequest, false},
		{"invalid threshold", tokenMakerA, request("bad", row, invalid), http.StatusUnprocessableEntity, false},
		{"missing threshold", tokenMakerA, request("", row), http.StatusUnprocessableEntity, false},
		{"invalid worth", tokenMakerA, request("10000", invalid, badWorth), http.StatusUnprocessableEntity, false},
		{"missing worth", tokenMakerA, request("10000", noWorth), http.StatusUnprocessableEntity, false},
	} {
		requestID := fmt.Sprintf("req-e6c-refusal-%d", i)
		rec := e6bPost(t, env, pathScreenOperators, tc.token, "application/json", requestID, tc.body)
		if rec.Code != tc.status {
			t.Fatalf("%s: status = %d, want %d; body=%s", tc.name, rec.Code, tc.status, rec.Body.String())
		}
		want := map[bool]string{true: "1", false: "0"}[tc.refused]
		requireE6b(t, tc.name+" refusal audit", fmt.Sprint(scalarInt(t, env.store,
			`SELECT count(*) FROM audit_record WHERE action = 'refusal' AND request_id = $1 AND target = 'migration-screening' AND reason = 'forbidden'`,
			requestID)), want)
	}
	for _, query := range []string{
		`SELECT count(*) FROM quarantine_record`,
		`SELECT count(*) FROM history_record WHERE action <> 'refusal'`,
		`SELECT count(*) FROM party_application`,
	} {
		requireE6b(t, query, fmt.Sprint(scalarInt(t, env.store, query)), "0")
	}
}

func TestE6cThresholdBoundaryIsInclusive(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	result := e6cScreen(t, env, "batch-boundary", "10000", []RowInput{
		e6cRow(testTIN(t, env.pack, 721), e6bNumber(721), "Exact Boundary", "vendor", "10000"),
	})
	if len(result.Leads) != 1 || result.Leads[0].Materiality.String() != "10000" {
		t.Fatalf("boundary leads = %+v, want one lead with materiality 10000", result.Leads)
	}
}

func TestE6cEmptyAndAllMatchedBatchesProduceNoLeadsOrQuarantine(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	empty := e6cScreen(t, env, "batch-empty", "10000", nil)
	if empty.Total != 0 || len(empty.Leads) != 0 || empty.Quarantined != 0 {
		t.Fatalf("empty result = %+v", empty)
	}
	tin1 := testTIN(t, env.pack, 731)
	in1 := e6bNumber(731)
	tin2 := testTIN(t, env.pack, 732)
	in2 := e6bNumber(732)
	e6cSeedRegistered(t, env, "all-1", tin1, in1)
	e6cSeedRegistered(t, env, "all-2", tin2, in2)
	matched := e6cScreen(t, env, "batch-all-matched", "0", []RowInput{
		e6cRow(tin1, in1, "Known One", "vendor", "50000"),
		e6cRow(tin2, in2, "Known Two", "importer", "60000"),
	})
	if matched.Matched != 2 || len(matched.Leads) != 0 || matched.Quarantined != 0 {
		t.Fatalf("all-matched result = %+v", matched)
	}
	if got := scalarInt(t, env.store, `SELECT count(*) FROM quarantine_record`); got != 0 {
		t.Fatalf("quarantine rows after empty/all matched = %d, want 0", got)
	}
}

func TestE6cDeterministicOrderingAndTiesAcrossReplay(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	rows := []RowInput{
		e6cRow(testTIN(t, env.pack, 741), e6bNumber(741), "Tie Z", "vendor", "15000"),
		e6cRow(testTIN(t, env.pack, 742), e6bNumber(742), "Tie A", "vendor", "15000"),
		e6cRow(testTIN(t, env.pack, 743), e6bNumber(743), "Highest", "vendor", "40000"),
	}
	first := e6cScreen(t, env, "batch-ties", "10000", rows)
	second := e6cScreen(t, env, "batch-ties", "10000", rows)
	if len(first.Leads) != 3 || len(second.Leads) != 3 {
		t.Fatalf("lead counts = %d/%d, want 3/3", len(first.Leads), len(second.Leads))
	}
	for i := range first.Leads {
		if first.Leads[i] != second.Leads[i] {
			t.Fatalf("lead %d differs across replay: %+v vs %+v", i, first.Leads[i], second.Leads[i])
		}
	}
	if first.Leads[0].Materiality.String() != "40000" {
		t.Fatalf("first lead = %+v, want 40000", first.Leads[0])
	}
	if first.Leads[1].Identity >= first.Leads[2].Identity {
		t.Fatalf("ties not ordered by identity: %q vs %q", first.Leads[1].Identity, first.Leads[2].Identity)
	}
}

func TestE6cZeroThresholdSurfacesAllUnmatchedValidRows(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	result := e6cScreen(t, env, "batch-zero", "0", []RowInput{
		e6cRow(testTIN(t, env.pack, 751), e6bNumber(751), "Zero One", "vendor", "0"),
		e6cRow(testTIN(t, env.pack, 752), e6bNumber(752), "Zero Two", "importer", "1"),
	})
	if len(result.Leads) != 2 {
		t.Fatalf("zero-threshold leads = %+v, want 2", result.Leads)
	}
	if result.Leads[0].Materiality.String() != "1" || result.Leads[1].Materiality.String() != "0" {
		t.Fatalf("zero-threshold order = %q,%q",
			result.Leads[0].Materiality.String(), result.Leads[1].Materiality.String())
	}
}

func TestE6cRepeatedIdentityYieldsOneLeadAndReplayIsIdempotent(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	tin := testTIN(t, env.pack, 761)
	number := e6bNumber(761)
	rows := []RowInput{
		e6cRow(tin, number, "Repeated Operator", "vendor", "12000"),
		e6cRow(testTIN(t, env.pack, 762), number, "Repeated Operator", "importer", "18000"),
	}
	first := e6cScreen(t, env, "batch-repeat-identity", "10000", rows)
	second := e6cScreen(t, env, "batch-repeat-identity", "10000", rows)
	if len(first.Leads) != 1 || len(second.Leads) != 1 {
		t.Fatalf("repeated identity leads = %d/%d, want 1/1", len(first.Leads), len(second.Leads))
	}
	if first.Leads[0].Materiality.String() != "18000" || first.Leads[0] != second.Leads[0] {
		t.Fatalf("repeated identity lead = %+v / %+v", first.Leads[0], second.Leads[0])
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'operator_lead_recorded'`,
		first.Leads[0].Reference); got != 1 {
		t.Fatalf("lead history rows = %d, want 1", got)
	}
}

func TestE6cMinorThresholdAndAuthorizationAndErrors(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	tin := testTIN(t, env.pack, 771)
	rows := []RowInput{e6cRow(tin, e6bNumber(771), "Minor Threshold", "vendor", "12000.50")}
	result, err := env.svc.ScreenOperatorsMinor(t.Context(), e6bActor(tokenService), "req-minor",
		"batch-minor", 1200050, rows)
	if err != nil {
		t.Fatalf("ScreenOperatorsMinor error: %v", err)
	}
	if len(result.Leads) != 1 || result.Threshold != "12000.50" {
		t.Fatalf("minor threshold result = %+v", result)
	}

	if _, err := env.svc.ScreenOperators(t.Context(), auth.Principal{}, "req", "batch", "10000", rows); err == nil {
		t.Fatal("ScreenOperators unauthorized = nil, want error")
	}
	if _, err := env.svc.ScreenOperators(t.Context(), e6bActor(tokenMakerA), "req", "batch", "bad", rows); err == nil {
		t.Fatal("ScreenOperators invalid threshold = nil, want error")
	}
	badWorth := rows
	badWorth[0].Worth = strPtr("not-a-number")
	if _, err := env.svc.ScreenOperators(t.Context(), e6bActor(tokenMakerA), "req", "batch", "10000", badWorth); err == nil {
		t.Fatal("ScreenOperators invalid worth = nil, want error")
	}
	missingWorth := []RowInput{validInput(tin, e6bNumber(772), "No Worth")}
	if _, err := env.svc.ScreenOperators(t.Context(), e6bActor(tokenMakerA), "req", "batch", "10000", missingWorth); err == nil {
		t.Fatal("ScreenOperators missing worth = nil, want error")
	}
	if _, err := env.svc.ScreenOperators(t.Context(), e6bActor(tokenMakerA), "req", "batch", "", rows); err == nil {
		t.Fatal("ScreenOperators empty threshold = nil, want error")
	}
}

func TestE6cInvalidIdentityVariantsQuarantineAndClosedStore(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	rows := []RowInput{
		e6cInput(RowInput{TIN: strPtr("BADTIN"), Kind: strPtr("individual"), Issuer: strPtr("HOME"),
			DocumentKind: strPtr("card"), DocumentNumber: strPtr(e6bNumber(781)),
			OfficialName: strPtr("Bad TIN")}, "vendor", "11000"),
		e6cRow(testTIN(t, env.pack, 782), "00000001!", "Bad Number", "vendor", "11000"),
		e6cInput(RowInput{TIN: strPtr(testTIN(t, env.pack, 783)), Kind: strPtr("individual"),
			Issuer: strPtr("HOME"), DocumentKind: strPtr("company_number"),
			DocumentNumber: strPtr("00000078"), OfficialName: strPtr("Unsupported Identity")}, "vendor", "11000"),
	}
	result := e6cScreen(t, env, "batch-invalid", "10000", rows)
	if result.Quarantined != 3 || len(result.Leads) != 0 {
		t.Fatalf("invalid rows result = quarantined %d leads %d", result.Quarantined, len(result.Leads))
	}
	for _, row := range result.Rows {
		if row.Status != StatusQuarantined || row.QuarantineReference == "" || row.DraftReference == "" {
			t.Fatalf("invalid row outcome = %+v", row)
		}
	}
	if got := e6cQuarantineCount(t, env, "batch-invalid"); got != 3 {
		t.Fatalf("invalid quarantine count = %d, want 3", got)
	}
	env.store.Close()
	if _, err := env.svc.ScreenOperators(t.Context(), e6bActor(tokenMakerA), "req", "batch", "10000", rows); err == nil {
		t.Fatal("ScreenOperators on closed store = nil, want error")
	}
}

func TestE6cResultTimeAndZeroValueHelpers(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	result := e6cScreen(t, env, "batch-time", "10000", []RowInput{
		e6cRow(testTIN(t, env.pack, 791), e6bNumber(791), "Timed", "vendor", "10000"),
	})
	if !result.CheckedAt.Equal(fixedInstant) || result.Batch != "batch-time" || result.Total != 1 {
		t.Fatalf("result metadata = %+v", result)
	}
	if got := env.svc.formatMinor(0); got != "0.00" {
		t.Fatalf("formatMinor(0) = %q, want 0.00", got)
	}
	if got := decimalPointer("0.0010000000"); got != nil {
		t.Fatalf("decimalPointer excess precision = %v, want nil", got)
	}
	if got := decimalPointer("12.50"); got == nil || got.String() != "12.50" {
		t.Fatalf("decimalPointer(12.50) = %v", got)
	}
	if leadReference("b", "i") == leadReference("b", "j") {
		t.Fatal("lead references collide for distinct identities")
	}
	if quarantineReference("b", batchRow{Row: 1}) != quarantineReference("b", batchRow{Row: 2}) {
		t.Fatal("quarantine reference should derive from row identity, not row number")
	}
	first := operatorCandidate{materialty: 100, row: batchRow{Row: 2}}
	second := operatorCandidate{materialty: 100, row: batchRow{Row: 1}}
	higher := operatorCandidate{materialty: 200, row: batchRow{Row: 3}}
	if !candidateWins(second, first) || candidateWins(first, second) || !candidateWins(higher, second) {
		t.Fatal("candidate ranking/tie-break failed")
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM history_record WHERE action = 'protected_read' AND purpose = 'operator_discovery'`,
	); got != 1 {
		t.Fatalf("discovery read audit rows = %d, want 1", got)
	}
}
