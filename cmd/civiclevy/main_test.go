package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/auth"
	"github.com/mtjikuzu/civiclevy/internal/clock"
	"github.com/mtjikuzu/civiclevy/internal/countrypack"
	"github.com/mtjikuzu/civiclevy/internal/store"
	"github.com/mtjikuzu/civiclevy/internal/store/storetest"
)

// waitForStatus polls url until it responds with wantStatus, returning the
// response body for the caller to read.
func waitForStatus(t *testing.T, url string, wantStatus int) []byte {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	deadlineCtx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	var lastStatus int
	var lastErr error
	for deadlineCtx.Err() == nil {
		req, err := http.NewRequestWithContext(deadlineCtx, http.MethodGet, url, http.NoBody)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
		} else {
			body, readErr := io.ReadAll(resp.Body)
			closeErr := resp.Body.Close()
			if readErr != nil {
				t.Fatalf("read response body: %v", readErr)
			}
			if closeErr != nil {
				t.Fatalf("close response body: %v", closeErr)
			}
			if resp.StatusCode == wantStatus {
				return body
			}
			lastStatus = resp.StatusCode
		}
		time.Sleep(10 * time.Millisecond)
	}
	if lastErr != nil {
		t.Fatalf("GET %s: %v", url, lastErr)
	}
	t.Fatalf("GET %s: last status %d, want %d", url, lastStatus, wantStatus)
	return nil
}

// listenLocal binds an ephemeral loopback listener for a test.
func listenLocal(t *testing.T) net.Listener {
	t.Helper()
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	return l
}

func TestRunServesHealthzAndShutsDown(t *testing.T) {
	t.Parallel()
	l := listenLocal(t)
	getenv := func(string) string { return "" }

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, getenv, io.Discard, l)
	}()

	body := waitForStatus(t, "http://"+l.Addr().String()+"/healthz", http.StatusOK)
	if !strings.Contains(string(body), `"status":"ok"`) {
		t.Fatalf("healthz body = %q, want status ok", body)
	}

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("run = %v, want nil after context cancellation", err)
	}
}

func TestRunWithoutDatabaseReportsNotReady(t *testing.T) {
	t.Parallel()
	l := listenLocal(t)
	getenv := func(string) string { return "" }

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, getenv, io.Discard, l)
	}()

	body := waitForStatus(t, "http://"+l.Addr().String()+"/readyz", http.StatusServiceUnavailable)
	if !strings.Contains(string(body), `"detail":"service is not ready"`) {
		t.Fatalf("readyz body = %q, want service is not ready problem", body)
	}

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
}

func TestRunInvalidDatabaseURL(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string {
		if key == "DATABASE_URL" {
			return "://not-a-url"
		}
		return ""
	}
	if err := run(t.Context(), getenv, io.Discard); err == nil {
		t.Fatal("run with invalid DATABASE_URL = nil, want error")
	}
}

func TestRunBindsConfiguredAddress(t *testing.T) {
	t.Parallel()
	probe := listenLocal(t)
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	getenv := func(key string) string {
		if key == "CIVICLEVY_ADDR" {
			return fmt.Sprintf("127.0.0.1:%d", port)
		}
		return ""
	}

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		errc <- run(ctx, getenv, io.Discard)
	}()

	waitForStatus(t, fmt.Sprintf("http://127.0.0.1:%d/healthz", port), http.StatusOK)

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
}

// closedPortURL returns a database URL pointing at a local port that is
// guaranteed to be closed when this helper returns.
func closedPortURL(t *testing.T) string {
	t.Helper()
	l := listenLocal(t)
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatalf("close listener: %v", err)
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("split host port: %v", err)
	}
	return "postgres://nobody@127.0.0.1:" + port + "/nope?sslmode=disable"
}

