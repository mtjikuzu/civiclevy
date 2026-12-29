package paymentcontract

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mtjikuzu/civiclevy/internal/domain"
)

func TestBuildPaymentClearedNormalisesAndOrders(t *testing.T) {
	t.Parallel()
	settled := "10"
	in := Message{Message: ActionPaymentCleared, Evidence: Evidence{
		PaymentReference: "PAY-7", Amount: "12.3", SettledAmount: &settled, Currency: "example",
		ValueDate: "2026-12-11", Channel: "cash", BankAccount: "BANK-1",
		Target: &Target{PlanReference: "PLAN-1"},
	}}
	p, issues := BuildPaymentCleared(in, 2)
	if len(issues) != 0 || p.Amount != "12.30" || p.SettledAmount == nil || *p.SettledAmount != "10.00" ||
		p.SchemaID != SchemaPaymentCleared || p.SchemaVersion != 1 || p.Subject() != "PAY-7" ||
		*p.Marker() != domain.VersionOne(SchemaPaymentCleared) || !Valid(p) {
		t.Fatalf("payment = %+v, issues=%v", p, issues)
	}
	reg := &Target{RegistrationReference: "REG-1", TaxType: "vat"}
	in.Target = reg
	in.SettledAmount = nil
	in.Amount = "12"
	withRegistration, issues := BuildPaymentCleared(in, 0)
	if len(issues) != 0 || withRegistration.Amount != "12" || withRegistration.Subject() != "REG-1" || !Valid(withRegistration) {
		t.Fatalf("registration payment = %+v, issues=%v", withRegistration, issues)
	}
}

func TestBuildPaymentClearedRejectsInvalidFields(t *testing.T) {
	t.Parallel()
	if _, issues := BuildPaymentCleared(Message{Message: "other"}, 2); len(issues) != 1 ||
		issues[0].Pointer != "/message" || issues[0].Reason != "message_unknown" {
		t.Fatalf("wrong action = %+v", issues)
	}
	if _, issues := BuildPaymentCleared(Message{Message: ActionPaymentCleared}, 2); len(issues) != 6 {
		t.Fatalf("missing fields = %+v", issues)
	}
	assertClearedIssue := func(name string, in Message, scale int, pointer, reason string) {
		t.Helper()
		_, issues := BuildPaymentCleared(in, scale)
		for _, issue := range issues {
			if issue.Pointer == pointer && issue.Reason == reason {
				return
			}
		}
		t.Errorf("%s: issues = %+v, want %s %s", name, issues, pointer, reason)
	}
	base := func() Message {
		return Message{Message: ActionPaymentCleared, Evidence: Evidence{
			PaymentReference: "PAY-7", Amount: "12.30", Currency: "example",
			ValueDate: "2026-12-11", Channel: "cash", BankAccount: "BANK-1",
		}}
	}
	badDate := base()
	badDate.ValueDate = "2026-02-31"
	assertClearedIssue("bad date", badDate, 2, "/value_date", "date_invalid")
	for _, target := range []Target{{RegistrationReference: "REG-1"}, {Purpose: "advance"},
		{Purpose: "non_tax"}, {Purpose: "instalment", RevenueCode: "fees"}, {PeriodStart: "2026-01-01"}} {
		badTarget := base()
		badTarget.Target = &target
		assertClearedIssue("bad target", badTarget, 2, "/target", "target_invalid")
	}
	nonTax := base()
	nonTax.Target = &Target{Purpose: PurposeNonTax, RevenueCode: "fees"}
	if payment, issues := BuildPaymentCleared(nonTax, 2); len(issues) != 0 ||
		payment.Target == nil || payment.Target.RevenueCode != "fees" || !Valid(payment) {
		t.Errorf("non-tax target = %+v, issues = %+v", payment, issues)
	}
	zero := base()
	zero.Amount = "0"
	assertClearedIssue("zero amount", zero, 2, "/amount", "amount_scale_invalid")
	precision := base()
	precision.Amount = "12.301"
	assertClearedIssue("precision amount", precision, 2, "/amount", "amount_scale_invalid")
	settledZero := base()
	settled := "0"
	settledZero.SettledAmount = &settled
	assertClearedIssue("zero settled", settledZero, 2, "/settled_amount", "amount_scale_invalid")
	settledPrecision := base()
	settled = "1.001"
	settledPrecision.SettledAmount = &settled
	assertClearedIssue("precision settled", settledPrecision, 2, "/settled_amount", "amount_scale_invalid")
}

func TestPaymentClearedValidationAndFixture(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "api", "testdata", "payments", "payment_cleared.json"))
	if err != nil {
		t.Fatal(err)
	}
	var p PaymentCleared
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatal(err)
	}
	if p.Subject() != "CLREG-0000000000000001" || !Valid(p) || *p.Marker() != domain.VersionOne(SchemaPaymentCleared) {
		t.Fatalf("fixture payment = %+v", p)
	}
	read, err := ReadPaymentCleared(data)
	if err != nil || !reflect.DeepEqual(read, p) {
		t.Fatalf("read fixture = %+v, %v", read, err)
	}
	invalid := p
	invalid.ValueDate = "2026-02-31"
	invalid.SettledAmount = new(string)
	*invalid.SettledAmount = "0"
	invalid.Target = &Target{RegistrationReference: "REG-1"}
	if Valid(invalid) {
		t.Fatal("invalid payment validated")
	}
	empty := PaymentCleared{SchemaID: SchemaPaymentCleared, SchemaVersion: 1}
	if Valid(empty) {
		t.Fatal("empty payment validated")
	}
	noTarget := p
	noTarget.Target = nil
	noTarget.PaymentReference = "PAY-8"
	if noTarget.Subject() != "PAY-8" {
		t.Fatalf("subject = %q", noTarget.Subject())
	}
}
