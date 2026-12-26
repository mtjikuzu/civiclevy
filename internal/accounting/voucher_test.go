package accounting

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

func (f requestFixture) readyDraft(t *testing.T) string {
	t.Helper()
	d, err := f.drafts.Create(t.Context(), f.maker, "create", Draft[examplePayload]{Payload: examplePayload{Note: "ready"}})
	if err != nil {
		t.Fatal(err)
	}
	return RequestsPath + d.Reference
}

func readVoucher(t *testing.T, body string) string {
	t.Helper()
	var result struct {
		Number string `json:"voucher_number"`
	}
	if err := json.Unmarshal([]byte(body), &result); err != nil {
		t.Fatal(err)
	}
	return result.Number
}

const firstVoucher = "26AD000001"

func TestConcurrentSubmissionsIssueGaplessVouchers(t *testing.T) {
	t.Parallel()
	f := requestSetup(t)
	start := make(chan struct{})
	var paths [20]string
	for i := range paths {
		paths[i] = f.readyDraft(t) + submitPath
	}
	var workers sync.WaitGroup
	var responses [len(paths)]*httptest.ResponseRecorder
	for i, path := range paths {
		workers.Go(func() {
			<-start
			responses[i] = f.serve(t, f.maker, path, revOne)
		})
	}
	close(start)
	workers.Wait()
	var numbers []string
	for _, res := range responses {
		if res.Code != 200 {
			t.Fatalf("submission = %d %s", res.Code, res.Body)
		}
		numbers = append(numbers, readVoucher(t, res.Body.String()))
	}
	slices.Sort(numbers)
	for i, number := range numbers {
		if want := fmt.Sprintf("26AD%06d", i+1); number != want {
			t.Fatalf("got %q, want %q", number, want)
		}
	}
}

func (f requestFixture) submitVoucher(t *testing.T, path, revision, want string) {
	t.Helper()
	body := f.call(t, f.maker, path+submitPath, revision, 200, "")
	if got := readVoucher(t, body); got != want {
		t.Fatalf("voucher = %q, want %q", got, want)
	}
}

func TestVoucherValidationAndRollbackLeaveNoGap(t *testing.T) {
	t.Parallel()
	f := requestSetup(t)
	invalid := RequestsPath + f.create(t).Reference
	f.call(t, f.maker, invalid+submitPath, revOne, 409, "invalid_state")
	if body := f.call(t, f.maker, invalid, "", 200, ""); strings.Contains(body, "voucher_number") {
		t.Fatalf("failed validation numbered a draft: %s", body)
	}

	path := f.readyDraft(t)
	// Roll back after both the counter and request have been written.
	rollback := errors.New("abort submission")
	err := f.service.store.WithTx(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		c := requestChange{actor: f.maker, reference: strings.TrimPrefix(path, RequestsPath), revision: 1, next: pendingState}
		current, err := f.service.forChange(ctx, tx, &c)
		if err != nil {
			return err
		}
		if _, err := f.service.apply(ctx, tx, current, c, f.service.clock.Now()); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("rollback = %v", err)
	}
	f.submitVoucher(t, path, revOne, firstVoucher)
	if got := readVoucher(t, f.call(t, f.other, path, "", 200, "")); got != firstVoucher {
		t.Fatalf("saved voucher = %q", got)
	}
}

func TestVoucherSeriesByLocalFiscalYearAndType(t *testing.T) {
	t.Parallel()
	f := requestSetup(t)
	f.service.pack.Timezone = "Etc/GMT+2"
	f.service.clock = clock.NewFixedClock(time.Date(2026, time.April, 1, 1, 0, 0, 0, time.UTC))
	first := f.readyDraft(t)
	f.submitVoucher(t, first, revOne, firstVoucher)
	f.submitVoucher(t, f.readyDraft(t), revOne, "26AD000002")
	next := f.readyDraft(t)
	f.service.clock = clock.NewFixedClock(time.Date(2026, time.April, 2, 12, 0, 0, 0, time.UTC))
	f.submitVoucher(t, next, revOne, "27AD000001")

	// A correction across the fiscal year boundary retains the original number.
	f.call(t, checker(firstSigner, supervisorRole), first+decisionPath, `{"revision":2,"decision":"send_back","reason":"correct date"}`, 200, "")
	f.submitVoucher(t, first, `{"revision":3}`, firstVoucher)
	f.submitVoucher(t, f.readyDraft(t), revOne, "27AD000002")

	kind := f.service.kinds[f.drafts.kind]
	kind.Name = "unmapped"
	if _, err := RegisterRequestKind(f.service, kind); err == nil {
		t.Fatal("registered a request kind without a voucher type")
	}
	kind.Name = "penalty"
	schedules := f.service.pack.Accounting.Approvals
	delete(schedules, kind.Name)
	if _, err := RegisterRequestKind(f.service, kind); err == nil {
		t.Fatal("registered a request kind without an approval schedule")
	}
	schedules[kind.Name] = schedules[exampleKind]
	drafts, err := RegisterRequestKind(f.service, kind)
	if err != nil {
		t.Fatal(err)
	}
	d, err := drafts.Create(t.Context(), f.maker, "create", Draft[json.RawMessage]{Payload: json.RawMessage(`{"note":"ready"}`)})
	if err != nil {
		t.Fatal(err)
	}
	f.submitVoucher(t, RequestsPath+d.Reference, revOne, "27P1000001")
}

func TestVoucherSeriesStopsAtSixDigits(t *testing.T) {
	t.Parallel()
	f := requestSetup(t)
	_, err := f.service.store.Exec(t.Context(), `INSERT INTO voucher_counter (fiscal_year, type, last_number)
		VALUES (2026, 'AD', 999998)`)
	if err != nil {
		t.Fatal(err)
	}
	f.submitVoucher(t, f.readyDraft(t), revOne, "26AD999999")
	path := f.readyDraft(t)
	f.call(t, f.maker, path+submitPath, revOne, 500, "")
	f.assertRequest(t, f.maker, path, draftState, 1, "0.00")
}
