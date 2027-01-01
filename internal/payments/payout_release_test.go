package payments

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
	"github.com/mtjikuzu/civiclevy/internal/testpack"
)

const (
	payoutReleaseTestActor    = "treasury-second"
	payoutReleaseTestApprover = "treasury-approver"
	payoutReleaseTestMaker    = "treasury-maker"
	payoutReleaseTestReason   = "channel unavailable"
)

type payoutReleaseTestEnv struct {
	payoutBatchTestEnv
	url     string
	signer  *releaseTestSigner
	channel *releaseTestChannel
}

type releaseTestSigner struct {
	mu     sync.Mutex
	keyID  string
	key    ed25519.PrivateKey
	err    error
	custom func([]byte) SignedPayoutFile
	calls  int
}

func (s *releaseTestSigner) SignPayoutFile(ctx context.Context, file []byte,
) (SignedPayoutFile, error) {
	if err := ctx.Err(); err != nil {
		return SignedPayoutFile{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls++
	if s.err != nil {
		return SignedPayoutFile{}, s.err
	}
	if s.custom != nil {
		return s.custom(file), nil
	}
	return SignedPayoutFile{KeyID: s.keyID, Signature: ed25519.Sign(s.key, file)}, nil
}

func (s *releaseTestSigner) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

func (s *releaseTestSigner) verify(file []byte, signature string) bool {
	raw, err := hex.DecodeString(signature)
	return err == nil && ed25519.Verify(s.key.Public().(ed25519.PublicKey), file, raw)
}

type releaseTestChannel struct {
	mu             sync.Mutex
	failRemaining  int
	failAfterStore bool
	calls          int
	writes         int
	held           map[string][]byte
}

func (c *releaseTestChannel) HandOff(ctx context.Context, handoff PayoutHandoff) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.failRemaining > 0 {
		c.failRemaining--
		if c.failAfterStore {
			c.storeLocked(handoff)
		}
		return errors.New(payoutReleaseTestReason)
	}
	c.storeLocked(handoff)
	return nil
}

func (c *releaseTestChannel) storeLocked(handoff PayoutHandoff) {
	if c.held == nil {
		c.held = make(map[string][]byte)
	}
	if _, ok := c.held[handoff.MessageID]; !ok {
		c.held[handoff.MessageID] = append([]byte(nil), handoff.File...)
		c.writes++
	}
}

func (c *releaseTestChannel) counts() (calls, writes, held int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls, c.writes, len(c.held)
}

func newPayoutReleaseTestEnv(t *testing.T) payoutReleaseTestEnv {
	t.Helper()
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
	base := newPayoutBatchTestEnvUsing(t, st, pack, c, true)
	seed := bytes.Repeat([]byte{0x22}, ed25519.SeedSize)
	key := ed25519.NewKeyFromSeed(seed)
	signer := &releaseTestSigner{keyID: payoutReleaseTestKeyID, key: key}
	channel := &releaseTestChannel{}
	base.svc = NewPayoutBatchService(PayoutBatchDeps{
		Store: st, Pack: pack, Clock: c, Signer: signer, Channel: channel,
	})
	return payoutReleaseTestEnv{
		payoutBatchTestEnv: base, url: url, signer: signer, channel: channel,
	}
}

func prepareReleaseBatch(t *testing.T, env payoutBatchTestEnv) PayoutBatch {
	t.Helper()
	seedPayoutBatchQueuedClaim(t, env, defaultPayoutBatchClaim(env))
	batch, err := env.svc.Prepare(t.Context(), fundingOfficer(payoutBatchTestActor),
		"req-prepare", PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

func payoutReleasePath(batch PayoutBatch, action string) string {
	return PayoutBatchesPath + "/" + batch.Reference + "/" + action
}

func assertPayoutReleaseRefused(t *testing.T, env payoutReleaseTestEnv, batch PayoutBatch,
	actor auth.Principal, status int, reason domain.Code,
) {
	t.Helper()
	handler := NewPayoutBatchHandler(env.svc)
	rec := payoutHTTP(t, handler, actor, http.MethodPost, payoutReleasePath(batch, "signature"), "")
	if rec.Code != status || !strings.Contains(rec.Body.String(), string(reason)) {
		t.Fatalf("release refusal = %d %s, want %d %s", rec.Code, rec.Body, status, reason)
	}
	assertPayoutBatchUntouchedByRelease(t, env, batch.Reference)
}

func assertPayoutBatchUntouchedByRelease(t *testing.T, env payoutReleaseTestEnv, reference string) {
	t.Helper()
	var state, instructionState, signature string
	var revision int
	err := env.store.QueryRow(t.Context(), `SELECT b.state,i.state,b.signature,b.revision
		FROM payments.payout_batch b JOIN payments.payout_instruction i
		  ON i.batch_reference=b.reference WHERE b.reference=$1`, reference).
		Scan(&state, &instructionState, &signature, &revision)
	if err != nil || state != PayoutBatchStatePrepared ||
		instructionState != PayoutInstructionStateQueued || signature != "" || revision != 1 {
		t.Fatalf("batch after refusal = %s %s %q rev %d, err %v",
			state, instructionState, signature, revision, err)
	}
	var handoffs int
	if err := env.store.QueryRow(t.Context(),
		`SELECT count(*) FROM payments.payout_handoff`).Scan(&handoffs); err != nil || handoffs != 0 {
		t.Fatalf("handoffs after refusal = %d, err %v", handoffs, err)
	}
	calls, writes, held := env.channel.counts()
	if calls != 0 || writes != 0 || held != 0 {
		t.Fatalf("released refusals called channel %d/%d/%d", calls, writes, held)
	}
}

func TestPayoutBatchReleaseRefusesPreparer(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := prepareReleaseBatch(t, env.payoutBatchTestEnv)
	assertPayoutReleaseRefused(t, env, batch, fundingOfficer(payoutBatchTestActor),
		http.StatusForbidden, domain.ReasonPreparerIsReleaser)
	if env.signer.callCount() != 0 {
		t.Fatal("preparer refusal called the signer")
	}
}

func TestPayoutBatchReleaseRefusesApproverAndMaker(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := prepareReleaseBatch(t, env.payoutBatchTestEnv)
	seedPayoutReleaseApproval(t, env.store, payoutReleaseTestMaker, payoutReleaseTestApprover)
	approver := fundingOfficer(payoutReleaseTestApprover)
	assertPayoutReleaseRefused(t, env, batch, approver,
		http.StatusForbidden, domain.ReasonApproverIsReleaser)
	maker := fundingOfficer(payoutReleaseTestMaker)
	assertPayoutReleaseRefused(t, env, batch, maker,
		http.StatusForbidden, domain.ReasonApproverIsReleaser)
	if env.signer.callCount() != 0 {
		t.Fatal("approver refusal called the signer")
	}
}

func seedPayoutReleaseApproval(t *testing.T, st *Store, maker, approver string) {
	t.Helper()
	var id int64
	err := st.QueryRow(t.Context(), `INSERT INTO payments.approval
		(target_kind,target_reference,maker,state,pinned_schedule)
		VALUES ('refund',$1,$2,'open','{}'::jsonb) RETURNING id`,
		payoutBatchTestClaimOne, maker).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	_, err = st.Exec(t.Context(), `INSERT INTO payments.refund_claim_decision
		(claim_reference,approval_id,actor,role,decision,rationale,decided_at)
		VALUES ($1,$2,$3,'refund_approver','approve','Checked.',now())`,
		payoutBatchTestClaimOne, id, approver)
	if err != nil {
		t.Fatal(err)
	}
}

func TestPayoutBatchReleaseRefusesDigestMismatch(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := prepareReleaseBatch(t, env.payoutBatchTestEnv)
	tamperPayoutBatchFile(t, env.url, batch.Reference)
	// The preparer is refused before the digest check; a second officer reaches it.
	handler := NewPayoutBatchHandler(env.svc)
	rec := payoutHTTP(t, handler, fundingOfficer(payoutBatchTestActor), http.MethodPost,
		payoutReleasePath(batch, "signature"), "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("preparer on altered file = %d %s", rec.Code, rec.Body)
	}
	other := fundingOfficer(payoutReleaseTestActor)
	rec = payoutHTTP(t, handler, other, http.MethodPost,
		payoutReleasePath(batch, "signature"), "")
	if rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), string(domain.ReasonDigestMismatch)) {
		t.Fatalf("digest mismatch = %d %s", rec.Code, rec.Body)
	}
	assertPayoutBatchUntouchedByRelease(t, env, batch.Reference)
	if env.signer.callCount() != 0 {
		t.Fatal("digest mismatch called the signer")
	}
}

func tamperPayoutBatchFile(t *testing.T, url, reference string) {
	t.Helper()
	admin, err := pgx.Connect(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	if _, err := admin.Exec(t.Context(),
		`ALTER TABLE payments.payout_batch DISABLE TRIGGER payout_batch_file_guard`); err != nil {
		t.Fatal(err)
	}
	tag, err := admin.Exec(t.Context(),
		`UPDATE payments.payout_batch SET file_bytes=$2 WHERE reference=$1`,
		reference, []byte("<tampered-payout-file/>"))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("tamper payout file = %v, rows %d", err, tag.RowsAffected())
	}
}

func TestPayoutBatchReleaseSignsAndRepeatsFailedHandoffOnce(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	env.channel.failRemaining = 1
	env.channel.failAfterStore = true
	batch := prepareReleaseBatch(t, env.payoutBatchTestEnv)
	handler := NewPayoutBatchHandler(env.svc)
	actor := fundingOfficer(payoutReleaseTestActor)
	rec := payoutHTTP(t, handler, actor, http.MethodPost,
		payoutReleasePath(batch, "signature"), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("release = %d %s", rec.Code, rec.Body)
	}
	var released PayoutBatch
	if err := json.Unmarshal(rec.Body.Bytes(), &released); err != nil {
		t.Fatal(err)
	}
	assertReleasedPayoutBatch(t, env, released, actor)
	calls, writes, held := env.channel.counts()
	if calls != 1 || writes != 1 || held != 1 {
		t.Fatalf("first handoff calls=%d writes=%d held=%d", calls, writes, held)
	}
	assertPayoutHandoffState(t, env, batch.Reference, payoutHandoffStatePending, 1)
	if err := env.svc.handOff(t.Context(), "PBT-MISSING"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing handoff = %v", err)
	}
	env.svc.channel = nil
	if err := env.svc.RetryHandoffs(t.Context()); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("retry without channel = %v", err)
	}
	env.svc.channel = env.channel
	if err := env.svc.RetryHandoffs(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls, writes, held = env.channel.counts()
	if calls != 2 || writes != 1 || held != 1 {
		t.Fatalf("repeated handoff calls=%d writes=%d held=%d", calls, writes, held)
	}
	assertPayoutHandoffState(t, env, batch.Reference, payoutHandoffStateConfirmed, 2)
	if err := env.svc.handOff(t.Context(), batch.Reference); err != nil {
		t.Fatalf("confirmed handoff repeat = %v", err)
	}
	assertPayoutReleaseHistory(t, env)
	rec = payoutHTTP(t, handler, actor, http.MethodPost,
		payoutReleasePath(batch, "signature"), "")
	if rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), string(domain.ReasonBatchAlreadyReleased)) {
		t.Fatalf("repeated release = %d %s", rec.Code, rec.Body)
	}
	rec = payoutHTTP(t, handler, actor, http.MethodPost,
		payoutReleasePath(batch, "cancellation"), "")
	if rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), string(domain.ReasonBatchAlreadyReleased)) {
		t.Fatalf("cancel released = %d %s", rec.Code, rec.Body)
	}
	if err := env.svc.RetryHandoffs(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls, writes, held = env.channel.counts()
	if calls != 2 || writes != 1 || held != 1 {
		t.Fatalf("retry after confirm calls=%d writes=%d held=%d", calls, writes, held)
	}
}

