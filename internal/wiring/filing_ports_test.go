package wiring

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/registration"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	f2oRegistration  = "typereg-f2o"
	f2oOtherTaxpayer = "taxpayer-f2o-other"
	f2oTaxpayer      = "taxpayer-f2o"
	f2oTaxType       = "vat"
)

type f2oObligation struct {
	reference string
	start     string
	end       string
	statutory string
	effective string
	extended  string
	state     string
	filed     string
}

func seedFilingReadViews(t *testing.T, st *store.Store) {
	t.Helper()
	rows := []struct {
		registration, taxpayer, tin, taxType string
	}{
		{f2oRegistration, f2oTaxpayer, "000000901", f2oTaxType},
		{"typereg-f2o-other-taxpayer", f2oOtherTaxpayer, "000000902", f2oTaxType},
		{"typereg-f2o-payroll", f2oTaxpayer, "000000901", "payroll"},
	}
	for _, row := range rows {
		if _, err := st.Exec(t.Context(),
			`INSERT INTO registration_view
			 (registration_reference, taxpayer_reference, tin, tax_type, state, view_state)
			 VALUES ($1, $2, $3, $4, 'active', 'ready')`,
			row.registration, row.taxpayer, row.tin, row.taxType); err != nil {
			t.Fatalf("seed registration view %s: %v", row.registration, err)
		}
	}
}

func insertF2oObligation(t *testing.T, st *store.Store, registration string,
	item f2oObligation,
) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`INSERT INTO obligation
		 (reference, registration_reference, return_type, period_start, period_end,
		  opens_on, statutory_due_date, effective_due_date, extended_due_date,
		  state, filed_return)
		 VALUES ($1, $2, 'vat_monthly', $3, $4, $3, $5, $6, $7, $8, $9)`,
		item.reference, registration, item.start, item.end, item.statutory,
		item.effective, item.extended, item.state, item.filed); err != nil {
		t.Fatalf("seed obligation %s: %v", item.reference, err)
	}
}

func seedOutstandingFilingRows(t *testing.T, st *store.Store) {
	t.Helper()
	seedFilingReadViews(t, st)
	items := []struct {
		registration string
		item         f2oObligation
	}{
		{f2oRegistration, f2oObligation{"ob-f2o-dec", "2026-12-01", "2027-01-01",
			"2027-01-20", "2027-01-20", "", "overdue", ""}},
		{f2oRegistration, f2oObligation{"ob-f2o-extended", "2026-11-01", "2026-12-01",
			"2026-12-20", "2027-01-20", "2027-02-19", "overdue", ""}},
		{f2oRegistration, f2oObligation{"ob-f2o-boundary", "2027-01-01", "2027-02-01",
			"2027-02-20", "2027-02-22", "", "open", ""}},
		{f2oRegistration, f2oObligation{"ob-f2o-filed", "2026-10-01", "2026-11-01",
			"2026-11-20", "2026-11-20", "", "filed", "return-filed"}},
		{f2oRegistration, f2oObligation{"ob-f2o-cancelled", "2026-09-01", "2026-10-01",
			"2026-10-20", "2026-10-20", "", "cancelled", ""}},
		{f2oRegistration, f2oObligation{"ob-f2o-waived", "2026-08-01", "2026-09-01",
			"2026-09-20", "2026-09-20", "", "waived", ""}},
		{f2oRegistration, f2oObligation{"ob-f2o-future", "2027-02-01", "2027-03-01",
			"2027-02-20", "2027-02-23", "", "open", ""}},
		{"typereg-f2o-other-taxpayer", f2oObligation{"ob-f2o-other-taxpayer",
			"2026-12-01", "2027-01-01", "2027-01-20", "2027-01-20", "", "overdue", ""}},
		{"typereg-f2o-payroll", f2oObligation{"ob-f2o-payroll",
			"2026-12-01", "2027-01-01", "2027-01-20", "2027-01-20", "", "overdue", ""}},
	}
	for _, row := range items {
		insertF2oObligation(t, st, row.registration, row.item)
	}
}

