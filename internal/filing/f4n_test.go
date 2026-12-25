package filing_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/filing"
	"github.com/mtjikuzu/civiclevy/internal/filing/formula"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f4nRegistration = f1sRegistration
	f4nObligation   = "ob-income-2026"
	f4nPeriodStart  = "2026-01-01"
	f4nPeriodEnd    = "2027-01-01"
	f4nDueDate      = "2027-06-30"
	f4nFiledOn      = "2027-01-05"
	f4nTaxable      = "200000.00"
	f4nTaxDue       = "33000.00"
	f4nTaxType      = "income_tax"
	f4nReturnType   = "income_annual"
	f4nCurrency     = "example"
	f4nTaxableField = "box_01_taxable_income"
	f4nTaxDueField  = "box_02_tax_due"
)

type f4nFiled struct {
	handler   http.Handler
	store     *store.Store
	returnRef string
}

func f4nReferenceBands() []countrypack.BracketBand {
	return []countrypack.BracketBand{
		{UpTo: "50000.00", Rate: "0"},
		{UpTo: "150000.00", Rate: "18"},
		{Rate: "30"},
	}
}

func f4nChangedBands() []countrypack.BracketBand {
	return []countrypack.BracketBand{
		{UpTo: "50000.00", Rate: "10"},
		{UpTo: "150000.00", Rate: "25"},
		{Rate: "40"},
	}
}

func f4nMutatePack(t *testing.T, base *countrypack.Pack, edition string,
	mutate func(*countrypack.ReturnDefinition),
) *countrypack.Pack {
	t.Helper()
	next := *base
	next.Edition = edition
	defs := append([]countrypack.ReturnDefinition(nil), base.Filing.Definitions...)
	for i := range defs {
		if defs[i].ReturnType == f4nReturnType {
			mutate(&defs[i])
		}
	}
	next.Filing.Definitions = defs
	if next.Checksum() == base.Checksum() {
		t.Fatal("changed income form left the pack checksum unchanged")
	}
	return &next
}

func f4nEditBracketRows(def *countrypack.ReturnDefinition,
	edit func([]countrypack.BracketRow) []countrypack.BracketRow,
) {
	tables := make(map[string]countrypack.BracketTable, len(def.BracketTables))
	for name, table := range def.BracketTables {
		rows := append([]countrypack.BracketRow(nil), table.Rows...)
		tables[name] = countrypack.BracketTable{Rows: edit(rows)}
	}
	def.BracketTables = tables
}

func f4nPack(t *testing.T, base *countrypack.Pack, edition string,
	bands []countrypack.BracketBand,
) *countrypack.Pack {
	t.Helper()
	return f4nMutatePack(t, base, edition, func(def *countrypack.ReturnDefinition) {
		f4nEditBracketRows(def, func(rows []countrypack.BracketRow) []countrypack.BracketRow {
			for j := range rows {
				rows[j].Bands = append([]countrypack.BracketBand(nil), bands...)
			}
			return rows
		})
	})
}

func f4nPackWithSecondBracketRow(t *testing.T, base *countrypack.Pack) *countrypack.Pack {
	t.Helper()
	return f4nMutatePack(t, base, "EXAMPLE-2", func(def *countrypack.ReturnDefinition) {
		f4nEditBracketRows(def, func(rows []countrypack.BracketRow) []countrypack.BracketRow {
			return append(rows, countrypack.BracketRow{
				From: f4nPeriodEnd, Bands: f4nChangedBands(),
			})
		})
	})
}

func f4nSeed(t *testing.T, st *store.Store) {
	t.Helper()
	insertFilingView(t, st, f4nRegistration, "000000001", "principal-owner", "A",
		f4nTaxType)
	if _, err := st.Exec(t.Context(), `UPDATE registration_view
		SET frequency = 'annual', fiscal_year_end = '12-31'
		WHERE registration_reference = $1`, f4nRegistration); err != nil {
		t.Fatalf("set annual registration view: %v", err)
	}
	insertFilingObligation(t, st, f1eObligation{
		ref: f4nObligation, registration: f4nRegistration, returnType: f4nReturnType,
		periodStart: f4nPeriodStart, periodEnd: f4nPeriodEnd, opensOn: f4nPeriodEnd,
		statutory: f4nDueDate, effective: f4nDueDate, state: "open",
	})
}

func f4nDraftBody(t *testing.T, revision int, taxable, taxDue string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"revision": revision,
		"fields": map[string]string{
			f4nTaxableField: taxable,
			f4nTaxDueField:  taxDue,
		},
	})
	if err != nil {
		t.Fatalf("encode income draft body: %v", err)
	}
	return string(body)
}

func f4nSaveDraft(t *testing.T, handler http.Handler, ref string, revision int,
	taxable, taxDue string,
) {
	t.Helper()
	f1iDecodeReturn(t, f1iRequest(t, handler, f1eOwner1(), http.MethodPut,
		f1iDraftPath(ref), f4nDraftBody(t, revision, taxable, taxDue)), http.StatusOK)
}

