package payments

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/audit"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

type touristClaimIssuer struct {
	pack   *countrypack.Pack
	clock  clock.Clock
	writer *audit.Writer
}

type touristClaimIssueMeta struct {
	actor       domain.PrincipalID
	office      string
	channel     string
	correlation string
	jobRun      string
	owner       string
}

func (h touristClaimHandler) issue(ctx context.Context, input claimInput,
	actor auth.Principal,
) (TouristClaim, error) {
	var claim TouristClaim
	issuer := touristClaimIssuer{pack: h.pack, clock: h.clock, writer: h.writer}
	err := h.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		meta := touristClaimIssueMeta{owner: string(actor.ID)}
		claim, err = issueTouristClaim(ctx, tx, issuer, input, meta)
		return err
	})
	if err != nil {
		return TouristClaim{}, err
	}
	return claim, nil
}

func issueTouristClaim(ctx context.Context, tx pgx.Tx, issuer touristClaimIssuer,
	input claimInput, meta touristClaimIssueMeta,
) (TouristClaim, error) {
	claim := TouristClaim{
		Reference: "touristclaim-" + strings.ToLower(rand.Text()), State: TouristClaimStateIssued, Revision: 1,
		PlannedDeparture: input.PlannedDeparture, PayoutMode: input.PayoutMode, Invoices: input.Invoices,
		Currency: issuer.pack.Currency, VerificationCode: rand.Text(),
		IssuedAt: issuer.clock.Now().UTC().Truncate(time.Microsecond),
	}
	if err := issuer.insertClaim(ctx, tx, claim, input.TravellerDocument, meta.owner); err != nil {
		return TouristClaim{}, err
	}
	if err := insertTouristInvoices(ctx, tx, claim, input.amounts); err != nil {
		return TouristClaim{}, err
	}
	if err := issuer.recordIssue(ctx, tx, claim, meta); err != nil {
		return TouristClaim{}, err
	}
	return claim, nil
}

