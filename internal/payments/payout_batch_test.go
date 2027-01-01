package payments

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mtjikuzu/civiclevy/internal/api"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	payoutBatchTestClaimOne = "RFC-PB-ONE"
	payoutBatchTestActor    = "treasury-test-1"
	payoutBatchTestOther    = "treasury-test-2"
	payoutBatchTestVoucher  = "VOUCHER-"
	payoutBatchTestPackDate = "2026-12-15"
	payoutBatchSecondClaim  = "RFC-PB-TWO"
)

type payoutBatchTestEnv struct {
	store   *Store
	pack    *countrypack.Pack
	clock   clock.Clock
	account PayoutAccount
	svc     *PayoutBatchService
}

type payoutBatchClaimSeed struct {
	Reference     string
	Taxpayer      string
	Payout        string
	AmountMinor   int64
	ResidualMinor int64
	CreatedAt     time.Time
}

func newPayoutBatchTestEnv(t *testing.T, verified bool) payoutBatchTestEnv {
	t.Helper()
	st, pack, c := payoutTestRuntime(t)
	return newPayoutBatchTestEnvUsing(t, st, pack, c, verified)
}

func newPayoutBatchTestEnvUsing(t *testing.T, st *Store, pack *countrypack.Pack,
	c clock.Clock, verified bool,
) payoutBatchTestEnv {
	t.Helper()
	accounts := NewPayoutAccountService(PayoutAccountDeps{
		Store: st, Pack: pack, Clock: c, Registry: payoutRegistry(),
		StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
	account := createPayoutTestAccount(t, accounts)
	if verified {
		verifyRefundDestination(t, accounts, account.Reference)
	}
	svc := NewPayoutBatchService(PayoutBatchDeps{Store: st, Pack: pack, Clock: c})
	return payoutBatchTestEnv{store: st, pack: pack, clock: c, account: account, svc: svc}
}

func secondVerifiedPayoutAccount(t *testing.T, env payoutBatchTestEnv) PayoutAccount {
	t.Helper()
	accounts := NewPayoutAccountService(PayoutAccountDeps{
		Store: env.store, Pack: env.pack, Clock: env.clock, Registry: payoutRegistry(),
		StepUp: payoutTestStepUp{valid: payoutTestCode},
	})
	request := payoutRequest()
	request.TaxpayerReference = "taxpayer-payout-two"
	request.AccountIdentifier = "PAYOUT000002"
	account, err := accounts.Create(t.Context(), payoutOwner(), "req-create-two", request)
	if err != nil {
		t.Fatal(err)
	}
	verifyRefundDestination(t, accounts, account.Reference)
	return account
}

func seedPayoutBatchQueuedClaim(t *testing.T, env payoutBatchTestEnv, seed payoutBatchClaimSeed) {
	t.Helper()
	created := seed.CreatedAt
	if created.IsZero() {
		created = env.clock.Now().UTC()
	}
	_, err := env.store.Exec(t.Context(), `INSERT INTO payments.refund_claim
		(reference,taxpayer,account_reference,tax_type,payout_account_reference,amount_minor,currency,
		 fractional_digits,intake,state,refund_reference,requested_by,created_at,pack_version,
		 net_residual_minor,voucher_number)
		VALUES ($1,$2,'ACC-PB','vat',$3,$4,$5,$6,'claim','queued',$1,$7,$8,$9,$10,$11)`,
		seed.Reference, seed.Taxpayer, seed.Payout, seed.AmountMinor,
		env.pack.Currency, env.pack.FractionalDigits, fundingTestPayer,
		created, env.pack.Edition, seed.ResidualMinor,
		payoutBatchTestVoucher+seed.Reference)
	if err != nil {
		t.Fatalf("insert queued claim %s: %v", seed.Reference, err)
	}
}

func defaultPayoutBatchClaim(env payoutBatchTestEnv) payoutBatchClaimSeed {
	return payoutBatchClaimSeed{
		Reference: payoutBatchTestClaimOne, Taxpayer: env.account.TaxpayerReference,
		Payout: env.account.Reference, AmountMinor: 2000000, ResidualMinor: 1250000,
	}
}

func assertPreparedPayoutBatch(t *testing.T, env payoutBatchTestEnv,
	batch PayoutBatch, claimRef, payoutRef string,
) {
	t.Helper()
	if !strings.HasPrefix(batch.Reference, "PBT-") ||
		batch.State != PayoutBatchStatePrepared || batch.Currency != env.pack.Currency ||
		batch.Total != "12500.00" || len(batch.FileSHA256) != 64 ||
		batch.InstructionCount != 1 || batch.ControlSum != "12500.00" ||
		batch.PreparedBy != payoutBatchTestActor ||
		!batch.PreparedAt.Equal(env.clock.Now().UTC().Truncate(time.Microsecond)) ||
		batch.Revision != 1 || len(batch.Instructions) != 1 {
		t.Fatalf("prepared batch = %+v", batch)
	}
	item := batch.Instructions[0]
	if item.LineNumber != 1 || item.ClaimReference != claimRef ||
		item.PayoutAccountReference != payoutRef || item.EndToEndID != claimRef ||
		item.Amount != "12500.00" || item.State != PayoutInstructionStateQueued {
		t.Fatalf("prepared instruction = %+v", item)
	}
}

func TestPayoutBatchPrepareUsesLedgerResidual(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, true)
	seedPayoutBatchQueuedClaim(t, env, defaultPayoutBatchClaim(env))
	actor := fundingOfficer(payoutBatchTestActor)
	batch, err := env.svc.Prepare(t.Context(), actor, "req-prepare",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	if err != nil {
		t.Fatal(err)
	}
	assertPreparedPayoutBatch(t, env, batch, payoutBatchTestClaimOne, env.account.Reference)
	assertStoredPayoutInstruction(t, env, batch.Reference)
	assertQueuedClaimUnchanged(t, env, payoutBatchTestClaimOne)
	assertPayoutBatchHistoryCounts(t, env, payoutBatchPreparedAction)
	got, err := env.svc.Get(t.Context(), actor, batch.Reference)
	if err != nil || got.Reference != batch.Reference ||
		len(got.Instructions) != 1 || got.Instructions[0].Amount != "12500.00" {
		t.Fatalf("read batch = %+v, err %v", got, err)
	}
}

func assertStoredPayoutInstruction(t *testing.T, env payoutBatchTestEnv, batchRef string) {
	t.Helper()
	var amount int64
	var account, endToEnd, state string
	err := env.store.QueryRow(t.Context(), `SELECT amount_minor,payout_account_reference,
		end_to_end_id,state FROM payments.payout_instruction WHERE batch_reference=$1 AND line_number=1`,
		batchRef).Scan(&amount, &account, &endToEnd, &state)
	if err != nil || amount != 1250000 || account != env.account.Reference ||
		endToEnd != payoutBatchTestClaimOne || state != PayoutInstructionStateQueued {
		t.Fatalf("stored instruction = %d %s %s %s, err %v", amount, account, endToEnd, state, err)
	}
}

func assertQueuedClaimUnchanged(t *testing.T, env payoutBatchTestEnv, reference string) {
	t.Helper()
	var state string
	var revision int
	err := env.store.QueryRow(t.Context(), `SELECT state,revision FROM payments.refund_claim
		WHERE reference=$1`, reference).Scan(&state, &revision)
	if err != nil || state != RefundClaimStateQueued || revision != 1 {
		t.Fatalf("claim state = %s revision = %d, err %v", state, revision, err)
	}
}

func assertPayoutBatchHistoryCounts(t *testing.T, env payoutBatchTestEnv, action string) {
	t.Helper()
	var rows int
	err := env.store.QueryRow(t.Context(), `SELECT count(*) FROM history_record
		WHERE action=$1`, action).Scan(&rows)
	if err != nil || rows != 1 {
		t.Fatalf("history %s = %d, want 1, err %v", action, rows, err)
	}
}

func TestPayoutBatchPrepareFreezesFileAndReadsItTwice(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, true)
	second := secondVerifiedPayoutAccount(t, env)
	seedPayoutBatchQueuedClaim(t, env, defaultPayoutBatchClaim(env))
	seedPayoutBatchQueuedClaim(t, env, payoutBatchClaimSeed{
		Reference: payoutBatchSecondClaim, Taxpayer: second.TaxpayerReference,
		Payout: second.Reference, AmountMinor: 50000, ResidualMinor: 30050,
	})
	actor := fundingOfficer(payoutBatchTestActor)
	batch, err := env.svc.Prepare(t.Context(), actor, "req-file",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne, payoutBatchSecondClaim}})
	if err != nil {
		t.Fatal(err)
	}
	if batch.Reference != "PBT-1" || batch.InstructionCount != 2 ||
		batch.ControlSum != "12800.50" || len(batch.FileSHA256) != 64 {
		t.Fatalf("prepared batch metadata = %+v", batch)
	}
	golden, err := os.ReadFile("testdata/payout_batch_file.xml")
	if err != nil {
		t.Fatal(err)
	}
	first, err := env.svc.File(t.Context(), actor, batch.Reference)
	if err != nil {
		t.Fatal(err)
	}
	secondRead, err := env.svc.File(t.Context(), actor, batch.Reference)
	if err != nil {
		t.Fatal(err)
	}
	if string(first.Bytes) != string(golden) ||
		string(secondRead.Bytes) != string(first.Bytes) ||
		first.SHA256 != secondRead.SHA256 || first.SHA256 != batch.FileSHA256 ||
		first.InstructionCount != 2 || first.ControlSum != "12800.50" {
		t.Fatalf("file = %+v second = %+v", first, secondRead)
	}
	assertStoredPayoutFile(t, env, batch, golden)
}

