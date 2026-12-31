package wiring

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
	"github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

func TestLedgerFactsPlanPositionReturnsMappedSchedule(t *testing.T) {
	t.Parallel()
	fixture, ledger, service, facts := openPaymentsLedgerFacts(t)
	payload := fixture.Handoff("PLAN-POSITION", 50000)
	setDueDates(payload, "2026-01-20")
	postPaymentsLedgerHandoff(t, ledger, fixture, service, payload)
	var account, liability string
	if err := ledger.QueryRow(t.Context(), `SELECT account_reference FROM taxpayer_account
		WHERE registration_reference=$1`, fixture.Registration).Scan(&account); err != nil {
		t.Fatal(err)
	}
	if err := ledger.QueryRow(t.Context(), `SELECT liability_reference FROM liability
		WHERE origin='return'`).Scan(&liability); err != nil {
		t.Fatal(err)
	}
	activations := accounting.PlanActivations{
		Store: ledger, Pack: fixture.Pack, Clock: fixture.Clock,
		PublishBooked: publishBooked, PublishUnwound: publishUnwound, PublishRefusal: publishRefusal,
	}
	instruction := &paymentcontract.PlanActivated{
		PlanReference: "PLAN-WIRING", AccountReference: account,
		CoveredLiabilities: []paymentcontract.LiabilityAmount{{LiabilityReference: liability, Amount: "500.00"}},
		Instalments: []paymentcontract.Instalment{{Number: 1, DueDate: "2027-01-01",
			Capital: "500.00", Interest: "0.00"}},
	}
	if err := activations.Activate(t.Context(), service, "evt-plan-wiring", instruction); err != nil {
		t.Fatal(err)
	}
	position, err := facts.PlanPosition(t.Context(), "PLAN-WIRING")
	if err != nil || position.State != "active" || position.AccountReference != account ||
		position.RegistrationReference != fixture.Registration || position.TaxpayerReference != fixture.Taxpayer ||
		position.Currency != fixture.Pack.Currency || len(position.Instalments) != 1 ||
		position.Instalments[0].LiabilityReference == "" || position.Instalments[0].Amount != "500.00" {
		t.Fatalf("plan position = %+v, %v", position, err)
	}
}

