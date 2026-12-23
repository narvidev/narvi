package wsbridge_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/platform"
	"github.com/narvidev/narvi/internal/sandboxagent/wsbridge"
)

var (
	eventBound = strconv.Itoa(platform.MaxEventFrameBytes)
	segmentSHA = strings.Repeat("ab", 32)
)

// segmentWait bounds a wait on frames of a chunk's size, slow to encode
// under the race detector.
const segmentWait = 20 * time.Second

// noBudget is a send budget no test reaches.
const noBudget = time.Hour

// mostCarried is how many different things segmentTurns lets its calls carry
// before what it waits for, more than the events of any request here.
const mostCarried = 20

func testToken(id string) sandboxws.Token {
	return sandboxws.Token{Type: "token", MessageId: id, SessionId: testSessionID, Gen: testGen, Text: "t"}
}

// one is a request of one segment.
func one(data []byte) []ports.RequestSegment {
	return []ports.RequestSegment{{SHA256: segmentSHA, Data: data}}
}

// carried lists what frames are: a request_segment as "<prompt>/<chunk> of
// <chunks>", with "+n" for n more chunks, any other by its messageId.
func carried(t *testing.T, frames []receivedFrame) string {
	t.Helper()
	var out []string
	for _, f := range frames {
		var seg sandboxws.RequestSegment
		if viewOf(t, f.data).Type != "request_segment" {
			out = append(out, viewOf(t, f.data).MessageID)
			continue
		}
		if err := json.Unmarshal(f.data, &seg); err != nil {
			t.Fatalf("a request_segment does not decode: %v", err)
		}
		is := fmt.Sprintf("%s/%d of %d", seg.PromptMessageId, seg.Chunk, seg.Chunks)
		if len(seg.More) > 0 {
			is += "+" + strconv.Itoa(len(seg.More))
		}
		out = append(out, is)
	}
	return strings.Join(out, ", ")
}

// segmentTurns calls send, then sends a token to tell when everything
// before it has arrived, until what the connection carried in between is
// want: an ack is read on a goroutine of the bridge's own, so calls may carry
// the same again before it is. Calls that carry something else each time are
// no late ack: past mostCarried of them it fails.
func segmentTurns(ctx context.Context, t *testing.T, bridge *wsbridge.Bridge, srv *boundServer, name, want string, send func()) {
	t.Helper()
	deadline := time.Now().Add(segmentWait)
	last, changes := "", 0
	for n := 0; ; n++ {
		before := len(srv.frames(0))
		send()
		mark := name + strconv.Itoa(n)
		if err := bridge.SendBestEffort(ctx, testToken(mark)); err != nil {
			t.Fatalf("SendBestEffort: %v", err)
		}
		var got string
		for {
			frames := srv.frames(0)[before:]
			if len(frames) > 0 && viewOf(t, frames[len(frames)-1].data).MessageID == mark {
				got = carried(t, frames[:len(frames)-1])
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the token never arrived", name)
			}
			time.Sleep(5 * time.Millisecond)
		}
		if got == want {
			return
		}
		if got != last {
			last, changes = got, changes+1
		}
		if changes > mostCarried || time.Now().After(deadline) {
			t.Fatalf("%s: call %d carried %q, want %q", name, n+1, got, want)
		}
	}
}

// TestSendRequestSegments_NeverBuffered: a request_segment (technical plan
// §52.4) is written live, only on a connection whose control plane stated
// that it consumes the event. One sent with no connection, or on any other,
// is dropped: more of them than the buffer holds evict no event, no
// connection is replayed one, and the next call writes it.
func TestSendRequestSegments_NeverBuffered(t *testing.T) {
	t.Parallel()

	srv := &boundServer{
		steps: []boundStep{
			{header: eventBound, frames: 2},
			{header: eventBound, segments: platform.RequestSegmentsHeaderValue, frames: 4},
		},
		fallback: boundStep{header: eventBound, segments: platform.RequestSegmentsHeaderValue},
	}
	server := httptest.NewServer(srv)
	t.Cleanup(server.Close)
	bridge := wsbridge.New(testSessionConfig("ws"+strings.TrimPrefix(server.URL, "http")), "sbx-1", "v", "d", noopHandler{},
		testDialTimeout, testLongHeartbeat, testMinBackoff, testMaxBackoff)
	send := func(ctx context.Context) { bridge.SendRequestSegments(ctx, "p1", one([]byte("hello")), noBudget) }
	token := func(ctx context.Context, id string) {
		t.Helper()
		if err := bridge.SendBestEffort(ctx, testToken(id)); err != nil {
			t.Fatalf("SendBestEffort: %v", err)
		}
	}

	token(context.Background(), "a")
	for range 1001 {
		send(context.Background())
	}
	ctx, cancel := context.WithCancel(context.Background())
	ctx = startBridgeRun(ctx, t, cancel, bridge)
	srv.waitFrames(t, 1, 1)
	send(ctx) // on a control plane that does not state it
	token(ctx, "b")
	if got := carried(t, srv.waitFrames(t, 1, 2)); got != "a, b" {
		t.Fatalf("a control plane that does not consume segments was written %q", got)
	}
	srv.waitFrames(t, 2, 2)
	token(ctx, "c")
	srv.waitFrames(t, 2, 3) // the replay is over: conn is live
	send(ctx)
	if got := carried(t, srv.waitFrames(t, 2, 4)); got != "a, b, c, p1/0 of 1" {
		t.Fatalf("the connection that states it carried %q, want the segment live, never replayed", got)
	}
	srv.waitFrames(t, 3, 3)
	token(ctx, "d")
	if got := carried(t, srv.waitFrames(t, 3, 4)); got != "a, b, c, d" {
		t.Fatalf("a reconnect was replayed %q, want no segment", got)
	}
}

