package payments

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	refundAdoptionReference = "REF-ADOPT-1"
	refundAdoptionVoucher   = "V-ADOPT-1"
)

type senderFamilyRefundStub struct {
	facts map[string]RefundLedger
	err   error
	calls []string
}

func (s *senderFamilyRefundStub) RefundLedger(_ context.Context,
	reference string,
) (RefundLedger, error) {
	s.calls = append(s.calls, reference)
	if s.err != nil {
		return RefundLedger{}, s.err
	}
	facts, ok := s.facts[reference]
	if !ok {
		return RefundLedger{}, domain.ErrNotFound
	}
	return facts, nil
}

func refundAdoptionOfficer() auth.Principal {
	return auth.Principal{
		ID: "principal-payments", Roles: []auth.Role{RolePaymentsOfficer},
		Office: "A", Offices: []auth.Office{"A"},
	}
}

func adoptedRefundFacts(state, amount string) RefundLedger {
	return RefundLedger{
		RefundReference: refundAdoptionReference, TaxpayerReference: payoutTestTaxpayer,
		AccountReference: "ACC-1", RegistrationReference: "REG-1",
		TaxType: "vat", Currency: "example",
		Reservation: &RefundLedgerReservation{Amount: amount, State: state},
	}
}

func newRefundAdoptionFixture(t *testing.T,
	facts map[string]RefundLedger,
) (*SenderFamilyService, *Store, *senderFamilyRefundStub, PayoutAccount, time.Time) {
	t.Helper()
	pack, c := planTestPack(t)
	st := openHistoryStore(t)
	accounts := NewPayoutAccountService(PayoutAccountDeps{
		Store: st, Pack: pack, Clock: c, Registry: payoutRegistry(),
		StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
	account := createPayoutTestAccount(t, accounts)
	verifyRefundDestination(t, accounts, account.Reference)
	stub := &senderFamilyRefundStub{facts: facts}
	ledger := &senderFamilyLedgerStub{items: []WorkInFlightItem{{
		Source: Source, Kind: "refund", Reference: refundAdoptionReference,
	}}}
	svc := NewSenderFamilyService(SenderFamilyDeps{
		Store: st, Clock: c, Ledger: ledger, RefundLedger: stub, Pack: pack,
	})
	return svc, st, stub, account, c.Now().UTC()
}

func loadAdoptedRefundClaim(t *testing.T, st *Store, reference string) RefundClaim {
	t.Helper()
	var claim RefundClaim
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var loadErr error
		claim, loadErr = loadRefundClaim(ctx, tx, reference)
		return loadErr
	})
	if err != nil {
		t.Fatalf("load adopted refund %s: %v", reference, err)
	}
	return claim
}

func TestRefundFamilyTakeoverAdoptsReservedRefundAsClaim(t *testing.T) {
	t.Parallel()
	facts := map[string]RefundLedger{
		refundAdoptionReference: adoptedRefundFacts(refundLedgerActive, "200.00"),
	}
	svc, st, stub, account, instant := newRefundAdoptionFixture(t, facts)
	if _, err := svc.Takeover(t.Context(), refundAdoptionOfficer(), "req-takeover", "refund"); err != nil {
		t.Fatalf("refund takeover with open reservation: %v", err)
	}
	adoption, err := svc.Adopt(t.Context(), refundAdoptionOfficer(), "req-adopt", "refund",
		SenderFamilyAdoptionRequest{Reference: refundAdoptionReference})
	if err != nil {
		t.Fatalf("adopt reserved refund: %v", err)
	}
	if adoption.Family != "refund" || adoption.Reference != refundAdoptionReference ||
		!adoption.AdoptedAt.Equal(instant) || adoption.Revision != 1 {
		t.Fatalf("adoption = %+v", adoption)
	}
	claim := loadAdoptedRefundClaim(t, st, refundAdoptionReference)
	if claim.Reference != refundAdoptionReference || claim.TaxpayerReference != payoutTestTaxpayer ||
		claim.AccountReference != "ACC-1" || claim.TaxType != "vat" ||
		claim.PayoutAccountReference != account.Reference || claim.Amount != "200.00" ||
		claim.Currency != "example" || claim.State != refundReserved ||
		claim.RefundReference != refundAdoptionReference || claim.Revision != 1 ||
		!claim.CreatedAt.Equal(instant) {
		t.Fatalf("adopted reserved claim = %+v", claim)
	}
	entries, err := audit.ReadHistory(t.Context(), st, refundAdoptionReference)
	if err != nil || len(entries) != 1 || entries[0].Action != refundClaimAdoptedAction ||
		entries[0].TargetKind != refundClaimKind || entries[0].NextState != refundReserved {
		t.Fatalf("refund adoption history = %+v, %v", entries, err)
	}
	repeat, err := svc.Adopt(t.Context(), refundAdoptionOfficer(), "req-adopt-again", "refund",
		SenderFamilyAdoptionRequest{Reference: refundAdoptionReference})
	if err != nil || repeat != adoption || len(stub.calls) != 1 {
		t.Fatalf("repeat adoption = %+v, %v calls=%v", repeat, err, stub.calls)
	}
}

