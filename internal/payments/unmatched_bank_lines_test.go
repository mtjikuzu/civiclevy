package payments

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

type queueTestRegistry struct {
	RegistryFacts
	facts           map[string]RegistrationFacts
	registrationErr error
	matches         []TaxpayerNumberMatch
	numberErr       error
	numberText      string
}

func (r *queueTestRegistry) Registration(_ context.Context, reference string) (RegistrationFacts, error) {
	if r.registrationErr != nil {
		return RegistrationFacts{}, r.registrationErr
	}
	facts, ok := r.facts[reference]
	if !ok {
		return RegistrationFacts{}, domain.ErrNotFound
	}
	return facts, nil
}

func (r *queueTestRegistry) TaxpayersByNumber(_ context.Context, text string) ([]TaxpayerNumberMatch, error) {
	r.numberText = text
	if r.numberErr != nil {
		return nil, r.numberErr
	}
	return r.matches, nil
}

type queueStatementReader []StatementLine

func (r queueStatementReader) BookedLines(_ context.Context, account string, after int64) ([]StatementLine, error) {
	if account != paymentTestBank || after != 0 {
		return nil, nil
	}
	return r, nil
}

func runQueueMatching(t *testing.T, st *Store, reader StatementReader) {
	t.Helper()
	pack, c := paymentTestPack(t)
	jobs, err := NewJobService(t.Context(), st, c)
	if err != nil {
		t.Fatal(err)
	}
	if err := jobs.ConfigureBankLines(pack, reader); err != nil {
		t.Fatal(err)
	}
	if err := jobs.BankLines.RunDaily(t.Context(), "daily"); err != nil {
		t.Fatal(err)
	}
}

func queuePrincipal(id, office string, roles ...auth.Role) auth.Principal {
	return auth.Principal{ID: domain.PrincipalID(id), Roles: roles,
		Office: auth.Office(office), Offices: []auth.Office{auth.Office(office)}}
}

func queueOfficer(office string) auth.Principal {
	return queuePrincipal("accounting-officer-"+office, office, "accounting_officer")
}

func readQueue(t *testing.T, h http.Handler, actor auth.Principal) *httptest.ResponseRecorder {
	t.Helper()
	return payoutHTTP(t, h, actor, http.MethodGet, UnmatchedBankLinesPath, "")
}

func decodeQueue(t *testing.T, rec *httptest.ResponseRecorder) []UnmatchedBankLine {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("queue = %d %s", rec.Code, rec.Body)
	}
	var lines []UnmatchedBankLine
	if err := json.Unmarshal(rec.Body.Bytes(), &lines); err != nil {
		t.Fatalf("decode queue %s: %v", rec.Body, err)
	}
	return lines
}

