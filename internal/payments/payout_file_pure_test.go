package payments

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
)

const (
	payoutFileTestHolder        = "Ada Lovelace"
	payoutFileTestCurrency      = "XXX"
	payoutFileTestPayer         = "XX00EXAMPLE0000000000"
	payoutFileTestAccount       = "PAYOUT000001"
	payoutFileTestSecondAccount = "PAYOUT000002"
	payoutFileTestControlSum    = "12800.50"
)

func payoutFileSpecForTest() payoutFileSpec {
	return payoutFileSpec{
		MessageID: "PBT-1", CreatedAt: time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC),
		PayingAccount: payoutFileTestPayer, Currency: payoutFileTestCurrency, Scale: 2,
		Instructions: []payoutFileInstruction{
			{EndToEndID: "RFC-PB-ONE", AmountMinor: 1250000,
				CreditorName: payoutFileTestHolder, CreditorAccount: payoutFileTestAccount,
				RemittanceText: "Refund claim RFC-PB-ONE"},
			{EndToEndID: "RFC-PB-TWO", AmountMinor: 30050,
				CreditorName: payoutFileTestHolder, CreditorAccount: payoutFileTestSecondAccount,
				RemittanceText: "Refund claim RFC-PB-TWO"},
		},
	}
}

func TestBuildPayoutFileMatchesGolden(t *testing.T) {
	t.Parallel()
	file, err := buildPayoutFile(payoutFileSpecForTest())
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/payout_batch_file.xml")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(file.Bytes, want) {
		t.Fatalf("payout file differs from golden\n--- got ---\n%s\n--- want ---\n%s", file.Bytes, want)
	}
	sum := sha256.Sum256(want)
	if file.SHA256 != hex.EncodeToString(sum[:]) || file.InstructionCount != 2 ||
		file.ControlSum != payoutFileTestControlSum {
		t.Fatalf("payout file metadata = %q %d %q", file.SHA256, file.InstructionCount, file.ControlSum)
	}
}

func TestBuildPayoutFileRejectsInvalidSpec(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*payoutFileSpec)
	}{
		{"bad paying account", func(s *payoutFileSpec) { s.PayingAccount = "lowercase" }},
		{"no instructions", func(s *payoutFileSpec) { s.Instructions = nil }},
		{"empty currency", func(s *payoutFileSpec) { s.Currency = "" }},
		{"bad currency", func(s *payoutFileSpec) { s.Currency = "XX" }},
		{"bad creditor name", func(s *payoutFileSpec) { s.Instructions[0].CreditorName = "A & B" }},
	} {
		spec := payoutFileSpecForTest()
		tc.change(&spec)
		if _, err := buildPayoutFile(spec); err == nil {
			t.Errorf("%s: buildPayoutFile succeeded", tc.name)
		}
	}
}

func TestPayoutFileSpecForBatchCopiesInstructionData(t *testing.T) {
	t.Parallel()
	row := payoutBatchRowForTest()
	instruction := payoutInstructionRowForTest()
	accounts := []payoutAccountFile{{HolderName: payoutFileTestHolder, Identifier: payoutFileTestAccount}}
	spec, err := payoutFileSpecForBatch(countrypack.PayoutsPolicy{
		PayingAccount: payoutFileTestPayer, FileCurrency: payoutFileTestCurrency,
	}, row, []storedPayoutInstruction{instruction}, accounts)
	if err != nil || spec.MessageID != row.Reference || spec.Currency != payoutFileTestCurrency ||
		spec.Scale != row.FractionalDigits || len(spec.Instructions) != 1 ||
		spec.Instructions[0].CreditorName != payoutFileTestHolder ||
		spec.Instructions[0].RemittanceText != "Refund claim RFC-1" {
		t.Fatalf("spec = %+v, err %v", spec, err)
	}
	if _, err := payoutFileSpecForBatch(countrypack.PayoutsPolicy{}, row, nil, nil); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty instructions err = %v", err)
	}
	if _, err := payoutFileSpecForBatch(countrypack.PayoutsPolicy{}, row,
		[]storedPayoutInstruction{instruction}, nil); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing account err = %v", err)
	}
	if _, err := payoutFileSpecForBatch(countrypack.PayoutsPolicy{}, row,
		[]storedPayoutInstruction{instruction}, []payoutAccountFile{{}}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("blank account err = %v", err)
	}
}