func TestPaymentsLedgerFactMapping(t *testing.T) {
	t.Parallel()
	cutoff := time.Date(2026, 2, 16, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		got  any
		want any
	}{
		{
			"refundable balance",
			paymentsRefundableBalance(accounting.ConsolidatedBalance{
				Taxpayer: "TP-1", Currency: "example", Cutoff: cutoff,
				Accounts: []accounting.BalanceSnapshot{{
					Reference: "ACC-1", Registration: "REG-1", TaxType: "vat", Office: "A",
					Credit: "500.00", ReservedCredit: "0.00", AvailableCredit: "500.00",
					NotYetDue: "75.00",
				}},
				CollectableArrears: "200.00", RefundableNetCredit: "300.00",
			}),
			payments.RefundableBalance{
				Taxpayer: "TP-1", Currency: "example", Cutoff: cutoff,
				CollectableDebt: "200.00", RefundableNetCredit: "300.00",
				Accounts: []payments.RefundableAccount{{
					AccountReference: "ACC-1", RegistrationReference: "REG-1", TaxType: "vat", Office: "A",
					Credit: "500.00", ReservedCredit: "0.00", AvailableCredit: "500.00",
					NotYetDue: "75.00",
				}},
			},
		},
		{
			"empty refundable accounts",
			paymentsRefundableBalance(accounting.ConsolidatedBalance{Taxpayer: "TP-1"}),
			payments.RefundableBalance{Taxpayer: "TP-1", Accounts: []payments.RefundableAccount{}},
		},
		{
			"reservable credit",
			paymentsReservableCredit(accounting.ReservableCredit{
				AccountReference: "ACC-1", Currency: "example",
				Reservable: "350.00", Free: "250.00", Held: "100.00",
				Credits: []accounting.ReservableCreditLot{{
					CreditReference: "CR-1", Amount: "250.00", Origin: "assessment",
					ReturnReference: "RET-1", Version: 1, Held: false,
				}},
			}),
			payments.ReservableCredit{
				AccountReference: "ACC-1", Currency: "example",
				Reservable: "350.00", Free: "250.00", Held: "100.00",
				Credits: []payments.ReservableCreditLot{{
					CreditReference: "CR-1", Amount: "250.00", Origin: "assessment",
					ReturnReference: "RET-1", Version: 1, Held: false,
				}},
			},
		},
		{
			"empty reservable credits",
			paymentsReservableCredit(accounting.ReservableCredit{AccountReference: "ACC-1"}),
			payments.ReservableCredit{AccountReference: "ACC-1", Credits: []payments.ReservableCreditLot{}},
		},
		{
			"journal lock",
			paymentsJournalLock(accounting.JournalLockFacts{Taxpayer: "TP-1", Held: true, Request: "REQ-1"}),
			payments.JournalLock{Taxpayer: "TP-1", Held: true, Request: "REQ-1"},
		},
		{
			"return credit",
			paymentsReturnCredit(accounting.ReturnCredit{
				ReturnReference: "RET-1", Version: 1, CreditReference: "CR-1", Held: true,
			}),
			payments.ReturnCredit{
				ReturnReference: "RET-1", Version: 1, CreditReference: "CR-1", Held: true,
			},
		},
		{
			"refund ledger",
			paymentsRefundLedger(accounting.RefundLedger{
				RefundReference: "REF-1", TaxpayerReference: "TP-1", AccountReference: "ACC-1",
				RegistrationReference: "REG-1", TaxType: "vat", Currency: "example", VoucherNumber: "V-1",
				Reservation: &accounting.RefundLedgerReservation{
					Amount: "200.00", State: "active",
					Credits: []accounting.RefundLedgerCredit{{
						CreditReference: "CR-1", Amount: "200.00",
						ReturnReference: "RET-1", Version: 1,
					}},
				},
				SetOffs: []accounting.RefundLedgerSetOff{{LiabilityReference: "LIA-1", TaxType: "paye", Amount: "75.00"}},
				Payable: &accounting.RefundLedgerPayable{Amount: "125.00", Interest: "1.50", State: "raised"},
			}),
			payments.RefundLedger{
				RefundReference: "REF-1", TaxpayerReference: "TP-1", AccountReference: "ACC-1",
				RegistrationReference: "REG-1", TaxType: "vat", Currency: "example", VoucherNumber: "V-1",
				Reservation: &payments.RefundLedgerReservation{
					Amount: "200.00", State: "active",
					Credits: []payments.RefundLedgerCredit{{
						CreditReference: "CR-1", Amount: "200.00",
						ReturnReference: "RET-1", Version: 1,
					}},
				},
				SetOffs: []payments.RefundLedgerSetOff{{LiabilityReference: "LIA-1", TaxType: "paye", Amount: "75.00"}},
				Payable: &payments.RefundLedgerPayable{Amount: "125.00", Interest: "1.50", State: "raised"},
			},
		},
		{
			"empty refund ledger",
			paymentsRefundLedger(accounting.RefundLedger{RefundReference: "REF-2"}),
			payments.RefundLedger{RefundReference: "REF-2", SetOffs: []payments.RefundLedgerSetOff{}},
		},
	}
	for _, tc := range cases {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s = %#v, want %#v", tc.name, tc.got, tc.want)
		}
	}
}

func TestLedgerFactsPaymentsPortRejectsUnavailableInput(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	facts := NewLedgerFacts(nil, nil)
	cutoff := time.Date(2026, 2, 16, 12, 0, 0, 0, time.UTC)
	if got, err := facts.RefundableBalance(ctx, "TP-1", cutoff); !errors.Is(err, accounting.ErrBalanceUnavailable) ||
		got.RefundableNetCredit != "" || len(got.Accounts) != 0 {
		t.Fatalf("refundable balance without store = %+v, %v", got, err)
	}
	if got, err := facts.ReservableCredit(ctx, "ACC-1"); !errors.Is(err, accounting.ErrBalanceUnavailable) ||
		got.Reservable != "" || len(got.Credits) != 0 {
		t.Fatalf("reservable credit without store = %+v, %v", got, err)
	}
	if got, err := facts.JournalLock(ctx, "TP-1"); !errors.Is(err, accounting.ErrBalanceUnavailable) ||
		got.Held || got.Request != "" {
		t.Fatalf("journal lock without store = %+v, %v", got, err)
	}
	if got, err := facts.ReturnCredit(ctx, "RET-1", 1); !errors.Is(err, accounting.ErrBalanceUnavailable) ||
		got.CreditReference != "" || got.Held {
		t.Fatalf("return credit without store = %+v, %v", got, err)
	}
	if got, err := facts.OpenLiabilities(ctx, "", 10); !errors.Is(err, accounting.ErrBalanceUnavailable) ||
		len(got.Liabilities) != 0 || got.NextCursor != "" {
		t.Fatalf("open liabilities without store = %+v, %v", got, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := facts.RefundableBalance(cancelled, "TP-1", cutoff); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled refundable balance = %v", err)
	}
	if _, err := facts.OpenLiabilities(cancelled, "", 10); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled open liabilities = %v", err)
	}
}

