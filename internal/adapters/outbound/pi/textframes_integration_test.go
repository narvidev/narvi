//go:build integration

package pi

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/sandboxagent/piproc/pitest"
)

// streamedText is a text block at index that the fake streams as n
// deltas, "<word>000 ", "<word>001 ", ...; whole is their concatenation.
func streamedText(index int, word string, n int) (events []map[string]any, whole string) {
	events = []map[string]any{{"type": "content_block_start", "index": index, "content_block": map[string]any{"type": "text", "text": ""}}}
	var b strings.Builder
	for i := range n {
		d := fmt.Sprintf("%s%03d ", word, i)
		b.WriteString(d)
		events = append(events, map[string]any{"type": "content_block_delta", "index": index, "delta": map[string]any{"type": "text_delta", "text": d}})
	}
	return append(events, map[string]any{"type": "content_block_stop", "index": index}), b.String()
}

// TestRealPi_TwoFramesPerTextPart pins pi's token cadence through this
// adapter, as TestTokenCadence_RealBinary_BoundedFramesPerTextPart pins
// OpenCode's: the loopback fake streams a text part in many deltas before
// a real read, and another after it; each part reaches the sink in two
// frames (§6.1, "Stored `token` frames"), a prefix of its text when it
// opens and its whole text, the last frame exactly the text the fake
// streamed; the turn completes and every event validates against the
// events schema.
func TestRealPi_TwoFramesPerTextPart(t *testing.T) {
	before, beforeText := streamedText(0, "w", 60)
	after, afterText := streamedText(0, "after", 40)
	r := newRig(t, func(n int, _ pitest.Request) []map[string]any {
		if n == 0 {
			return pitest.MessageEvents("tool_use", before, pitest.ToolBlock(1, "toolu_fake", "read", map[string]any{"path": "fixture.txt"}))
		}
		return pitest.MessageEvents("end_turn", after)
	})
	if err := os.WriteFile(filepath.Join(r.work, "fixture.txt"), []byte("FIXTURE-CONTENT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := r.turn(context.Background(), prompt("probe the token cadence", nil))
	if res.err != nil {
		t.Fatal(res.err)
	}
	if ec := res.complete(t); ec.Outcome != sandboxws.ExecutionCompleteOutcomeCompleted {
		t.Fatalf("outcome %s (%v), want completed", ec.Outcome, ec.Reason)
	}
	frames := map[string][]string{}
	var order []string
	for _, ev := range res.events {
		tok, ok := ev.(sandboxws.Token)
		if !ok {
			continue
		}
		if _, seen := frames[tok.MessageId]; !seen {
			order = append(order, tok.MessageId)
		}
		frames[tok.MessageId] = append(frames[tok.MessageId], tok.Text)
	}
	if len(order) != 2 {
		t.Fatalf("token frames arrived for %d parts %v, want 2 (the text before the read and the text after it)", len(order), order)
	}
	for i, whole := range []string{beforeText, afterText} {
		got := frames[order[i]]
		t.Logf("text part %s: %d frames, final %d bytes", order[i], len(got), len(got[len(got)-1]))
		if len(got) != 2 {
			t.Errorf("text part %s: %d token frames, want 2: the text when the part opens, then its whole text", order[i], len(got))
			continue
		}
		if got[0] == "" || len(got[0]) >= len(whole) || !strings.HasPrefix(whole, got[0]) {
			t.Errorf("text part %s: first frame %q, want a strict prefix of the part's text, sent as it opens", order[i], got[0])
		}
		if got[1] != whole {
			t.Errorf("text part %s: last frame %q, want the part's whole text %q", order[i], got[1], whole)
		}
	}
	validate(t, eventsSchema(t), res)
	checkTimeline(t, res.events)
}
