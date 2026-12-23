package sessionactor

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/adapters/outbound/postgres/sqlcgen"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/platform"
)

// TestWithRequestStore_ChangesNothingButTheKey holds technical plan
// §52.4's "a turn that does not store is sent exactly as it was built" from
// the other side: asking a storing turn for its requests adds
// "requestStore":true to the prompt and changes no other byte, whatever
// the prompt carries.
func TestWithRequestStore_ChangesNothingButTheKey(t *testing.T) {
	conversation, model, effort := "conv-1", "anthropic/claude-x", "high"
	prompt := "the turn's request"
	for _, tc := range []struct {
		name    string
		receipt bool
		models  declaredModels
		turn    sqlcgen.Turn
		session sqlcgen.Session
	}{
		{name: "a bare prompt", turn: sqlcgen.Turn{Prompt: &prompt}},
		{
			name: "every optional key", receipt: true,
			session: sqlcgen.Session{OpencodeConversationID: &conversation},
			turn:    sqlcgen.Turn{Prompt: &prompt, ModelID: &model, PlanMode: true},
			models: declaredModels{effort: &effort, entries: []sandboxws.ModelsFileEntry{{
				Provider: sandboxws.ModelsFileEntryProviderAnthropic, Id: "claude-x", Name: "X",
				Efforts:      []sandboxws.ModelsFileEntryEffortsElem{sandboxws.ModelsFileEntryEffortsElemHigh},
				DefaultLevel: sandboxws.ModelsFileEntryDefaultLevelHigh, ContextWindow: 200000,
				Cost: sandboxws.ModelsFileEntryCost{Input: 3, Output: 15},
			}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			built, err := buildPromptPayload("session-1", tc.session, sqlcgen.Sandbox{Gen: 4}, tc.turn, "msg-1", tc.receipt, tc.models)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(built, []byte("requestStore")) {
				t.Fatalf("a prompt built for a turn that does not store carries requestStore: %s", built)
			}
			asked, err := withRequestStore(built)
			if err != nil {
				t.Fatal(err)
			}
			if n := bytes.Count(asked, []byte(`"requestStore":true`)); n != 1 {
				t.Fatalf("the asking prompt carries requestStore:true %d times: %s", n, asked)
			}
			without := bytes.Replace(asked, []byte(`"requestStore":true,`), nil, 1)
			if !bytes.Equal(without, built) {
				t.Fatalf("asking for the requests changed another byte:\n built %s\n asked %s", built, asked)
			}
		})
	}
	if _, err := withRequestStore(json.RawMessage(`{"type":"prompt"}`)); err == nil {
		t.Fatal("a payload that is not a whole prompt was rewritten")
	}
}

// TestRequestStoreRepos holds the repositories a dispatch asks the store
// about: every one of the session's, named owner/repo as the rollout
// re-check names them, and none at all (never storing) when one of them
// cannot be named.
func TestRequestStoreRepos(t *testing.T) {
	for _, tc := range []struct {
		name   string
		repos  string
		want   []string
		wantOK bool
	}{
		{"one repository", `[{"url":"https://github.com/Acme/App.git"}]`, []string{"Acme/App"}, true},
		{"two repositories", `[{"url":"https://github.com/acme/app"},{"name":"lib","url":"https://github.com/acme/lib.git","branch":null}]`, []string{"acme/app", "acme/lib"}, true},
		{"no repository", `[]`, []string{}, true},
		{"a column that does not decode", `{"url":"https://github.com/acme/app"}`, nil, false},
		{"a host no source control serves", `[{"url":"https://github.com/acme/app"},{"url":"https://example.invalid/acme/app"}]`, nil, false},
		{"a URL naming no repository", `[{"url":"https://github.com/acme"}]`, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := requestStoreRepos(sqlcgen.Session{Repos: []byte(tc.repos)})
			if ok != tc.wantOK || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("requestStoreRepos = %v, %v; want %v, %v", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

// TestRequestSegmentInBounds holds the bounds a request_segment's announced
// lengths are checked against before anything is decoded or narrowed: at
// most platform.MaxRequestSegmentEventChunks chunks, their data together at
// most base64 of platform.MaxRequestSegmentChunkBytes however it is split,
// and each one's place below a count of at most a turn's bound in chunks,
// plus one.
func TestRequestSegmentInBounds(t *testing.T) {
	const maxChars = 699052 // base64 of 512 KiB
	if maxRequestSegmentChunks != platform.MaxTurnRequestStoreBytes/platform.MaxRequestSegmentChunkBytes+1 {
		t.Fatalf("maxRequestSegmentChunks = %d", maxRequestSegmentChunks)
	}
	many := func(n int) func(*sandboxws.RequestSegment) {
		return func(e *sandboxws.RequestSegment) {
			for range n - 1 {
				e.More = append(e.More, sandboxws.RequestSegmentChunk{Chunks: 1, Data: "aGVsbG8="})
			}
		}
	}
	for _, tc := range []struct {
		name string
		edit func(*sandboxws.RequestSegment)
		want bool
	}{
		{"a chunk", func(*sandboxws.RequestSegment) {}, true},
		{"the data at its bound", func(e *sandboxws.RequestSegment) { e.Data = strings.Repeat("A", maxChars) }, true},
		{"the data one character past it", func(e *sandboxws.RequestSegment) { e.Data = strings.Repeat("A", maxChars+1) }, false},
		{"two chunks past it together", func(e *sandboxws.RequestSegment) {
			e.Data = strings.Repeat("A", maxChars)
			e.More = []sandboxws.RequestSegmentChunk{{Chunks: 1, Data: "aGVsbG8="}}
		}, false},
		{"the most chunks", many(platform.MaxRequestSegmentEventChunks), true},
		{"one chunk past the most", many(platform.MaxRequestSegmentEventChunks + 1), false},
		{"the last chunk of the most a segment has", func(e *sandboxws.RequestSegment) { e.Chunk, e.Chunks = 128, 129 }, true},
		{"one chunk more than a turn holds", func(e *sandboxws.RequestSegment) { e.Chunk, e.Chunks = 0, 130 }, false},
		{"a place past the count", func(e *sandboxws.RequestSegment) { e.Chunk, e.Chunks = 2, 2 }, false},
		{"a place past the count, in more", func(e *sandboxws.RequestSegment) {
			e.More = []sandboxws.RequestSegmentChunk{{Chunk: 1, Chunks: 1, Data: "aGVsbG8="}}
		}, false},
		{"a negative place", func(e *sandboxws.RequestSegment) { e.Chunk = -1 }, false},
		{"no chunk", func(e *sandboxws.RequestSegment) { e.Chunks = 0 }, false},
		{"a count past an int32", func(e *sandboxws.RequestSegment) { e.Chunk, e.Chunks = 0, 1<<33 }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			evt := sandboxws.RequestSegment{Chunk: 0, Chunks: 1, Data: "aGVsbG8="}
			tc.edit(&evt)
			if got := requestSegmentInBounds(segmentChunks(evt)); got != tc.want {
				t.Fatalf("requestSegmentInBounds = %v, want %v", got, tc.want)
			}
		})
	}
	// However the most data is split, its base64 passes.
	for _, n := range []int{2, 3, 5, 1000, platform.MaxRequestSegmentEventChunks} {
		chunks, left := make([]sandboxws.RequestSegmentChunk, n), platform.MaxRequestSegmentChunkBytes
		for i := range chunks {
			size := 1
			if i == n-1 {
				size = left
			}
			left -= size
			chunks[i] = sandboxws.RequestSegmentChunk{Chunks: 1, Data: strings.Repeat("A", base64.StdEncoding.EncodedLen(size))}
		}
		if !requestSegmentInBounds(chunks) {
			t.Fatalf("512 KiB in %d chunks is refused", n)
		}
	}
}

// TestReadRequestStep holds what a recorded manifest gives the store: its
// layout on a storing turn, the request's not being segmented when it was
// recorded without spans, and nothing on a turn that does not store or for
// a step whose request never came.
func TestReadRequestStep(t *testing.T) {
	turnID := pgtype.UUID{Bytes: [16]byte{1}, Valid: true}
	sha, size := strings.Repeat("ab", 32), 7
	ref := "call_1"
	parts := []sandboxws.RequestPart{
		{Sha256: strings.Repeat("01", 32), Bytes: 3, Kind: "frame"},
		{Sha256: strings.Repeat("02", 32), Bytes: 4, Kind: "tool_result", Ref: &ref},
	}
	layout := &decisiontrace.RequestLayout{SHA256: sha, Bytes: 7, Parts: []decisiontrace.RequestPart{
		{SHA256: strings.Repeat("01", 32), Bytes: 3, Kind: "frame"},
		{SHA256: strings.Repeat("02", 32), Bytes: 4, Kind: "tool_result", Ref: "call_1"},
	}}
	manifest := func(capture string, segmented bool, withParts bool) sandboxws.StepManifest {
		m := sandboxws.StepManifest{StepId: "s1", Capture: capture, Segmented: segmented, PayloadSha256: &sha, PayloadBytes: &size}
		if withParts {
			m.RequestParts = parts
		}
		return m
	}
	for _, tc := range []struct {
		name    string
		storing bool
		evt     sandboxws.StepManifest
		want    *requestStep
	}{
		{"a storing turn's layout", true, manifest("recorded", true, true), &requestStep{turnID: turnID, stepID: "s1", layout: layout}},
		{"a request not cut into spans", true, manifest("recorded", false, false), &requestStep{turnID: turnID, stepID: "s1", notSegmented: true}},
		{"a segmented request with no layout", true, manifest("recorded", true, false), nil},
		{"a step with no request recorded", true, manifest("missing", false, false), nil},
		{"a layout on a turn that does not store", false, manifest("recorded", true, true), nil},
		{"an unsegmented step of a turn that does not store", false, manifest("recorded", false, false), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := readRequestStep(turnID, tc.storing, tc.evt)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("readRequestStep = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestCallRequestStore_PauseLength holds how long the store is left alone
// after a call given up: SandboxEventAckTimeout from when it was given up,
// not the call's own, shorter bound.
func TestCallRequestStore_PauseLength(t *testing.T) {
	const pause = time.Hour
	a := &Actor{timeouts: platform.Timeouts{RequestStoreCallTimeout: 10 * time.Millisecond, SandboxEventAckTimeout: pause}}
	start := time.Now()
	err := a.callRequestStore(context.Background(), func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	})
	end := time.Now()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a call that never answers returned %v, want it given up", err)
	}
	if until := a.requestStorePausedUntil; until.Before(start.Add(pause)) || until.After(end.Add(pause)) {
		t.Fatalf("the store is left alone for %s after the call, want %s", until.Sub(end), pause)
	}
	asked := false
	err = a.callRequestStore(context.Background(), func(context.Context) error { asked = true; return nil })
	if asked || !errors.Is(err, errRequestStorePaused) {
		t.Fatalf("during the pause: asked %v, error %v; want the store not asked", asked, err)
	}
}