func TestPaymentsPlanFactsMapping(t *testing.T) {
	t.Parallel()
	cutoff := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	until := cutoff.AddDate(0, 1, 0)
	cases := []struct {
		name string
		got  any
		want any
	}{
		{
			"plan facts",
			paymentsPlanFacts(accounting.PlanFacts{
				AccountReference: "ACC-1", RegistrationReference: "REG-1",
				TaxpayerReference: "TP-1", TaxType: "vat", Currency: "example",
				Cutoff: cutoff, Revision: 4, ActivePlan: "PLAN-1", Unpaid: true,
				NotYetDue: "75.00", PriorDefaults: 1,
				Liabilities: []accounting.PlanFactLiability{{
					LiabilityReference: "LIA-1", Origin: "plan", PlanReference: "PLAN-1",
					DueDate: "2026-12-01", OpenByComponent: map[string]string{"RPPISTL": "100.00"},
				}},
				Holds: []accounting.PlanFactHold{{
					HoldReference: "PLAN-1", Source: "urn:civiclevy:payments", Kind: "plan",
					StopsPenalty: true, StopsCollection: true, EffectiveFrom: cutoff, EffectiveTo: &until,
				}},
			}),
			payments.PlanFacts{
				AccountReference: "ACC-1", RegistrationReference: "REG-1",
				TaxpayerReference: "TP-1", TaxType: "vat", Currency: "example",
				Cutoff: cutoff, Revision: 4, ActivePlan: "PLAN-1", Unpaid: true,
				NotYetDue: "75.00", PriorDefaults: 1,
				Liabilities: []payments.PlanLiability{{
					LiabilityReference: "LIA-1", Origin: "plan", PlanReference: "PLAN-1",
					DueDate: "2026-12-01", OpenByComponent: map[string]string{"RPPISTL": "100.00"},
				}},
				Holds: []payments.PlanHold{{
					HoldReference: "PLAN-1", Source: "urn:civiclevy:payments", Kind: "plan",
					StopsPenalty: true, StopsCollection: true, EffectiveFrom: cutoff, EffectiveTo: &until,
				}},
			},
		},
		{
			"empty plan facts",
			paymentsPlanFacts(accounting.PlanFacts{AccountReference: "ACC-1"}),
			payments.PlanFacts{AccountReference: "ACC-1",
				Liabilities: []payments.PlanLiability{}, Holds: []payments.PlanHold{}},
		},
		{
			"plan position",
			paymentsPlanPosition(accounting.PlanPosition{
				AccountReference: "ACC-1", RegistrationReference: "REG-1",
				TaxpayerReference: "TP-1", TaxType: "vat", Currency: "example",
				State: "active",
				Instalments: []accounting.PlanInstalment{{
					Number: 1, LiabilityReference: "LIA-1", DueDate: "2027-01-01",
					Amount: "500.00", State: "open",
				}},
			}),
			payments.PlanPosition{
				AccountReference: "ACC-1", RegistrationReference: "REG-1",
				TaxpayerReference: "TP-1", TaxType: "vat", Currency: "example",
				State: "active",
				Instalments: []payments.PlanInstalmentFact{{
					Number: 1, LiabilityReference: "LIA-1", DueDate: "2027-01-01",
					Amount: "500.00", State: "open",
				}},
			},
		},
		{
			"open liabilities",
			paymentsOpenLiabilityPage(accounting.OpenLiabilityPage{
				Liabilities: []accounting.OpenLiability{{
					LiabilityReference: "LIAB-1", AccountReference: "ACC-1",
					RegistrationReference: "REG-1", TaxType: "vat", Currency: "example",
					Origin: "return", PeriodStart: "2026-01-01", PeriodEnd: "2026-03-31",
					DueDate: "2026-04-24", Settlement: "open",
					OpenByComponent: map[string]string{"TAXLB": "1200.00"}, Revision: 4,
				}},
				NextCursor: "after-liab-1",
			}),
			payments.OpenLiabilityPage{
				Liabilities: []payments.OpenLiability{{
					LiabilityReference: "LIAB-1", AccountReference: "ACC-1",
					RegistrationReference: "REG-1", TaxType: "vat", Currency: "example",
					Origin: "return", PeriodStart: "2026-01-01", PeriodEnd: "2026-03-31",
					DueDate: "2026-04-24", Settlement: "open",
					OpenByComponent: map[string]string{"TAXLB": "1200.00"}, Revision: 4,
				}},
				NextCursor: "after-liab-1",
			},
		},
		{
			"empty open liabilities",
			paymentsOpenLiabilityPage(accounting.OpenLiabilityPage{}),
			payments.OpenLiabilityPage{Liabilities: []payments.OpenLiability{}},
		},
	}
	for _, tc := range cases {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s = %#v, want %#v", tc.name, tc.got, tc.want)
		}
	}
}