func seedFilingTaxReturn(t *testing.T, st *store.Store, registration, returnRef,
	obligation string,
) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`INSERT INTO tax_return
		 (reference, obligation, registration_reference, return_type)
		 VALUES ($1, $2, $3, 'vat_monthly')`,
		returnRef, obligation, registration); err != nil {
		t.Fatalf("seed tax return %s: %v", returnRef, err)
	}
}

func seedFilingReturnVersion(t *testing.T, st *store.Store, returnRef, state string,
	filedAt time.Time,
) {
	t.Helper()
	if _, err := st.Exec(t.Context(),
		`INSERT INTO return_version
		 ("return", version_no, state, channel, definition_code, definition_version,
		  content, content_digest, submitted_by, filed_at, filed_on)
		 VALUES ($1, 1, $2, 'api', 'vat_monthly', 1, '{"fields":{}}'::jsonb,
		         repeat('a', 64), 'principal-owner', $3, '2027-01-05')`,
		returnRef, state, filedAt); err != nil {
		t.Fatalf("seed return version for %s: %v", returnRef, err)
	}
}

func f2oPeriod(year, month int) (string, string) {
	start := time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC)
	return start.Format(time.DateOnly), start.AddDate(0, 1, 0).Format(time.DateOnly)
}

func TestF2oOutstandingReturnsReadsRealFilingObligations(t *testing.T) {
	t.Parallel()
	_, _, filingStore := openModuleStores(t)
	seedOutstandingFilingRows(t, filingStore)
	c, pack := wiringPack(t)
	ports := newFilingPortsAt(filingStore, pack, c)

	items, err := ports.OutstandingReturns(t.Context(), registration.FilingQuery{
		Taxpayer: f2oTaxpayer, TaxType: f2oTaxType, Through: "2027-02-22",
	})
	if err != nil {
		t.Fatalf("OutstandingReturns: %v", err)
	}
	want := []registration.OutstandingReturn{
		{Obligation: "ob-f2o-dec", PeriodStart: "2026-12-01", PeriodEnd: "2027-01-01",
			DueDate: "2027-01-20"},
		{Obligation: "ob-f2o-extended", PeriodStart: "2026-11-01", PeriodEnd: "2026-12-01",
			DueDate: "2027-02-19"},
		{Obligation: "ob-f2o-boundary", PeriodStart: "2027-01-01", PeriodEnd: "2027-02-01",
			DueDate: "2027-02-22"},
	}
	if len(items) != len(want) {
		t.Fatalf("outstanding returns = %+v, want %+v", items, want)
	}
	for i := range want {
		if items[i] != want[i] {
			t.Fatalf("outstanding return %d = %+v, want %+v", i, items[i], want[i])
		}
	}
	empty, err := ports.OutstandingReturns(t.Context(), registration.FilingQuery{
		Taxpayer: f2oTaxpayer, TaxType: f2oTaxType, Through: "2026-12-31",
	})
	if err != nil || len(empty) != 0 || empty == nil {
		t.Fatalf("early outstanding returns = %#v, %v; want empty non-nil", empty, err)
	}
}

