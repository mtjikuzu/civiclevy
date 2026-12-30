package accounting

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

const (
	openLiabilityQueryLimit = 2
	openQueryReturnOne      = "OPEN-1"
	openQueryReturnTwo      = "OPEN-2"
	openQueryReturnThree    = "OPEN-3"
	openQueryReturnSettled  = "OPEN-SETTLED"
	openQueryReturnNil      = "OPEN-NIL"
	openQueryTypeSettled    = "settled_return"
	openQueryTypeNil        = "nil_return"
	openQueryTypeOne        = "open_return_one"
	openQueryTypeTwo        = "open_return_two"
	openQueryTypeThree      = "open_return_three"
	openQueryAmountOne      = "1200.00"
	openQueryAmountTwo      = "250.00"
	openQueryAmountThree    = "75.50"
	openQueryOrigin         = "return"
	openQuerySettlementOpen = "open"
)

type openLiabilityExpectation struct {
	reference string
	amount    string
}

type openLiabilityFixture struct {
	assessment assessmentFixture
	payload    acctest.Payload
	cursor     string
}

func TestOpenLiabilitiesQueryPagesEventFields(t *testing.T) {
	t.Parallel()
	fixture := newOpenLiabilityFixture(t)
	q := OpenLiabilitiesQuery{Store: fixture.assessment.store, Pack: fixture.assessment.Pack}
	first, err := q.OpenLiabilities(t.Context(), fixture.cursor, openLiabilityQueryLimit)
	if err != nil || len(first.Liabilities) != openLiabilityQueryLimit || first.NextCursor == "" {
		t.Fatalf("first open liability page = %+v, %v", first, err)
	}
	expectations := openLiabilityExpectations(t, fixture)
	assertOpenLiabilityPage(t, first, expectations[:openLiabilityQueryLimit], fixture.payload)
	last, err := q.OpenLiabilities(t.Context(), first.NextCursor, openLiabilityQueryLimit)
	if err != nil || len(last.Liabilities) != 1 || last.NextCursor != "" {
		t.Fatalf("last open liability page = %+v, %v", last, err)
	}
	assertOpenLiabilityPage(t, last, expectations[openLiabilityQueryLimit:], fixture.payload)
	assertOpenLiabilityRevision(t, fixture.assessment, first.Liabilities)
}

func newOpenLiabilityFixture(t *testing.T) openLiabilityFixture {
	t.Helper()
	f := newAssessmentFixture(t)
	settleOpenLiabilityForTest(t, f)
	postOpenLiability(t, f, openQueryReturnNil, openQueryTypeNil, 0)
	payload := postOpenLiability(t, f, openQueryReturnOne, openQueryTypeOne, 120000)
	postOpenLiability(t, f, openQueryReturnTwo, openQueryTypeTwo, 25000)
	postOpenLiability(t, f, openQueryReturnThree, openQueryTypeThree, 7550)
	return openLiabilityFixture{assessment: f, payload: payload}
}

func postOpenLiability(t *testing.T, f assessmentFixture,
	returnRef, returnType string, minor int64,
) acctest.Payload {
	t.Helper()
	payload := f.Handoff(returnRef, minor)
	payload["return_type"] = returnType
	f.post(t, payload)
	return payload
}

func settleOpenLiabilityForTest(t *testing.T, f assessmentFixture) {
	t.Helper()
	postOpenLiability(t, f, openQueryReturnSettled, openQueryTypeSettled, 5000)
	if err := f.pay(t, "OPEN-SETTLE-PAYMENT", 5000); err != nil {
		t.Fatalf("settle liability: %v", err)
	}
}

func openLiabilityExpectations(t *testing.T, fixture openLiabilityFixture) []openLiabilityExpectation {
	t.Helper()
	items := []struct {
		returnReference string
		amount          string
	}{
		{openQueryReturnOne, openQueryAmountOne},
		{openQueryReturnTwo, openQueryAmountTwo},
		{openQueryReturnThree, openQueryAmountThree},
	}
	expectations := make([]openLiabilityExpectation, 0, len(items))
	for _, item := range items {
		expectations = append(expectations, openLiabilityExpectation{
			reference: liabilityReferenceForReturn(t, fixture.assessment, item.returnReference),
			amount:    item.amount,
		})
	}
	slices.SortFunc(expectations, func(a, b openLiabilityExpectation) int {
		return strings.Compare(a.reference, b.reference)
	})
	return expectations
}

func liabilityReferenceForReturn(t *testing.T, f assessmentFixture, returnRef string) string {
	t.Helper()
	var reference string
	err := f.store.QueryRow(t.Context(), `SELECT l.liability_reference
		FROM liability l JOIN assessment a ON a.liability_id = l.id
		WHERE a.return_reference = $1`, returnRef).Scan(&reference)
	if err != nil || reference == "" {
		t.Fatalf("liability reference for %s = %q, %v", returnRef, reference, err)
	}
	return reference
}

func assertOpenLiabilityPage(t *testing.T, page OpenLiabilityPage,
	expectations []openLiabilityExpectation, payload acctest.Payload,
) {
	t.Helper()
	if len(page.Liabilities) != len(expectations) {
		t.Fatalf("open liabilities = %d, want %d", len(page.Liabilities), len(expectations))
	}
	for index, item := range page.Liabilities {
		assertOpenLiability(t, item, expectations[index], payload)
	}
}