func TestUnmatchedBankLinesSuggestsIntendedOrderFirst(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	pack, c := paymentTestPack(t)
	insertClearTestOrder(t, st, clearTestOrderSpec{Reference: prefValidRef, Kind: OrderKindLiability,
		Liability: "L-1", Account: "A-1", Registration: "REG-A", TaxType: "vat",
		Currency: pack.Currency, AmountMinor: prefAmountMinor})
	insertClearTestOrder(t, st, clearTestOrderSpec{Reference: "RF91EXV17", Kind: OrderKindLiability,
		Liability: "L-2", Account: "A-1", Registration: "REG-A", TaxType: "vat",
		Currency: pack.Currency, AmountMinor: prefAmountMinor})
	runQueueMatching(t, st, queueStatementReader{{
		ID: 1, EntryReference: "E-DMG", ValueOn: prefToday,
		AmountMinor: prefAmountMinor, CreditorReference: prefWrongRef,
	}})
	registry := &queueTestRegistry{facts: map[string]RegistrationFacts{
		"REG-A": {RegistrationReference: "REG-A", TaxpayerReference: "TP-A",
			TIN: "000000017", Office: "A"},
	}}
	h := NewUnmatchedBankLinesHandler(st, pack, c, registry)
	lines := decodeQueue(t, readQueue(t, h, queueOfficer("A")))
	if len(lines) != 1 || lines[0].Reason != reasonPaymentReferenceInvalid ||
		lines[0].PaymentReference == "" || lines[0].CreditorReference != prefWrongRef {
		t.Fatalf("lines = %+v", lines)
	}
	suggestions := lines[0].Suggestions
	if len(suggestions) < 2 || suggestions[0].Kind != suggestionKindOrder ||
		suggestions[0].Basis != suggestionBasisReference ||
		suggestions[0].Reference != prefValidRef ||
		suggestions[0].TaxpayerReference != "TP-A" ||
		suggestions[0].RegistrationReference != "REG-A" ||
		suggestions[1].Basis != suggestionBasisSameAmount ||
		suggestions[1].Reference != "RF91EXV17" {
		t.Fatalf("suggestions = %+v", suggestions)
	}
	var state, paymentReference string
	var cleared bool
	err := st.QueryRow(t.Context(), `SELECT p.state, coalesce(p.payment_reference, ''),
		EXISTS (SELECT FROM payments.payment_part_outcome o
			WHERE o.payment_reference=p.reference AND o.state='pending')
		FROM payments.bank_line b JOIN payments.payment p ON p.reference=b.payment_reference
		WHERE b.ledger_line_id=1`).Scan(&state, &paymentReference, &cleared)
	if err != nil || state != PaymentStateCleared || paymentReference != "" || !cleared {
		t.Fatalf("payment state=%q ref=%q pending=%t err=%v",
			state, paymentReference, cleared, err)
	}
	if evidence := clearTestEvidence(t, st); len(evidence) != 1 || evidence[0].HasTarget {
		t.Fatalf("cleared evidence = %+v", evidence)
	}
}

func TestUnmatchedBankLinesHideOtherOffices(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	pack, c := paymentTestPack(t)
	insertClearTestOrder(t, st, clearTestOrderSpec{Reference: prefValidRef, Kind: OrderKindLiability,
		Liability: "L-A", Account: "A-1", Registration: "REG-A", TaxType: "vat",
		Currency: pack.Currency, AmountMinor: 100})
	insertClearTestOrder(t, st, clearTestOrderSpec{Reference: "RF91EXV17", Kind: OrderKindLiability,
		Liability: "L-B", Account: "B-1", Registration: "REG-B", TaxType: "vat",
		Currency: pack.Currency, AmountMinor: 200})
	runQueueMatching(t, st, queueStatementReader{
		{ID: 1, EntryReference: "E-A", ValueOn: prefToday, AmountMinor: 100,
			CreditorReference: prefWrongRef},
		{ID: 2, EntryReference: "E-B", ValueOn: prefToday, AmountMinor: 200,
			CreditorReference: "RF91EXV18"},
	})
	registry := &queueTestRegistry{facts: map[string]RegistrationFacts{
		"REG-A": {RegistrationReference: "REG-A", TaxpayerReference: "TP-A", Office: "A"},
		"REG-B": {RegistrationReference: "REG-B", TaxpayerReference: "TP-B", Office: "B"},
	}}
	h := NewUnmatchedBankLinesHandler(st, pack, c, registry)
	linesA := decodeQueue(t, readQueue(t, h, queueOfficer("A")))
	if len(linesA) != 1 || linesA[0].EntryReference != "E-A" ||
		len(linesA[0].Suggestions) == 0 || linesA[0].Suggestions[0].Reference != prefValidRef {
		t.Fatalf("office A lines = %+v", linesA)
	}
	linesB := decodeQueue(t, readQueue(t, h, queueOfficer("B")))
	if len(linesB) != 1 || linesB[0].EntryReference != "E-B" ||
		len(linesB[0].Suggestions) == 0 || linesB[0].Suggestions[0].Reference != "RF91EXV17" {
		t.Fatalf("office B lines = %+v", linesB)
	}
}