func TestF2oUnpostedReturnsAndDraftsReadRealFiling(t *testing.T) {
	t.Parallel()
	_, _, filingStore := openModuleStores(t)
	seedOutstandingFilingRows(t, filingStore)
	base := time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	included := []string{"submitted", "awaiting_prior", "awaiting_approval",
		"assessed", "handed_over"}
	for i, state := range included {
		ref := "return-unposted-" + state
		obligation := "ob-unposted-" + state
		start, end := f2oPeriod(2025, i+1)
		insertF2oObligation(t, filingStore, f2oRegistration, f2oObligation{
			obligation, start, end, "2027-02-20", "2027-02-22", "", "open", "",
		})
		seedFilingTaxReturn(t, filingStore, f2oRegistration, ref, obligation)
		seedFilingReturnVersion(t, filingStore, ref, state, base.Add(time.Duration(i)*time.Minute))
	}
	for i, state := range []string{"posted", "rejected", "replaced", "withdrawn"} {
		ref := "return-terminal-" + state
		obligation := "ob-terminal-" + state
		start, end := f2oPeriod(2025, i+7)
		insertF2oObligation(t, filingStore, f2oRegistration, f2oObligation{
			obligation, start, end, "2027-02-20", "2027-02-22", "", "open", "",
		})
		seedFilingTaxReturn(t, filingStore, f2oRegistration, ref, obligation)
		seedFilingReturnVersion(t, filingStore, ref, state,
			base.Add(time.Duration(10+i)*time.Minute))
	}
	c, pack := wiringPack(t)
	ports := newFilingPortsAt(filingStore, pack, c)

	items, err := ports.UnpostedReturns(t.Context(), registration.UnpostedReturnsQuery{
		Taxpayer: f2oTaxpayer, TaxType: f2oTaxType,
	})
	if err != nil {
		t.Fatalf("UnpostedReturns: %v", err)
	}
	if len(items) != len(included) {
		t.Fatalf("unposted returns = %+v, want %d in-flight versions", items, len(included))
	}
	for i, state := range included {
		if items[i].Obligation != "ob-unposted-"+state || items[i].TaxType != f2oTaxType ||
			items[i].Processed || !items[i].UnpostedAt.Equal(base.Add(time.Duration(i)*time.Minute)) {
			t.Fatalf("unposted return %d = %+v, want %s at %s", i, items[i], state,
				base.Add(time.Duration(i)*time.Minute))
		}
	}
	if _, err := filingStore.Exec(t.Context(),
		`UPDATE return_version SET state = 'posted', revision = revision + 1
		 WHERE "return" = 'return-unposted-handed_over'`); err != nil {
		t.Fatalf("mark version posted: %v", err)
	}
	after, err := ports.UnpostedReturns(t.Context(), registration.UnpostedReturnsQuery{
		Taxpayer: f2oTaxpayer, TaxType: f2oTaxType,
	})
	if err != nil {
		t.Fatalf("UnpostedReturns after acknowledgement: %v", err)
	}
	if len(after) != len(included)-1 {
		t.Fatalf("unposted returns after acknowledgement = %+v, want %d", after, len(included)-1)
	}
	for _, item := range after {
		if item.Obligation == "ob-unposted-handed_over" {
			t.Fatalf("posted version still listed: %+v", item)
		}
	}

	seedDraftFilingRows(t, filingStore)
	refs, err := ports.DraftReturns(t.Context(), registration.FilingQuery{
		Taxpayer: f2oTaxpayer, TaxType: f2oTaxType,
	})
	if err != nil {
		t.Fatalf("DraftReturns: %v", err)
	}
	if len(refs) != 2 || refs[0] != "return-draft-a" || refs[1] != "return-draft-b" {
		t.Fatalf("draft returns = %v, want [return-draft-a return-draft-b]", refs)
	}
}

func seedDraftFilingRows(t *testing.T, st *store.Store) {
	t.Helper()
	rows := []struct {
		registration, obligation, returnRef string
		hasDraft                            bool
	}{
		{f2oRegistration, "ob-draft-a", "return-draft-a", true},
		{f2oRegistration, "ob-draft-b", "return-draft-b", true},
		{"typereg-f2o-other-taxpayer", "ob-draft-other", "return-draft-other", true},
		{f2oRegistration, "ob-draft-none", "return-no-draft", false},
	}
	for i, row := range rows {
		start, end := f2oPeriod(2024, i+1)
		insertF2oObligation(t, st, row.registration, f2oObligation{
			row.obligation, start, end, "2027-02-20", "2027-02-22",
			"", "open", "",
		})
		seedFilingTaxReturn(t, st, row.registration, row.returnRef, row.obligation)
		if !row.hasDraft {
			continue
		}
		if _, err := st.Exec(t.Context(),
			`INSERT INTO return_draft ("return", definition_version, updated_by)
			 VALUES ($1, 1, 'principal-owner')`, row.returnRef); err != nil {
			t.Fatalf("seed return draft %s: %v", row.returnRef, err)
		}
	}
}