func assertOpenLiability(t *testing.T, item OpenLiability,
	expectation openLiabilityExpectation, payload acctest.Payload,
) {
	t.Helper()
	if item.LiabilityReference != expectation.reference ||
		len(item.OpenByComponent) != 1 ||
		item.OpenByComponent[planTaxComponent] != expectation.amount ||
		item.Settlement != openQuerySettlementOpen || item.Origin != openQueryOrigin ||
		item.PeriodStart != payload["period_start"].(string) ||
		item.PeriodEnd != payload["period_end"].(string) ||
		item.DueDate != payload["due_date"].(string) ||
		item.AccountReference == "" || item.RegistrationReference == "" ||
		item.TaxType != "vat" || item.Currency == "" || item.Revision <= 0 {
		t.Fatalf("open liability = %+v, want %+v", item, expectation)
	}
}

func assertOpenLiabilityRevision(t *testing.T, f assessmentFixture, items []OpenLiability) {
	t.Helper()
	if len(items) == 0 {
		t.Fatal("no open liabilities to compare")
	}
	var revision int
	if err := f.store.QueryRow(t.Context(), `SELECT revision FROM taxpayer_account
		WHERE account_reference = $1`, items[0].AccountReference).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.Revision != revision {
			t.Fatalf("open liability revision = %d, want account revision %d", item.Revision, revision)
		}
	}
}

func TestOpenLiabilitiesQueryRejectsUnavailableInput(t *testing.T) {
	t.Parallel()
	fixtures := acctest.New(t)
	ctx := t.Context()
	cases := []struct {
		name   string
		query  OpenLiabilitiesQuery
		cursor string
		limit  int
	}{
		{"missing store", OpenLiabilitiesQuery{Pack: fixtures.Pack}, "", 10},
		{"missing pack", OpenLiabilitiesQuery{Store: &Store{}}, "", 10},
		{"zero limit", OpenLiabilitiesQuery{Store: &Store{}, Pack: fixtures.Pack}, "", 0},
		{"invalid cursor", OpenLiabilitiesQuery{Store: &Store{}, Pack: fixtures.Pack}, "not*base64", 10},
	}
	for _, tc := range cases {
		if _, err := tc.query.OpenLiabilities(ctx, tc.cursor, tc.limit); !errors.Is(err, ErrBalanceUnavailable) {
			t.Fatalf("%s error = %v, want balance unavailable", tc.name, err)
		}
	}
	assertOpenLiabilitiesStoreErrors(t, fixtures.Pack)
}

func assertOpenLiabilitiesStoreErrors(t *testing.T, pack *countrypack.Pack) {
	t.Helper()
	ctx := t.Context()
	st := accountStore(t)
	q := OpenLiabilitiesQuery{Store: st, Pack: pack}
	empty, err := q.OpenLiabilities(ctx, "", 10)
	if err != nil || len(empty.Liabilities) != 0 || empty.NextCursor != "" {
		t.Fatalf("empty open liabilities = %+v, %v", empty, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := q.OpenLiabilities(cancelled, "", 10); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("cancelled open liabilities error = %v", err)
	}
	if _, err := st.Exec(ctx, `INSERT INTO import_progress (state) VALUES ('pending')`); err != nil {
		t.Fatal(err)
	}
	if _, err := q.OpenLiabilities(ctx, "", 10); !errors.Is(err, ErrBalanceIncomplete) {
		t.Fatalf("pending import error = %v, want balance incomplete", err)
	}
}

func TestFormatOpenLiability(t *testing.T) {
	t.Parallel()
	pack := &countrypack.Pack{Currency: "example", FractionalDigits: 2}
	q := OpenLiabilitiesQuery{Pack: pack}
	record := openLiabilityRow{
		reference: "LIAB-1", account: "ACC-1", registration: "REG-1",
		taxType: "vat", currency: "example", origin: "return",
		periodStart: "2026-01-01", periodEnd: "2026-03-31",
		dueDate: "2026-04-24", settlement: "open", revision: 2,
	}
	empty, err := q.formatOpenLiability(record)
	if err != nil || empty.OpenByComponent[planTaxComponent] != "0.00" {
		t.Fatalf("empty open components = %+v, %v", empty, err)
	}
	record.open = map[string]int64{planTaxComponent: 120050, "INTRES": 250}
	multiple, err := q.formatOpenLiability(record)
	if err != nil || multiple.OpenByComponent[planTaxComponent] != "1200.50" ||
		multiple.OpenByComponent["INTRES"] != "2.50" {
		t.Fatalf("multiple open components = %+v, %v", multiple, err)
	}
	bad := OpenLiabilitiesQuery{Pack: &countrypack.Pack{Currency: "example", FractionalDigits: -1}}
	if _, err := bad.formatOpenLiability(record); err == nil {
		t.Fatal("invalid pack scale accepted")
	}
}

func TestOpenLiabilityCursorRoundTrip(t *testing.T) {
	t.Parallel()
	encoded := encodeOpenLiabilityCursor("LIAB-12")
	if encoded == "" || encoded == "LIAB-12" {
		t.Fatalf("cursor %q is not opaque", encoded)
	}
	decoded, err := decodeOpenLiabilityCursor(encoded)
	if err != nil || decoded != "LIAB-12" {
		t.Fatalf("decoded cursor = %q, %v", decoded, err)
	}
	decoded, err = decodeOpenLiabilityCursor("")
	if err != nil || decoded != "" {
		t.Fatalf("empty cursor = %q, %v", decoded, err)
	}
	if _, err := decodeOpenLiabilityCursor("not*base64"); !errors.Is(err, ErrBalanceUnavailable) {
		t.Fatalf("invalid cursor error = %v", err)
	}
}