func assertReleasedPayoutBatch(t *testing.T, env payoutReleaseTestEnv, batch PayoutBatch,
	actor auth.Principal,
) {
	t.Helper()
	if batch.State != PayoutBatchStateReleased || batch.ReleasedBy != actor.ID ||
		batch.ReleasedAt == nil || !batch.ReleasedAt.Equal(env.clock.Now().UTC().Truncate(time.Microsecond)) ||
		batch.SigningKeyID != payoutReleaseTestKeyID || batch.Signature == "" ||
		batch.Revision != 2 || len(batch.Instructions) != 1 ||
		batch.Instructions[0].State != PayoutInstructionStateSent {
		t.Fatalf("released batch = %+v", batch)
	}
	file, err := env.svc.File(t.Context(), fundingOfficer(payoutBatchTestActor), batch.Reference)
	if err != nil {
		t.Fatal(err)
	}
	if !env.signer.verify(file.Bytes, batch.Signature) {
		t.Fatal("stored signature did not verify against the frozen file")
	}
}

func assertPayoutHandoffState(t *testing.T, env payoutReleaseTestEnv, reference, want string,
	attempts int,
) {
	t.Helper()
	handoff, err := loadPayoutHandoff(t.Context(), env.store, reference)
	if err != nil || handoff.State != want || handoff.Attempts != attempts ||
		(want == payoutHandoffStateConfirmed) != (handoff.ConfirmedAt != nil) {
		t.Fatalf("handoff = %+v, err %v; want %s attempts %d", handoff, err, want, attempts)
	}
	if want == payoutHandoffStatePending && handoff.LastError != payoutReleaseTestReason {
		t.Fatalf("pending handoff last error = %q", handoff.LastError)
	}
}