type f2oReadCall struct {
	name string
	call func() error
}

func f2oOutstandingError(ctx context.Context, ports *filingPorts,
	query registration.FilingQuery,
) error {
	_, err := ports.OutstandingReturns(ctx, query)
	return err
}

func f2oUnpostedError(ctx context.Context, ports *filingPorts,
	query registration.UnpostedReturnsQuery,
) error {
	_, err := ports.UnpostedReturns(ctx, query)
	return err
}

func f2oDraftError(ctx context.Context, ports *filingPorts,
	query registration.FilingQuery,
) error {
	_, err := ports.DraftReturns(ctx, query)
	return err
}

func f2oAssertReadErrors(t *testing.T, what, want string, cases []f2oReadCall) {
	t.Helper()
	for _, tc := range cases {
		if err := tc.call(); err == nil {
			t.Fatalf("%s %s returned nil error, want %s", tc.name, what, want)
		}
	}
}

func TestF2oFilingReadPortsPropagateStoreAndQueryErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	outstanding := registration.FilingQuery{
		Taxpayer: f2oTaxpayer, TaxType: f2oTaxType, Through: "2027-02-22",
	}
	unposted := registration.UnpostedReturnsQuery{
		Taxpayer: f2oTaxpayer, TaxType: f2oTaxType,
	}
	drafts := registration.FilingQuery{Taxpayer: f2oTaxpayer, TaxType: f2oTaxType}
	nilStore := []f2oReadCall{
		{"nil outstanding", func() error {
			return f2oOutstandingError(ctx, nil, outstanding)
		}},
		{"nil unposted", func() error {
			return f2oUnpostedError(ctx, nil, unposted)
		}},
		{"nil drafts", func() error {
			return f2oDraftError(ctx, nil, drafts)
		}},
	}
	f2oAssertReadErrors(t, "store", "unavailable store error", nilStore)

	_, _, filingStore := openModuleStores(t)
	ports := newFilingPorts(filingStore)
	badQueries := []f2oReadCall{
		{"invalid through", func() error {
			q := outstanding
			q.Through = "2027-02-30"
			return f2oOutstandingError(ctx, ports, q)
		}},
		{"missing outstanding taxpayer", func() error {
			q := outstanding
			q.Taxpayer = ""
			return f2oOutstandingError(ctx, ports, q)
		}},
		{"missing unposted tax type", func() error {
			q := unposted
			q.TaxType = ""
			return f2oUnpostedError(ctx, ports, q)
		}},
		{"missing draft taxpayer", func() error {
			q := drafts
			q.Taxpayer = ""
			return f2oDraftError(ctx, ports, q)
		}},
	}
	f2oAssertReadErrors(t, "query", "refusal", badQueries)

	filingStore.Close()
	closed := []f2oReadCall{
		{"closed outstanding", func() error {
			return f2oOutstandingError(ctx, ports, outstanding)
		}},
		{"closed unposted", func() error {
			return f2oUnpostedError(ctx, ports, unposted)
		}},
		{"closed drafts", func() error {
			return f2oDraftError(ctx, ports, drafts)
		}},
	}
	f2oAssertReadErrors(t, "store", "closed store error", closed)
}

type f2oFilingModeCase struct {
	name string
	opts []BuildOption
	env  map[string]string
	want string
}

func f2oAssertFilingModeBuild(t *testing.T, registry *store.Store, pack *countrypack.Pack,
	c clock.Clock, base map[string]string, tc f2oFilingModeCase,
) {
	t.Helper()
	getenv := func(key string) string {
		if value, ok := tc.env[key]; ok {
			return value
		}
		return base[key]
	}
	services, err := Build(registry, pack, c, getenv, slog.New(slog.DiscardHandler), tc.opts...)
	if tc.want != "" {
		if err == nil || services != nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("Build %s = %v, %v; want error containing %q", tc.name, services, err, tc.want)
		}
		return
	}
	if err != nil || services == nil {
		t.Fatalf("Build %s = %v, %v; want services", tc.name, services, err)
	}
}

