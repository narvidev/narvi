//go:build integration

package main

import (
	"sync"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
)

// newHeldPi is a heldRuntime on the pinned pi: its model answers only once
// released.
func newHeldPi(t *testing.T) heldRuntime {
	t.Helper()
	received, releaseCh := make(chan struct{}), make(chan struct{})
	var receiveOnce, releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseCh) }) }
	adapter, _ := newPiTestAdapter(t, func(int, pitest.Request) []map[string]any {
		receiveOnce.Do(func() { close(received) })
		<-releaseCh
		return pitest.TextReply("released: the turn ends here")
	})
	t.Cleanup(release) // first: the fake's Close waits for its answer
	return heldRuntime{adapter: adapter, received: received, release: release}
}

// The checkout and a turn exclude each other on pi as on OpenCode
// (checkout_test.go).
func TestHandleCheckout_BusyWhileATurnRunsOnPi(t *testing.T) {
	checkBusyWhileTurnRuns(t, newHeldPi(t))
}

func TestHandleCheckout_ATurnOnPiWaitsForACheckoutInProgress(t *testing.T) {
	checkTurnWaitsForCheckoutInProgress(t, newHeldPi(t))
}

func TestHandleCheckout_ATurnOnPiWaitsForARealCheckout(t *testing.T) {
	checkTurnWaitsForRealCheckout(t, newHeldPi(t))
}
