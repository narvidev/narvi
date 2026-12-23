//go:build integration

package pi

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
)

// spools are the spool directories under the rig's slots.
func (r *rig) spools() []string {
	r.t.Helper()
	found, err := filepath.Glob(filepath.Join(r.root, "run", "proc", "*", "spool"))
	if err != nil {
		r.t.Fatal(err)
	}
	return found
}

// TestStoredRequest_IsTheRequestTheProviderReceived: on a turn that stores
// its requests, what each step's manifest lays out, rebuilt from the segments
// sent so far, is byte for byte the body the provider received for that step,
// a sub-agent's steps included; each later step adds only what its request
// has new; the spool is there while a step runs and gone once the turn has
// ended; and the same process's next turn, which does not store, spools and
// sends nothing.
func TestStoredRequest_IsTheRequestTheProviderReceived(t *testing.T) {
	var r *rig
	var during atomic.Int64
	r = newRig(t, func(n int, req pitest.Request) []map[string]any {
		if n == 1 {
			during.Store(int64(len(r.spools())))
		}
		return readThenAnswer("fixture.txt")(n, req)
	})
	if err := os.WriteFile(filepath.Join(r.work, "fixture.txt"), []byte("FIXTURE-CONTENT \u00e9 <>&\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := r.turn(context.Background(), storing(prompt("read the fixture", nil)))
	if res.err != nil {
		t.Fatal(res.err)
	}
	res.complete(t)
	reqs, ms := messageRequests(r.fake), manifests(res.events)
	sent, _ := storedRequests(res.events)
	if len(ms) != 2 || len(reqs) != 2 || len(sent) != 2 {
		t.Fatalf("%d manifests, %d requests, %d sent; want 2 of each", len(ms), len(reqs), len(sent))
	}
	for i, m := range ms {
		if got := rebuilt(t, m, sent[:i+1]...); got != reqs[i].Raw {
			t.Errorf("step %d lays out %d bytes, the provider received %d, or others", i+1, len(got), len(reqs[i].Raw))
		}
	}
	held := map[string]bool{}
	fresh := make([]int, len(sent))
	for i, s := range sent {
		for _, seg := range s.Segments {
			if !held[seg.SHA256] {
				held[seg.SHA256] = true
				fresh[i] += len(seg.Data)
			}
		}
	}
	if fresh[0] > len(reqs[0].Raw) || fresh[1] >= fresh[0]/2 {
		t.Errorf("the steps add %v bytes to requests of %d and %d, want the second only its new messages", fresh, len(reqs[0].Raw), len(reqs[1].Raw))
	}
	t.Logf("requests of %d and %d bytes add %v bytes, in %d and %d segments", len(reqs[0].Raw), len(reqs[1].Raw), fresh, len(sent[0].Segments), len(sent[1].Segments))
	if after := r.spools(); during.Load() != 1 || len(after) != 0 {
		t.Errorf("%d spools during the turn and %v after, want one, then none", during.Load(), after)
	}

	conversation := res.conversationID
	next := r.turn(context.Background(), prompt("again", &conversation))
	if next.err != nil {
		t.Fatal(next.err)
	}
	next.complete(t)
	sent, _ = storedRequests(next.events)
	for _, m := range manifests(next.events) {
		if len(m.RequestParts) != 0 || m.Capture != "recorded" {
			t.Errorf("a turn that does not store sent a manifest with capture %s and %d parts", m.Capture, len(m.RequestParts))
		}
	}
	if len(sent) != 0 || len(r.spools()) != 0 {
		t.Errorf("a turn that does not store sent %d requests and left %v", len(sent), r.spools())
	}
}

// TestStoredRequest_ASubAgentsToo: a storing turn's sub-agent has its own
// requests stored, each manifest of its lane and of the primary's laying out
// the exact body the provider received for that step; its spool is its own,
// and goes with its process, whose Stop is all that removes it.
func TestStoredRequest_ASubAgentsToo(t *testing.T) {
	var (
		r        *rig
		mu       sync.Mutex
		sub, own int
		during   int
	)
	r = newRig(t, func(_ int, req pitest.Request) []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		if isSubAgentRequest(req) {
			sub++
			if sub == 1 {
				during = len(r.spools())
				return pitest.ToolReply("read", map[string]any{"path": "fixture.txt"})
			}
			return pitest.TextReply("SUB-DONE")
		}
		own++
		if own == 1 {
			return subAgentCall("general", "SUB-PROMPT")
		}
		return pitest.TextReply("DONE")
	})
	if err := os.WriteFile(filepath.Join(r.work, "fixture.txt"), []byte("FIXTURE-CONTENT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := r.turn(context.Background(), storing(prompt("delegate it", nil)))
	if res.err != nil {
		t.Fatal(res.err)
	}
	res.complete(t)
	received := map[string]string{}
	for _, req := range messageRequests(r.fake) {
		received[rawSHA(req.Raw)] = req.Raw
	}
	sent, _ := storedRequests(res.events)
	lanes := map[bool]int{}
	for _, m := range manifests(res.events) {
		body, ok := received[textOf(m.PayloadSha256)]
		if !ok || rebuilt(t, m, sent...) != body {
			t.Errorf("step %s lays out no request the provider received", m.StepId)
		}
		delete(received, textOf(m.PayloadSha256))
		lanes[m.SubTaskId != nil]++
	}
	if lanes[true] != 2 || lanes[false] != 2 || len(received) != 0 {
		t.Errorf("%d manifests of the sub-agent's and %d of the primary's, %d requests with none; want 2, 2 and 0", lanes[true], lanes[false], len(received))
	}
	if after := r.spools(); during != 2 || len(after) != 0 {
		t.Errorf("%d spools while the sub-agent runs and %v after the turn, want two, then none", during, after)
	}
}