func TestRefundFamilyAdoptionImportsRaisedPayableAndSetOffs(t *testing.T) {
	t.Parallel()
	facts := adoptedRefundFacts(refundLedgerConsumed, "200.00")
	facts.VoucherNumber = refundAdoptionVoucher
	facts.SetOffs = []RefundLedgerSetOff{{
		LiabilityReference: "LIA-1", TaxType: "paye", Amount: "80.00",
	}}
	facts.Payable = &RefundLedgerPayable{Amount: "125.00", Interest: "5.00", State: refundPayableRaised}
	svc, st, _, _, _ := newRefundAdoptionFixture(t, map[string]RefundLedger{
		refundAdoptionReference: facts,
	})
	if _, err := svc.Takeover(t.Context(), refundAdoptionOfficer(), "req-takeover", "refund"); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Adopt(t.Context(), refundAdoptionOfficer(), "req-adopt", "refund",
		SenderFamilyAdoptionRequest{Reference: refundAdoptionReference}); err != nil {
		t.Fatalf("adopt raised refund: %v", err)
	}
	claim := loadAdoptedRefundClaim(t, st, refundAdoptionReference)
	if claim.State != RefundClaimStateAwaitingFunding || claim.Amount != "200.00" ||
		claim.NetResidual != "120.00" || claim.VoucherNumber != refundAdoptionVoucher {
		t.Fatalf("adopted raised claim = %+v", claim)
	}
	lines, err := loadRefundSetOffsFromStore(t, st, claim)
	if err != nil || len(lines) != 1 || lines[0].LiabilityReference != "LIA-1" ||
		lines[0].Amount != "80.00" {
		t.Fatalf("adopted set-offs = %+v, %v", lines, err)
	}
}

func loadRefundSetOffsFromStore(t *testing.T, st *Store,
	claim RefundClaim,
) ([]paymentcontract.LiabilityAmount, error) {
	t.Helper()
	var lines []paymentcontract.LiabilityAmount
	err := st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		lines, err = loadRefundSetOffs(ctx, tx, claim)
		return err
	})
	return lines, err
}

