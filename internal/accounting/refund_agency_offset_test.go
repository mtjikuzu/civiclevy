package accounting

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/accounting/acctest"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/paymentcontract"
)

const (
	agencyTestCode      = "example_agency"
	agencyPayableChart  = "2310"
	agencyClaimOne      = "CLAIM-1"
	agencyClaimTwo      = "CLAIM-2"
	agencyPayableAmount = "12500.00"
	agencyPayableMinor  = 12500_00
)

func agencyOffsetInstruction(claim, amount string) *paymentcontract.RefundAgencyOffset {
	return &paymentcontract.RefundAgencyOffset{
		Refund:               paymentcontract.Refund{RefundReference: refundReference},
		AgencyCode:           agencyTestCode,
		AgencyClaimReference: claim,
		Amount:               amount,
	}
}

func agencyOffsetPayable(t *testing.T) (assessmentFixture, RefundReservations, *refundReplies) {
	t.Helper()
	f, p := creditReallocationSetup(t)
	p.post(t, p.Handoff(refundGrant, -agencyPayableMinor))
	replies := &refundReplies{}
	s := replies.receiver(f.service)
	in := reserveRefundForSetOff(t, p, s, agencyPayableAmount)
	if _, err := s.Approve(t.Context(), p.service, approvalEvent, in); err != nil {
		t.Fatal(err)
	}
	assertReady(t, *replies, agencyPayableAmount, 0)
	return p, s, replies
}

func TestRefundAgencyOffsetLowersPayableAndListsOffsets(t *testing.T) {
	t.Parallel()
	p, s, replies := agencyOffsetPayable(t)
	ctx := t.Context()
	first := agencyOffsetInstruction(agencyClaimOne, "2000.00")
	if err := s.OffsetAgency(ctx, p.service, "offset-1", first); err != nil {
		t.Fatal(err)
	}
	if err := s.OffsetAgency(ctx, p.service, "offset-replay", first); err != nil {
		t.Fatal(err)
	}
	want := []RefundOffset{{AgencyCode: agencyTestCode, AgencyClaimReference: agencyClaimOne, Amount: "2000.00"}}
	requireOffsetReply(t, replies.offsets, 1, "10500.00", want)
	assertAgencyOffsetJournal(t, p, agencyClaimOne, 2000_00, 10500_00)
	if err := s.OffsetAgency(ctx, p.service, "changed", agencyOffsetInstruction(agencyClaimOne, "2001.00")); err != nil {
		t.Fatal(err)
	}
	requireOffsetRefusal(t, replies, "instruction_reference_conflict", agencyClaimOne)

	second := agencyOffsetInstruction(agencyClaimTwo, "500.00")
	if err := s.OffsetAgency(ctx, p.service, "offset-2", second); err != nil {
		t.Fatal(err)
	}
	want = append(want, RefundOffset{AgencyCode: agencyTestCode, AgencyClaimReference: agencyClaimTwo, Amount: "500.00"})
	requireOffsetReply(t, replies.offsets[1:], 1, "10000.00", want)
	assertAgencyOffsetTotals(t, p, 2, 10000_00)
}

func requireOffsetReply(t *testing.T, got []RefundOffsetApplied, count int, payable string, want []RefundOffset) {
	t.Helper()
	if len(got) != count {
		t.Fatalf("offset replies = %d, want %d: %+v", len(got), count, got)
	}
	reply := got[len(got)-1]
	if reply.Schema() != domain.VersionOne("RefundOffsetApplied") || reply.RefundReference != refundReference ||
		reply.Payable != payable || !slices.Equal(reply.Offsets, want) {
		t.Fatalf("offset reply = %+v, want payable %s offsets %+v", reply, payable, want)
	}
}