func TestPaymentsArrearsReportMapping(t *testing.T) {
	t.Parallel()
	cutoff := time.Date(2026, 3, 31, 12, 0, 0, 0, time.UTC)
	to := 365
	cases := []struct {
		name string
		got  any
		want any
	}{
		{
			"arrears report",
			paymentsArrearsReport(accounting.ArrearsReport{
				ReportView: accounting.ReportView{
					Currency: "example", Cutoff: cutoff, FlowMonth: "2026-03",
					AgeBands: []accounting.ReportAgeBand{
						{Code: "0-365", FromDays: 0, ToDays: &to},
						{Code: "over-365", FromDays: 366},
					},
					Stock: []accounting.ReportStockRow{{
						TaxType: "vat", AgeBand: "over-365",
						Category: "collectable", Amount: "40000.00",
					}},
					Total: "40000.00",
				},
				Period: "2026-03", PeriodState: "closed",
				RevenueByTreasuryCode: map[string]string{"11": "1000000.00"},
			}),
			payments.ArrearsReport{
				Currency: "example", Cutoff: cutoff, Period: "2026-03",
				PeriodState: "closed", Total: "40000.00",
				AgeBands: []payments.ArrearsAgeBand{
					{Code: "0-365", FromDays: 0, ToDays: &to},
					{Code: "over-365", FromDays: 366},
				},
				Stock: []payments.ArrearsStockRow{{
					TaxType: "vat", AgeBand: "over-365",
					Category: "collectable", Amount: "40000.00",
				}},
				RevenueByTreasuryCode: map[string]string{"11": "1000000.00"},
			},
		},
		{
			"empty arrears report",
			paymentsArrearsReport(accounting.ArrearsReport{}),
			payments.ArrearsReport{
				AgeBands: []payments.ArrearsAgeBand{},
				Stock:    []payments.ArrearsStockRow{},
			},
		},
	}
	for _, tc := range cases {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("%s = %#v, want %#v", tc.name, tc.got, tc.want)
		}
	}
}

func TestPaymentsLedgerFactsRefundableBalance(t *testing.T) {
	t.Parallel()
	fixture, ledger, service, facts := openPaymentsLedgerFacts(t)
	credit := fixture.Handoff("P0H-CREDIT", -50000)
	setDueDates(credit, "2026-01-20")
	postPaymentsLedgerHandoff(t, ledger, fixture, service, credit)
	debt := fixture.Handoff("P0H-DEBT", 20000)
	debt["handoff_reference"] = "HO-P0H-DEBT"
	debt["tax_type"], debt["return_type"] = "paye", "paye_monthly"
	setDueDates(debt, "2026-01-25")
	postPaymentsLedgerHandoff(t, ledger, fixture, service, debt)

	balance, err := facts.RefundableBalance(t.Context(), fixture.Taxpayer, fixture.Clock.Now())
	if err != nil || balance.Taxpayer != fixture.Taxpayer ||
		balance.CollectableDebt != "200.00" || balance.RefundableNetCredit != "300.00" ||
		len(balance.Accounts) != 2 {
		t.Fatalf("refundable balance = %+v, %v", balance, err)
	}
	accounts := map[string]payments.RefundableAccount{}
	for _, account := range balance.Accounts {
		accounts[account.TaxType] = account
	}
	if vat := accounts["vat"]; vat.Credit != "500.00" || vat.AvailableCredit != "500.00" || vat.NotYetDue != "0.00" {
		t.Fatalf("vat refundable account = %+v", vat)
	}
	if paye := accounts["paye"]; paye.Credit != "0.00" || paye.AvailableCredit != "0.00" {
		t.Fatalf("paye refundable account = %+v", paye)
	}
	missing, err := facts.RefundableBalance(t.Context(), "TP-UNKNOWN", fixture.Clock.Now())
	if err == nil || missing.RefundableNetCredit != "" || len(missing.Accounts) != 0 {
		t.Fatalf("unknown taxpayer refundable balance = %+v, %v", missing, err)
	}
}

