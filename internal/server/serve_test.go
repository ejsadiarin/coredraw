package server_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/ejsadiarin/coredraw/internal/server"
)

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

// serveSlow starts Serve with a handler that answers once release is closed,
// and sends it one request. It returns when that request is being handled.
func serveSlow(t *testing.T, grace time.Duration) (release chan struct{}, body chan string, served chan error) {
	t.Helper()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	t.Cleanup(stop)
	release, body, served = make(chan struct{}), make(chan string, 1), make(chan error, 1)
	started := make(chan struct{})
	srv := &http.Server{Addr: freeAddr(t), Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_, _ = io.WriteString(w, "saved")
	})}
	go func() { served <- server.Serve(ctx, srv, grace) }()
	go func() {
		var res *http.Response
		var err error
		for range 100 { // until it listens
			if res, err = http.Get("http://" + srv.Addr); !errors.Is(err, syscall.ECONNREFUSED) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err != nil {
			body <- "cut: " + err.Error()
			return
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		body <- string(b)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the request never reached the handler")
	}
	return release, body, served
}

func TestServe_SIGTERMLetsARequestUnderWayFinish(t *testing.T) {
	release, body, served := serveSlow(t, 5*time.Second)
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-served:
		t.Fatalf("Serve returned (%v) with a request still under way", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	if got := <-body; got != "saved" {
		t.Errorf("answer = %q, want %q", got, "saved")
	}
	if err := <-served; err != nil {
		t.Errorf("Serve = %v, want nil", err)
	}
}

func TestServe_GivesUpWhenGraceRunsOut(t *testing.T) {
	release, _, served := serveSlow(t, 50*time.Millisecond)
	defer close(release)
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-served:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Serve = %v, want deadline exceeded", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not give up")
	}
}

func TestServe_ReportsAPortInUse(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if err := server.Serve(context.Background(), &http.Server{Addr: l.Addr().String()}, time.Second); err == nil {
		t.Error("Serve = nil on a port in use, want an error")
	}
}
