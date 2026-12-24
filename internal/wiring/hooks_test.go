package wiring

import (
	"context"
	"errors"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/delivery"
	"github.com/mtjikuzu/civiclevy/internal/party"
	"github.com/mtjikuzu/civiclevy/internal/registration"
)

func hookMethodName(t *testing.T, hook func(context.Context) error) string {
	t.Helper()
	if hook == nil {
		t.Fatal("after-poll hook is nil")
	}
	name := runtime.FuncForPC(reflect.ValueOf(hook).Pointer()).Name()
	name = strings.TrimSuffix(name, "-fm")
	if dot := strings.LastIndex(name, "."); dot >= 0 {
		name = name[dot+1:]
	}
	return name
}

func hookMethodNames(t *testing.T, hooks []func(context.Context) error) []string {
	t.Helper()
	names := make([]string, len(hooks))
	for i, hook := range hooks {
		names[i] = hookMethodName(t, hook)
	}
	return names
}

func TestServicesAfterPollHooksMatchProductionOrder(t *testing.T) {
	t.Parallel()
	var nilServices *Services
	if hooks := nilServices.AfterPollHooks(); hooks != nil {
		t.Fatalf("nil services hooks = %d, want none", len(hooks))
	}
	if hooks := (&Services{}).AfterPollHooks(); len(hooks) != 0 {
		t.Fatalf("empty services hooks = %d, want none", len(hooks))
	}
	services := &Services{Registration: &registration.Service{}, Party: &party.Service{}}
	want := []string{
		"DispatchCustomsHolds",
		"DispatchNotices",
		"RetryCompanyEntry",
		"DispatchDeregistrationFiling",
		"DispatchDueChecks",
		"DispatchDueRiskDeliveries",
	}
	if got := hookMethodNames(t, services.AfterPollHooks()); !reflect.DeepEqual(got, want) {
		t.Fatalf("after-poll hooks = %v, want %v", got, want)
	}
	onlyRegistration := &Services{Registration: &registration.Service{}}
	wantRegistration := []string{
		"DispatchCustomsHolds",
		"DispatchNotices",
		"DispatchDeregistrationFiling",
		"DispatchDueChecks",
		"DispatchDueRiskDeliveries",
	}
	if got := hookMethodNames(t, onlyRegistration.AfterPollHooks()); !reflect.DeepEqual(got, wantRegistration) {
		t.Fatalf("registration-only hooks = %v, want %v", got, wantRegistration)
	}
	onlyParty := &Services{Party: &party.Service{}}
	if got := hookMethodNames(t, onlyParty.AfterPollHooks()); !reflect.DeepEqual(got, []string{"RetryCompanyEntry"}) {
		t.Fatalf("party-only hooks = %v, want RetryCompanyEntry", got)
	}
}

func TestServicesDispatchPassRunsPollAndHooksAndJoinsErrors(t *testing.T) {
	t.Parallel()
	var nilServices *Services
	if _, err := nilServices.DispatchPass(t.Context()); err == nil || !strings.Contains(err.Error(), "dispatcher unavailable") {
		t.Fatalf("nil services DispatchPass error = %v, want dispatcher unavailable", err)
	}
	if _, err := (&Services{}).DispatchPass(t.Context()); err == nil || !strings.Contains(err.Error(), "dispatcher unavailable") {
		t.Fatalf("nil dispatcher DispatchPass error = %v, want dispatcher unavailable", err)
	}

	// A dispatcher without a store fails its poll, yet every hook still runs
	// and both errors are reported.
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	services := &Services{Dispatcher: delivery.NewDispatcher(nil, c, delivery.DefaultConfig(), nil)}
	if _, err := services.DispatchPass(t.Context()); err == nil {
		t.Fatal("DispatchPass with a failing poll and no hooks returned nil error")
	}

	hookErr := errors.New("hook failed")
	ran := 0
	dispatcher := delivery.NewDispatcher(nil, c, delivery.DefaultConfig(), nil)
	result, err := runDispatchPass(t.Context(), dispatcher, []func(context.Context) error{
		func(context.Context) error { ran++; return nil },
		func(context.Context) error { ran++; return hookErr },
	})
	if result.Acknowledged != 0 || result.Failed != 0 || result.DeadLettered != 0 || len(result.Deliveries) != 0 ||
		!errors.Is(err, hookErr) || !strings.Contains(err.Error(), "delivery store unavailable") {
		t.Fatalf("runDispatchPass result=%+v err=%v, want joined poll and hook errors", result, err)
	}
	if ran != 2 {
		t.Fatalf("hooks ran = %d, want 2", ran)
	}
}