// TestSendRequestSegments_SentUntilAcked: a segment longer than a chunk goes
// out whole, in order, under the ids the control plane acks; sent again, only
// the chunks no ack answered are written, and none once every one is; and
// another prompt's turn is sent it afresh, an ack of the earlier one changing
// nothing.
func TestSendRequestSegments_SentUntilAcked(t *testing.T) {
	t.Parallel()

	data := bytes.Repeat([]byte("0123456789abcdef"), platform.MaxRequestSegmentChunkBytes/16+1)
	lost := make(chan struct{})
	srv := &boundServer{fallback: boundStep{header: eventBound, segments: platform.RequestSegmentsHeaderValue, acks: func(frame []byte) bool {
		var seg sandboxws.RequestSegment
		if json.Unmarshal(frame, &seg) != nil || seg.Type != "request_segment" || seg.PromptMessageId != "p1" {
			return false
		}
		select {
		case <-lost:
			return true
		default:
			return seg.Chunk != 1
		}
	}}}
	bridge, ctx := startBoundBridge(t, srv)
	if err := bridge.SendBestEffort(ctx, testToken("up")); err != nil {
		t.Fatalf("SendBestEffort: %v", err)
	}
	srv.waitFrames(t, 1, 1)
	segmentTurns(ctx, t, bridge, srv, "live", "", func() {})

	first := len(srv.frames(0))
	bridge.SendRequestSegments(ctx, "p1", one(data), noBudget)
	for deadline := time.Now().Add(segmentWait); len(srv.frames(0)) < first+2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d frames carry the segment, want 2", len(srv.frames(0))-first)
		}
	}
	var whole []byte
	at := 0
	for _, f := range srv.frames(0)[first:] {
		var seg sandboxws.RequestSegment
		if err := json.Unmarshal(f.data, &seg); err != nil {
			t.Fatalf("frame %d is no request_segment: %v", at, err)
		}
		chunk, err := base64.StdEncoding.DecodeString(seg.Data)
		if err != nil {
			t.Fatalf("chunk %d: %v", at, err)
		}
		if seg.AckId == nil || *seg.AckId != "request_segment:"+seg.MessageId || seg.Sha256 != segmentSHA ||
			seg.Chunk != at || seg.Chunks != 2 || len(f.data) > platform.MaxEventFrameBytes {
			t.Fatalf("chunk %d is %s/%d of %d, id %s, %d bytes", at, seg.Sha256, seg.Chunk, seg.Chunks, seg.MessageId, len(f.data))
		}
		whole = append(whole, chunk...)
		at++
	}
	if at != 2 || !bytes.Equal(whole, data) {
		t.Fatalf("%d chunks carry %d bytes, want 2 carrying the segment's %d", at, len(whole), len(data))
	}
	again := func(prompt string) func() {
		return func() { bridge.SendRequestSegments(ctx, prompt, one(data), noBudget) }
	}
	segmentTurns(ctx, t, bridge, srv, "one-lost", "p1/1 of 2", again("p1"))
	close(lost)
	segmentTurns(ctx, t, bridge, srv, "all-acked", "", again("p1"))
	segmentTurns(ctx, t, bridge, srv, "next-turn", "p2/0 of 2, p2/1 of 2", again("p2"))
}