func TestRunWithUnreachableDatabaseStartsButNotReady(t *testing.T) {
	t.Parallel()
	l := listenLocal(t)
	getenv := func(key string) string {
		if key == "DATABASE_URL" {
			return closedPortURL(t)
		}
		return ""
	}

	ctx, cancel := context.WithCancel(context.Background())
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, getenv, nil, l)
	}()

	waitForStatus(t, "http://"+l.Addr().String()+"/readyz", http.StatusServiceUnavailable)

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
}

func TestEnvOrNilGetter(t *testing.T) {
	t.Parallel()
	if got := envOr(nil, "KEY", "fallback"); got != "fallback" {
		t.Fatalf("envOr(nil) = %q, want fallback", got)
	}
}

func TestStartRefusesSimulatedAccountingBeforeListening(t *testing.T) {
	t.Parallel()
	env := map[string]string{"CIVICLEVY_ACCOUNTING_MODE": "simulated", "CIVICLEVY_ADDR": "invalid"}
	var output bytes.Buffer
	code := start(t.Context(), func(key string) string { return env[key] }, &output)
	if code != 1 || !strings.Contains(output.String(), "configure Accounting mode") {
		t.Fatalf("start = %d, %s, want Accounting mode refusal", code, output.String())
	}
}

func TestStartStartupFailureLogsAndReturnsOne(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string {
		if key == "DATABASE_URL" {
			return "://not-a-url"
		}
		return ""
	}

	var logs bytes.Buffer
	if code := start(t.Context(), getenv, &logs); code != 1 {
		t.Fatalf("start with invalid DATABASE_URL = %d, want 1", code)
	}
	got := logs.String()
	if !strings.Contains(got, "civiclevy startup failed") {
		t.Fatalf("start log = %q, want startup failure message", got)
	}
	if !strings.Contains(got, "level=ERROR") {
		t.Fatalf("start log = %q, want error level", got)
	}
}

func TestRunFailsWhenPackInvalid(t *testing.T) {
	t.Parallel()
	_ = t.Context()
	l := listenLocal(t)
	getenv := func(string) string { return "" }
	failingLoader := func(clock.Clock) (*countrypack.Pack, error) {
		return nil, errors.New("invalid pack")
	}

	if err := runWithListener(t.Context(), getenv, io.Discard, l, failingLoader); err == nil {
		t.Fatal("runWithListener with invalid pack = nil, want error")
	}
}

// TestStartupFailsOnNonBooleanGuard proves the startup path stops and
// surfaces an error naming a guard whose expression is not boolean.
func TestStartupFailsOnNonBooleanGuard(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	err := startupGuardError(t, "flag == 1")
	if err == nil {
		t.Fatal("runWithListener with non-boolean guard = nil, want error")
	}
	if !strings.Contains(err.Error(), "load country pack") {
		t.Fatalf("error %q does not surface the pack load failure", err)
	}
	if !strings.Contains(err.Error(), "startup_flag_guard") {
		t.Fatalf("error %q does not name guard startup_flag_guard", err)
	}
}

// TestStartupFailsOnUndeclaredGuardField proves the startup path stops and
// surfaces an error naming a guard that references an undeclared input.
func TestStartupFailsOnUndeclaredGuardField(t *testing.T) {
	t.Parallel()
	_ = t.Context()

	err := startupGuardError(t, "flag && not_declared")
	if err == nil {
		t.Fatal("runWithListener with undeclared guard field = nil, want error")
	}
	if !strings.Contains(err.Error(), "load country pack") {
		t.Fatalf("error %q does not surface the pack load failure", err)
	}
	if !strings.Contains(err.Error(), "startup_flag_guard") {
		t.Fatalf("error %q does not name guard startup_flag_guard", err)
	}
}