func assertPayoutReleaseHistory(t *testing.T, env payoutReleaseTestEnv) {
	t.Helper()
	assertPayoutBatchHistoryCounts(t, env.payoutBatchTestEnv, payoutBatchReleasedAction)
	assertPayoutBatchHistoryCounts(t, env.payoutBatchTestEnv, payoutInstructionSentAction)
}

func TestPayoutBatchCancellationCancelsPreparedBatch(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := prepareReleaseBatch(t, env.payoutBatchTestEnv)
	handler := NewPayoutBatchHandler(env.svc)
	actor := fundingOfficer(payoutReleaseTestActor)
	rec := payoutHTTP(t, handler, actor, http.MethodPost,
		payoutReleasePath(batch, "cancellation"), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s", rec.Code, rec.Body)
	}
	var cancelled PayoutBatch
	if err := json.Unmarshal(rec.Body.Bytes(), &cancelled); err != nil {
		t.Fatal(err)
	}
	if cancelled.State != PayoutBatchStateCancelled || cancelled.CancelledBy != actor.ID ||
		cancelled.CancelledAt == nil ||
		!cancelled.CancelledAt.Equal(env.clock.Now().UTC().Truncate(time.Microsecond)) ||
		cancelled.Revision != 2 || len(cancelled.Instructions) != 1 ||
		cancelled.Instructions[0].State != PayoutInstructionStateWithdrawn {
		t.Fatalf("cancelled batch = %+v", cancelled)
	}
	assertPayoutBatchHistoryCounts(t, env.payoutBatchTestEnv, payoutBatchCancelledAction)
	rec = payoutHTTP(t, handler, actor, http.MethodPost,
		payoutReleasePath(batch, "cancellation"), "")
	if rec.Code != http.StatusConflict ||
		!strings.Contains(rec.Body.String(), string(domain.ReasonInvalidState)) {
		t.Fatalf("repeated cancel = %d %s", rec.Code, rec.Body)
	}
	rebatched, err := env.svc.Prepare(t.Context(), fundingOfficer(payoutBatchTestActor),
		"req-rebatch", PayoutBatchRequest{Claims: []string{payoutBatchTestClaimOne}})
	if err != nil || rebatched.Reference == batch.Reference ||
		rebatched.Instructions[0].State != PayoutInstructionStateQueued {
		t.Fatalf("rebatch = %+v, err %v", rebatched, err)
	}
}

