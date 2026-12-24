package controlplane

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/app/modelcatalog"
	"github.com/narvidev/narvi/internal/app/modelrelay"
	"github.com/narvidev/narvi/internal/app/sessionactivity"
	"github.com/narvidev/narvi/internal/platform"
)

// TestNewHTTPServer_EndsTheRelayedCalls: the server's shutdown ends the model
// relay's calls in progress (technical plan §45.5), which the process would
// otherwise leave open in its ledger.
func TestNewHTTPServer_EndsTheRelayedCalls(t *testing.T) {
	t.Parallel()

	timeouts := platform.DefaultTimeouts()
	timeouts.ModelRelayDrainGrace = time.Millisecond
	relay := modelrelay.NewRelay(nil, modelrelay.Keys{}, modelcatalog.Resolver{}, nil, nil, timeouts)
	ended := make(chan struct{})
	relay.OnCut(func() { close(ended) })
	srv := newHTTPServer("", http.NotFoundHandler(), sessionactivity.NewWaiter(sessionactivity.Config{}), relay)
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Error("the shutdown left the relay's calls running")
	}
}