func TestUnmatchedBankLinesReasonsAndResolvedLines(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	pack, c := paymentTestPack(t)
	runQueueMatching(t, st, queueStatementReader{
		{ID: 1, EntryReference: "E-NONE", ValueOn: prefToday, AmountMinor: 125,
			ReferenceText: "No reference"},
		{ID: 2, EntryReference: "E-OLD", ValueOn: "2025-12-31", AmountMinor: 250,
			CreditorReference: prefValidRef},
	})
	registry := &queueTestRegistry{}
	h := NewUnmatchedBankLinesHandler(st, pack, c, registry)
	lines := decodeQueue(t, readQueue(t, h, queueOfficer("A")))
	if len(lines) != 2 {
		t.Fatalf("lines = %+v", lines)
	}
	reasons := map[string]string{}
	for _, line := range lines {
		reasons[line.EntryReference] = line.Reason
	}
	if reasons["E-NONE"] != bankReferenceMissing || reasons["E-OLD"] != bankChannelNotInEffect {
		t.Fatalf("reasons = %v", reasons)
	}
	if _, err := st.Exec(t.Context(), `UPDATE payments.payment_part_outcome
		SET state='held', suspense_reference='SUS-1' WHERE payment_reference=$1`,
		lines[0].PaymentReference); err != nil {
		t.Fatal(err)
	}
	held := decodeQueue(t, readQueue(t, h, queueOfficer("A")))
	if len(held) != 2 || held[0].SuspenseReference != "SUS-1" {
		t.Fatalf("held lines = %+v", held)
	}
	if _, err := st.Exec(t.Context(), `UPDATE payments.payment_part_outcome
		SET state='cleared', account_reference='ACC-1'
		WHERE payment_reference=$1`, lines[0].PaymentReference); err != nil {
		t.Fatal(err)
	}
	resolved := decodeQueue(t, readQueue(t, h, queueOfficer("A")))
	if len(resolved) != 1 || resolved[0].EntryReference != "E-NONE" {
		t.Fatalf("resolved lines = %+v", resolved)
	}
}

func TestUnmatchedBankLinesSuggestTaxpayerNumber(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	pack, c := paymentTestPack(t)
	const text = "TIN 000000017 payment"
	runQueueMatching(t, st, queueStatementReader{{
		ID: 1, EntryReference: "E-TP", ValueOn: prefToday, AmountMinor: 125,
		ReferenceText: text,
	}})
	registry := &queueTestRegistry{matches: []TaxpayerNumberMatch{{
		TaxpayerReference: "TP-A", TIN: "000000017", Office: "A",
	}}}
	h := NewUnmatchedBankLinesHandler(st, pack, c, registry)
	lines := decodeQueue(t, readQueue(t, h, queueOfficer("A")))
	if len(lines) != 1 || len(lines[0].Suggestions) != 1 ||
		lines[0].Suggestions[0].Kind != suggestionKindTaxpayer ||
		lines[0].Suggestions[0].Basis != suggestionBasisTaxpayerNumber ||
		lines[0].Suggestions[0].Reference != "TP-A" ||
		lines[0].Suggestions[0].TIN != "000000017" {
		t.Fatalf("lines = %+v", lines)
	}
	if registry.numberText != text {
		t.Fatalf("taxpayer lookup text = %q", registry.numberText)
	}
}

func TestUnmatchedBankLinesProvisionalReportLeavesNoPayment(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	pack, c := paymentTestPack(t)
	runQueueMatching(t, st, queueStatementReader{{
		ID: 1, Kind: "intraday", EntryReference: "E-PROV", ValueOn: prefToday,
		AmountMinor: 125, ReferenceText: "No reference",
	}})
	var outcome, payment string
	err := st.QueryRow(t.Context(), `SELECT outcome, coalesce(payment_reference, '')
		FROM payments.bank_line WHERE entry_reference = 'E-PROV'`).Scan(&outcome, &payment)
	if err != nil || outcome != bankUnmatched || payment != "" {
		t.Fatalf("provisional line outcome=%q payment=%q, %v", outcome, payment, err)
	}
	h := NewUnmatchedBankLinesHandler(st, pack, c, &queueTestRegistry{})
	if lines := decodeQueue(t, readQueue(t, h, queueOfficer("A"))); len(lines) != 0 {
		t.Fatalf("provisional lines = %+v", lines)
	}
}

