package api

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"github.com/voidstarit/rookery/internal/fleet"
)

type coverageReconciler struct {
	mu    sync.Mutex
	wake  chan struct{}
	calls int
	err   error
}

func newCoverageReconciler(err error) *coverageReconciler {
	return &coverageReconciler{wake: make(chan struct{}, 1), err: err}
}

func (c *coverageReconciler) ReconcileFleet(context.Context, fleet.Guard) error {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()
	return c.err
}

func (c *coverageReconciler) WakeFleet() {}

func (c *coverageReconciler) FleetWake() <-chan struct{} { return c.wake }

func (c *coverageReconciler) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func TestServerFleetGuardAndReconciler(t *testing.T) {
	server := &Server{logger: zerolog.Nop()}
	if server.Epoch() != 0 || server.CanProvision(0) || server.CanProvision(1) {
		t.Fatal("fresh server fleet guard should be unready")
	}
	server.fleetEpoch.Store(5)
	server.fleetReady.Store(true)
	if server.Epoch() != 5 || !server.CanProvision(5) || server.CanProvision(4) || server.CanProvision(0) {
		t.Fatal("ready server fleet guard checks failed")
	}

	server.SetFleetController(nil)
	done := make(chan struct{})
	go func() {
		server.RunFleetReconciler(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("RunFleetReconciler with nil controller did not return")
	}

	for _, reconcileErr := range []error{nil, errors.New("fleet failed")} {
		reconciler := newCoverageReconciler(reconcileErr)
		server.SetFleetController(reconciler)
		ctx, cancel := context.WithCancel(context.Background())
		finished := make(chan struct{})
		go func() {
			server.RunFleetReconciler(ctx)
			close(finished)
		}()
		reconciler.wake <- struct{}{}
		deadline := time.Now().Add(time.Second)
		for reconciler.count() == 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if reconciler.count() == 0 {
			t.Fatal("RunFleetReconciler did not reconcile after wake")
		}
		cancel()
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Fatal("RunFleetReconciler did not stop after cancel")
		}
	}
}