func TestPayoutBatchLimitsUseCountAndAmount(t *testing.T) {
	t.Parallel()
	pack := refundReadPack(t)
	pack.Payments.Payouts.MaxInstructions = 2
	pack.Payments.Payouts.MaxAmount = "12800.50"
	for _, tc := range []struct {
		name  string
		count int
		total int64
		large bool
	}{
		{"at limit", 2, 1280050, false},
		{"too many", 3, 100, true},
		{"too much", 2, 1280051, true},
	} {
		got, err := payoutBatchExceedsLimits(pack, tc.count, tc.total)
		if err != nil || got != tc.large {
			t.Errorf("%s: exceeds = %t, err %v; want %t", tc.name, got, err, tc.large)
		}
	}
	if _, err := payoutBatchExceedsLimits(nil, 1, 1); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("nil pack err = %v", err)
	}
	pack.Payments.Payouts.MaxInstructions = 0
	if _, err := payoutBatchExceedsLimits(pack, 1, 1); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("missing limit err = %v", err)
	}
	pack.Payments.Payouts.MaxInstructions = 2
	pack.Payments.Payouts.MaxAmount = "bad"
	if _, err := payoutBatchExceedsLimits(pack, 1, 1); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("bad max amount err = %v", err)
	}
	issue := payoutBatchTooLargeError()
	var validation *fieldValidationError
	if !errors.As(issue, &validation) || len(validation.Issues) != 1 ||
		validation.Issues[0].Pointer != "/claims" ||
		validation.Issues[0].Reason != string(domain.ReasonBatchTooLarge) {
		t.Fatalf("too large error = %v", issue)
	}
}

func TestPayoutFileViewValidatesStoredMetadata(t *testing.T) {
	t.Parallel()
	row := payoutBatchRowForTest()
	file, err := payoutFileView(row)
	if err != nil || file.Reference != row.Reference || string(file.Bytes) != string(row.FileBytes) ||
		file.SHA256 != row.FileSHA256 || file.InstructionCount != 1 || file.ControlSum != "12500.00" {
		t.Fatalf("file = %+v, err %v", file, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*storedPayoutBatch)
	}{
		{"missing bytes", func(r *storedPayoutBatch) { r.FileBytes = nil }},
		{"short digest", func(r *storedPayoutBatch) { r.FileSHA256 = "abc" }},
		{"not hex digest", func(r *storedPayoutBatch) { r.FileSHA256 = strings.Repeat("z", 64) }},
		{"zero count", func(r *storedPayoutBatch) { r.InstructionCount = 0 }},
		{"zero control sum", func(r *storedPayoutBatch) { r.ControlSumMinor = 0 }},
		{"control sum mismatch", func(r *storedPayoutBatch) { r.ControlSumMinor-- }},
		{"empty currency", func(r *storedPayoutBatch) { r.Currency = "" }},
	} {
		bad := row
		tc.change(&bad)
		if _, err := payoutFileView(bad); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("%s: err = %v, want unavailable", tc.name, err)
		}
	}
}

func TestBuildPayoutInstructionsRejectsBlankClaimReference(t *testing.T) {
	t.Parallel()
	claim := batchClaim{kind: batchClaimRefund, reference: " ", payoutAccountRef: "payout-1", amountMinor: 100}
	if _, err := buildPayoutInstructions(payoutBatchRowForTest(), []batchClaim{claim}, time.Time{}); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("blank claim reference err = %v", err)
	}
}
