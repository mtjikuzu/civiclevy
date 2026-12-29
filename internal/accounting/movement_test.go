package accounting

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const (
	testAssessment         = "assessment"
	testAssessmentReversal = "assessment_reversal"
	testFiling             = "urn:civiclevy:filing"
	testPayments           = "urn:civiclevy:payments"
	testAccounting         = "urn:civiclevy:accounting"
)

func TestMovementStartupRejectsInvalidHandlers(t *testing.T) {
	t.Parallel()
	handle := func(context.Context, MovementInstruction) error { return nil }
	assessment := MovementHandler{Kind: testAssessment, Handle: handle}
	hasRule := func(kind string) bool { return kind == testAssessment }
	for _, tc := range []struct {
		name     string
		handlers []MovementHandler
		want     string
	}{
		{"duplicate", []MovementHandler{assessment, assessment}, "duplicate"},
		{"missing rule", []MovementHandler{assessment, {Kind: testAssessmentReversal, Handle: handle}}, "posting rule"},
		{"missing handler", []MovementHandler{{Kind: testAssessment}}, "nil"},
		{"unknown kind", []MovementHandler{{Kind: "invented", Handle: handle}}, "kind_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			service, err := NewService(hasRule, tc.handlers...)
			kind := tc.handlers[len(tc.handlers)-1].Kind
			if service != nil || err == nil || !strings.Contains(err.Error(), kind) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("startup = %v, %v, want failure naming %q and %q", service, err, kind, tc.want)
			}
		})
	}
}

func TestMovementRefusedBeforeHandler(t *testing.T) {
	t.Parallel()
	if ErrSourceNotAuthorised.Error() != "source_not_authorised" || ErrKindUnknown.Error() != "kind_unknown" {
		t.Fatal("unexpected movement refusal reasons")
	}
	handler := MovementHandler{Kind: testAssessment, Handle: func(context.Context, MovementInstruction) error {
		t.Fatal("refused instruction reached the handler")
		return nil
	}}
	service, err := NewService(func(string) bool { return true }, handler)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		kind, source string
		reason       error
	}{
		{testAssessment, testPayments, ErrSourceNotAuthorised},
		{testAssessment, "", ErrSourceNotAuthorised},
		{"invented", testFiling, ErrKindUnknown},
		{"payment", testPayments, ErrKindUnknown},
		{"payment", testFiling, ErrSourceNotAuthorised},
	} {
		instruction := MovementInstruction{Kind: tc.kind, Source: tc.source}
		if err := service.DispatchMovement(t.Context(), instruction); !errors.Is(err, tc.reason) {
			t.Errorf("dispatch %+v = %v, want %s", instruction, err, tc.reason)
		}
	}
}

func TestMovementDispatchUsesOnlyTheAuthorisedHandler(t *testing.T) {
	t.Parallel()
	wantErr := errors.New("handler failed")
	var calls []string
	handler := func(kind string) MovementHandler {
		return MovementHandler{Kind: kind, Handle: func(_ context.Context, in MovementInstruction) error {
			calls = append(calls, kind)
			if in.Kind != kind || in.Source != testFiling {
				t.Errorf("handler %q got %+v", kind, in)
			}
			return wantErr
		}}
	}
	service, err := NewService(func(string) bool { return true }, handler(testAssessment), handler(testAssessmentReversal))
	if err != nil {
		t.Fatal(err)
	}
	instruction := MovementInstruction{Kind: testAssessmentReversal, Source: testFiling}
	if err := service.DispatchMovement(t.Context(), instruction); !errors.Is(err, wantErr) {
		t.Errorf("dispatch = %v, want handler error", err)
	}
	if len(calls) != 1 || calls[0] != instruction.Kind {
		t.Errorf("handlers called = %v, want only %q", calls, instruction.Kind)
	}
}

func TestMovementReversalPairsAndSources(t *testing.T) {
	t.Parallel()
	service, err := NewService(nil)
	if err != nil {
		t.Fatal(err)
	}
	forward := map[string][]string{
		testFiling:   {testAssessment},
		testPayments: {"payment", "non_tax_receipt", "refund", "refund_agency_offset", "refund_interest", "tourist_refund", "verification_deposit", "plan_capital", "plan_interest"},
		testAccounting: {"allocation", "reallocation", "interest", "late_payment_penalty", "late_filing_penalty",
			"penalty", "waiver", "adjustment", "write_off", "suspense_clearance", "dishonour_penalty",
			"set_off", "ledger_voucher", "fx_difference", "impairment", "plan_interest_recognition"},
	}
	for source, kinds := range forward {
		for _, kind := range kinds {
			inverse := kind + "_reversal"
			if kind == "write_off" {
				inverse = "write_off_reinstatement"
			}
			checkMovement(t, service, kind, source, inverse)
			checkMovement(t, service, inverse, source, "")
		}
	}
	checkMovement(t, service, "closing", testAccounting, "")
	if len(service.movements) != 53 {
		t.Errorf("got %d movement kinds, want 26 pairs and closing", len(service.movements))
	}
}

func checkMovement(t *testing.T, service *Service, kind, source, inverse string) {
	t.Helper()
	if got := service.movements[kind].source; got != source {
		t.Errorf("source of %s = %q, want %q", kind, got, source)
	}
	if got, ok := service.ReversalKind(kind); got != inverse || ok != (inverse != "") {
		t.Errorf("reversal of %s = %q, %t, want %q", kind, got, ok, inverse)
	}
}