func TestRefundFamilyAdoptionErrorsAndExistingClaim(t *testing.T) {
	t.Parallel()
	facts := map[string]RefundLedger{
		refundAdoptionReference: adoptedRefundFacts(refundLedgerActive, "200.00"),
	}
	svc, st, stub, _, _ := newRefundAdoptionFixture(t, facts)
	if _, err := svc.Takeover(t.Context(), refundAdoptionOfficer(), "req-takeover", "refund"); err != nil {
		t.Fatal(err)
	}
	unknown, err := svc.Adopt(t.Context(), refundAdoptionOfficer(), "req-unknown", "refund",
		SenderFamilyAdoptionRequest{Reference: "REF-MISSING"})
	if !errors.Is(err, domain.ErrNotFound) || unknown.Reference != "" {
		t.Fatalf("unknown refund adoption = %+v, %v", unknown, err)
	}
	stub.err = errors.New("ledger unavailable")
	if _, err := svc.Adopt(t.Context(), refundAdoptionOfficer(), "req-fail", "refund",
		SenderFamilyAdoptionRequest{Reference: refundAdoptionReference}); err == nil {
		t.Fatal("ledger failure adopted a refund")
	}
	stub.err = nil
	if _, err := svc.Adopt(t.Context(), refundAdoptionOfficer(), "req-adopt", "refund",
		SenderFamilyAdoptionRequest{Reference: refundAdoptionReference}); err != nil {
		t.Fatal(err)
	}
	err = st.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return svc.adoptRefundInTx(ctx, tx, refundAdoptionOfficer(), "req-existing",
			refundAdoptionReference)
	})
	if err != nil {
		t.Fatalf("adopt existing claim: %v", err)
	}
	var claims int
	if err := st.QueryRow(t.Context(), `SELECT count(*) FROM payments.refund_claim
		WHERE reference=$1`, refundAdoptionReference).Scan(&claims); err != nil || claims != 1 {
		t.Fatalf("refund claims = %d, %v", claims, err)
	}
}

