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
	"github.com/mtjikuzu/civiclevy/internal/delivery"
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

func TestStartEventDeliveryIgnoresNilAndStopsOnCancel(t *testing.T) {
	t.Parallel()
	startEventDelivery(t.Context(), nil)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c := clock.NewFixedClock(time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC))
	startEventDelivery(ctx, delivery.NewDispatcher(nil, c, delivery.DefaultConfig(), nil))
}
