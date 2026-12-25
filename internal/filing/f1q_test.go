package filing_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func f1qAuditorA() auth.Principal {
	return auth.Principal{
		ID: "principal-auditor-a", Roles: []auth.Role{auth.RoleAuditor},
		Office: "A", Offices: []auth.Office{"A"}, Segments: []string{"small"},
	}
}

func f1qChangedRatePack(t *testing.T, base *countrypack.Pack, edition, rate string) *countrypack.Pack {
	t.Helper()
	next := *base
	next.Edition = edition
	next.Filing.Definitions = f1qChangedDefinitions(base.Filing.Definitions, rate)
	if next.Checksum() == base.Checksum() && edition == base.Edition {
		t.Fatal("changed rate pack has the same checksum as the original")
	}
	return &next
}

func f1qChangedDefinitions(defs []countrypack.ReturnDefinition,
	rate string,
) []countrypack.ReturnDefinition {
	out := make([]countrypack.ReturnDefinition, len(defs))
	for i, def := range defs {
		out[i] = f1qChangedVATDefinition(def, rate)
	}
	return out
}

func f1qChangedVATDefinition(def countrypack.ReturnDefinition, rate string) countrypack.ReturnDefinition {
	if def.ReturnType != "vat_monthly" {
		return def
	}
	def.RateTables = f1qChangedRateTables(def.RateTables, rate)
	return def
}

func f1qChangedRateTables(tables map[string]countrypack.RateTable,
	rate string,
) map[string]countrypack.RateTable {
	out := make(map[string]countrypack.RateTable, len(tables))
	for name, table := range tables {
		rows := append([]countrypack.RateRow(nil), table.Rows...)
		if name == "standard" {
			f1qSetRate(rows, rate)
		}
		out[name] = countrypack.RateTable{Rows: rows}
	}
	return out
}

func f1qSetRate(rows []countrypack.RateRow, rate string) {
	for j := range rows {
		rows[j].Rate = rate
	}
}

func f1qPrepareAssessed(t *testing.T) (*store.Store, *countrypack.Pack, http.Handler, string) {
	t.Helper()
	st := openFilingTestStore(t)
	pack := f1iPack(t)
	handler := filing.NewReturnHandler(st, pack, f1iClock(), f1oTestOptions()...)
	f1iSeedRegistration(t, st, "typereg-1")
	f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
	opened := f1lPrepareCleanDraft(t, handler)
	f1lDecodeVersion(t, f1lSubmit(t, handler, f1eOwner1(), opened.Reference,
		`{}`, "f1q-submit"), http.StatusCreated)
	return st, pack, handler, opened.Reference
}

func TestF1qReplayUsesPinnedEditionAfterPackChangesAndShowsPins(t *testing.T) {
	t.Parallel()
	st, pack, handler, ref := f1qPrepareAssessed(t)
	stored := f1pDecodeAssessment(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1pAssessmentPath(ref, 1), "", ""))
	if stored.AssessedTaxDue != "15000.00" || stored.PackEdition != "EXAMPLE-1" ||
		stored.PackChecksum != pack.Checksum() || len(stored.RuleRows) != 1 ||
		stored.RuleRows[0].Rate != "10" {
		t.Fatalf("stored assessment = %+v", stored)
	}
	before := f1pSnapshot(t, st)

	current := f1qChangedRatePack(t, pack, "EXAMPLE-2", "12")
	if current.Checksum() == pack.Checksum() {
		t.Fatal("current pack checksum did not change")
	}
	nextHandler := filing.NewReturnHandler(st, current, f1iClock(), f1oTestOptions()...)
	for _, tc := range []struct {
		name  string
		actor auth.Principal
	}{
		{"taxpayer", f1eOwner1()},
		{"officer", f1eCheckerA()},
		{"auditor", f1qAuditorA()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			replayed := f1pDecodeAssessment(t, f1lRequest(t, nextHandler, tc.actor,
				http.MethodGet, f1pAssessmentPath(ref, 1), "", ""))
			if !reflect.DeepEqual(replayed, stored) {
				t.Fatalf("replayed assessment = %+v, want stored %+v", replayed, stored)
			}
		})
	}
	if after := f1pSnapshot(t, st); after != before {
		t.Fatalf("replay changed stored state: before=%s after=%s", before, after)
	}
}

func f1qSeedPinnedAssessment(t *testing.T, st *store.Store, handler http.Handler,
	packChecksum, packEdition string, assessedMinor int64,
) string {
	t.Helper()
	ref := f1pSeedSubmittedVersion(t, st, handler, "ob-1")
	ruleRows := `[{"table":"standard","kind":"rate","target":"box_02_output_vat",` +
		`"from":"2026-01-01","rate":"10"}]`
	computed := `{"box_02_output_vat":2500000,"box_05_net_tax_due":1500000}`
	if _, err := st.Exec(t.Context(),
		`INSERT INTO assessment
		 ("return", version_no, outcome, definition_code, definition_version,
		  pack_edition, pack_checksum, engine_version, rule_rows, inputs_digest,
		  computed, declared_tax_due, assessed_tax_due, currency, due_date, filed_on)
		 VALUES ($1, 1, 'passed', 'vat_monthly', 1, $2, $3, 1, $4::jsonb, $5,
		         $6::jsonb, 1500000, $7, 'example', '2027-02-20', '2027-01-05')`,
		ref, packEdition, packChecksum, ruleRows, f1pExpectedInputsDigest(t),
		computed, assessedMinor); err != nil {
		t.Fatalf("seed stored assessment: %v", err)
	}
	return ref
}