func TestPayoutBatchReleaseRequiresWiringRoleAndState(t *testing.T) {
	t.Parallel()
	unwired := NewPayoutBatchService(PayoutBatchDeps{})
	if _, err := unwired.Release(t.Context(), fundingOfficer(payoutBatchTestActor),
		"req", "PBT-1"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unwired release = %v", err)
	}
	if err := unwired.RetryHandoffs(t.Context()); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unwired retry = %v", err)
	}
	env := newPayoutReleaseTestEnv(t)
	applicant := auth.Principal{ID: "applicant", Roles: []auth.Role{auth.RoleApplicant}}
	if _, err := env.svc.Release(t.Context(), applicant, "req", "PBT-1"); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("applicant release = %v", err)
	}
	if _, err := unwired.Cancel(t.Context(), fundingOfficer(payoutBatchTestActor),
		"req", "PBT-1"); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("unwired cancel = %v", err)
	}
	if _, err := env.svc.Cancel(t.Context(), applicant, "req", "PBT-1"); conflictReason(err) != domain.ReasonRoleMissing {
		t.Fatalf("applicant cancel = %v", err)
	}
	actor := fundingOfficer(payoutReleaseTestActor)
	if _, err := env.svc.Release(t.Context(), actor, "req", " "); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank release = %v", err)
	}
	if _, err := env.svc.Cancel(t.Context(), actor, "req", " "); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("blank cancel = %v", err)
	}
	if _, err := env.svc.Release(t.Context(), actor, "req", "PBT-MISSING"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing release = %v", err)
	}
	if _, err := env.svc.Cancel(t.Context(), actor, "req", "PBT-MISSING"); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing cancel = %v", err)
	}
	batch := prepareReleaseBatch(t, env.payoutBatchTestEnv)
	if _, err := env.svc.Withdraw(t.Context(), fundingOfficer(payoutBatchTestActor),
		"req-withdraw", batch.Reference); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.Release(t.Context(), actor, "req", batch.Reference); conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("withdrawn release = %v", err)
	}
	if _, err := env.svc.Cancel(t.Context(), actor, "req", batch.Reference); conflictReason(err) != domain.ReasonInvalidState {
		t.Fatalf("withdrawn cancel = %v", err)
	}
}