func TestRefundFamilyAdoptionRequiresVerifiedPayoutAccountAndLedger(t *testing.T) {
	t.Parallel()
	pack, c := planTestPack(t)
	st := openHistoryStore(t)
	facts := map[string]RefundLedger{
		refundAdoptionReference: adoptedRefundFacts(refundLedgerActive, "200.00"),
	}
	stub := &senderFamilyRefundStub{facts: facts}
	svc := NewSenderFamilyService(SenderFamilyDeps{
		Store: st, Clock: c, Ledger: &senderFamilyLedgerStub{}, RefundLedger: stub, Pack: pack,
	})
	if _, err := svc.Takeover(t.Context(), refundAdoptionOfficer(), "req-takeover", "refund"); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Adopt(t.Context(), refundAdoptionOfficer(), "req-adopt", "refund",
		SenderFamilyAdoptionRequest{Reference: refundAdoptionReference})
	if conflictReason(err) != domain.ReasonPayoutAccountUnverified {
		t.Fatalf("adoption without payout account = %v", err)
	}
	noLedger := NewSenderFamilyService(SenderFamilyDeps{
		Store: st, Clock: c, Ledger: &senderFamilyLedgerStub{}, Pack: pack,
	})
	if _, err := noLedger.Adopt(t.Context(), refundAdoptionOfficer(), "req-no-ledger", "refund",
		SenderFamilyAdoptionRequest{Reference: refundAdoptionReference}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("refund adoption without ledger = %v", err)
	}
	accounts := NewPayoutAccountService(PayoutAccountDeps{
		Store: st, Pack: pack, Clock: c, Registry: payoutRegistry(),
		StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
	account := createPayoutTestAccount(t, accounts)
	verifyRefundDestination(t, accounts, account.Reference)
	if _, err := svc.Adopt(t.Context(), refundAdoptionOfficer(), "req-adopt", "refund",
		SenderFamilyAdoptionRequest{Reference: refundAdoptionReference}); err != nil {
		t.Fatal(err)
	}
	stub.facts["REF-SECOND"] = RefundLedger{
		RefundReference: "REF-SECOND", TaxpayerReference: payoutTestTaxpayer,
		AccountReference: "ACC-2", TaxType: "vat", Currency: pack.Currency,
		Reservation: &RefundLedgerReservation{Amount: "10.00", State: refundLedgerActive},
	}
	_, err = svc.Adopt(t.Context(), refundAdoptionOfficer(), "req-conflict", "refund",
		SenderFamilyAdoptionRequest{Reference: "REF-SECOND"})
	if conflictReason(err) != domain.ReasonClaimAlreadyOpen {
		t.Fatalf("second open claim adoption = %v", err)
	}
}

func TestBuildAdoptedRefundRecordRejectsBadFacts(t *testing.T) {
	t.Parallel()
	pack, _ := planTestPack(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	validActive := func() RefundLedger {
		return adoptedRefundFacts(refundLedgerActive, "200.00")
	}
	validRaised := func() RefundLedger {
		facts := adoptedRefundFacts(refundLedgerConsumed, "200.00")
		facts.VoucherNumber = refundAdoptionVoucher
		facts.SetOffs = []RefundLedgerSetOff{{
			LiabilityReference: "LIA-1", TaxType: "paye", Amount: "80.00",
		}}
		facts.Payable = &RefundLedgerPayable{Amount: "125.00", Interest: "5.00", State: refundPayableRaised}
		return facts
	}
	for _, tc := range []struct {
		name   string
		change func(*RefundLedger)
	}{
		{"wrong reference", func(f *RefundLedger) { f.RefundReference = "REF-OTHER" }},
		{"missing reservation", func(f *RefundLedger) { f.Reservation = nil }},
		{"missing taxpayer", func(f *RefundLedger) { f.TaxpayerReference = " " }},
		{"missing account", func(f *RefundLedger) { f.AccountReference = "" }},
		{"missing tax type", func(f *RefundLedger) { f.TaxType = "" }},
		{"wrong currency", func(f *RefundLedger) { f.Currency = "other" }},
		{"bad reservation amount", func(f *RefundLedger) { f.Reservation.Amount = "bad" }},
		{"zero reservation amount", func(f *RefundLedger) { f.Reservation.Amount = "0.00" }},
		{"released reservation", func(f *RefundLedger) { f.Reservation.State = "released" }},
		{"raised payable with active reservation", func(f *RefundLedger) {
			*f = validRaised()
			f.Reservation.State = refundLedgerActive
		}},
		{"settled payable", func(f *RefundLedger) {
			*f = validRaised()
			f.Payable.State = "settled"
		}},
		{"blank voucher", func(f *RefundLedger) {
			*f = validRaised()
			f.VoucherNumber = " "
		}},
		{"bad payable amount", func(f *RefundLedger) {
			*f = validRaised()
			f.Payable.Amount = "bad"
		}},
		{"bad interest", func(f *RefundLedger) {
			*f = validRaised()
			f.Payable.Interest = "bad"
		}},
		{"interest over payable", func(f *RefundLedger) {
			*f = validRaised()
			f.Payable.Interest = "125.00"
		}},
		{"blank set-off reference", func(f *RefundLedger) {
			*f = validRaised()
			f.SetOffs[0].LiabilityReference = " "
		}},
		{"padded set-off reference", func(f *RefundLedger) {
			*f = validRaised()
			f.SetOffs[0].LiabilityReference = " LIA-1 "
		}},
		{"duplicate set-off", func(f *RefundLedger) {
			*f = validRaised()
			f.SetOffs = append(f.SetOffs, f.SetOffs[0])
		}},
		{"bad set-off amount", func(f *RefundLedger) {
			*f = validRaised()
			f.SetOffs[0].Amount = "bad"
		}},
		{"zero set-off amount", func(f *RefundLedger) {
			*f = validRaised()
			f.SetOffs[0].Amount = "0.00"
		}},
		{"set-off over ceiling", func(f *RefundLedger) {
			*f = validRaised()
			f.SetOffs[0].Amount = "200.01"
		}},
		{"set-off residual mismatch", func(f *RefundLedger) {
			*f = validRaised()
			f.SetOffs[0].Amount = "70.00"
		}},
	} {
		facts := validActive()
		tc.change(&facts)
		if _, err := buildAdoptedRefundRecord(pack, refundAdoptionReference, facts, now); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("%s: err = %v, want unavailable", tc.name, err)
		}
	}
	if _, err := buildAdoptedRefundRecord(nil, refundAdoptionReference, validActive(), now); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack err = %v", err)
	}
	if _, err := buildAdoptedRefundRecord(pack, refundAdoptionReference, validRaised(), now); err != nil {
		t.Fatalf("valid raised facts rejected: %v", err)
	}
}
