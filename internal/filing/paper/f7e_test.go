package paper

import (
	"net/http"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func f7eAssertDocumentState(t *testing.T, env *f7bEnv, view DocumentView,
	wantState string,
) {
	t.Helper()
	if view.State != wantState || view.Batch != "" {
		t.Fatalf("created document state/batch = %q/%q, want %q/empty",
			view.State, view.Batch, wantState)
	}
	read := f7bDecodeDocument(t, f7bGet(t, env.handler, f7bIntake(),
		http.MethodGet, view.Reference), http.StatusOK)
	if read.Reference != view.Reference || read.State != wantState ||
		read.CaptureMode != view.CaptureMode || read.Batch != "" {
		t.Fatalf("read document = %+v, want state %q for mode %q",
			read, wantState, view.CaptureMode)
	}
	var stored string
	if err := env.st.QueryRow(t.Context(),
		`SELECT state FROM paper_document WHERE reference = $1`, view.Reference).
		Scan(&stored); err != nil {
		t.Fatalf("read stored document state: %v", err)
	}
	if stored != wantState {
		t.Fatalf("stored document state = %q, want %q", stored, wantState)
	}
}

func f7eAssertDocumentCounts(t *testing.T, env *f7bEnv, want int) {
	t.Helper()
	var docs, receipts, events, history, filed int
	if err := env.st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM paper_document),
		(SELECT count(*) FROM filing_receipt),
		(SELECT count(*) FROM outbox),
		(SELECT count(*) FROM obligation_history),
		(SELECT count(*) FROM obligation WHERE state = 'filed')`).
		Scan(&docs, &receipts, &events, &history, &filed); err != nil {
		t.Fatalf("count paper rows: %v", err)
	}
	if docs != want || receipts != want || events != want ||
		history != want || filed != want {
		t.Fatalf("counts = docs %d receipts %d events %d history %d filed %d, want %d each",
			docs, receipts, events, history, filed, want)
	}
}

func TestF7eRoutesFrontCaptureToInCaptureAndLeavesDoubleForBatch(t *testing.T) {
	t.Parallel()
	env := newF7bEnv(t, nil)
	tin := f7bValidTIN(t, env.pack)
	f7bSeedOpen(t, env, tin)
	f7bSeedObligation(t, env.st, "ob-income", "typereg-1", "2026-01-01", "2026-01-01", "open")
	if _, err := env.st.Exec(t.Context(),
		`UPDATE obligation SET return_type = 'income_annual' WHERE reference = 'ob-income'`); err != nil {
		t.Fatalf("set income obligation return type: %v", err)
	}

	vat := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(),
		f7bBody(t, tin, "vat_monthly", "2026-12-01", f7bStampDate, "A"),
		"f7e-vat-double"), http.StatusCreated)
	if vat.CaptureMode != countrypack.CaptureModeDouble {
		t.Fatalf("VAT capture mode = %q, want double", vat.CaptureMode)
	}
	f7eAssertDocumentState(t, env, vat, DocumentStateReceived)

	front := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(),
		f7cBody(t, tin, []any{f7cAttachment(f7cAuditedStatements, "EVID-F7E", f7cDigest)}),
		"f7e-income-front"), http.StatusCreated)
	if front.CaptureMode != countrypack.CaptureModeFront {
		t.Fatalf("income capture mode = %q, want front", front.CaptureMode)
	}
	f7eAssertDocumentState(t, env, front, DocumentStateInCapture)

	if vat.Reference == front.Reference || vat.Receipt.Reference == front.Receipt.Reference {
		t.Fatalf("documents or receipts collided: %q/%q %q/%q",
			vat.Reference, front.Reference, vat.Receipt.Reference, front.Receipt.Reference)
	}
	f7eAssertDocumentCounts(t, env, 2)
}

func TestF7eSingleAndBarcodeWaitForBatchOrDecodedPayload(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, mode, key string
	}{
		{name: "single", mode: countrypack.CaptureModeSingle, key: "f7e-vat-single"},
		{name: "barcode", mode: countrypack.CaptureModeBarcode, key: "f7e-vat-barcode"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := newF7bEnv(t, f7ePackWithCaptureMode(t, tc.mode))
			tin := f7bValidTIN(t, env.pack)
			f7bSeedOpen(t, env, tin)

			view := f7bDecodeDocument(t, f7bPost(t, env.handler, f7bIntake(),
				f7bBody(t, tin, "vat_monthly", "2026-12-01", f7bStampDate, "A"),
				tc.key), http.StatusCreated)
			if view.CaptureMode != tc.mode {
				t.Fatalf("capture mode = %q, want %q", view.CaptureMode, tc.mode)
			}
			f7eAssertDocumentState(t, env, view, DocumentStateReceived)
			f7eAssertDocumentCounts(t, env, 1)
		})
	}
}

func f7ePackWithCaptureMode(t *testing.T, mode string) *countrypack.Pack {
	t.Helper()
	base := f7bPack(t)
	copied := *base
	copied.Filing.ReturnTypes = append([]countrypack.ReturnType(nil),
		base.Filing.ReturnTypes...)
	found := false
	for i := range copied.Filing.ReturnTypes {
		if copied.Filing.ReturnTypes[i].Code == "vat_monthly" {
			copied.Filing.ReturnTypes[i].CaptureMode = mode
			found = true
		}
	}
	if !found {
		t.Fatal("vat_monthly return type not in pack")
	}
	return &copied
}