func requireOffsetRefusal(t *testing.T, replies *refundReplies, reason, reference string) {
	t.Helper()
	if len(replies.refused) != 1 || replies.refused[0].Reason != reason ||
		replies.refused[0].Reference != reference || replies.refused[0].Message != RefundAgencyOffsetKind {
		t.Fatalf("offset refusal = %+v, want %s for %s", replies.refused, reason, reference)
	}
	replies.refused = nil
}

func assertAgencyOffsetJournal(t *testing.T, p assessmentFixture, claim string, amount, payable int64) {
	t.Helper()
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM ledger_entry WHERE source='urn:civiclevy:payments'
			AND kind='refund_agency_offset' AND business_reference=$1)=1 AND
		(SELECT count(*) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
			WHERE e.kind='refund_agency_offset' AND l.amount_minor=$2
			AND l.account_id IS NULL AND l.credit_id IS NULL AND l.bank_account='')=2 AND
		(SELECT count(*) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
			WHERE e.kind='refund_agency_offset' AND l.line_no=1 AND l.side='debit'
			AND l.ledger_account='2300' AND l.amount_minor=$2)=1 AND
		(SELECT count(*) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
			WHERE e.kind='refund_agency_offset' AND l.line_no=2 AND l.side='credit'
			AND l.ledger_account=$3 AND l.amount_minor=$2)=1 AND
		(SELECT count(*) FROM refund_agency_offset WHERE refund_reference=$4
			AND agency_claim_reference=$1 AND agency_code=$5 AND amount_minor=$2)=1 AND
		(SELECT count(*) FROM instruction WHERE source='urn:civiclevy:payments'
			AND message='refund_agency_offset' AND reference=$1)=1 AND
		(SELECT count(*) FROM core.history_record WHERE target=$4
			AND action='refund_agency_offset' AND changed_fields @> ARRAY['amount_minor']::text[])=1 AND
		(SELECT amount_minor FROM refund_payable WHERE refund_reference=$4
			AND state='raised' AND revision=2)=$6`,
		claim, amount, agencyPayableChart, refundReference, agencyTestCode, payable).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("expected one agency offset journal for %s: %v", claim, err)
	}
}

func assertAgencyOffsetTotals(t *testing.T, p assessmentFixture, offsets int, payable int64) {
	t.Helper()
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM refund_agency_offset WHERE refund_reference=$1)=$2 AND
		(SELECT count(*) FROM ledger_entry WHERE kind='refund_agency_offset')=$2 AND
		(SELECT amount_minor FROM refund_payable WHERE refund_reference=$1 AND state='raised')=$3`,
		refundReference, offsets, payable).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("offset totals = %d offsets, payable %d: %v", offsets, payable, err)
	}
}

func TestRefundAgencyOffsetRefusesAbovePayableAndUnknownAgency(t *testing.T) {
	t.Parallel()
	p, s, replies := agencyOffsetPayable(t)
	ctx := t.Context()
	if err := s.OffsetAgency(ctx, p.service, "above", agencyOffsetInstruction("TOO-MUCH", "13000.00")); err != nil {
		t.Fatal(err)
	}
	requireOffsetRefusal(t, replies, offsetAbovePayableRefusal, "TOO-MUCH")
	unknown := agencyOffsetInstruction("UNKNOWN-AGENCY", "100.00")
	unknown.AgencyCode = "unknown_agency"
	if err := s.OffsetAgency(ctx, p.service, "unknown", unknown); err != nil {
		t.Fatal(err)
	}
	requireOffsetRefusal(t, replies, agencyUnknownRefusal, "UNKNOWN-AGENCY")
	missing := agencyOffsetInstruction("MISSING", "100.00")
	missing.RefundReference = "REF-MISSING"
	if err := s.OffsetAgency(ctx, p.service, "missing", missing); err != nil {
		t.Fatal(err)
	}
	requireOffsetRefusal(t, replies, "reservation_unknown", "MISSING")
	scale := agencyOffsetInstruction("BAD-SCALE", "1.001")
	if err := s.OffsetAgency(ctx, p.service, "scale", scale); err != nil {
		t.Fatal(err)
	}
	requireOffsetRefusal(t, replies, "amount_scale_invalid", "BAD-SCALE")
	assertNoAgencyOffset(t, p)
}