func TestF1qReplayUnavailableLeavesStateUnchangedAndReturnsNoFigure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		archive    func(t *testing.T, st *store.Store, pack, other *countrypack.Pack)
		pinnedEdit string
		assessed   int64
		pointer    string
	}{
		{
			name:       "missing archived edition",
			archive:    func(*testing.T, *store.Store, *countrypack.Pack, *countrypack.Pack) {},
			pinnedEdit: "EXAMPLE-1",
			assessed:   1500000,
			pointer:    "/pack_edition",
		},
		{
			name: "archived edition differs from pin",
			archive: func(t *testing.T, st *store.Store, pack, other *countrypack.Pack) {
				t.Helper()
				f1qInsertArchive(t, st, pack.Checksum(), other)
			},
			pinnedEdit: "EXAMPLE-1",
			assessed:   1500000,
			pointer:    "/pack_edition",
		},
		{
			name: "checksum does not match archive content",
			archive: func(t *testing.T, st *store.Store, pack, _ *countrypack.Pack) {
				t.Helper()
				sameEdition := f1qChangedRatePack(t, pack, pack.Edition, "12")
				f1qInsertArchive(t, st, pack.Checksum(), sameEdition)
			},
			pinnedEdit: "EXAMPLE-1",
			assessed:   1500000,
			pointer:    "/pack_checksum",
		},
		{
			name: "malformed archive content",
			archive: func(t *testing.T, st *store.Store, pack, _ *countrypack.Pack) {
				t.Helper()
				if _, err := st.Exec(t.Context(),
					`INSERT INTO core.pack_archive (checksum, edition) VALUES ($1, $2::bytea)`,
					pack.Checksum(), []byte("{")); err != nil {
					t.Fatalf("insert malformed archive: %v", err)
				}
			},
			pinnedEdit: "EXAMPLE-1",
			assessed:   1500000,
			pointer:    "/pack_checksum",
		},
		{
			name: "archive has trailing content",
			archive: func(t *testing.T, st *store.Store, pack, _ *countrypack.Pack) {
				t.Helper()
				data, err := json.Marshal(pack)
				if err != nil {
					t.Fatalf("marshal pack: %v", err)
				}
				if _, err := st.Exec(t.Context(),
					`INSERT INTO core.pack_archive (checksum, edition) VALUES ($1, $2::bytea)`,
					pack.Checksum(), append(data, []byte("{}")...)); err != nil {
					t.Fatalf("insert trailing archive: %v", err)
				}
			},
			pinnedEdit: "EXAMPLE-1",
			assessed:   1500000,
			pointer:    "/pack_checksum",
		},
		{
			name: "recomputed result differs from stored result",
			archive: func(t *testing.T, st *store.Store, pack, _ *countrypack.Pack) {
				t.Helper()
				f1qInsertArchive(t, st, pack.Checksum(), pack)
			},
			pinnedEdit: "EXAMPLE-1",
			assessed:   999999,
			pointer:    "/assessment",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := openFilingTestStore(t)
			pack := f1iPack(t)
			handler := filing.NewReturnHandler(st, pack, f1iClock(), f1oTestOptions()...)
			f1iSeedRegistration(t, st, "typereg-1")
			f1iSeedObligation(t, st, "typereg-1", "ob-1", "2026-12-01", "2027-01-01", "open")
			other := f1qChangedRatePack(t, pack, "EXAMPLE-2", "12")
			tc.archive(t, st, pack, other)
			checksum := pack.Checksum()
			ref := f1qSeedPinnedAssessment(t, st, handler, checksum, tc.pinnedEdit, tc.assessed)
			before := f1pSnapshot(t, st)

			rec := f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
				f1pAssessmentPath(ref, 1), "", "")
			f1iAssertProblem(t, rec, http.StatusConflict, tc.pointer, "replay_unavailable")
			body := rec.Body.String()
			if strings.Contains(body, "assessed_tax_due") || strings.Contains(body, "15000.00") ||
				strings.Contains(body, "9999.99") {
				t.Fatalf("replay refusal returned a figure: %s", body)
			}
			if after := f1pSnapshot(t, st); after != before {
				t.Fatalf("replay refusal changed stored state: before=%s after=%s", before, after)
			}
		})
	}
}

func f1qInsertArchive(t *testing.T, st *store.Store, checksum string, pack *countrypack.Pack) {
	t.Helper()
	data, err := json.Marshal(pack)
	if err != nil {
		t.Fatalf("marshal archive pack: %v", err)
	}
	if _, err := st.Exec(t.Context(),
		`INSERT INTO core.pack_archive (checksum, edition) VALUES ($1, $2::bytea)`,
		checksum, data); err != nil {
		t.Fatalf("insert archive pack: %v", err)
	}
}