func TestF2oFilingModeSelectsRealOrSimulatedAndRefusesUnknown(t *testing.T) {
	t.Parallel()
	_, registry, filingStore := openModuleStores(t)
	c, pack := wiringPack(t)
	env := fullEnvironment(t)
	for _, tc := range []f2oFilingModeCase{
		{name: "default real", opts: []BuildOption{WithFilingStore(filingStore)}, env: env},
		{name: "option real", opts: []BuildOption{
			WithFilingStore(filingStore), WithFilingMode(FilingModeReal)}, env: env},
		{name: "env real", opts: []BuildOption{WithFilingStore(filingStore)},
			env: map[string]string{FilingModeEnv: "real"}},
		{name: "missing store", env: env, want: "Filing store is required"},
		{name: "explicit simulated", opts: []BuildOption{
			WithFilingStore(filingStore), WithFilingMode(FilingModeSimulated)}, env: env, want: "test double"},
		{name: "env simulated", opts: []BuildOption{WithFilingStore(filingStore)},
			env: map[string]string{FilingModeEnv: "simulated"}, want: "test double"},
		{name: "unknown option", opts: []BuildOption{WithFilingStore(filingStore), WithFilingMode("other")},
			env: env, want: "unsupported"},
		{name: "unknown env", opts: []BuildOption{WithFilingStore(filingStore)},
			env: map[string]string{FilingModeEnv: "other"}, want: "unsupported"},
	} {
		f2oAssertFilingModeBuild(t, registry, pack, c, env, tc)
	}
	for input, want := range map[FilingMode]FilingMode{
		"": FilingModeReal, FilingModeReal: FilingModeReal,
	} {
		got, err := normalizeFilingMode(input)
		if err != nil || got != want {
			t.Fatalf("normalizeFilingMode(%q) = %q, %v; want %q", input, got, err, want)
		}
	}
	if _, err := normalizeFilingMode("bogus"); err == nil {
		t.Fatal("normalizeFilingMode(bogus) returned nil error, want refusal")
	}
	if _, err := normalizeFilingMode(FilingModeSimulated); err == nil {
		t.Fatal("normalizeFilingMode(simulated) returned nil error, want refusal")
	}
}

func TestRegistryReadsRefuseUnreadyFilingViews(t *testing.T) {
	t.Parallel()
	_, _, st := openModuleStores(t)
	seedFilingReadViews(t, st)
	c, pack := wiringPack(t)
	ports := newFilingPortsAt(st, pack, c)
	opened := newFilingOpenedPeriods(st, pack)
	ctx := t.Context()
	q := registration.FilingQuery{Taxpayer: f2oTaxpayer, TaxType: f2oTaxType, Through: "2027-01-01"}
	for _, state := range []string{"stale", "bootstrapping"} {
		if _, err := st.Exec(ctx, `UPDATE registration_view SET view_state=$1 WHERE registration_reference=$2`, state, f2oRegistration); err != nil {
			t.Fatal(err)
		}
		_, draftErr := ports.DraftReturns(ctx, q)
		_, unpostedErr := ports.UnpostedReturns(ctx, registration.UnpostedReturnsQuery{Taxpayer: q.Taxpayer, TaxType: q.TaxType})
		_, openErr := opened.OpenedThrough(ctx, c.Now(), f2oRegistration)
		_, dueErr := ports.OutstandingReturns(ctx, q)
		for name, err := range map[string]error{"draft": draftErr, "unposted": unpostedErr, "opened": openErr, "due": dueErr} {
			var conflict domain.ConflictError
			if !errors.As(err, &conflict) || conflict.Conflict().Reason != domain.ReasonRegistrationViewNotReady {
				t.Errorf("%s on %s view returned %v, want registration_view_not_ready", name, state, err)
			}
		}
	}
}