func assertStoredPayoutFile(t *testing.T, env payoutBatchTestEnv, batch PayoutBatch, golden []byte) {
	t.Helper()
	var bytes []byte
	var digest string
	var count int
	var control int64
	err := env.store.QueryRow(t.Context(), `SELECT file_bytes,file_sha256,
		instruction_count,control_sum_minor FROM payments.payout_batch WHERE reference=$1`,
		batch.Reference).Scan(&bytes, &digest, &count, &control)
	if err != nil || string(bytes) != string(golden) || digest != batch.FileSHA256 ||
		count != 2 || control != 1280050 {
		t.Fatalf("stored file = %d bytes digest %q count %d control %d, err %v",
			len(bytes), digest, count, control, err)
	}
}

func TestPayoutBatchPrepareRefusesBatchAbovePackLimit(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, true)
	second := secondVerifiedPayoutAccount(t, env)
	env.pack.Payments.Payouts.MaxInstructions = 1
	seedPayoutBatchQueuedClaim(t, env, defaultPayoutBatchClaim(env))
	seedPayoutBatchQueuedClaim(t, env, payoutBatchClaimSeed{
		Reference: payoutBatchSecondClaim, Taxpayer: second.TaxpayerReference,
		Payout: second.Reference, AmountMinor: 50000, ResidualMinor: 30050,
	})
	handler := NewPayoutBatchHandler(env.svc)
	actor := fundingOfficer(payoutBatchTestActor)
	rec := payoutHTTP(t, handler, actor, http.MethodPost, PayoutBatchesPath,
		`{"claims":["`+payoutBatchTestClaimOne+`","`+payoutBatchSecondClaim+`"]}`)
	if rec.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(rec.Body.String(), `"reason":"batch_too_large"`) ||
		!strings.Contains(rec.Body.String(), `"pointer":"/claims"`) {
		t.Fatalf("too large response = %d %s", rec.Code, rec.Body)
	}
	assertPayoutBatchRows(t, env.store, 0, 0)
}