func TestPaymentsLedgerFactsReservableCredit(t *testing.T) {
	t.Parallel()
	fixture, ledger, service, facts := openPaymentsLedgerFacts(t)
	free := fixture.Handoff("P0H-FREE", -25000)
	setDueDates(free, "2026-01-20")
	postPaymentsLedgerHandoff(t, ledger, fixture, service, free)
	held := fixture.Handoff("P0H-HELD", -10000)
	held["refund_verify_hold"] = true
	setDueDates(held, "2026-01-20")
	postPaymentsLedgerHandoff(t, ledger, fixture, service, held)

	var account string
	if err := ledger.QueryRow(t.Context(),
		`SELECT account_reference FROM taxpayer_account WHERE tax_type='vat'`).Scan(&account); err != nil {
		t.Fatal(err)
	}
	credit, err := facts.ReservableCredit(t.Context(), account)
	if err != nil || credit.Free != "250.00" || credit.Held != "100.00" ||
		credit.Reservable != "350.00" || len(credit.Credits) != 2 {
		t.Fatalf("reservable credit = %+v, %v", credit, err)
	}
	lots := map[string]payments.ReservableCreditLot{}
	for _, lot := range credit.Credits {
		lots[lot.ReturnReference] = lot
	}
	assertPaymentCreditLot(t, lots["P0H-FREE"], "250.00", false)
	assertPaymentCreditLot(t, lots["P0H-HELD"], "100.00", true)
	for _, lot := range credit.Credits {
		returned, err := facts.ReturnCredit(t.Context(), lot.ReturnReference, lot.Version)
		if err != nil || returned.CreditReference != lot.CreditReference || returned.Held != lot.Held {
			t.Fatalf("return credit for %s = %+v, %v; lot = %+v", lot.ReturnReference, returned, err, lot)
		}
	}
	lock, err := facts.JournalLock(t.Context(), fixture.Taxpayer)
	if err != nil || lock.Taxpayer != fixture.Taxpayer || lock.Held || lock.Request != "" {
		t.Fatalf("journal lock = %+v, %v", lock, err)
	}
	empty, err := facts.ReservableCredit(t.Context(), "ACC-UNKNOWN")
	if err == nil || empty.Reservable != "" || len(empty.Credits) != 0 {
		t.Fatalf("unknown account reservable credit = %+v, %v", empty, err)
	}
}

func openPaymentsLedgerFacts(t *testing.T) (acctest.Fixtures, *store.Store, *accounting.Service, *LedgerFacts) {
	t.Helper()
	_, _, _, ledger := openAccountingModuleStores(t)
	fixture := acctest.New(t)
	if err := accounting.LoadChart(t.Context(), ledger, fixture.Pack.Accounting.Chart); err != nil {
		t.Fatal(err)
	}
	service, err := accountingMovements(ledger, fixture.Clock, fixture.Pack)
	if err != nil {
		t.Fatal(err)
	}
	return fixture, ledger, service, NewLedgerFacts(ledger, fixture.Pack)
}

func postPaymentsLedgerHandoff(t *testing.T, ledger *store.Store, fixture acctest.Fixtures,
	service *accounting.Service, payload acctest.Payload,
) {
	t.Helper()
	intake := accounting.HandoffIntake{Pack: fixture.Pack, Clock: fixture.Clock}
	applyNoticeHandoff(t, ledger, intake, service, payload)
}

func setDueDates(payload acctest.Payload, day string) {
	payload["due_date"], payload["statutory_due_date"] = day, day
}

func assertPaymentCreditLot(t *testing.T, lot payments.ReservableCreditLot, amount string, held bool) {
	t.Helper()
	if lot.Amount != amount || lot.Held != held || lot.CreditReference == "" ||
		lot.Origin != "assessment" || lot.Version != 1 {
		t.Fatalf("reservable lot = %+v, want amount %s held %t", lot, amount, held)
	}
}
