//go:build integration

package main

import (
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
)

// TestHandlePrompt_RunsFullSubstitutionChainOnPi: the text the pinned pi
// sends its model is the prompt with every placeholder resolved, as on
// OpenCode (handleprompt_test.go).
func TestHandlePrompt_RunsFullSubstitutionChainOnPi(t *testing.T) {
	adapter, fake := newPiTestAdapter(t, func(int, pitest.Request) []map[string]any { return pitest.TextReply("done") })
	checkSubstitutionChain(t, adapter, func() string {
		reqs := fake.Requests()
		if len(reqs) == 0 {
			return ""
		}
		return reqs[0].LastUserText()
	})
}