func TestPayoutBatchFileGuardRefusesDirectUpdate(t *testing.T) {
	t.Parallel()
	url := storetest.MigratedURL(t)
	st, err := OpenStore(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if err := st.ApplyRuntimeGrants(t.Context()); err != nil {
		t.Fatal(err)
	}
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	pack, err := testpack.Default(c)
	if err != nil {
		t.Fatal(err)
	}
	env := newPayoutBatchTestEnvUsing(t, st, pack, c, true)
	seedPayoutBatchQueuedClaim(t, env, defaultPayoutBatchClaim(env))
	batch, err := env.svc.Prepare(t.Context(), fundingOfficer(payoutBatchTestActor),
		"req-guard", PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	if err != nil {
		t.Fatal(err)
	}
	admin, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	for _, tc := range []struct {
		name  string
		query string
		arg   any
	}{
		{"bytes", `UPDATE payments.payout_batch SET file_bytes=$2 WHERE reference=$1`, []byte("<tampered/>")},
		{"digest", `UPDATE payments.payout_batch SET file_sha256=$2 WHERE reference=$1`, strings.Repeat("b", 64)},
	} {
		_, err := admin.Exec(t.Context(), tc.query, batch.Reference, tc.arg)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || !strings.Contains(pgErr.Message, "immutable") {
			t.Errorf("%s update error = %v, want immutable trigger refusal", tc.name, err)
		}
	}
}

func coolingBatchEnv(t *testing.T) (*PayoutAccountService, PayoutAccount, payoutBatchTestEnv) {
	t.Helper()
	svc, _, next := replacementAccounts(t)
	env := payoutBatchTestEnv{
		store: svc.store, pack: svc.pack, clock: svc.clock,
		svc: NewPayoutBatchService(PayoutBatchDeps{
			Store: svc.store, Pack: svc.pack, Clock: svc.clock,
		}),
	}
	seedPayoutBatchQueuedClaim(t, env, payoutBatchClaimSeed{
		Reference: payoutBatchTestClaimOne, Taxpayer: next.TaxpayerReference,
		Payout: next.Reference, AmountMinor: 2000000, ResidualMinor: 1250000,
	})
	return svc, next, env
}

func refuseCoolingBatch(t *testing.T, env payoutBatchTestEnv, key string) {
	t.Helper()
	_, err := env.svc.Prepare(t.Context(), fundingOfficer(payoutBatchTestActor), key,
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	if conflictReason(err) != domain.ReasonPayoutAccountCoolingOff {
		t.Fatalf("cooling conflict = %v", err)
	}
	assertPayoutBatchRows(t, env.store, 0, 0)
}

func TestPayoutBatchRefusesCoolingOffAccountWithoutCreatingBatch(t *testing.T) {
	t.Parallel()
	_, _, env := coolingBatchEnv(t)
	refuseCoolingBatch(t, env, "req-cooling")
	refuseCoolingBatch(t, env, "req-cooling-again")
	pauses, err := loadRefundClockPauses(t.Context(), env.store, payoutBatchTestClaimOne)
	if err != nil || len(pauses) != 1 || pauses[0].Reason != payoutCoolingPauseReason ||
		pauses[0].ClosedAt != nil {
		t.Fatalf("cooling pauses = %+v, %v; want one open %s pause", pauses, err, payoutCoolingPauseReason)
	}
}

func TestCoolingActivationClosesClaimPauseAndBatchIsAccepted(t *testing.T) {
	t.Parallel()
	svc, next, env := coolingBatchEnv(t)
	refuseCoolingBatch(t, env, "req-cooling")
	runCoolingJob(t, svc, 12)
	pauses, err := loadRefundClockPauses(t.Context(), env.store, payoutBatchTestClaimOne)
	if err != nil || len(pauses) != 1 || pauses[0].ClosedAt == nil ||
		pauses[0].ClosedAt.Before(pauses[0].OpenedAt) {
		t.Fatalf("pauses after activation = %+v, %v; want one closed pause", pauses, err)
	}
	var closed int
	if err := env.store.QueryRow(t.Context(), `SELECT count(*) FROM core.history_record
		WHERE target=$1 AND action=$2`, payoutBatchTestClaimOne,
		refundClockPauseClosedAction).Scan(&closed); err != nil || closed != 1 {
		t.Fatalf("closed pause history rows = %d, %v; want 1", closed, err)
	}
	runCoolingJob(t, svc, 12)
	batch, err := env.svc.Prepare(t.Context(), fundingOfficer(payoutBatchTestActor), "req-active",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	if err != nil {
		t.Fatalf("prepare after activation: %v", err)
	}
	assertPreparedPayoutBatch(t, env, batch, payoutBatchTestClaimOne, next.Reference)
}

func TestCoolingRefusalReportsLookupFailure(t *testing.T) {
	t.Parallel()
	_, _, env := coolingBatchEnv(t)
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	cause := domain.NewConflict(domain.ReasonPayoutAccountCoolingOff, "/claims", "cooling")
	err := env.svc.pauseOnCoolingRefusal(cancelled, []string{payoutBatchTestClaimOne}, cause)
	if err == nil || conflictReason(err) == domain.ReasonPayoutAccountCoolingOff {
		t.Fatalf("lookup with a cancelled context = %v, want the lookup failure", err)
	}
	other := domain.NewConflict(domain.ReasonPayoutAccountUnverified, "/claims", "unverified")
	if got := env.svc.pauseOnCoolingRefusal(cancelled, []string{payoutBatchTestClaimOne}, other); !errors.Is(got, other) {
		t.Fatalf("other refusal = %v, want it returned unchanged", got)
	}
}

func TestCoolingPauseCloseReportsFailure(t *testing.T) {
	t.Parallel()
	svc, next, _ := coolingBatchEnv(t)
	err := svc.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		return svc.closeCoolingPauses(cancelled, tx, next.Reference, JobRun{ID: 1}, svc.clock.Now())
	})
	if err == nil {
		t.Fatal("closing cooling pauses with a cancelled context returned nil")
	}
}

func TestCoolingRefusalReportsPauseFailure(t *testing.T) {
	t.Parallel()
	_, _, env := coolingBatchEnv(t)
	pack := *env.pack
	pack.Payments.Refunds.PauseReasons = []string{"information_request"}
	env.svc.pack = &pack
	_, err := env.svc.Prepare(t.Context(), fundingOfficer(payoutBatchTestActor), "req-no-reason",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	if err == nil || conflictReason(err) == domain.ReasonPayoutAccountCoolingOff {
		t.Fatalf("prepare without a configured pause reason = %v, want the pause failure", err)
	}
}

func TestPayoutBatchRefusesUnverifiedAccountWithoutCreatingBatch(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, false)
	seedPayoutBatchQueuedClaim(t, env, defaultPayoutBatchClaim(env))
	_, err := env.svc.Prepare(t.Context(), fundingOfficer(payoutBatchTestActor), "req-unverified",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	if conflictReason(err) != domain.ReasonPayoutAccountUnverified {
		t.Fatalf("unverified conflict = %v", err)
	}
	assertPayoutBatchRows(t, env.store, 0, 0)
}

func assertPayoutBatchRows(t *testing.T, st *Store, batches, instructions int) {
	t.Helper()
	var gotBatches, gotInstructions int
	err := st.QueryRow(t.Context(), `SELECT
		(SELECT count(*) FROM payments.payout_batch),
		(SELECT count(*) FROM payments.payout_instruction)`).Scan(&gotBatches, &gotInstructions)
	if err != nil || gotBatches != batches || gotInstructions != instructions {
		t.Fatalf("batch rows = %d, instruction rows = %d, err %v",
			gotBatches, gotInstructions, err)
	}
}

func TestPayoutInstructionTriggerRefusesUnverifiedAccount(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, false)
	seedPayoutBatchQueuedClaim(t, env, defaultPayoutBatchClaim(env))
	now := env.clock.Now().UTC()
	var batchRef string
	err := env.store.QueryRow(t.Context(), `INSERT INTO payments.payout_batch
		(state,currency,fractional_digits,total_minor,prepared_by,prepared_at)
		VALUES ('prepared',$1,$2,$3,$4,$5) RETURNING reference`,
		env.pack.Currency, env.pack.FractionalDigits, int64(1250000),
		payoutBatchTestActor, now).Scan(&batchRef)
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.store.Exec(t.Context(), `INSERT INTO payments.payout_instruction
		(batch_reference,line_number,claim_reference,payout_account_reference,
		 end_to_end_id,amount_minor,state,created_at)
		VALUES ($1,1,$2,$3,$2,$4,'queued',$5)`,
		batchRef, payoutBatchTestClaimOne, env.account.Reference, int64(1250000), now)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" ||
		!strings.Contains(pgErr.Message, "verified payout account") {
		t.Fatalf("trigger error = %v", err)
	}
	assertPayoutBatchRows(t, env.store, 1, 0)
}

func TestPayoutBatchRefusesClaimAlreadyInLiveBatch(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, true)
	seedPayoutBatchQueuedClaim(t, env, defaultPayoutBatchClaim(env))
	actor := fundingOfficer(payoutBatchTestActor)
	if _, err := env.svc.Prepare(t.Context(), actor, "req-one",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}}); err != nil {
		t.Fatal(err)
	}
	_, err := env.svc.Prepare(t.Context(), actor, "req-two",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	var validation *fieldValidationError
	if !errors.As(err, &validation) || len(validation.Issues) != 1 ||
		validation.Issues[0].Pointer != "/claims/0" ||
		validation.Issues[0].Reason != string(domain.ReasonClaimNotQueued) {
		t.Fatalf("second batch error = %v", err)
	}
	assertPayoutBatchRows(t, env.store, 1, 1)
}

