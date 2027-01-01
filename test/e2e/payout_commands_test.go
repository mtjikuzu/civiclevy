package e2e

import (
	"bytes"
	"net/http"
	"testing"

	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

const holdTouristClaim = `SELECT reference FROM payments.tourist_claim WHERE reference=$1 FOR UPDATE`

func (j *jp29Journey) postPayoutCommand(path, token, body, key string) httpResult {
	j.t.Helper()
	result, err := j.a.do(j.t.Context(), http.MethodPost, path, token, body, key)
	if err != nil {
		j.t.Errorf("POST %s: %v", path, err)
	}
	return result
}

func (j *jp29Journey) replayPayoutCommand(path, token, body, key string, status int) httpResult {
	j.t.Helper()
	first := j.postPayoutCommand(path, token, body, key)
	journeyStatus(j.t, path, first, status)
	replay := j.postPayoutCommand(path, token, body, key)
	if replay.Status != status || !bytes.Equal(first.Body, replay.Body) ||
		first.Header.Get("Location") != replay.Header.Get("Location") {
		j.t.Errorf("POST %s replay = %d %s, want original %d response and location", path, replay.Status, replay.Body, status)
	}
	return first
}

func TestPayoutCommandReplay(t *testing.T) {
	t.Parallel()
	j := newJP29Journey(t)
	d := j.validateExit("D").Reference
	e := j.validateExit("E").Reference
	reimbursement := journeyBody(t, jp29StepReimburse, paymentsmodule.CreateOperatorReimbursementRequest{
		PayoutAccountReference: j.account, Claims: []string{e}})
	j.replayPayoutCommand(paymentsmodule.OperatorReimbursementsPath, cast.RefundOperator.Token,
		reimbursement, "reimburse", http.StatusCreated)

	payout := journeyBody(t, jp29StepPayout, map[string]any{jp29AccountField: j.account})
	path := paymentsmodule.TouristClaimsPath + "/" + d + "/payout"
	j.replayPayoutCommand(path, cast.PaymentsOfficer.Token, payout, "payout", http.StatusOK)
	changed := j.postPayoutCommand(path, cast.PaymentsOfficer.Token, "{}", "payout")
	if err := checkConflictProblem(path, changed, "/idempotency_key", "idempotency_key_conflict"); err != nil {
		t.Error(err)
	}

	body := journeyBody(t, jp29StepBatch, paymentsmodule.PayoutBatchRequest{Claims: []string{d}})
	for _, action := range []string{"withdrawal", "cancellation", "signature"} {
		token := cast.TreasuryOfficer.Token
		prepared := j.replayPayoutCommand(paymentsmodule.PayoutBatchesPath, token, body,
			"prepare-"+action, http.StatusCreated)
		batch := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, jp29StepBatch, prepared, http.StatusCreated)
		if action == "signature" {
			token = cast.TreasuryOfficer2.Token
		}
		j.replayPayoutCommand(paymentsmodule.PayoutBatchesPath+"/"+batch.Reference+"/"+action,
			token, "", action, http.StatusOK)
	}
	requireJourneyEqual(t, "batches", j.batchCount(), 4)
	j.checkFiles(1)
	finishMoneyJourney(t, j.a)
}

func TestTouristPayoutRacingReimbursement(t *testing.T) {
	t.Parallel()
	j := newJP29Journey(t)
	ref := j.validateExit("D").Reference
	payout := journeyBody(t, jp29StepPayout, map[string]any{jp29AccountField: j.account})
	request := journeyBody(t, jp29StepReimburse, paymentsmodule.CreateOperatorReimbursementRequest{
		PayoutAccountReference: j.account, Claims: []string{ref}})
	raceOperator := func(path, token, body string) httpResult {
		var result, operator httpResult
		storetest.RaceOnRow(t, j.a.services.PaymentsStore, holdTouristClaim, ref, func() {
			result = j.postPayoutCommand(path, token, body, "")
		}, func() {
			operator = j.postPayoutCommand(paymentsmodule.OperatorReimbursementsPath,
				cast.RefundOperator.Token, request, "")
		})
		journeyStatus(t, jp29StepReimburse, operator, http.StatusConflict)
		return result
	}
	direct := raceOperator(paymentsmodule.TouristClaimsPath+"/"+ref+"/payout", cast.PaymentsOfficer.Token, payout)
	journeyStatus(t, jp29StepPayout, direct, http.StatusOK)
	requireJourneyEqual(t, "batches", j.batchCount(), 0)
	body := journeyBody(t, jp29StepBatch, paymentsmodule.PayoutBatchRequest{Claims: []string{ref}})
	batch := raceOperator(paymentsmodule.PayoutBatchesPath, cast.TreasuryOfficer.Token, body)
	journeyStatus(t, jp29StepBatch, batch, http.StatusCreated)
	requireJourneyEqual(t, "batches", j.batchCount(), 1)
	finishMoneyJourney(t, j.a)
}

func TestPayoutBatchRacingReverseClaimOrder(t *testing.T) {
	t.Parallel()
	j := newJP29Journey(t)
	for _, name := range []string{"D", "E"} {
		j.validateExit(name)
		journeyStatus(t, jp29StepPayout, j.payout(name, map[string]any{jp29AccountField: j.account}), http.StatusOK)
	}
	d, e := j.claims["D"].Reference, j.claims["E"].Reference
	batchBody := func(a, b string) string {
		return journeyBody(t, jp29StepBatch, paymentsmodule.PayoutBatchRequest{Claims: []string{a, b}})
	}
	first, second := batchBody(min(d, e), max(d, e)), batchBody(max(d, e), min(d, e))
	var prepared, refused httpResult
	storetest.RaceOnRow(t, j.a.services.PaymentsStore, holdTouristClaim, min(d, e), func() {
		prepared = j.postPayoutCommand(paymentsmodule.PayoutBatchesPath, cast.TreasuryOfficer.Token, first, "")
	}, func() {
		refused = j.postPayoutCommand(paymentsmodule.PayoutBatchesPath, cast.TreasuryOfficer2.Token, second, "")
	})
	batch := journeyDecodeResponse[paymentsmodule.PayoutBatch](t, jp29StepBatch, prepared, http.StatusCreated)
	requireJourneyEqual(t, "instructions", len(batch.Instructions), 2)
	j.refused(jp29StepBatch, refused, http.StatusUnprocessableEntity, "/claims/0", "claim_not_queued")
	requireJourneyEqual(t, "batches", j.batchCount(), 1)
	finishMoneyJourney(t, j.a)
}