func assertNoAgencyOffset(t *testing.T, p assessmentFixture) {
	t.Helper()
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT
		NOT EXISTS (SELECT FROM ledger_entry WHERE kind='refund_agency_offset') AND
		NOT EXISTS (SELECT FROM refund_agency_offset) AND
		(SELECT amount_minor=1250000 AND revision=1 AND state='raised'
			FROM refund_payable WHERE refund_reference=$1)`, refundReference).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("refused offset changed ledger state: %v", err)
	}
}

func TestRefundAgencyOffsetRemainingPayableMustBeDisbursed(t *testing.T) {
	t.Parallel()
	p, s, replies := agencyOffsetPayable(t)
	ctx := t.Context()
	if err := s.OffsetAgency(ctx, p.service, "offset", agencyOffsetInstruction(agencyClaimOne, "2000.00")); err != nil {
		t.Fatal(err)
	}
	var settled []RefundJournal
	s.PublishSettled = func(_ context.Context, _ pgx.Tx, _ string, _ time.Time, reply RefundJournal) error {
		settled = append(settled, reply)
		return nil
	}
	paid := &paymentcontract.RefundDisbursed{
		RefundAmount: paymentcontract.RefundAmount{Refund: paymentcontract.Refund{RefundReference: refundReference},
			Amount: "12500.00"},
		BankAccount: "refunds",
	}
	replies.expectRefusal(t, s.Disburse(ctx, p.service, "full", paid), "refund_amount_mismatch")
	paid.Amount = "10500.00"
	if err := s.Disburse(ctx, p.service, "remaining", paid); err != nil {
		t.Fatal(err)
	}
	if len(settled) != 1 || settled[0].RefundReference != refundReference {
		t.Fatalf("settlement replies = %+v", settled)
	}
	assertOffsetSettlement(t, p, settled[0].JournalReference)
	if err := s.OffsetAgency(ctx, p.service, "after-settle", agencyOffsetInstruction("CLAIM-AFTER", "1.00")); err != nil {
		t.Fatal(err)
	}
	requireOffsetRefusal(t, replies, "reservation_unknown", "CLAIM-AFTER")
}

func assertOffsetSettlement(t *testing.T, p assessmentFixture, journal string) {
	t.Helper()
	var ok bool
	err := p.store.QueryRow(t.Context(), `SELECT
		(SELECT state='settled' AND revision=3 AND amount_minor=1050000
			FROM refund_payable WHERE refund_reference=$1) AND
		(SELECT count(*) FROM refund_agency_offset WHERE refund_reference=$1)=1 AND
		(SELECT count(*) FROM ledger_entry WHERE kind='refund')=2 AND
		(SELECT sum(CASE WHEN side='credit' THEN amount_minor ELSE -amount_minor END)
			FROM ledger_line WHERE ledger_account='2300')=0 AND
		(SELECT count(*) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
			JOIN ledger_journal j ON j.id=e.journal_id
			WHERE j.journal_reference=$2 AND e.kind='refund' AND l.side='debit'
			AND l.ledger_account='2300' AND l.amount_minor=1050000)=1 AND
		(SELECT count(*) FROM ledger_line l JOIN ledger_entry e ON e.id=l.entry_id
			JOIN ledger_journal j ON j.id=e.journal_id
			WHERE j.journal_reference=$2 AND e.kind='refund' AND l.side='credit'
			AND l.ledger_account='1020' AND l.bank_account='refunds' AND l.amount_minor=1050000)=1`,
		refundReference, journal).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("remaining payable did not settle against the offset: %v", err)
	}
}

func TestRefundAgencyOffsetRuleAndMalformedInputs(t *testing.T) {
	t.Parallel()
	f := acctest.New(t)
	poster := journalPoster{pack: f.Pack}
	rule, err := poster.refundAgencyOffsetRule(postingPart{AgencyCode: agencyTestCode}, f.Pack.ValidFrom)
	if err != nil || rule.ID != RefundAgencyOffsetKind || rule.Debit != "2300" || rule.Credit != agencyPayableChart {
		t.Fatalf("agency offset rule = %+v, %v", rule, err)
	}
	if _, err := poster.refundAgencyOffsetRule(postingPart{AgencyCode: "unknown_agency"}, f.Pack.ValidFrom); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("unknown agency rule = %v", err)
	}
	broken := *f.Pack
	broken.Accounting.PostingRules = slices.DeleteFunc(slices.Clone(broken.Accounting.PostingRules),
		func(rule countrypack.PostingRule) bool { return rule.Kind == refundKind })
	missing := journalPoster{pack: &broken}
	if _, err := missing.refundAgencyOffsetRule(postingPart{AgencyCode: agencyTestCode}, f.Pack.ValidFrom); !errors.Is(err, countrypack.ErrMissingPolicy) {
		t.Fatalf("missing refund rule = %v", err)
	}
	if err := RefundAgencyOffsetHandler().Handle(t.Context(), MovementInstruction{}); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("handler without posting = %v", err)
	}
	invalid := *f.Pack
	invalid.Currency = ""
	posting := refundAgencyOffsetPosting{poster: journalPoster{pack: &invalid}}
	if _, err := posting.reply(nil, 0); err == nil {
		t.Fatal("invalid pack formatted the remaining payable")
	}
	badZone := *f.Pack
	badZone.Timezone = "Invalid/Zone"
	badPosting := refundAgencyOffsetPosting{poster: journalPoster{pack: &badZone}, at: time.Unix(0, 0)}
	if err := badPosting.apply(t.Context()); err == nil {
		t.Fatal("invalid pack timezone posted an offset")
	}
	var s RefundReservations
	if err := s.OffsetAgency(t.Context(), nil, "", nil); !errors.Is(err, domain.ErrMalformedPayload) {
		t.Fatalf("empty offset = %v", err)
	}
	service, err := NewService(func(string) bool { return false }, RefundAgencyOffsetHandler())
	if err != nil {
		t.Fatalf("dynamic movement rejected at startup: %v", err)
	}
	wrongSource := MovementInstruction{Kind: RefundAgencyOffsetKind, Source: accountingSource}
	if err := service.DispatchMovement(t.Context(), wrongSource); !errors.Is(err, ErrSourceNotAuthorised) {
		t.Fatalf("internal agency offset = %v", err)
	}
}

func TestRefundAgencyOffsetWithoutPublisher(t *testing.T) {
	t.Parallel()
	p, s, _ := agencyOffsetPayable(t)
	s.PublishOffset = nil
	if err := s.OffsetAgency(t.Context(), p.service, "no-publisher",
		agencyOffsetInstruction(agencyClaimOne, "2000.00")); err != nil {
		t.Fatal(err)
	}
	assertAgencyOffsetJournal(t, p, agencyClaimOne, 2000_00, 10500_00)
	broken := *s.Pack
	broken.Currency = ""
	err := p.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		posting := refundAgencyOffsetPosting{tx: tx, reference: refundReference, poster: journalPoster{pack: &broken}}
		_, err := posting.offsetsSoFar(ctx)
		return err
	})
	if err == nil {
		t.Fatal("offsets read with invalid pack money")
	}
}

func TestRefundAgencyOffsetRollsBackOnFailure(t *testing.T) {
	t.Parallel()
	t.Run("publish failure", func(t *testing.T) {
		t.Parallel()
		p, s, _ := agencyOffsetPayable(t)
		s.PublishOffset = func(context.Context, pgx.Tx, string, time.Time, RefundOffsetApplied) error {
			return domain.ErrUnavailable
		}
		err := s.OffsetAgency(t.Context(), p.service, "publish", agencyOffsetInstruction(agencyClaimOne, "2000.00"))
		if !errors.Is(err, domain.ErrUnavailable) {
			t.Fatalf("publish failure = %v", err)
		}
		assertNoAgencyOffset(t, p)
	})
	t.Run("missing refund rule", func(t *testing.T) {
		t.Parallel()
		p, s, _ := agencyOffsetPayable(t)
		broken := *s.Pack
		broken.Accounting.PostingRules = slices.DeleteFunc(slices.Clone(s.Pack.Accounting.PostingRules),
			func(rule countrypack.PostingRule) bool { return rule.Kind == refundKind })
		s.Pack = &broken
		err := s.OffsetAgency(t.Context(), p.service, "missing-rule", agencyOffsetInstruction(agencyClaimOne, "2000.00"))
		if !errors.Is(err, countrypack.ErrMissingPolicy) {
			t.Fatalf("missing refund rule = %v", err)
		}
		assertNoAgencyOffset(t, p)
	})
	t.Run("stale payable revision", func(t *testing.T) {
		t.Parallel()
		p, _, _ := agencyOffsetPayable(t)
		err := p.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			posting := refundAgencyOffsetPosting{
				tx: tx, reference: refundReference, payableRevision: agencyPayableMinor, payableMinor: agencyPayableMinor,
			}
			return posting.lowerPayable(ctx, agencyPayableMinor-2000_00)
		})
		if conflict, ok := errors.AsType[*domain.Error](err); !ok || conflict.Reason() != domain.ReasonRevisionConflict {
			t.Fatalf("stale payable update = %v", err)
		}
		assertNoAgencyOffset(t, p)
	})
	t.Run("closed transaction", func(t *testing.T) {
		t.Parallel()
		p, s, _ := agencyOffsetPayable(t)
		var closed pgx.Tx
		_ = p.store.WithTx(t.Context(), func(_ context.Context, tx pgx.Tx) error {
			closed = tx
			return errors.New("roll back")
		})
		err := s.applyAgencyOffset(t.Context(), closed, p.service, "closed",
			agencyOffsetInstruction(agencyClaimOne, "2000.00"))
		if err == nil {
			t.Fatal("offset applied on a closed transaction")
		}
		posting := refundAgencyOffsetPosting{tx: closed, reference: refundReference, poster: journalPoster{pack: s.Pack}}
		if _, err := posting.offsetsSoFar(t.Context()); err == nil {
			t.Fatal("offsets read from a closed transaction")
		}
		assertNoAgencyOffset(t, p)
	})
	t.Run("stale payable during apply", func(t *testing.T) {
		t.Parallel()
		p, s, _ := agencyOffsetPayable(t)
		amount, err := s.Pack.Money("2000.00")
		if err != nil {
			t.Fatal(err)
		}
		err = p.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
			posting := refundAgencyOffsetPosting{
				poster: journalPoster{service: p.service, pack: s.Pack, clock: s.Clock},
				tx:     tx,
				publish: func(context.Context, pgx.Tx, string, time.Time, RefundOffsetApplied) error {
					return nil
				},
				key:       instructionKey{paymentcontract.Source, RefundAgencyOffsetKind, agencyClaimOne},
				reference: refundReference, agencyCode: agencyTestCode, claimReference: agencyClaimOne,
				eventID: "stale-apply", at: s.Clock.Now().UTC().Truncate(time.Microsecond),
				amount: amount, minor: amount.MinorUnits(), payableMinor: agencyPayableMinor,
				payableRevision: 99, digest: "stale",
			}
			return posting.apply(ctx)
		})
		if conflict, ok := errors.AsType[*domain.Error](err); !ok || conflict.Reason() != domain.ReasonRevisionConflict {
			t.Fatalf("stale payable apply = %v", err)
		}
		assertNoAgencyOffset(t, p)
	})
}