func TestPayoutBatchReleaseRollsBackSignerFailure(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	batch := prepareReleaseBatch(t, env.payoutBatchTestEnv)
	sentinel := errors.New("signer failed")
	env.signer.err = sentinel
	actor := fundingOfficer(payoutReleaseTestActor)
	if _, err := env.svc.Release(t.Context(), actor, "req", batch.Reference); !errors.Is(err, domain.ErrUnavailable) || !errors.Is(err, sentinel) {
		t.Fatalf("signer failure = %v", err)
	}
	assertPayoutBatchUntouchedByRelease(t, env, batch.Reference)
	env.signer.err = nil
	env.signer.custom = func([]byte) SignedPayoutFile { return SignedPayoutFile{} }
	if _, err := env.svc.Release(t.Context(), actor, "req", batch.Reference); !errors.Is(err, domain.ErrUnavailable) {
		t.Fatalf("empty signature = %v", err)
	}
	assertPayoutBatchUntouchedByRelease(t, env, batch.Reference)
}

func TestPayoutReleaseStoreErrorsPropagate(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sentinel := errors.New("payout release store failed")
	row := releasedPayoutBatchForTest()
	handoff := storedPayoutHandoff{
		BatchReference: row.Reference, MessageID: row.Reference,
		State: payoutHandoffStatePending, CreatedAt: row.PreparedAt,
	}
	if err := updatePayoutBatchReleased(ctx, riskFailTx{execErr: sentinel}, row, 1); !errors.Is(err, sentinel) {
		t.Fatalf("update released = %v", err)
	}
	if err := updatePayoutBatchReleased(ctx, riskFailTx{}, row, 1); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("update released conflict = %v", err)
	}
	if err := updatePayoutBatchCancelled(ctx, riskFailTx{execErr: sentinel}, row, 1); !errors.Is(err, sentinel) {
		t.Fatalf("update cancelled = %v", err)
	}
	if err := updatePayoutBatchCancelled(ctx, riskFailTx{}, row, 1); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("update cancelled conflict = %v", err)
	}
	if _, err := markPayoutInstructionsSent(ctx, riskFailTx{execErr: sentinel}, row.Reference); !errors.Is(err, sentinel) {
		t.Fatalf("mark sent = %v", err)
	}
	if err := sentPayoutInstructions(ctx, riskFailTx{execErr: sentinel}, row.Reference, 1); !errors.Is(err, sentinel) {
		t.Fatalf("sent instructions error = %v", err)
	}
	if err := sentPayoutInstructions(ctx, riskFailTx{}, row.Reference, 1); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("sent instructions conflict = %v", err)
	}
	if err := insertPayoutHandoff(ctx, riskFailTx{execErr: sentinel}, handoff); !errors.Is(err, sentinel) {
		t.Fatalf("insert handoff = %v", err)
	}
	if _, err := loadPayoutHandoff(ctx, riskFailTx{queryRowErr: sentinel}, row.Reference); !errors.Is(err, sentinel) {
		t.Fatalf("load handoff = %v", err)
	}
	if _, err := loadPayoutHandoff(ctx, riskFailTx{queryRowErr: pgx.ErrNoRows}, row.Reference); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("missing handoff = %v", err)
	}
	if _, err := listPendingPayoutHandoffs(ctx, riskFailTx{queryErr: sentinel}); !errors.Is(err, sentinel) {
		t.Fatalf("list handoffs = %v", err)
	}
	if err := recordPayoutHandoffFailure(ctx, riskFailTx{execErr: sentinel},
		row.Reference, payoutReleaseTestReason, row.PreparedAt); !errors.Is(err, sentinel) {
		t.Fatalf("record failure = %v", err)
	}
	if err := confirmPayoutHandoff(ctx, riskFailTx{execErr: sentinel},
		row.Reference, row.PreparedAt); !errors.Is(err, sentinel) {
		t.Fatalf("confirm handoff = %v", err)
	}
	if err := confirmPayoutHandoff(ctx, riskFailTx{}, row.Reference, row.PreparedAt); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("confirm missing handoff = %v", err)
	}
}

