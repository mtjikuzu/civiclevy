// Package browsertest runs isolated Chrome journeys for the portal and HTTP tests.
package browsertest

import (
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

const driver = "chrome-devtools-axi"

// Run starts a named browser session, runs the script once at mobile width
// and requires its success marker before shutting down the session.
func Run(t *testing.T, session, script string) {
	t.Helper()
	journey(t, session, script, (*exec.Cmd).CombinedOutput)
}

func configureDriver(cmd *exec.Cmd, session, port string) {
	cmd.Env = append(os.Environ(),
		"CHROME_DEVTOOLS_AXI_SESSION="+session,
		"CHROME_DEVTOOLS_AXI_PORT="+port,
		"CHROME_DEVTOOLS_AXI_IDLE_TIMEOUT_MS=60000",
	)
}

func journey(t *testing.T, session, script string, execute func(*exec.Cmd) ([]byte, error)) {
	t.Helper()
	ctx := t.Context()
	port := freePort(t)
	run := func(cmd *exec.Cmd) {
		t.Helper()
		configureDriver(cmd, session, port)
		out, err := execute(cmd)
		if err != nil || (cmd.Args[1] == "run" && !strings.Contains(string(out), "journey passed")) {
			t.Fatalf("browser %v: %v %s", cmd.Args[1:], err, out)
		}
	}
	defer run(exec.CommandContext(ctx, driver, "stop"))

	// The kernel can reassign the port between closing our listener and
	// starting the bridge. Driver 0.1.39 reserves exit 48 for EADDRINUSE.
	// Only retry that failed bind, before any browser interaction.
	start := exec.CommandContext(ctx, driver, "start")
	configureDriver(start, session, port)
	out, err := execute(start)
	if err != nil {
		if !strings.Contains(string(out), "exited with code 48 before becoming ready on port ") {
			t.Fatalf("browser start: %v %s", err, out)
		}
		port = freePort(t)
		run(exec.CommandContext(ctx, driver, "start"))
	}

	run(exec.CommandContext(ctx, driver, "pages"))
	run(exec.CommandContext(ctx, driver, "selectpage", "1"))
	run(exec.CommandContext(ctx, driver, "resize", "320", "720"))
	cmd := exec.CommandContext(ctx, driver, "run")
	cmd.Stdin = strings.NewReader(script)
	run(cmd)
}

func freePort(t *testing.T) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find free browser driver port: %v", err)
	}
	port := strconv.Itoa(listener.Addr().(*net.TCPAddr).Port)
	if err := listener.Close(); err != nil {
		t.Fatalf("release browser driver port: %v", err)
	}
	return port
}