func startupGuardError(t *testing.T, expression string) error {
	t.Helper()
	data, err := os.ReadFile("../../internal/countrypack/packs/republic-of-example.json")
	if err != nil {
		t.Fatalf("read reference pack: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("decode reference pack: %v", err)
	}
	m["inputs"] = []any{map[string]any{"name": "flag", "type": "bool"}}
	m["guards"] = []any{map[string]any{"name": "startup_flag_guard", "expression": expression}}
	data, err = json.Marshal(m)
	if err != nil {
		t.Fatalf("encode reference pack: %v", err)
	}
	loader := func(c clock.Clock) (*countrypack.Pack, error) {
		return countrypack.Load(data, c)
	}
	return runWithListener(t.Context(), func(string) string { return "" }, io.Discard, nil, loader)
}

// TestPackEndpointRequiresAuthentication proves the public choices endpoint is
// mounted behind authentication on the running service.
func TestPackEndpointRequiresAuthentication(t *testing.T) {
	t.Parallel()
	l := listenLocal(t)
	getenv := func(string) string { return "" }

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, getenv, io.Discard, l)
	}()

	body := waitForStatus(t, "http://"+l.Addr().String()+"/api/v1/pack", http.StatusUnauthorized)
	if !strings.Contains(string(body), `"status":401`) {
		t.Fatalf("pack endpoint body = %q, want 401 problem", body)
	}

	cancel()
	if err := <-errc; err != nil {
		t.Fatalf("run = %v, want nil", err)
	}
}

func getWithSyntheticToken(t *testing.T, url, token string) (int, error) {
	t.Helper()
	client := &http.Client{Timeout: 5 * time.Second}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, http.NoBody)
	if err != nil {
		return 0, err
	}
	if token != "" {
		req.Header.Set(auth.SyntheticPrincipalHeader, token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	if err := resp.Body.Close(); err != nil {
		return 0, err
	}
	return resp.StatusCode, nil
}

func TestSyntheticPrincipalsAreGated(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		setting    string
		token      string
		wantStatus int
		wantLog    string
		wantNoLog  string
	}{
		{name: "unset rejects token", setting: "", token: "maker-a", wantStatus: http.StatusUnauthorized, wantNoLog: "synthetic principals enabled"},
		{name: "disabled rejects token", setting: "disabled", token: "maker-a", wantStatus: http.StatusUnauthorized, wantNoLog: "synthetic principals enabled"},
		{name: "enabled accepts token", setting: "enabled", token: "maker-a", wantStatus: http.StatusOK, wantLog: "synthetic principals enabled"},
		{name: "enabled rejects missing token", setting: "enabled", token: "", wantStatus: http.StatusUnauthorized, wantLog: "synthetic principals enabled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			runSyntheticPrincipalCase(t, tt.setting, tt.token, tt.wantStatus, tt.wantLog, tt.wantNoLog)
		})
	}
}

