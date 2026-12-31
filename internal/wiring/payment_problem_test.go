package wiring

import (
	"log/slog"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/accounting"
	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/domain"
	paymentsmodule "github.com/mtjikuzu/civiclevy/internal/payments"
	"github.com/mtjikuzu/civiclevy/internal/store"
)

const (
	wiringProblemReportedAction = "payment_problem_reported"
	wiringProblemClass          = "dishonoured"
	wiringProblemSource         = "taxpayer"
	wiringReversalJournal       = "JRN-WIRE-R"
)

func openProblemWiring(t *testing.T) (*Services, *store.Store, *store.Store) {
	t.Helper()
	ctx := t.Context()
	base, registry, filing, accountingStore := openAccountingModuleStores(t)
	paymentsStore, err := OpenPaymentsStore(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(paymentsStore.Close)
	if err := paymentsStore.ApplyRuntimeGrants(ctx); err != nil {
		t.Fatal(err)
	}
	c, pack := wiringPack(t)
	env := fullEnvironment(t)
	services, err := BuildContext(ctx, registry, pack, c, func(key string) string { return env[key] },
		slog.New(slog.DiscardHandler), WithFilingStore(filing), WithAccountingStore(accountingStore),
		WithPaymentsStore(paymentsStore))
	if err != nil {
		t.Fatal(err)
	}
	return services, paymentsStore, accountingStore
}

func TestManualProblemReportReachesLedgerAndReturnNoticeFollowsReversal(t *testing.T) {
	t.Parallel()
	services, paymentsStore, accountingStore := openProblemWiring(t)
	c, pack := wiringPack(t)
	service := paymentsmodule.NewPaymentService(paymentsmodule.PaymentDeps{
		Store: paymentsStore, Pack: pack, Clock: c,
	})
	cleared := recordClearedWiringPayment(t, service, "125.00", "", "E-WIRE-PROBLEM")
	part := cleared.Reference + "-1"
	dispatchWiringOutcomes(t, services)
	reportManualProblem(t, service, cleared.Reference)
	dispatchWiringOutcomes(t, services)
	dispatchWiringOutcomes(t, services)
	assertLedgerProblemReported(t, accountingStore, part)
	assertProblemInstructionAnswered(t, paymentsStore, part)
	appendWiringAccountingEvent(t, accountingStore, wiringAccountingEvent{
		ID: "payment-reversed:" + part, Action: "payment_reversed", Subject: part,
		Revision: 1, At: c.Now(), Payload: accounting.PaymentReversed{
			PaymentReply:     accounting.PaymentReply{PayloadSchema: domain.VersionOne("PaymentReversed")},
			PaymentReference: part, Class: wiringProblemClass,
			PenaltyAmount: "0.00", JournalReference: wiringReversalJournal,
		},
	})
	dispatchWiringOutcomes(t, services)
	assertProblemPaymentState(t, service, cleared.Reference, paymentsmodule.PaymentStateReversed)
	assertReturnNotified(t, paymentsStore, cleared.Reference)
	assertProblemClearedAfterClosure(t, services, service, paymentsStore, accountingStore, c.Now())
}

func reportManualProblem(t *testing.T, service *paymentsmodule.PaymentService, reference string) {
	t.Helper()
	actor := auth.Principal{ID: "wiring-payment-officer", Roles: []auth.Role{paymentsmodule.RolePaymentsOfficer}}
	view, err := service.ReportProblem(t.Context(), actor, "wire-problem", reference,
		paymentsmodule.PaymentProblemReportRequest{Class: wiringProblemClass, SourceParty: wiringProblemSource})
	if err != nil || view.State != paymentsmodule.PaymentStateReturnReported {
		t.Fatalf("report problem = %+v, %v", view, err)
	}
}

func assertLedgerProblemReported(t *testing.T, accountingStore *store.Store, part string) {
	t.Helper()
	var problemReference, class, source, reportedBy, state string
	err := accountingStore.QueryRow(t.Context(), `SELECT p.problem_reference, p.class,
		p.source_party, p.reported_by, p.state FROM problem_payment p
		JOIN receipt r ON r.id = p.receipt_id WHERE r.payment_reference = $1`, part).
		Scan(&problemReference, &class, &source, &reportedBy, &state)
	if err != nil || class != wiringProblemClass || source != wiringProblemSource ||
		reportedBy != paymentsmodule.Source || state != "reported" {
		t.Fatalf("ledger problem = %s/%s/%s/%s/%s, %v",
			problemReference, class, source, reportedBy, state, err)
	}
	if got := countRows(t, accountingStore, `SELECT count(*) FROM outbox
		WHERE event_type = 'io.civiclevy.accounting.instruction_applied'
		AND data->>'message' = $1 AND data->>'subject' = $2`, wiringProblemReportedAction, part); got != 1 {
		t.Fatalf("ledger problem applied answers = %d, want 1", got)
	}
}

func assertProblemInstructionAnswered(t *testing.T, paymentsStore *store.Store, part string) {
	t.Helper()
	var state string
	err := paymentsStore.QueryRow(t.Context(), `SELECT state FROM payments.instruction
		WHERE message = $1 AND reference = $2`, wiringProblemReportedAction, part).Scan(&state)
	if err != nil || state != paymentsmodule.InstructionStateAnswered {
		t.Fatalf("problem instruction state = %q, %v", state, err)
	}
}

func assertProblemPaymentState(t *testing.T, service *paymentsmodule.PaymentService,
	reference, want string,
) {
	t.Helper()
	actor := auth.Principal{ID: "wiring-reader", Roles: []auth.Role{paymentsmodule.RolePaymentsOfficer}}
	payment, err := service.Get(t.Context(), actor, "wire-read", reference)
	if err != nil || payment.State != want {
		t.Fatalf("payment %s = %s, %v; want %s", reference, payment.State, err, want)
	}
}

func assertReturnNotified(t *testing.T, paymentsStore *store.Store, paymentReference string) {
	t.Helper()
	if got := countRows(t, paymentsStore, `SELECT count(*) FROM payments.outbox
		WHERE event_type = $1 AND subject = $2`, paymentsmodule.PaymentReturnNotifiedType,
		paymentReference); got != 1 {
		t.Fatalf("return notices = %d, want 1", got)
	}
}

func assertProblemClearedAfterClosure(t *testing.T, services *Services,
	service *paymentsmodule.PaymentService, paymentsStore, accountingStore *store.Store, at time.Time,
) {
	t.Helper()
	cleared := recordClearedWiringPayment(t, service, "75.00", "", "E-WIRE-PROBLEM-2")
	part := cleared.Reference + "-1"
	dispatchWiringOutcomes(t, services)
	reportManualProblem(t, service, cleared.Reference)
	dispatchWiringOutcomes(t, services)
	appendWiringAccountingEvent(t, accountingStore, wiringAccountingEvent{
		ID: "problem-closed:" + part, Action: "payment_problem_closed", Subject: part,
		Revision: 1, At: at, Payload: accounting.PaymentProblemClosed{
			PaymentReply:     accounting.PaymentReply{PayloadSchema: domain.VersionOne("PaymentProblemClosed")},
			PaymentReference: part, ProblemReference: "PP-WIRE", Outcome: "no_reversal",
		},
	})
	dispatchWiringOutcomes(t, services)
	assertProblemPaymentState(t, service, cleared.Reference, paymentsmodule.PaymentStateCleared)
	if got := countRows(t, paymentsStore, `SELECT count(*) FROM payments.outbox
		WHERE event_type = $1 AND subject = $2`, paymentsmodule.PaymentReturnNotifiedType,
		cleared.Reference); got != 0 {
		t.Fatalf("no-reversal return notices = %d, want 0", got)
	}
}
