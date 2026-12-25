// Package browsertest runs isolated Chrome journeys for the portal and HTTP tests.
package browsertest

import (
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
)

// Run starts a named browser session, runs the script once at mobile width
// and requires its success marker before shutting down the session.
func Run(t *testing.T, session, script string, execute func(env []string, input string, args ...string) ([]byte, error)) {
	t.Helper()
	env := driverEnv(session, freePort(t))
	run := func(input string, args ...string) {
		t.Helper()
		out, err := execute(env, input, args...)
		if bindConflict(args[0], out, err) {
			env = driverEnv(session, freePort(t))
			out, err = execute(env, input, args...)
		}
		if err != nil || (args[0] == "run" && !strings.Contains(string(out), "journey passed")) {
			t.Fatalf("browser %v: %v %s", args, err, out)
		}
	}
	defer run("", "stop")
	run("", "start")
	run("", "pages")
	run("", "selectpage", "1")
	run("", "resize", "320", "720")
	run(script, "run")
}

// The kernel can reassign the port between closing our listener and starting
// the bridge. Driver 0.1.39 reserves exit 48 for EADDRINUSE. Only retry that
// failed bind, before any browser interaction.
func bindConflict(command string, out []byte, err error) bool {
	return err != nil && command == "start" &&
		strings.Contains(string(out), "exited with code 48 before becoming ready on port ")
}

func driverEnv(session, port string) []string {
	return append(os.Environ(),
		"CHROME_DEVTOOLS_AXI_SESSION="+session,
		"CHROME_DEVTOOLS_AXI_PORT="+port,
		"CHROME_DEVTOOLS_AXI_IDLE_TIMEOUT_MS=60000",
	)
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
