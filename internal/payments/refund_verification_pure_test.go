package payments

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

func TestVerificationDecisions(t *testing.T) {
	t.Parallel()
	open := refundVerification{State: verificationOpen, Revision: 1, CreditReference: holdRef}
	awaiting := refundVerification{State: awaitingCredit, Revision: 1}
	release := verificationDecision{Revision: 1, Decision: decisionRelease, EvidenceSHA256: payoutCheckTestDigest}
	decline := release
	decline.Decision = decisionDecline
	approve := verificationDecision{Revision: 2, Decision: decisionApprove}
	pending, err := open.decide(release, payoutMakerID)
	if err != nil || pending.Maker != payoutMakerID || pending.EvidenceSHA256 != payoutCheckTestDigest {
		t.Fatalf("proposal = %+v, %v", pending, err)
	}
	rejection, err := awaiting.decide(decline, payoutMakerID)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		before refundVerification
		input  verificationDecision
		actor  domain.PrincipalID
		state  string
		want   error
	}{
		{"release before posting", awaiting, release, payoutMakerID, "", domain.ErrConflict},
		{"stale revision", pending, release, payoutMakerID, "", domain.ErrConflict},
		{"maker", pending, approve, payoutMakerID, "", domain.ErrForbidden},
		{"approve release", pending, approve, payoutCheckerID, verificationReleasing, nil},
		{"approve decline", rejection, approve, payoutCheckerID, verificationDeclined, nil},
		{"no proposal", open, verificationDecision{Revision: 1, Decision: decisionApprove}, payoutMakerID, "", domain.ErrConflict},
		{"replace proposal", pending, verificationDecision{Revision: 2, Decision: decisionDecline}, payoutCheckerID, "", domain.ErrConflict},
	} {
		got, err := tc.before.decide(tc.input, tc.actor)
		if !errors.Is(err, tc.want) || got.State != tc.state {
			t.Errorf("%s: %+v, %v", tc.name, got, err)
		}
	}
}

func TestWaitingClaimDecisionConflicts(t *testing.T) {
	t.Parallel()
	for _, state := range []string{refundVerifying, refundReserved} {
		claim := RefundClaim{State: state}
		err := claim.CheckDecision()
		if state == refundReserved && err != nil {
			t.Fatal(err)
		}
		if state == refundVerifying {
			rec := httptest.NewRecorder()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/", nil)
			api.WriteErrorProblem(rec, req, err)
			if rec.Code != 409 || !strings.Contains(rec.Body.String(), holdActive) {
				t.Fatalf("decision = %d %s", rec.Code, rec.Body)
			}
		}
	}
}

func TestUnconfirmedCreditOnlyPausesTheShortfall(t *testing.T) {
	t.Parallel()
	pack, err := testpack.Default(clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		free, lot, amount, state string
		want                     error
	}{
		{"150.00", "100.00", "50.00", refundSubmitted, nil},
		{"150.00", "100.00", "50.01", refundVerifying, nil},
		{"150.00", "151.00", "50.00", "", domain.ErrUnavailable},
		{"missing", "100.00", "50.00", "", domain.ErrUnavailable},
	} {
		credit := refundLedger(pack.Currency).credit
		credit.Free = tc.free
		credit.Credits = []ReservableCreditLot{{CreditReference: "CR-free", Amount: "50.00"}, {CreditReference: holdRef, Amount: tc.lot}}
		claim := RefundClaim{Amount: tc.amount, TaxType: "vat", RefundableNetCredit: "150.00"}
		err := credit.includeUnconfirmed(pack, []string{holdRef})
		if err == nil {
			_, err = claim.evaluate(pack, credit)
		}
		if !errors.Is(err, tc.want) || claim.State != tc.state {
			t.Errorf("credit %+v: %s, %v", tc, claim.State, err)
		}
	}
}

func TestRefundFlagRequiresConsistentLedgerFacts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	flag := RefundFlag{ReturnReference: flaggedReturn, Version: 1, Amount: "-150.00", EventID: "flag-1"}
	if err := ReceiveRefundFlag(ctx, nil, nil, nil, flag); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		fact ReturnCredit
		err  error
	}{
		{ReturnCredit{ReturnReference: flaggedReturn, Version: 2, CreditReference: holdRef}, nil},
		{ReturnCredit{ReturnReference: flaggedReturn, Version: 1}, nil},
		{ReturnCredit{}, domain.ErrUnavailable},
	} {
		s := refundClaims{ledger: inconsistentCredit{fact: tc.fact, err: tc.err}}
		v := refundVerification{ReturnReference: flag.ReturnReference, Version: flag.Version}
		if err := s.lookupCredit(ctx, &v); !errors.Is(err, domain.ErrUnavailable) {
			t.Fatalf("credit %+v = %v", tc, err)
		}
	}
}

type inconsistentCredit struct {
	LedgerFacts
	fact ReturnCredit
	err  error
}

func (l inconsistentCredit) ReturnCredit(context.Context, string, int) (ReturnCredit, error) {
	return l.fact, l.err
}