func runSyntheticPrincipalCase(t *testing.T, setting, token string, wantStatus int, wantLog, wantNoLog string) {
	t.Helper()
	l := listenLocal(t)
	var logs bytes.Buffer
	getenv := func(key string) string {
		if key == "CIVICLEVY_SYNTHETIC_PRINCIPALS" {
			return setting
		}
		return ""
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errc := make(chan error, 1)
	go func() {
		errc <- runWithListener(ctx, getenv, &logs, l)
	}()

	base := "http://" + l.Addr().String()
	waitForStatus(t, base+"/healthz", http.StatusOK)
	status, err := getWithSyntheticToken(t, base+"/api/v1/pack", token)
	cancel()
	runErr := <-errc
	if err != nil {
		t.Fatalf("pack request: %v", err)
	}
	if runErr != nil {
		t.Fatalf("runWithListener = %v, want nil", runErr)
	}
	if status != wantStatus {
		t.Fatalf("pack status = %d, want %d", status, wantStatus)
	}
	assertSyntheticPrincipalLog(t, logs.String(), wantLog, wantNoLog)
}

func assertSyntheticPrincipalLog(t *testing.T, got, wantLog, wantNoLog string) {
	t.Helper()
	if wantLog != "" && !strings.Contains(got, wantLog) {
		t.Fatalf("startup log = %q, missing %q", got, wantLog)
	}
	if wantNoLog != "" && strings.Contains(got, wantNoLog) {
		t.Fatalf("startup log = %q, unexpectedly contains %q", got, wantNoLog)
	}
	if strings.Contains(got, "maker-a") {
		t.Fatalf("startup log leaked synthetic token: %q", got)
	}
}

func TestStartCleanRunReturnsZero(t *testing.T) {
	t.Parallel()
	probe := listenLocal(t)
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()

	getenv := func(key string) string {
		if key == "CIVICLEVY_ADDR" {
			return fmt.Sprintf("127.0.0.1:%d", port)
		}
		return ""
	}

	ctx, cancel := context.WithCancel(context.Background())
	codec := make(chan int, 1)
	go func() {
		codec <- start(ctx, getenv, io.Discard)
	}()

	waitForStatus(t, fmt.Sprintf("http://127.0.0.1:%d/healthz", port), http.StatusOK)

	cancel()
	if code := <-codec; code != 0 {
		t.Fatalf("start = %d, want 0", code)
	}
}

// Finish schema setup before starting the HTTP readiness deadline.
func migratedDatabaseURL(t *testing.T, seed string) string {
	t.Helper()
	url := storetest.URL(t)
	st, err := store.New(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err = st.Init(t.Context()); err != nil {
		t.Fatal(err)
	}
	if seed != "" {
		if _, err := st.Exec(t.Context(), seed); err != nil {
			t.Fatal(err)
		}
	}
	return url
}

func TestServiceClockDefaultsToTheSystemClock(t *testing.T) {
	t.Parallel()
	c, err := serviceClock(func(string) string { return "" })
	if err != nil {
		t.Fatalf("serviceClock: %v", err)
	}
	if _, ok := c.(clock.RealClock); !ok {
		t.Fatalf("serviceClock() = %T, want the system clock", c)
	}
}

func TestServiceClockUsesTheDemonstrationFileWithSyntheticPrincipals(t *testing.T) {
	t.Parallel()
	path := t.TempDir() + "/clock"
	if err := os.WriteFile(path, []byte("2026-12-15T12:00:00Z"), 0o600); err != nil {
		t.Fatalf("write clock file: %v", err)
	}
	c, err := serviceClock(func(key string) string {
		return map[string]string{demoClockFileEnv: path, "CIVICLEVY_SYNTHETIC_PRINCIPALS": "enabled"}[key]
	})
	if err != nil {
		t.Fatalf("serviceClock: %v", err)
	}
	if got := c.Now(); got.Year() != 2026 || got.Month() != time.December || got.Day() != 15 {
		t.Fatalf("Now() = %v, want the demonstration day 2026-12-15", got)
	}
}

func TestServiceClockRefusesTheDemonstrationFileWithoutSyntheticPrincipals(t *testing.T) {
	t.Parallel()
	path := t.TempDir() + "/clock"
	if err := os.WriteFile(path, []byte("2026-12-15T12:00:00Z"), 0o600); err != nil {
		t.Fatalf("write clock file: %v", err)
	}
	for _, synthetic := range []string{"", "disabled", "true"} {
		_, err := serviceClock(func(key string) string {
			return map[string]string{demoClockFileEnv: path, "CIVICLEVY_SYNTHETIC_PRINCIPALS": synthetic}[key]
		})
		if err == nil || !strings.Contains(err.Error(), "local evaluation only") {
			t.Fatalf("serviceClock with synthetic principals %q = %v, want a local-evaluation refusal", synthetic, err)
		}
	}
}

func TestServiceClockRefusesAnUnreadableDemonstrationFile(t *testing.T) {
	t.Parallel()
	_, err := serviceClock(func(key string) string {
		return map[string]string{demoClockFileEnv: t.TempDir() + "/absent", "CIVICLEVY_SYNTHETIC_PRINCIPALS": "enabled"}[key]
	})
	if err == nil || !strings.Contains(err.Error(), demoClockFileEnv) {
		t.Fatalf("serviceClock with a missing file = %v, want an error naming %s", err, demoClockFileEnv)
	}
}