func f4nPrepare(t *testing.T, pack *countrypack.Pack) f4nFiled {
	t.Helper()
	st := openFilingTestStore(t)
	handler := filing.NewReturnHandler(st, pack, f1iClock(), f1oTestOptions()...)
	f4nSeed(t, st)
	opened := f1iOpenReturn(t, handler, f4nObligation)
	return f4nFiled{handler: handler, store: st, returnRef: opened.Reference}
}

func f4nValidateClean(t *testing.T, handler http.Handler, ref string) {
	t.Helper()
	validation := f1jDecodeValidation(t, f1iRequest(t, handler, f1eOwner1(),
		http.MethodPost, f1jValidationPath(ref), "{}"))
	if len(validation.Issues) != 0 || len(validation.Warnings) != 0 ||
		len(validation.Computed) != 1 ||
		validation.Computed[f4nTaxDueField] != f4nTaxDue {
		t.Fatalf("income validation = %+v, want clean with tax due %s",
			validation, f4nTaxDue)
	}
}

func f4nFileIncome(t *testing.T, pack *countrypack.Pack) f4nFiled {
	t.Helper()
	filed := f4nPrepare(t, pack)
	f4nSaveDraft(t, filed.handler, filed.returnRef, 1, f4nTaxable, f4nTaxDue)
	f4nValidateClean(t, filed.handler, filed.returnRef)
	submitted := f1lDecodeVersion(t, f1lSubmit(t, filed.handler, f1eOwner1(),
		filed.returnRef, `{}`, "f4n-income"), http.StatusCreated)
	if submitted.DefinitionCode != f4nReturnType || submitted.DefinitionVersion != 1 ||
		submitted.State != filing.ReturnStateSubmitted {
		t.Fatalf("submitted income version = %+v", submitted)
	}
	return filed
}

func f4nAssertHandedOver(t *testing.T, handler http.Handler, ref string) {
	t.Helper()
	detail := f1lDecodeVersion(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1lVersionPath(ref, 1), "", ""), http.StatusOK)
	if detail.State != filing.ReturnStateHandedOver || detail.Revision != 3 ||
		len(detail.History) != 3 ||
		detail.History[0].ToState != filing.ReturnStateSubmitted ||
		detail.History[1].ToState != filing.ReturnStateAssessed ||
		detail.History[2].FromState != filing.ReturnStateAssessed ||
		detail.History[2].ToState != filing.ReturnStateHandedOver {
		t.Fatalf("handed over income version = %+v", detail)
	}
}

func f4nAssertPinnedBands(t *testing.T, rows []formula.RuleRow,
	bands []countrypack.BracketBand,
) {
	t.Helper()
	if len(rows) != 1 {
		t.Fatalf("assessment rule rows = %+v, want exactly one", rows)
	}
	row := rows[0]
	wantBands := make([]formula.RuleBand, 0, len(bands))
	for _, band := range bands {
		wantBands = append(wantBands, formula.RuleBand{UpTo: band.UpTo, Rate: band.Rate})
	}
	if row.Table != "income" || row.Kind != formula.RuleRowKindBracket ||
		row.Target != f4nTaxDueField || row.From != f4nPeriodStart || row.Until != "" ||
		!reflect.DeepEqual(row.Bands, wantBands) {
		t.Fatalf("assessment rule row = %+v, want income bracket from %s bands %+v",
			row, f4nPeriodStart, wantBands)
	}
}

func f4nAssertIncomeAssessment(t *testing.T, handler http.Handler, pack *countrypack.Pack,
	ref string, bands []countrypack.BracketBand,
) filing.AssessmentView {
	t.Helper()
	view := f1pDecodeAssessment(t, f1lRequest(t, handler, f1eOwner1(), http.MethodGet,
		f1pAssessmentPath(ref, 1), "", ""))
	if view.Return != ref || view.Version != 1 ||
		view.Outcome != filing.AssessmentOutcomePassed ||
		view.DefinitionCode != f4nReturnType || view.DefinitionVersion != 1 ||
		view.PackEdition != pack.Edition || view.PackChecksum != pack.Checksum() ||
		view.DeclaredTaxDue != f4nTaxDue || view.AssessedTaxDue != f4nTaxDue ||
		view.Currency != f4nCurrency || view.DueDate != f4nDueDate ||
		view.FiledOn != f4nFiledOn || len(view.Computed) != 1 ||
		view.Computed[f4nTaxDueField] != f4nTaxDue {
		t.Fatalf("income assessment = %+v", view)
	}
	f4nAssertPinnedBands(t, view.RuleRows, bands)
	return view
}

func f4nAssertHandoff(t *testing.T, st *store.Store, ref string,
) (string, filing.LiabilityHandoffRequested) {
	t.Helper()
	handoffRef, payload := f1sAssertFirstHandoffRow(t, st, ref, 3300000)
	if payload.RegistrationReference != f4nRegistration ||
		payload.TaxpayerReference != "taxpayer-000000001" ||
		payload.TaxType != f4nTaxType || payload.ReturnType != f4nReturnType ||
		payload.PeriodStart != f4nPeriodStart || payload.PeriodEnd != f4nPeriodEnd ||
		payload.DueDate != f4nDueDate || payload.StatutoryDueDate != f4nDueDate ||
		payload.Entries[0].Amount != f4nTaxDue {
		t.Fatalf("income handoff payload = %+v", payload)
	}
	return handoffRef, payload
}