func (h touristClaimIssuer) insertClaim(ctx context.Context, tx pgx.Tx, claim TouristClaim,
	document, owner string,
) error {
	key := store.ProfileKey(tx)
	cipher, err := key.Seal([]byte(document))
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO payments.tourist_claim
		(reference,state,traveller_document_cipher,traveller_document_index,planned_departure,
		 payout_mode,verification_code_hash,invoice_count,currency,fractional_digits,pack_version,issued_at,
		 operator_principal)
		VALUES ($1,$2,$3,$4,$5::text::date,$6,$7,$8,$9,$10,$11,$12,$13)`,
		claim.Reference, claim.State, cipher, key.BlindIndex(touristDocumentIndex, document), claim.PlannedDeparture,
		claim.PayoutMode, key.BlindIndex(touristCodeIndex, claim.VerificationCode), len(claim.Invoices),
		claim.Currency, h.pack.FractionalDigits, h.pack.Edition, claim.IssuedAt, owner)
	return err
}

func insertTouristInvoices(ctx context.Context, tx pgx.Tx, claim TouristClaim, amounts []invoiceAmounts) error {
	// Take unique keys in a consistent order even when two operators submit
	// overlapping purchases in opposite orders. Keep the original line numbers.
	order := make([]int, len(claim.Invoices))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(i, j int) int {
		a, b := claim.Invoices[i], claim.Invoices[j]
		return cmp.Or(cmp.Compare(a.SellerRegistration, b.SellerRegistration), cmp.Compare(a.InvoiceNumber, b.InvoiceNumber), cmp.Compare(a.InvoiceDay, b.InvoiceDay))
	})
	for _, i := range order {
		line := claim.Invoices[i]
		tag, err := tx.Exec(ctx, `INSERT INTO payments.tourist_invoice
			(claim,line_number,seller_registration,invoice_number,invoice_day,spend_minor,vat_minor)
			VALUES ($1,$2,$3,$4,$5::text::date,$6,$7)
			ON CONFLICT ON CONSTRAINT tourist_invoice_claimed_once DO NOTHING`,
			claim.Reference, i+1, line.SellerRegistration, line.InvoiceNumber, line.InvoiceDay, amounts[i].spend, amounts[i].vat)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return domain.NewConflict(domain.ReasonInvoiceAlreadyClaimed, touristInvoicesPointer, "An invoice has already been claimed.")
		}
	}
	return nil
}

func (h touristClaimIssuer) recordIssue(ctx context.Context, tx pgx.Tx, claim TouristClaim,
	meta touristClaimIssueMeta,
) error {
	notice := TouristClaimIssued{SchemaID: SchemaTouristClaimIssued, SchemaVersion: 1, ClaimReference: claim.Reference,
		PlannedDeparture: claim.PlannedDeparture, PayoutMode: claim.PayoutMode, InvoiceCount: len(claim.Invoices)}
	data, err := json.Marshal(notice)
	if err != nil {
		return err
	}
	if err := appendPaymentEvent(ctx, tx, Event{ID: TouristClaimIssuedAction + ":" + claim.Reference,
		Type: TouristClaimIssuedType, Subject: claim.Reference, Time: claim.IssuedAt, Data: data}, claim.Revision); err != nil {
		return err
	}
	claim.VerificationCode = ""
	record := audit.HistoryRecord{
		Target: claim.Reference, TargetKind: touristClaimKind, TargetRevision: claim.Revision,
		Action: TouristClaimIssuedAction, NextState: claim.State, BasisReference: h.pack.Edition,
		ChangedFields: []string{fieldState, fieldTravellerDocument, fieldPlannedDeparture, fieldPayoutMode, fieldInvoices},
		Actor:         meta.actor, Office: meta.office, Channel: meta.channel, CorrelationReference: meta.correlation,
	}
	return WriteHistory(ctx, tx, h.writer, HistoryChange{Record: record, After: claim, JobRun: meta.jobRun})
}

func (h touristClaimHandler) read(ctx context.Context, event audit.Event) (TouristClaim, error) {
	var claim TouristClaim
	err := h.db.WithTx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var cipher []byte
		var scale int
		err := tx.QueryRow(ctx, `SELECT reference,state,traveller_document_cipher,
			to_char(planned_departure,'YYYY-MM-DD'),payout_mode,currency,fractional_digits,issued_at,revision,reason
			FROM payments.tourist_claim WHERE reference=$1`, event.Target).Scan(&claim.Reference, &claim.State, &cipher,
			&claim.PlannedDeparture, &claim.PayoutMode, &claim.Currency, &scale, &claim.IssuedAt, &claim.Revision, &claim.Reason)
		if errors.Is(err, pgx.ErrNoRows) {
			return domain.ErrNotFound
		}
		if err != nil {
			return err
		}
		claim.Invoices, err = readTouristInvoices(ctx, tx, claim.Reference, claim.Currency, scale)
		if err != nil {
			return err
		}
		document, err := store.ProfileKey(tx).Open(cipher)
		if err != nil {
			return err
		}
		claim.TravellerDocument = string(document)
		event.Reason = "traveller_document_read"
		return h.writer.RecordRead(ctx, tx, event)
	})
	if err != nil {
		return TouristClaim{}, err
	}
	return claim, nil
}

func readTouristInvoices(ctx context.Context, tx pgx.Tx, ref, currency string, scale int) ([]TouristInvoice, error) {
	rows, err := tx.Query(ctx, `SELECT seller_registration,invoice_number,to_char(invoice_day,'YYYY-MM-DD'),
		spend_minor,vat_minor FROM payments.tourist_invoice WHERE claim=$1 ORDER BY line_number`, ref)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TouristInvoice, error) {
		var line TouristInvoice
		var spend, vat int64
		if err := row.Scan(&line.SellerRegistration, &line.InvoiceNumber, &line.InvoiceDay, &spend, &vat); err != nil {
			return line, err
		}
		total, err := domain.NewMoney(currency, scale, spend)
		if err != nil {
			return line, err
		}
		tax, err := domain.NewMoney(currency, scale, vat)
		line.Spend, line.VAT = total.String(), tax.String()
		return line, err
	})
}
