package server

import (
	"context"
	"fmt"
	"net/http"
	"time"
)

// ShutdownGrace is how long requests under way get to finish after SIGTERM.
// It must stay below the pod's terminationGracePeriodSeconds (Kubernetes'
// default, 30), after which the process is killed.
const ShutdownGrace = 20 * time.Second

// Serve runs srv until ctx ends, then stops taking requests and lets those
// under way finish for up to grace. It returns only once they have, so the
// caller may close what they use. An error means srv never listened, or that
// requests were still running when grace ran out.
func Serve(ctx context.Context, srv *http.Server, grace time.Duration) error {
	served := make(chan error, 1)
	go func() { served <- srv.ListenAndServe() }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.WithoutCancel(ctx), grace)
	defer cancel()
	if err := srv.Shutdown(shut); err != nil {
		return fmt.Errorf("shut down: %w", err)
	}
	return nil
}