func TestTaxpayerSuggestionsWithoutLookupAndEmptyText(t *testing.T) {
	t.Parallel()
	svc := &unmatchedBankLines{registry: &queueTestRegistry{matches: []TaxpayerNumberMatch{{
		TaxpayerReference: "TP-A", TIN: "000000017",
	}}}}
	suggestions, offices, err := svc.taxpayerSuggestions(t.Context(), " - / . ")
	if err != nil || suggestions != nil || offices != nil {
		t.Fatalf("empty text suggestions = %+v %+v %v", suggestions, offices, err)
	}
	svc.registry = &queueRegistryWithoutNumbers{}
	suggestions, offices, err = svc.taxpayerSuggestions(t.Context(), "TIN 000000017")
	if err != nil || suggestions != nil || offices != nil {
		t.Fatalf("missing lookup suggestions = %+v %+v %v", suggestions, offices, err)
	}
	svc.registry = &queueTestRegistry{matches: []TaxpayerNumberMatch{{TIN: "000000017"}}}
	suggestions, _, err = svc.taxpayerSuggestions(t.Context(), "TIN 000000017")
	if err != nil || len(suggestions) != 0 {
		t.Fatalf("blank taxpayer suggestions = %+v, %v", suggestions, err)
	}
}

type queueRegistryWithoutNumbers struct{ RegistryFacts }

func TestUnmatchedBankLinesHandlerGuards(t *testing.T) {
	t.Parallel()
	pack, c := paymentTestPack(t)
	registry := &queueTestRegistry{}
	officer := queueOfficer("A")
	cases := []struct {
		name   string
		build  func() http.Handler
		actor  auth.Principal
		method string
		status int
		reason string
	}{
		{"method", func() http.Handler {
			return NewUnmatchedBankLinesHandler(new(Store), pack, c, registry)
		}, officer, http.MethodPost, http.StatusMethodNotAllowed, ""},
		{"unauthenticated", func() http.Handler {
			return NewUnmatchedBankLinesHandler(new(Store), pack, c, registry)
		}, auth.Principal{}, http.MethodGet, http.StatusUnauthorized, ""},
		{"unavailable store", func() http.Handler {
			return NewUnmatchedBankLinesHandler(nil, pack, c, registry)
		}, officer, http.MethodGet, http.StatusServiceUnavailable, ""},
		{"unavailable pack", func() http.Handler {
			return NewUnmatchedBankLinesHandler(new(Store), nil, c, registry)
		}, officer, http.MethodGet, http.StatusServiceUnavailable, ""},
		{"unavailable clock", func() http.Handler {
			return NewUnmatchedBankLinesHandler(new(Store), pack, nil, registry)
		}, officer, http.MethodGet, http.StatusServiceUnavailable, ""},
		{"unavailable registry", func() http.Handler {
			return NewUnmatchedBankLinesHandler(new(Store), pack, c, nil)
		}, officer, http.MethodGet, http.StatusServiceUnavailable, ""},
		{"role missing", func() http.Handler {
			return NewUnmatchedBankLinesHandler(new(Store), pack, c, registry)
		}, queuePrincipal("cashier", "A", RoleCashier), http.MethodGet,
			http.StatusForbidden, string(domain.ReasonRoleMissing)},
		{"office scope", func() http.Handler {
			return NewUnmatchedBankLinesHandler(new(Store), pack, c, registry)
		}, auth.Principal{ID: "accounting-c", Roles: []auth.Role{"accounting_officer"},
			Office: "C", Offices: []auth.Office{"A"}}, http.MethodGet,
			http.StatusForbidden, string(domain.ReasonOfficeScope)},
		{"missing office", func() http.Handler {
			return NewUnmatchedBankLinesHandler(new(Store), pack, c, registry)
		}, auth.Principal{ID: "accounting-d", Roles: []auth.Role{"accounting_officer"}},
			http.MethodGet, http.StatusForbidden, string(domain.ReasonOfficeScope)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rec := payoutHTTP(t, tc.build(), tc.actor, tc.method, UnmatchedBankLinesPath, "")
			if rec.Code != tc.status || (tc.reason != "" && !containsText(rec.Body.String(), tc.reason)) {
				t.Fatalf("response = %d %s, want %d %s", rec.Code, rec.Body, tc.status, tc.reason)
			}
		})
	}
}