func TestPayoutBatchWithdrawalReleasesClaimForRebatch(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, true)
	seedPayoutBatchQueuedClaim(t, env, defaultPayoutBatchClaim(env))
	actor := fundingOfficer(payoutBatchTestActor)
	prepared, err := env.svc.Prepare(t.Context(), actor, "req-prepare",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	if err != nil {
		t.Fatal(err)
	}
	withdrawn, err := env.svc.Withdraw(t.Context(), actor, "req-withdraw", prepared.Reference)
	if err != nil {
		t.Fatal(err)
	}
	assertWithdrawnPayoutBatch(t, env, withdrawn)
	assertStoredPayoutBatchWithdrawn(t, env, prepared.Reference)
	assertPayoutBatchHistoryCounts(t, env, payoutBatchWithdrawnAction)
	assertPayoutBatchHistoryCounts(t, env, payoutInstructionGoneAction)
	rebatched, err := env.svc.Prepare(t.Context(), actor, "req-rebatch",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	if err != nil || rebatched.Reference == prepared.Reference ||
		rebatched.Instructions[0].State != PayoutInstructionStateQueued {
		t.Fatalf("rebatch = %+v, err %v", rebatched, err)
	}
	assertPayoutBatchRows(t, env.store, 2, 2)
}

func assertWithdrawnPayoutBatch(t *testing.T, env payoutBatchTestEnv, batch PayoutBatch) {
	t.Helper()
	if batch.State != PayoutBatchStateWithdrawn || batch.WithdrawnBy != payoutBatchTestActor ||
		batch.WithdrawnAt == nil || !batch.WithdrawnAt.Equal(env.clock.Now().UTC().Truncate(time.Microsecond)) ||
		batch.Revision != 2 || len(batch.Instructions) != 1 ||
		batch.Instructions[0].State != PayoutInstructionStateWithdrawn {
		t.Fatalf("withdrawn batch = %+v", batch)
	}
}

func assertStoredPayoutBatchWithdrawn(t *testing.T, env payoutBatchTestEnv, batchRef string) {
	t.Helper()
	var state, instructionState string
	err := env.store.QueryRow(t.Context(), `SELECT b.state,i.state
		FROM payments.payout_batch b JOIN payments.payout_instruction i
		  ON i.batch_reference=b.reference WHERE b.reference=$1`, batchRef).
		Scan(&state, &instructionState)
	if err != nil || state != PayoutBatchStateWithdrawn ||
		instructionState != PayoutInstructionStateWithdrawn {
		t.Fatalf("stored withdrawn batch = %s %s, err %v", state, instructionState, err)
	}
}

func TestPayoutBatchWithdrawalRefusesOtherOfficerAndRepeatedWithdrawal(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, true)
	seedPayoutBatchQueuedClaim(t, env, defaultPayoutBatchClaim(env))
	actor := fundingOfficer(payoutBatchTestActor)
	batch, err := env.svc.Prepare(t.Context(), actor, "req-prepare",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	if err != nil {
		t.Fatal(err)
	}
	other := fundingOfficer(payoutBatchTestOther)
	if _, err := env.svc.Withdraw(t.Context(), other, "req-other", batch.Reference); conflictReason(err) != domain.ReasonOwnerOnly {
		t.Fatalf("other officer withdrawal = %v", err)
	}
	if _, err := env.svc.Withdraw(t.Context(), actor, "req-withdraw", batch.Reference); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.Withdraw(t.Context(), actor, "req-again", batch.Reference); conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("repeated withdrawal = %v", err)
	}
	if _, err := env.svc.Get(t.Context(), actor, "PBT-MISSING"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing batch = %v", err)
	}
}

