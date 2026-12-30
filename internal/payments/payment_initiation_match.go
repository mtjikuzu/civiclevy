package payments

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/countrypack"
)

func (t initiatedTransfer) matches(account, reference string, amount int64) bool {
	return t.account == account && t.amount == amount && (reference == "" || reference == t.order)
}

// An open banking callback can name both a bank entry and the ID handed to
// the provider. Lock both in a stable order before looking for the first arrival.
func (s *PaymentService) recordOpenBanking(ctx context.Context, tx pgx.Tx, cmd paymentCommand,
	entry, id string, paid *Payment,
) error {
	if entry == "" {
		entry = cmd.value.Identity.ProviderReference
	}
	if id == "" {
		id = entry
	}
	transfer, err := lookupInitiation(ctx, tx, id)
	if err != nil {
		return err
	}
	keys := []string{entry}
	if transfer.order != "" {
		if transfer.channel != cmd.value.Channel || !transfer.matches(cmd.value.BankAccount, cmd.value.PaymentReference, cmd.value.AmountMinor) {
			return initiationConflict()
		}
		cmd.value.PaymentReference = transfer.order
		if id != entry {
			keys = append(keys, id)
			slices.Sort(keys)
		}
	}
	return s.recordBankIdentities(ctx, tx, cmd, keys, paid)
}

func (s *PaymentService) recordBankIdentities(ctx context.Context, tx pgx.Tx, cmd paymentCommand,
	keys []string, paid *Payment,
) error {
	var existing storedPayment
	var missing []paymentIdentity
	for _, key := range keys {
		identity := paymentIdentity{Kind: paymentIdentityBank, BankAccount: cmd.value.BankAccount, EntryReference: key}
		row, found, err := lockPaymentByIdentity(ctx, tx, identity)
		if err != nil {
			return err
		}
		if !found {
			missing = append(missing, identity)
			continue
		}
		if existing.Reference != "" && existing.Reference != row.Reference {
			return initiationConflict()
		}
		existing = row
	}
	if err := s.bookOrConfirm(ctx, tx, cmd, existing, paid); err != nil {
		return err
	}
	for _, identity := range missing {
		if err := addBankIdentity(ctx, tx, paid.Reference, identity, cmd.now); err != nil {
			return err
		}
	}
	return nil
}

// A statement may have reached the ordinary bank-transfer path before
// the provider supplied the channel. Keep the original booking and allocation.
func (s *PaymentService) bookOrConfirm(ctx context.Context, tx pgx.Tx, cmd paymentCommand,
	row storedPayment, paid *Payment,
) error {
	if row.Reference == "" {
		return s.recordPaymentTx(ctx, tx, cmd, paid)
	}
	if row.Channel != cmd.value.Channel && row.Channel != countrypack.PaymentChannelBankTransfer {
		return initiationConflict()
	}
	if cmd.value.PaymentReference != "" && row.PaymentReference != cmd.value.PaymentReference {
		return initiationConflict()
	}
	cmd.settlement = true
	cmd.value.Channel = row.Channel
	cmd.value.Identity = paymentIdentity{Kind: paymentIdentityBank, BankAccount: row.Part.BankAccount, EntryReference: row.Part.EntryReference}
	return s.useExistingPayment(ctx, tx, cmd, row, paid)
}