func containsText(text, want string) bool {
	for i := 0; i+len(want) <= len(text); i++ {
		if text[i:i+len(want)] == want {
			return true
		}
	}
	return false
}

func TestUnmatchedBankLinesRegistryErrorsPropagate(t *testing.T) {
	t.Parallel()
	st := openHistoryStore(t)
	pack, c := paymentTestPack(t)
	insertClearTestOrder(t, st, clearTestOrderSpec{Reference: prefValidRef, Kind: OrderKindLiability,
		Liability: "L-1", Account: "A-1", Registration: "REG-A", TaxType: "vat",
		Currency: pack.Currency, AmountMinor: 100})
	runQueueMatching(t, st, queueStatementReader{{
		ID: 1, EntryReference: "E-1", ValueOn: prefToday, AmountMinor: 100,
		CreditorReference: prefWrongRef,
	}})
	for _, tc := range []struct {
		name     string
		registry *queueTestRegistry
	}{
		{"order registration", &queueTestRegistry{registrationErr: errors.New("registry down")}},
		{"taxpayer number", &queueTestRegistry{
			registrationErr: domain.ErrNotFound,
			numberErr:       errors.New("lookup down"),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := NewUnmatchedBankLinesHandler(st, pack, c, tc.registry)
			rec := readQueue(t, h, queueOfficer("A"))
			if rec.Code != http.StatusInternalServerError {
				t.Fatalf("queue = %d %s, want 500", rec.Code, rec.Body)
			}
		})
	}
}

func assertUnmatchedBankLinesAccessRoles(t *testing.T) {
	t.Helper()
	pack, _ := paymentTestPack(t)
	access := unmatchedBankLinesAccess(pack)
	if len(access.Roles) == 0 || access.Office != unmatchedBankLinesOfficeScope {
		t.Fatalf("pack access = %+v", access)
	}
	roles := slices.Concat(pack.Permissions[unmatchedBankLinesReadPermission],
		pack.Permissions[unmatchedBankLinesPayPermission])
	for _, role := range roles {
		if !slices.Contains(access.Roles, role) {
			t.Fatalf("pack access roles = %v, missing %q", access.Roles, role)
		}
	}
}

func TestUnmatchedBankLinesAccessAndOfficeHelpers(t *testing.T) {
	t.Parallel()
	if access := unmatchedBankLinesAccess(nil); len(access.Roles) != 0 {
		t.Fatalf("nil pack access roles = %v", access.Roles)
	}
	assertUnmatchedBankLinesAccessRoles(t)
	officer := queueOfficer("A")
	if !officeVisible(nil, officer) || !officeVisible(map[string]bool{"A": true}, officer) {
		t.Fatal("own or unowned line hidden")
	}
	if officeVisible(map[string]bool{"B": true}, officer) {
		t.Fatal("other office line visible")
	}
	if bankLineRemittanceText(unmatchedBankLineRow{creditorReference: " RF-1 "}) != " RF-1 " ||
		bankLineRemittanceText(unmatchedBankLineRow{referenceText: "free"}) != "free" {
		t.Fatal("remittance text preference changed")
	}
	cache := orderFactsCache{registry: &queueTestRegistry{facts: map[string]RegistrationFacts{
		"REG-A": {RegistrationReference: "REG-A", Office: "A"},
	}}}
	for range 2 {
		if facts, err := cache.get(t.Context(), "REG-A"); err != nil || facts.Office != "A" {
			t.Fatalf("cached facts = %+v, %v", facts, err)
		}
	}
	if facts, err := cache.get(t.Context(), ""); err != nil || facts.RegistrationReference != "" {
		t.Fatalf("empty registration facts = %+v, %v", facts, err)
	}
	if _, err := cache.get(t.Context(), "missing"); err != nil {
		t.Fatalf("missing registration error = %v", err)
	}
}