func TestPayoutBatchPrepareRefusesClaimHeldByPauseBreaker(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, true)
	seedPayoutBatchQueuedClaim(t, env, defaultPayoutBatchClaim(env))
	if _, err := env.store.Exec(t.Context(), `UPDATE payments.refund_claim
		SET approved_by_system=true WHERE reference=$1`, payoutBatchTestClaimOne); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Exec(t.Context(), `INSERT INTO payments.risk_score
		(claim_reference,score,lane,rules,assessed_on,pack_version,created_at)
		VALUES ($1,10,'green','[]'::jsonb,$2,$3,$4)`,
		payoutBatchTestClaimOne, payoutBatchTestPackDate, env.pack.Edition,
		env.clock.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	breakers := NewCircuitBreakerService(CircuitBreakerDeps{
		Store: env.store, Pack: env.pack, Clock: env.clock,
	})
	commissioner := auth.Principal{ID: "commissioner-test",
		Roles: []auth.Role{auth.RoleCommissioner}}
	if _, err := breakers.Raise(t.Context(), commissioner, CircuitBreakerRequest{
		Scope: CircuitBreakerScopeTaxType, Target: "vat", Kind: CircuitBreakerKindPause,
	}); err != nil {
		t.Fatal(err)
	}
	_, err := env.svc.Prepare(t.Context(), fundingOfficer(payoutBatchTestActor), "req-held",
		PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	fields, ok := api.ConflictFields(err)
	if !ok || conflictReason(err) != domain.ReasonBreakerActive || len(fields) != 1 ||
		!strings.Contains(fields[0].Detail, payoutBatchTestClaimOne) {
		t.Fatalf("breaker refusal = %v", err)
	}
	assertPayoutBatchRows(t, env.store, 0, 0)
}

func TestPayoutBatchHandlerValidatesRequestsAndAccess(t *testing.T) {
	t.Parallel()
	env := newPayoutBatchTestEnv(t, true)
	seedPayoutBatchQueuedClaim(t, env, defaultPayoutBatchClaim(env))
	handler := NewPayoutBatchHandler(env.svc)
	actor := fundingOfficer(payoutBatchTestActor)
	created := payoutHTTP(t, handler, actor, http.MethodPost, PayoutBatchesPath,
		`{"claims":["`+payoutBatchTestClaimOne+`"]}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("prepare = %d %s", created.Code, created.Body)
	}
	var batch PayoutBatch
	if err := json.Unmarshal(created.Body.Bytes(), &batch); err != nil {
		t.Fatal(err)
	}
	read := payoutHTTP(t, handler, actor, http.MethodGet,
		PayoutBatchesPath+"/"+batch.Reference, "")
	if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), batch.Reference) {
		t.Fatalf("read = %d %s", read.Code, read.Body)
	}
	assertPayoutFileHandlerResponse(t, handler, actor, batch.Reference)
	closed := payoutHTTP(t, handler, actor, http.MethodPost,
		PayoutBatchesPath+"/"+batch.Reference+"/withdrawal", "")
	if closed.Code != http.StatusOK ||
		!strings.Contains(closed.Body.String(), `"state":"withdrawn"`) {
		t.Fatalf("withdraw = %d %s", closed.Code, closed.Body)
	}
	repeated := payoutHTTP(t, handler, actor, http.MethodPost,
		PayoutBatchesPath+"/"+batch.Reference+"/withdrawal", "")
	if repeated.Code != http.StatusConflict {
		t.Fatalf("repeated withdraw = %d %s", repeated.Code, repeated.Body)
	}
	assertPayoutBatchHandlerProblems(t, handler, actor)
	assertPayoutBatchHandlerGuard(t, handler, actor)
}

func assertPayoutFileHandlerResponse(t *testing.T, handler http.Handler,
	actor auth.Principal, reference string,
) {
	t.Helper()
	path := PayoutBatchesPath + "/" + reference + "/file"
	first := payoutHTTP(t, handler, actor, http.MethodGet, path, "")
	second := payoutHTTP(t, handler, actor, http.MethodGet, path, "")
	if first.Code != http.StatusOK || second.Code != http.StatusOK ||
		first.Header().Get("Content-Type") != payoutFileContentType ||
		first.Header().Get(payoutFileCountHeader) != "1" ||
		first.Header().Get(payoutFileControlSumHeader) != "12500.00" ||
		first.Header().Get(payoutFileDigestHeader) == "" ||
		!bytes.Equal(first.Body.Bytes(), second.Body.Bytes()) ||
		first.Header().Get(payoutFileDigestHeader) != second.Header().Get(payoutFileDigestHeader) ||
		!strings.Contains(first.Body.String(), "<Document") {
		t.Fatalf("file response = %d %s headers %v", first.Code, first.Body, first.Header())
	}
}
func assertPayoutBatchHandlerProblems(t *testing.T, handler http.Handler, actor auth.Principal) {
	t.Helper()
	for _, tc := range []struct {
		name, body, reason string
		status             int
	}{
		{"empty", `{}`, "claims_required", http.StatusUnprocessableEntity},
		{"blank", `{"claims":[" "]}`, "claim_required", http.StatusUnprocessableEntity},
		{"duplicate", `{"claims":["RFC-X","RFC-X"]}`, "claim_duplicated", http.StatusUnprocessableEntity},
		{"malformed", "{", "invalid request body", http.StatusBadRequest},
	} {
		assertPayoutHTTPProblem(t, handler, actor, payoutHTTPProblemCase{
			method: http.MethodPost, path: PayoutBatchesPath, body: tc.body,
			status: tc.status, reason: tc.reason,
		})
	}
	applicant := auth.Principal{ID: "applicant", Roles: []auth.Role{auth.RoleApplicant}}
	assertPayoutHTTPProblem(t, handler, applicant, payoutHTTPProblemCase{
		method: http.MethodPost, path: PayoutBatchesPath, body: `{"claims":["RFC-X"]}`,
		status: http.StatusForbidden, reason: string(domain.ReasonRoleMissing),
	})
}

func assertPayoutBatchHandlerGuard(t *testing.T, handler http.Handler, actor auth.Principal) {
	t.Helper()
	if rec := payoutHTTP(t, handler, auth.Principal{}, http.MethodGet,
		PayoutBatchesPath+"/PBT-1", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d %s", rec.Code, rec.Body)
	}
	rec := payoutHTTP(t, handler, actor, http.MethodPut, PayoutBatchesPath, "")
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, POST" {
		t.Fatalf("method = %d %s allow=%q", rec.Code, rec.Body, rec.Header().Get("Allow"))
	}
	if rec := payoutHTTP(t, handler, actor, http.MethodGet, PayoutBatchesPath, ""); rec.Code != http.StatusOK {
		t.Fatalf("list = %d %s", rec.Code, rec.Body)
	}
	if rec := payoutHTTP(t, handler, auth.Principal{}, http.MethodGet,
		PayoutBatchesPath, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous list = %d %s", rec.Code, rec.Body)
	}
	applicant := auth.Principal{ID: "applicant", Roles: []auth.Role{auth.RoleApplicant}}
	if rec := payoutHTTP(t, handler, applicant, http.MethodGet,
		PayoutBatchesPath, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("forbidden list = %d %s", rec.Code, rec.Body)
	}
	if rec := payoutHTTP(t, NewPayoutBatchHandler(nil), actor, http.MethodGet,
		PayoutBatchesPath, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired list = %d %s", rec.Code, rec.Body)
	}
	if rec := payoutHTTP(t, NewPayoutBatchHandler(nil), actor, http.MethodGet,
		PayoutBatchesPath+"/PBT-1", ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unwired = %d %s", rec.Code, rec.Body)
	}
	if rec := payoutHTTP(t, handler, actor, http.MethodGet,
		PayoutBatchesPath+"/missing", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown read = %d %s", rec.Code, rec.Body)
	}
	if rec := payoutHTTP(t, handler, actor, http.MethodGet,
		PayoutBatchesPath+"/missing/file", ""); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown file = %d %s", rec.Code, rec.Body)
	}
}

func TestPayoutBatchServiceRequiresWiringAndRole(t *testing.T) {
	t.Parallel()
	svc := NewPayoutBatchService(PayoutBatchDeps{})
	actor := fundingOfficer(payoutBatchTestActor)
	assertPayoutBatchUnwiredErrors(t, svc, actor)
	env := newPayoutBatchTestEnv(t, true)
	assertPayoutBatchListRefusals(t, env)
	assertPayoutBatchRoleRefusals(t, env)
	assertPayoutBatchBlankLookupErrors(t, env, actor)
	if !env.svc.permitted(actor) || svc.permitted(actor) {
		t.Fatal("permission check disagreed with the pack")
	}
}

func assertPayoutBatchUnwiredErrors(t *testing.T, svc *PayoutBatchService, actor auth.Principal) {
	t.Helper()
	claims := PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}}
	for _, tc := range []struct {
		name string
		call func() error
	}{
		{"prepare", func() error { _, err := svc.Prepare(t.Context(), actor, "req", claims); return err }},
		{"get", func() error { _, err := svc.Get(t.Context(), actor, "PBT-1"); return err }},
		{"list", func() error { _, err := svc.List(t.Context(), actor); return err }},
		{"file", func() error { _, err := svc.File(t.Context(), actor, "PBT-1"); return err }},
		{"withdraw", func() error { _, err := svc.Withdraw(t.Context(), actor, "req", "PBT-1"); return err }},
	} {
		if err := tc.call(); !errors.Is(err, domain.ErrUnavailable) {
			t.Errorf("unwired %s = %v", tc.name, err)
		}
	}
}

func assertPayoutBatchListRefusals(t *testing.T, env payoutBatchTestEnv) {
	t.Helper()
	if _, err := env.svc.List(t.Context(), auth.Principal{}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("unidentified list = %v", err)
	}
}

func assertPayoutBatchRoleRefusals(t *testing.T, env payoutBatchTestEnv) {
	t.Helper()
	claims := PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}}
	if _, err := env.svc.Prepare(t.Context(), auth.Principal{}, "req", claims); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("missing actor prepare = %v", err)
	}
	applicant := auth.Principal{ID: "applicant", Roles: []auth.Role{auth.RoleApplicant}}
	for _, tc := range []struct {
		name string
		call func() error
	}{
		{"prepare", func() error { _, err := env.svc.Prepare(t.Context(), applicant, "req", claims); return err }},
		{"get", func() error { _, err := env.svc.Get(t.Context(), applicant, "PBT-1"); return err }},
		{"file", func() error { _, err := env.svc.File(t.Context(), applicant, "PBT-1"); return err }},
		{"withdraw", func() error {
			_, err := env.svc.Withdraw(t.Context(), applicant, "req", "PBT-1")
			return err
		}},
	} {
		if err := tc.call(); conflictReason(err) != domain.ReasonRoleMissing {
			t.Errorf("applicant %s = %v", tc.name, err)
		}
	}
}

func assertPayoutBatchBlankLookupErrors(t *testing.T, env payoutBatchTestEnv, actor auth.Principal) {
	t.Helper()
	if _, err := env.svc.Get(t.Context(), actor, " "); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank get = %v", err)
	}
	if _, err := env.svc.File(t.Context(), actor, " "); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank file = %v", err)
	}
	if _, err := env.svc.Withdraw(t.Context(), actor, "req", " "); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank withdraw = %v", err)
	}
}

func TestPayoutBatchStoreAndPrepareErrorsPropagate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sentinel := errors.New("payout batch store failed")
	row := payoutBatchRowForTest()
	instruction := payoutInstructionRowForTest()
	if _, err := nextPayoutBatchReference(ctx, riskFailTx{queryRowErr: sentinel}); !errors.Is(err, sentinel) {
		t.Fatalf("next batch reference = %v", err)
	}
	if err := insertPayoutInstructions(ctx, riskFailTx{execErr: sentinel},
		[]storedPayoutInstruction{instruction}); !errors.Is(err, sentinel) {
		t.Fatalf("insert instructions = %v", err)
	}
	if _, err := livePayoutBatchClaims(ctx, riskFailTx{queryErr: sentinel},
		[]string{payoutBatchTestClaimOne}); !errors.Is(err, sentinel) {
		t.Fatalf("live claims = %v", err)
	}
	if err := insertPayoutBatch(ctx, riskFailTx{execErr: sentinel}, row); !errors.Is(err, sentinel) {
		t.Fatalf("insert batch = %v", err)
	}
	if err := insertPayoutInstruction(ctx, riskFailTx{execErr: sentinel}, instruction); !errors.Is(err, sentinel) {
		t.Fatalf("insert instruction = %v", err)
	}
	if _, err := loadPayoutBatch(ctx, riskFailTx{queryRowErr: sentinel}, row.Reference, false); !errors.Is(err, sentinel) {
		t.Fatalf("load batch = %v", err)
	}
	if _, err := loadPayoutBatch(ctx, riskFailTx{queryRowErr: pgx.ErrNoRows}, row.Reference, true); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing batch = %v", err)
	}
	if _, err := listPayoutInstructions(ctx, riskFailTx{queryErr: sentinel}, row.Reference); !errors.Is(err, sentinel) {
		t.Fatalf("list instructions = %v", err)
	}
	if err := updatePayoutBatchWithdrawn(ctx, riskFailTx{execErr: sentinel}, row, row.Revision); !errors.Is(err, sentinel) {
		t.Fatalf("update batch = %v", err)
	}
	if err := updatePayoutBatchWithdrawn(ctx, riskFailTx{}, row, row.Revision); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("update batch conflict = %v", err)
	}
	if _, err := withdrawPayoutInstructions(ctx, riskFailTx{execErr: sentinel}, row.Reference); !errors.Is(err, sentinel) {
		t.Fatalf("withdraw instructions = %v", err)
	}
	env := newPayoutBatchTestEnv(t, true)
	if _, _, err := env.svc.prepareTx(ctx, riskFailTx{queryRowErr: sentinel},
		fundingOfficer(payoutBatchTestActor), "req", []string{payoutBatchTestClaimOne}); !errors.Is(err, sentinel) {
		t.Fatalf("prepare tx lock = %v", err)
	}
}
