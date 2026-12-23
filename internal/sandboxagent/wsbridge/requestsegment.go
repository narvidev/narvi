package wsbridge

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"

	"github.com/narvidev/narvi/contracts/gen/go/sandboxws"
	"github.com/narvidev/narvi/internal/app/ports"
	"github.com/narvidev/narvi/internal/platform"
)

const (
	// requestSegmentAckPrefix starts the ackId of a request_segment
	// (events.schema.json's RequestSegment, technical plan §52.4).
	requestSegmentAckPrefix = "request_segment:"
	// maxUnackedSegmentEvents bounds the events whose chunks are remembered
	// until their ack: past it, a store that stays silent, they are
	// forgotten, and sent again as any unacked chunk is.
	maxUnackedSegmentEvents = 128
)

// segmentAcks is what the control plane acked of one turn's request
// segments. A chunk is named by its segment's sha256 and its place.
type segmentAcks struct {
	// prompt is the turn's, the prompt segments were last sent for.
	prompt string
	// held are the chunks acked; sent the chunks of each event no ack
	// answered yet, by its ackId; events numbers the events sent.
	held   map[string]struct{}
	sent   map[string][]string
	events int
}

// SendRequestSegments sends segments, the parts of a step's request
// (technical plan §52.4), for the turn of the prompt promptMessageID: those
// of their chunks the control plane has not acked for that prompt yet,
// in as few request_segment events as their bounds allow
// (platform.MaxRequestSegmentChunkBytes of data,
// platform.MaxRequestSegmentEventChunks chunks).
//
// Nothing is buffered, unlike every other event: segments waiting for a
// connection would evict the session's own events, and up to a turn's 64
// MiB of them would be replayed at each reconnect before a command is read.
// With no live connection, while a fresh one replays the buffer, or on one
// whose control plane did not state that it consumes the event, it writes
// nothing and returns. The caller sends a segment again with each step whose
// request holds it: what an ack answered meanwhile is not written twice, and
// what a lost connection or the store's own failure left unanswered is.
//
// It writes no further event once budget has passed, so a slow store never
// holds the caller for a whole request: each call writes one at least, and
// what is left goes with the next. The budget is read between two events,
// never as a deadline on a write: a write given up closes the connection.
func (b *Bridge) SendRequestSegments(ctx context.Context, promptMessageID string, segments []ports.RequestSegment, budget time.Duration) {
	start := time.Now()
	b.connMu.Lock()
	conn, terms := b.conn, b.connTerms
	b.connMu.Unlock()
	if conn == nil || !terms.requestSegments {
		return
	}
	var (
		event []sandboxws.RequestSegmentChunk
		names []string
		size  int
	)
	// flush writes the event filled so far; false ends the call, the
	// budget being spent, or the connection lost or reading less than an
	// event's bounds.
	flush := func() bool {
		if len(event) == 0 {
			return true
		}
		id := b.segmentsSent(promptMessageID, names)
		ackID := requestSegmentAckPrefix + id
		payload, err := json.Marshal(sandboxws.RequestSegment{
			Type: "request_segment", MessageId: id, AckId: &ackID, SessionId: b.sessionID, Gen: b.sessionGen,
			PromptMessageId: promptMessageID, Sha256: event[0].Sha256, Chunk: event[0].Chunk, Chunks: event[0].Chunks, Data: event[0].Data,
			More: event[1:],
		})
		event, names, size = nil, nil, 0
		return err == nil && len(payload) <= terms.bound && conn.Write(ctx, websocket.MessageText, payload) == nil &&
			time.Since(start) < budget
	}
	for _, seg := range segments {
		chunks := (len(seg.Data) + platform.MaxRequestSegmentChunkBytes - 1) / platform.MaxRequestSegmentChunkBytes
		for i := range chunks {
			name := seg.SHA256 + ":" + strconv.Itoa(i)
			if b.segmentHeld(promptMessageID, name) {
				continue
			}
			data := seg.Data[i*platform.MaxRequestSegmentChunkBytes : min((i+1)*platform.MaxRequestSegmentChunkBytes, len(seg.Data))]
			if (size+len(data) > platform.MaxRequestSegmentChunkBytes || len(event) == platform.MaxRequestSegmentEventChunks) && !flush() {
				return
			}
			event = append(event, sandboxws.RequestSegmentChunk{Sha256: seg.SHA256, Chunk: i, Chunks: chunks, Data: base64.StdEncoding.EncodeToString(data)})
			names, size = append(names, name), size+len(data)
		}
	}
	flush()
}

// segmentHeld reports whether the chunk name was acked for prompt,
// forgetting what an earlier prompt's acks said: a turn holds its own
// segments.
func (b *Bridge) segmentHeld(prompt, name string) bool {
	b.segMu.Lock()
	defer b.segMu.Unlock()
	if b.segments.prompt != prompt {
		b.segments = segmentAcks{prompt: prompt, held: map[string]struct{}{}, sent: map[string][]string{}, events: b.segments.events}
	}
	_, held := b.segments.held[name]
	return held
}

// segmentsSent records an event carrying the chunks names, about to be
// written for prompt, and returns its messageId.
func (b *Bridge) segmentsSent(prompt string, names []string) string {
	b.segMu.Lock()
	defer b.segMu.Unlock()
	b.segments.events++
	id := prompt + ":" + strconv.Itoa(b.segments.events)
	if b.segments.prompt == prompt {
		if len(b.segments.sent) >= maxUnackedSegmentEvents {
			clear(b.segments.sent)
		}
		b.segments.sent[requestSegmentAckPrefix+id] = names
	}
	return id
}

// segmentsAcked records ackID when it is a request_segment's, and reports
// whether it is. One of an event no longer known (another prompt's, or one
// forgotten) changes nothing.
func (b *Bridge) segmentsAcked(ackID string) bool {
	if !strings.HasPrefix(ackID, requestSegmentAckPrefix) {
		return false
	}
	b.segMu.Lock()
	defer b.segMu.Unlock()
	for _, name := range b.segments.sent[ackID] {
		b.segments.held[name] = struct{}{}
	}
	delete(b.segments.sent, ackID)
	return true
}
