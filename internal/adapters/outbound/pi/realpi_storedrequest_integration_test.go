//go:build integration

package pi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/domain/influence"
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

// TestStoredRequest_EachUnitHasItsBytes: on every step of a storing turn, the
// influence measure (technical plan §52.5) ties each unit of the manifest to
// the bytes of the stored request that hold it, and the request it would
// replay with all the guidance removed keeps everything else: a file, an ADR
// and a file read by one command, a skill read through a link, a failed read.
func TestStoredRequest_EachUnitHasItsBytes(t *testing.T) {
	skillRoot, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(skillRoot, "tidy")
	script := []struct {
		tool  string
		input map[string]any
	}{
		{"read", map[string]any{"path": "repo/AGENTS.md"}},
		{"bash", map[string]any{"command": "cat repo/docs/adr/0001-x.md repo/c.txt"}},
		{"read", map[string]any{"path": "tidy-link/SKILL.md"}},
		{"read", map[string]any{"path": "repo/missing.md"}},
		{"bash", map[string]any{"command": "printf OUTPUT-MARKER"}},
	}
	r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
		if n < len(script) {
			return pitest.MessageEvents("tool_use", pitest.ToolBlock(0, "toolu_m"+string(rune('a'+n)), script[n].tool, script[n].input))
		}
		return pitest.TextReply("READ-ALL")
	}, func(c *Config) {
		c.Skills = []DeliveredSkill{{Name: "tidy", Path: filepath.Join(skillDir, "SKILL.md"), TreeID: strings.Repeat("b", 40)}}
	})
	gitRepo(t, filepath.Join(r.work, "repo"), map[string]string{
		"AGENTS.md": "AGENTS-MARKER\n", "docs/adr/0001-x.md": "ADR-MARKER\n", "c.txt": "CAT-MARKER\n",
	})
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: tidy\ndescription: Tidies.\n---\nSKILL-MARKER\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(skillDir, filepath.Join(r.work, "tidy-link")); err != nil {
		t.Fatal(err)
	}
	res := r.turn(context.Background(), storing(prompt("read every marker", nil)))
	if res.err != nil {
		t.Fatal(res.err)
	}
	res.complete(t)
	ms := manifests(res.events)
	sent, _ := storedRequests(res.events)
	if len(ms) != len(script)+1 || len(sent) != len(ms) {
		t.Fatalf("%d manifests and %d requests sent, want %d of each", len(ms), len(sent), len(script)+1)
	}
	guidance := []string{"AGENTS-MARKER", "ADR-MARKER", "CAT-MARKER", "SKILL-MARKER"}
	var lane []decisiontrace.Delta
	for i, m := range ms {
		d := manifestFromEvent(m)
		lane = append(lane, decisiontrace.Delta{Index: d.Index, Rebased: d.Rebased, Entered: d.Entered, Left: d.Left})
		body := rebuilt(t, m, sent[:i+1]...)
		request, err := influence.Place([]byte(body), spansOf(m), lane, r.work)
		if err != nil {
			t.Fatalf("step %d: %v", i+1, err)
		}
		candidates := request.Candidates(influence.Guidance)
		baseline, err := request.Arm(candidates, influence.Mask{}, influence.RemoveByPlaceholder)
		if err != nil {
			t.Fatal(err)
		}
		if string(baseline) != body {
			t.Errorf("step %d: a request with no thinking is not its own baseline", i+1)
		}
		without, err := request.Arm(candidates, influence.Mask{To: len(candidates)}, influence.RemoveByPlaceholder)
		if err != nil {
			t.Fatal(err)
		}
		for _, marker := range guidance {
			if strings.Contains(string(without), marker) {
				t.Errorf("step %d: %s is left with every candidate removed", i+1, marker)
			}
		}
		// What is not guidance stays: the prompt, and each call.
		for _, kept := range append([]string{"read every marker"}, []string{"toolu_ma", "toolu_mb", "toolu_mc", "toolu_md", "toolu_me", "OUTPUT-MARKER"}...) {
			if strings.Contains(body, kept) != strings.Contains(string(without), kept) {
				t.Errorf("step %d: %q went with the guidance", i+1, kept)
			}
		}
	}
	last := rebuilt(t, ms[len(ms)-1], sent...)
	for _, marker := range append(guidance, "OUTPUT-MARKER") {
		if !strings.Contains(last, marker) {
			t.Errorf("the last request never held %s: nothing here removes it", marker)
		}
	}
}

// spansOf are the labelled ranges a stored step's manifest lays out, as the
// read route serves them.
func spansOf(m sandboxws.StepManifest) []decisiontrace.RequestSpan {
	var l decisiontrace.RequestLayout
	for _, p := range m.RequestParts {
		l.Parts = append(l.Parts, decisiontrace.RequestPart{SHA256: p.Sha256, Bytes: int64(p.Bytes), Kind: p.Kind, Ref: textOf(p.Ref)})
	}
	return l.Spans()
}
