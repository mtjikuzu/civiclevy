package migration

import (
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/duplicate"
)

func e6dCompanyRow(number, name, source, worth string) RowInput {
	return RowInput{
		Kind:           strPtr(kindOrganisation),
		Issuer:         strPtr("HOME"),
		DocumentKind:   strPtr(duplicate.CompanyDocumentKind),
		DocumentNumber: strPtr(number),
		OfficialName:   strPtr(name),
		Source:         strPtr(source),
		Worth:          strPtr(worth),
	}
}

func e6dCompanyRowWithTIN(tin, number, name, source, worth string) RowInput {
	row := e6dCompanyRow(number, name, source, worth)
	row.TIN = strPtr(tin)
	return row
}

func e6dSeedRegisteredCompany(t *testing.T, env *testEnv, suffix, tin, number, name string) {
	t.Helper()
	if _, err := env.store.Exec(t.Context(),
		`INSERT INTO taxpayer (reference, party, tin, registered_on, status, created_at)
		 VALUES ($1, $2, $3, '2026-12-15', 'active', $4)`,
		"taxpayer-e6d-"+suffix, "party-e6d-"+suffix, tin, fixedInstant,
	); err != nil {
		t.Fatalf("seed e6d taxpayer: %v", err)
	}
	if _, err := env.store.Exec(t.Context(),
		`INSERT INTO identity_record
		 (reference, kind, issuer, document_kind, number, official_name, alias, birth_date,
		  locality, application, revision, lineage, party, office, state, pack_version,
		  created_at, updated_at)
		 VALUES ($1, 'organisation', 'HOME', 'company_number', $2, $3, '', '', '',
		         $4, 1, $4, $5, 'A', 'active', $6, $7, $7)`,
		"identity-e6d-"+suffix, number, name, "taxpayer-e6d-"+suffix, "party-e6d-"+suffix,
		env.pack.Edition, fixedInstant,
	); err != nil {
		t.Fatalf("seed e6d company identity: %v", err)
	}
}