func f4nAcknowledge(t *testing.T, st *store.Store, handoffRef, businessRef string) {
	t.Helper()
	ackAt := f1iInstant.Add(5 * time.Second)
	ack := f1uAcknowledgement(t, handoffRef, []string{businessRef},
		f1uJournalReference, ackAt)
	event := f1uAcknowledgementEvent(t, f1uAckEventID, ack, ackAt)
	inbox := filing.NewInbox(st, f1iClock(),
		filing.WithInboxApply(filing.NewHandoffAcknowledgements(f1iPack(t)).Apply))
	if err := inbox.Receive(t.Context(), filing.Destination, event); err != nil {
		t.Fatalf("receive income handoff acknowledgement: %v", err)
	}
}

func f4nAssertPosted(t *testing.T, st *store.Store, ref, handoffRef string) {
	t.Helper()
	f1uAssertHandoffRow(t, st, handoffRef, filing.HandoffStateAcknowledged,
		f1uJournalReference, 2)
	f1uAssertVersionRow(t, st, ref, filing.ReturnStatePosted, 4, 4)
	f1uAssertPostedHistory(t, st, ref, f1iInstant.Add(5*time.Second))
	f1uAssertPostedEvent(t, st, ref, handoffRef, f4nTaxDue)
	f1uAssertPostedVersionRead(t, st, ref)
}

func TestF4nFilesIncomeAnnualReturnAndPostsBracketTax(t *testing.T) {
	t.Parallel()
	pack := f1iPack(t)
	filed := f4nFileIncome(t, pack)
	f4nAssertHandedOver(t, filed.handler, filed.returnRef)
	f4nAssertIncomeAssessment(t, filed.handler, pack, filed.returnRef,
		f4nReferenceBands())
	handoffRef, payload := f4nAssertHandoff(t, filed.store, filed.returnRef)
	f4nAcknowledge(t, filed.store, handoffRef, payload.Entries[0].BusinessReference)
	f4nAssertPosted(t, filed.store, filed.returnRef, handoffRef)
}

func TestF4nRefusesIncomeTaxDueMismatchWithoutWriting(t *testing.T) {
	t.Parallel()
	filed := f4nPrepare(t, f1iPack(t))
	f4nSaveDraft(t, filed.handler, filed.returnRef, 1, f4nTaxable, "32000.00")
	before := f1lSnapshot(t, filed.store)
	validation := f1jDecodeValidation(t, f1iRequest(t, filed.handler, f1eOwner1(),
		http.MethodPost, f1jValidationPath(filed.returnRef), "{}"))
	if len(validation.Warnings) != 0 || len(validation.Issues) != 1 ||
		validation.Issues[0].Pointer != "/fields/"+f4nTaxDueField ||
		validation.Issues[0].Reason != "tax_due_mismatch" ||
		validation.Issues[0].Detail == "" {
		t.Fatalf("income validation refusal = %+v", validation)
	}
	if validation.Computed[f4nTaxDueField] != f4nTaxDue {
		t.Fatalf("income computed tax due = %v, want %s",
			validation.Computed[f4nTaxDueField], f4nTaxDue)
	}
	if got := f1lSnapshot(t, filed.store); got != before {
		t.Fatalf("validation refusal changed stored state: before=%s after=%s", before, got)
	}
}

func TestF4nUsesBracketRowInForceForPeriod(t *testing.T) {
	t.Parallel()
	pack := f4nPackWithSecondBracketRow(t, f1iPack(t))
	filed := f4nFileIncome(t, pack)
	view := f4nAssertIncomeAssessment(t, filed.handler, pack, filed.returnRef,
		f4nReferenceBands())
	if view.AssessedTaxDue != f4nTaxDue {
		t.Fatalf("income tax with period bracket row = %s, want %s",
			view.AssessedTaxDue, f4nTaxDue)
	}
}

func TestF4nReplaysEarlierIncomeAssessmentAfterBandsChange(t *testing.T) {
	t.Parallel()
	pack := f1iPack(t)
	filed := f4nFileIncome(t, pack)
	stored := f4nAssertIncomeAssessment(t, filed.handler, pack, filed.returnRef,
		f4nReferenceBands())
	before := f1pSnapshot(t, filed.store)

	next := f4nPack(t, pack, "EXAMPLE-2", f4nChangedBands())
	nextHandler := filing.NewReturnHandler(filed.store, next, f1iClock(),
		f1oTestOptions()...)
	replayed := f4nAssertIncomeAssessment(t, nextHandler, pack, filed.returnRef,
		f4nReferenceBands())
	if !reflect.DeepEqual(replayed, stored) {
		t.Fatalf("replayed income assessment = %+v, want stored %+v", replayed, stored)
	}
	if after := f1pSnapshot(t, filed.store); after != before {
		t.Fatalf("income replay changed stored state: before=%s after=%s", before, after)
	}
}
