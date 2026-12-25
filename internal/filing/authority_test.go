package filing_test

import (
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestF3mRequireFactAuthorityRefusesEachKindLeftOnInstruction(t *testing.T) {
	t.Parallel()
	st := openFilingTestStore(t)
	if err := filing.RequireFactAuthority(t.Context(), st); err != nil {
		t.Fatalf("RequireFactAuthority with all facts = %v, want nil", err)
	}
	for _, kind := range filing.InstructionKinds {
		if _, err := st.Exec(t.Context(),
			`UPDATE derivation_authority SET authority = $1 WHERE instruction_kind = $2`,
			filing.AuthorityInstruction, kind); err != nil {
			t.Fatalf("set %s authority to instruction: %v", kind, err)
		}
		err := filing.RequireFactAuthority(t.Context(), st)
		if err == nil || !strings.Contains(err.Error(), kind) ||
			!strings.Contains(err.Error(), filing.AuthorityInstruction) {
			t.Fatalf("RequireFactAuthority with %s on instruction = %v, want refusal naming the kind", kind, err)
		}
		assertAuthoritiesExceptAreFact(t, st, kind)
		if _, err := st.Exec(t.Context(),
			`UPDATE derivation_authority SET authority = $1 WHERE instruction_kind = $2`,
			filing.AuthorityFact, kind); err != nil {
			t.Fatalf("restore %s authority to fact: %v", kind, err)
		}
	}
}

func assertAuthoritiesExceptAreFact(t *testing.T, st *store.Store, exempt string) {
	t.Helper()
	var others int
	if err := st.QueryRow(t.Context(),
		`SELECT count(*) FROM derivation_authority
		 WHERE authority <> $1 AND instruction_kind <> $2`,
		filing.AuthorityFact, exempt).Scan(&others); err != nil {
		t.Fatalf("count non-fact authorities: %v", err)
	}
	if others != 0 {
		t.Fatalf("other kinds moved off fact while %s was on instruction: %d", exempt, others)
	}
}

func TestF3mRequireFactAuthorityRefusesMissingStoreAndNamesAllOffendingKinds(t *testing.T) {
	t.Parallel()
	if err := filing.RequireFactAuthority(t.Context(), nil); err == nil ||
		!strings.Contains(err.Error(), "store unavailable") {
		t.Fatalf("RequireFactAuthority(nil) = %v, want store unavailable", err)
	}
	st := openFilingTestStore(t)
	if _, err := st.Exec(t.Context(),
		`UPDATE derivation_authority SET authority = $1 WHERE instruction_kind IN ('pause', 'stub')`,
		filing.AuthorityInstruction); err != nil {
		t.Fatalf("set two kinds to instruction: %v", err)
	}
	err := filing.RequireFactAuthority(t.Context(), st)
	if err == nil || !strings.Contains(err.Error(), "pause") || !strings.Contains(err.Error(), "stub") {
		t.Fatalf("RequireFactAuthority with two kinds on instruction = %v, want both named", err)
	}
	closed := openFilingTestStore(t)
	closed.Close()
	if err := filing.RequireFactAuthority(t.Context(), closed); err == nil ||
		!strings.Contains(err.Error(), "read filing derivation authority") {
		t.Fatalf("RequireFactAuthority on closed store = %v, want read error", err)
	}
}

func TestF3mFactAuthorityInstructionDisagreementIsFindingNotChange(t *testing.T) {
	t.Parallel()
	pack := f1dReferencePack(t)
	reader := &fakeSnapshotReader{responses: map[string]snapshotResponse{
		"typereg-1": {snapshot: monthlySnapshot("typereg-1")},
	}}
	st, receiver := newF1dReceiver(t, reader, pack)
	if err := receiver.Receive(t.Context(), filing.Destination,
		viewStartEvent(t, "evt-f3m-start", "typereg-1")); err != nil {
		t.Fatalf("receive start fact: %v", err)
	}
	before := authorityObligationsSnapshot(t, st, "typereg-1")
	event := instructionEvent("evt-f3m-truncate", filing.EventTypeTruncate, map[string]any{
		"schema_id": "FinalPeriod", "schema_version": 1, "reference": "evt-f3m-truncate",
		"case_reference": "case-1", "taxpayer": "taxpayer-1",
		"effective_date": "2027-01-15", "due_interval_days": 30,
		"instruction": "truncate", "created_at": "2027-01-15T12:00:00Z",
		"targets": []any{map[string]any{
			"registration": "typereg-1", "tax_type": "vat", "frequency": "monthly",
			"obligation": "vat-2027-01", "final_period_start": "2027-01-01",
			"original_period_end": "2027-01-31", "final_period_end": "2027-01-14",
			"due_date": "2027-02-14", "cancelled_from": "2027-02-01", "missing_returns": nil,
		}},
	})
	instructionReceiver := filing.NewInstructionReceiver(st, clock.NewFixedClock(inboxInstant), pack)
	if err := instructionReceiver.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive differing truncate instruction: %v", err)
	}
	if after := authorityObligationsSnapshot(t, st, "typereg-1"); after != before {
		t.Fatalf("fact authority changed obligations on a disagreeing instruction:\nbefore=%s\nafter=%s",
			before, after)
	}
	comparisons := readStoredComparisons(t, st)
	var found bool
	for _, comparison := range comparisons {
		if comparison.reference == "evt-f3m-truncate" {
			found = true
			if comparison.kind != filing.InstructionTruncate || comparison.result != filing.ComparisonDiffer {
				t.Fatalf("truncate comparison = %+v, want truncate differ", comparison)
			}
		}
	}
	if !found {
		t.Fatalf("comparisons = %+v, want the disagreeing truncate row", comparisons)
	}
	checker := auth.Principal{ID: "principal-checker-a", Roles: []auth.Role{auth.RoleChecker},
		Office: "A", Offices: []auth.Office{"A"}}
	list := comparisonList(t, filing.NewComparisonHandler(st),
		filing.DerivationComparisonsPath+"?result=differ", checker)
	if len(list) != 1 || list[0].Reference != "evt-f3m-truncate" {
		t.Fatalf("officer disagreement list = %+v, want one truncate finding", list)
	}
}

func authorityObligationsSnapshot(t *testing.T, st *store.Store, registration string) string {
	t.Helper()
	var snapshot string
	if err := st.QueryRow(t.Context(),
		`SELECT count(*)::text || ':' || COALESCE(string_agg(
		        reference || '=' || period_start || '/' || period_end || '/' || state,
		        ',' ORDER BY period_start), '')
		 FROM obligation WHERE registration_reference = $1`, registration).Scan(&snapshot); err != nil {
		t.Fatalf("snapshot obligations for %s: %v", registration, err)
	}
	return snapshot
}