func e6dLeadHistoryCount(t *testing.T, env *testEnv, reference string) int64 {
	t.Helper()
	return scalarInt(t, env.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'operator_lead_recorded'`,
		reference)
}

// Case 1: Given 1 known company and 1 unmatched platform operator above
// materiality, when linked, then only the operator becomes a lead.
func TestE6dCase1KnownCompanyAndUnmatchedPlatformOperator(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	knownTIN := testTIN(t, env.pack, 801)
	knownNumber := "00008001"
	e6dSeedRegisteredCompany(t, env, "known", knownTIN, knownNumber, "Known Company Ltd")
	operatorTIN := testTIN(t, env.pack, 802)
	rows := []RowInput{
		e6dCompanyRowWithTIN(knownTIN, knownNumber, "Known Company Ltd", "company", "50000"),
		e6cRow(operatorTIN, e6bNumber(802), "Platform Operator", "digital_platform", "25000"),
	}
	result := e6cScreen(t, env, "file-registrar", "10000", rows)
	if result.Matched != 1 || result.Quarantined != 0 || len(result.Leads) != 1 {
		t.Fatalf("screen result = matched %d quarantined %d leads %d; want 1/0/1",
			result.Matched, result.Quarantined, len(result.Leads))
	}
	lead := result.Leads[0]
	if lead.DocumentNumber != e6bNumber(802) || lead.OfficialName != "Platform Operator" ||
		lead.Source != "digital_platform" || lead.Materiality.String() != "25000" {
		t.Fatalf("lead = %+v, want the unmatched platform operator", lead)
	}
	if result.Rows[0].Status != StatusMatched || result.Rows[1].Status != StatusLead {
		t.Fatalf("row statuses = %+v, want known company matched and operator lead", result.Rows)
	}
	if got := e6dLeadHistoryCount(t, env, lead.Reference); got != 1 {
		t.Fatalf("lead history rows = %d, want 1", got)
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM history_record WHERE target = $1 AND action = 'operator_lead_recorded' AND next_state = 'lead'`,
		lead.Reference); got != 1 {
		t.Fatalf("persisted lead state = %d, want 1", got)
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM history_record WHERE action = 'operator_lead_recorded'`); got != 1 {
		t.Fatalf("total lead history rows = %d, want 1", got)
	}
}

// Case 2: Given 1 operator repeated in mobile money, payment, land and vehicle
// files, when replayed, then the same identity yields 1 prioritised lead.
func TestE6dCase2RepeatedOperatorAcrossSourcesYieldsOnePrioritisedLead(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	tin := testTIN(t, env.pack, 811)
	number := e6bNumber(811)
	files := []e6dFile{
		{"file-mobile-money", "mobile_money", "12000"},
		{"file-payment-gateway", "payment_gateway", "18000"},
		{"file-land", "land", "30000"},
		{"file-vehicle", "vehicle", "25000"},
	}
	var firstReference string
	for _, file := range files {
		firstReference = assertE6dRepeatedFileLead(t, env, file, tin, number, firstReference)
	}
	if got := e6dLeadHistoryCount(t, env, firstReference); got != 1 {
		t.Fatalf("lead history rows across files and replays = %d, want 1", got)
	}
	if got := scalarInt(t, env.store,
		`SELECT count(*) FROM history_record WHERE action = 'operator_lead_recorded'`); got != 1 {
		t.Fatalf("total lead history rows = %d, want 1", got)
	}

	combined := []RowInput{
		e6cRow(tin, number, "Repeated Operator", "mobile_money", "12000"),
		e6cRow(tin, number, "Repeated Operator", "payment_gateway", "18000"),
		e6cRow(tin, number, "Repeated Operator", "land", "30000"),
		e6cRow(tin, number, "Repeated Operator", "vehicle", "25000"),
		e6cRow(testTIN(t, env.pack, 812), e6bNumber(812), "Lower Operator", "vehicle", "15000"),
	}
	result := e6cScreen(t, env, "file-combined", "10000", combined)
	if len(result.Leads) != 2 {
		t.Fatalf("combined leads = %d (%+v), want 2 distinct identities", len(result.Leads), result.Leads)
	}
	if result.Leads[0].Identity != result.Leads[1].Identity && result.Leads[0].DocumentNumber != number ||
		result.Leads[0].Materiality.String() != "30000" || result.Leads[0].Source != "land" {
		t.Fatalf("first combined lead = %+v, want repeated operator at 30000 from land", result.Leads[0])
	}
	if result.Leads[1].Materiality.String() != "15000" {
		t.Fatalf("second combined lead = %+v, want 15000", result.Leads[1])
	}
	if result.Leads[0].Reference != firstReference {
		t.Fatalf("combined lead reference = %q, want shared %q", result.Leads[0].Reference, firstReference)
	}
	if got := e6dLeadHistoryCount(t, env, firstReference); got != 1 {
		t.Fatalf("replayed lead history rows = %d, want 1", got)
	}
	if got := e6dLeadHistoryCount(t, env, result.Leads[1].Reference); got != 1 {
		t.Fatalf("lower operator lead history rows = %d, want 1", got)
	}
}

type e6dFile struct {
	batch, source, worth string
}

func assertE6dRepeatedFileLead(t *testing.T, env *testEnv, file e6dFile, tin, number, firstReference string) string {
	t.Helper()
	row := e6cRow(tin, number, "Repeated Operator", file.source, file.worth)
	result := e6cScreen(t, env, file.batch, "10000", []RowInput{row})
	if len(result.Leads) != 1 {
		t.Fatalf("%s leads = %+v, want 1", file.batch, result.Leads)
	}
	if firstReference == "" {
		firstReference = result.Leads[0].Reference
	} else if result.Leads[0].Reference != firstReference {
		t.Fatalf("%s lead reference = %q, want shared %q", file.batch, result.Leads[0].Reference, firstReference)
	}
	if result.Leads[0].Source != file.source {
		t.Fatalf("%s lead source = %q, want %q", file.batch, result.Leads[0].Source, file.source)
	}
	return firstReference
}

func TestE6dDefaultSourceComesFromPack(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t)
	if got := env.svc.defaultOperatorSource(); got != "vendor" {
		t.Fatalf("pack default source = %q, want vendor", got)
	}
	custom := &Service{pack: &countrypack.Pack{Discovery: countrypack.Discovery{DefaultSource: "land"}}}
	if got := custom.defaultOperatorSource(); got != "land" {
		t.Fatalf("custom default source = %q, want land", got)
	}
	fallback := &Service{}
	if got := fallback.defaultOperatorSource(); got != defaultOperatorSource {
		t.Fatalf("nil-pack default source = %q, want %q", got, defaultOperatorSource)
	}
	empty := &Service{pack: &countrypack.Pack{}}
	if got := empty.defaultOperatorSource(); got != defaultOperatorSource {
		t.Fatalf("empty-pack default source = %q, want %q", got, defaultOperatorSource)
	}
}