func TestPayoutHandoffJobRepeatsPendingHandoff(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	env.channel.failRemaining = 1
	batch := prepareReleaseBatch(t, env.payoutBatchTestEnv)
	if _, err := env.svc.Release(t.Context(), fundingOfficer(payoutReleaseTestActor),
		"req-release", batch.Reference); err != nil {
		t.Fatal(err)
	}
	jobs, err := NewJobService(t.Context(), env.store, env.clock)
	if err != nil {
		t.Fatal(err)
	}
	jobs.PayoutHandoffs = env.svc
	if err := jobs.RunHourly(t.Context(), JobPayoutHandoff, env.clock.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	assertPayoutHandoffState(t, env, batch.Reference, payoutHandoffStateConfirmed, 2)
}

func TestSignatureReplayLeavesUnconfirmedHandoffPending(t *testing.T) {
	t.Parallel()
	env := newPayoutReleaseTestEnv(t)
	env.channel.failRemaining = 1
	env.channel.failAfterStore = true
	batch := prepareReleaseBatch(t, env.payoutBatchTestEnv)
	handler := NewPayoutBatchHandler(env.svc)
	sign := func(actor auth.Principal) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), actor),
			http.MethodPost, payoutReleasePath(batch, "signature"), http.NoBody)
		req.Header.Set("Idempotency-Key", "sign-once")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	actor := fundingOfficer(payoutReleaseTestActor)
	first, replay := sign(actor), sign(actor)
	if first.Code != http.StatusOK || replay.Code != first.Code || replay.Body.String() != first.Body.String() {
		t.Fatalf("signature %d %s, replay %d %s", first.Code, first.Body, replay.Code, replay.Body)
	}
	actor.Roles = nil
	if denied := sign(actor); denied.Code != http.StatusForbidden {
		t.Fatalf("replay after role removal = %d %s", denied.Code, denied.Body)
	}
	if calls, writes, held := env.channel.counts(); calls != 1 || writes != 1 || held != 1 {
		t.Fatalf("handoff calls=%d writes=%d held=%d", calls, writes, held)
	}
	assertPayoutHandoffState(t, env, batch.Reference, payoutHandoffStatePending, 1)
}
