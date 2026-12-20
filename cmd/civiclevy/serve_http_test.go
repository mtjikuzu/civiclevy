package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mtjikuzu/civiclevy/internal/clock"
)

type failingListener struct{}

func (failingListener) Accept() (net.Conn, error) {
	return nil, &net.OpError{Op: "accept", Err: net.ErrClosed}
}

func (failingListener) Close() error   { return nil }
func (failingListener) Addr() net.Addr { return &net.TCPAddr{} }

func TestServeHTTPReportsServeError(t *testing.T) {
	t.Parallel()
	srv := &http.Server{Handler: http.NewServeMux()}
	err := serveHTTP(t.Context(), slog.Default(), failingListener{}, srv)
	if err == nil || !strings.Contains(err.Error(), "serve:") {
		t.Fatalf("serveHTTP error = %v, want serve error", err)
	}
}

func TestServeHTTPShutsDownOnCancel(t *testing.T) {
	t.Parallel()
	l := listenLocal(t)
	ctx, cancel := context.WithCancel(t.Context())
	srv := &http.Server{Handler: http.NewServeMux()}
	errc := make(chan error, 1)
	go func() { errc <- serveHTTP(ctx, slog.Default(), l, srv) }()
	cancel()
	select {
	case err := <-errc:
		if err != nil {
			t.Fatalf("serveHTTP = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("serveHTTP did not return after cancellation")
	}
}

func TestNewHTTPServerSetsTimeouts(t *testing.T) {
	t.Parallel()
	srv := newHTTPServer(clock.RealClock{}, nil, slog.Default(), nil, nil)
	if srv.ReadHeaderTimeout == 0 || srv.ReadTimeout == 0 || srv.WriteTimeout == 0 || srv.IdleTimeout == 0 {
		t.Fatalf("newHTTPServer timeouts = %v %v %v %v, want all set",
			srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout)
	}
}