// TestSendRequestSegments_OverTheBoundIsNotWritten: a control plane that
// states it consumes segments and reads less than one is written none, and
// the connection goes on.
func TestSendRequestSegments_OverTheBoundIsNotWritten(t *testing.T) {
	t.Parallel()

	srv := &boundServer{fallback: boundStep{header: "40000", segments: platform.RequestSegmentsHeaderValue}}
	bridge, ctx := startBoundBridge(t, srv)
	segmentTurns(ctx, t, bridge, srv, "up", "", func() {})
	segmentTurns(ctx, t, bridge, srv, "over", "", func() {
		bridge.SendRequestSegments(ctx, "p1", one(bytes.Repeat([]byte("x"), 40_000)), noBudget)
	})
	segmentTurns(ctx, t, bridge, srv, "under", "p1/0 of 1", func() {
		bridge.SendRequestSegments(ctx, "p1", one([]byte("short")), noBudget)
	})
}

// TestSendRequestSegments_GroupedWithinTheBounds: a request's segments
// travel in as few events as an event's two bounds allow, its data and its
// chunks' number, every one of them sent once, and an event of short
// segments at the number's bound is under the frame's; and once each event
// is acked, none of their chunks is sent again.
func TestSendRequestSegments_GroupedWithinTheBounds(t *testing.T) {
	t.Parallel()

	segments := func(n, size int) []ports.RequestSegment {
		out := make([]ports.RequestSegment, n)
		for i := range out {
			out[i] = ports.RequestSegment{SHA256: fmt.Sprintf("%064x", i), Data: bytes.Repeat([]byte("x"), size)}
		}
		return out
	}
	const most, data = platform.MaxRequestSegmentEventChunks, platform.MaxRequestSegmentChunkBytes
	for _, tc := range []struct {
		name string
		send []ports.RequestSegment
		want string
	}{
		{"as many as an event carries", segments(most, 1), fmt.Sprintf("p1/0 of 1+%d", most-1)},
		{"one more", segments(most+1, 1), fmt.Sprintf("p1/0 of 1+%d, p1/0 of 1", most-1)},
		{"as much data as an event carries", segments(4, data/4), "p1/0 of 1+3"},
		{"one byte more", append(segments(4, data/4), ports.RequestSegment{SHA256: segmentSHA, Data: []byte("x")}), "p1/0 of 1+3, p1/0 of 1"},
		{"a long segment between short ones", append(append(segments(2, 1), ports.RequestSegment{SHA256: segmentSHA, Data: bytes.Repeat([]byte("y"), data+1)}),
			ports.RequestSegment{SHA256: strings.Repeat("cd", 32), Data: []byte("z")}), "p1/0 of 1+1, p1/0 of 2, p1/1 of 2+1"},
		{"none", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var acks atomic.Bool
			srv := &boundServer{fallback: boundStep{header: eventBound, segments: platform.RequestSegmentsHeaderValue,
				acks: func(frame []byte) bool { return acks.Load() && viewOf(t, frame).Type == "request_segment" }}}
			bridge, ctx := startBoundBridge(t, srv)
			segmentTurns(ctx, t, bridge, srv, "up", "", func() {})
			segmentTurns(ctx, t, bridge, srv, "sent", tc.want, func() { bridge.SendRequestSegments(ctx, "p1", tc.send, noBudget) })
			for _, f := range srv.frames(0) {
				if len(f.data) > platform.MaxEventFrameBytes {
					t.Fatalf("a frame is %d bytes, over the event bound", len(f.data))
				}
			}
			// An event's ack holds every chunk it carried.
			acks.Store(true)
			segmentTurns(ctx, t, bridge, srv, "acked", "", func() { bridge.SendRequestSegments(ctx, "p1", tc.send, noBudget) })
		})
	}
}

// TestSendRequestSegments_StopsAtItsBudget: a call whose budget has passed
// writes no further event, but always one, so calls of no budget at all still
// send a request whole, one event each, once each is acked; the connection
// goes on.
func TestSendRequestSegments_StopsAtItsBudget(t *testing.T) {
	t.Parallel()

	srv := &boundServer{fallback: boundStep{header: eventBound, segments: platform.RequestSegmentsHeaderValue,
		acks: func(frame []byte) bool { return viewOf(t, frame).Type == "request_segment" }}}
	bridge, ctx := startBoundBridge(t, srv)
	segmentTurns(ctx, t, bridge, srv, "up", "", func() {})
	data := bytes.Repeat([]byte("x"), 2*platform.MaxRequestSegmentChunkBytes+1)
	for i, want := range []string{"p1/0 of 3", "p1/1 of 3", "p1/2 of 3", ""} {
		segmentTurns(ctx, t, bridge, srv, fmt.Sprintf("call%d-", i), want, func() { bridge.SendRequestSegments(ctx, "p1", one(data), 0) })
	}
	if n := srv.connCount(); n != 1 {
		t.Fatalf("%d connections, want the first kept", n)
	}
}
