package platform_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/narvidev/narvi/internal/domain/continuity"
	"github.com/narvidev/narvi/internal/domain/decisiontrace"
	"github.com/narvidev/narvi/internal/domain/plan"
	"github.com/narvidev/narvi/internal/domain/turn"
	"github.com/narvidev/narvi/internal/platform"
)

// TestDefaultFrameReadLimitBytes_IsTheLibraryDefault pins
// DefaultFrameReadLimitBytes to the read limit a fresh connection of the
// WebSocket library has when nothing calls SetReadLimit on it: a message of
// exactly that many bytes reads, and one byte more fails with
// ErrMessageTooBig. A library upgrade that moves its default fails here, so
// the bound the control plane holds an agent that states no read limit to
// (technical plan §3.3, §6.1) can never silently drift from what that agent
// reads.
func TestDefaultFrameReadLimitBytes_IsTheLibraryDefault(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		size    int
		wantErr error
	}{
		{name: "exactly the default reads", size: platform.DefaultFrameReadLimitBytes},
		{name: "one byte past it fails", size: platform.DefaultFrameReadLimitBytes + 1, wantErr: websocket.ErrMessageTooBig},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()

			type readResult struct {
				n   int
				err error
			}
			results := make(chan readResult, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					results <- readResult{err: err}
					return
				}
				defer func() { _ = conn.CloseNow() }()
				// A fresh connection: nothing calls SetReadLimit.
				_, data, err := conn.Read(r.Context())
				results <- readResult{n: len(data), err: err}
			}))
			defer server.Close()

			conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			if err != nil {
				t.Fatalf("Dial: %v", err)
			}
			defer func() { _ = conn.CloseNow() }()
			if err := conn.Write(ctx, websocket.MessageText, bytes.Repeat([]byte("a"), tc.size)); err != nil {
				t.Fatalf("Write(%d bytes): %v", tc.size, err)
			}

			var got readResult
			select {
			case got = <-results:
			case <-ctx.Done():
				t.Fatal("the server never finished its read")
			}
			if tc.wantErr == nil {
				if got.err != nil || got.n != tc.size {
					t.Fatalf("read of a %d-byte message on a fresh connection = %d bytes, %v; want it read whole", tc.size, got.n, got.err)
				}
				return
			}
			if !errors.Is(got.err, tc.wantErr) {
				t.Fatalf("read of a %d-byte message on a fresh connection = %d bytes, %v; want %v", tc.size, got.n, got.err, tc.wantErr)
			}
		})
	}
}

// TestWireLimits_Ordered pins the order the event direction's bounds rest
// on: a history page holds at least one maximal event
// (FetchHistoryMaxReplyBytes >= MaxEventFrameBytes), and the control plane
// reads at least what an agent writes to a peer that states no limit
// (MaxEventFrameBytes >= DefaultFrameReadLimitBytes).
func TestWireLimits_Ordered(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name                    string
		larger, smaller         int
		largerName, smallerName string
	}{
		{name: "a history page holds a maximal event", larger: platform.FetchHistoryMaxReplyBytes, smaller: platform.MaxEventFrameBytes,
			largerName: "FetchHistoryMaxReplyBytes", smallerName: "MaxEventFrameBytes"},
		{name: "the control plane reads what an agent writes to a peer that states nothing", larger: platform.MaxEventFrameBytes, smaller: platform.DefaultFrameReadLimitBytes,
			largerName: "MaxEventFrameBytes", smallerName: "DefaultFrameReadLimitBytes"},
		// A request_segment chunk in base64, with 64 KiB for its envelope,
		// fits one event.
		{name: "a request segment's chunk fits one event", larger: platform.MaxEventFrameBytes, smaller: base64.StdEncoding.EncodedLen(platform.MaxRequestSegmentChunkBytes) + 64<<10,
			largerName: "MaxEventFrameBytes", smallerName: "base64(MaxRequestSegmentChunkBytes) + 64 KiB"},
		{name: "a turn stores at least one maximal chunk", larger: platform.MaxTurnRequestStoreBytes, smaller: platform.MaxRequestSegmentChunkBytes + platform.RequestStoreChunkChargeBytes,
			largerName: "MaxTurnRequestStoreBytes", smallerName: "MaxRequestSegmentChunkBytes + RequestStoreChunkChargeBytes"},
		// A stored request reads no more than a turn may hold, however
		// often its layout cites a segment.
		{name: "a stored request is read within a turn's bound", larger: platform.MaxTurnRequestStoreBytes, smaller: decisiontrace.MaxRequestBytes,
			largerName: "MaxTurnRequestStoreBytes", smallerName: "decisiontrace.MaxRequestBytes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.larger < tc.smaller {
				t.Fatalf("%s = %d is below %s = %d", tc.largerName, tc.larger, tc.smallerName, tc.smaller)
			}
		})
	}
}

// TestContinuityRecapMaxBytes pins the recap's budget (technical plan
// §35.5) between its two bounds: at or below half of
// DefaultFrameReadLimitBytes, so a gen whose agent states no read limit
// keeps at least half its prompt bound for the prompt itself, and large
// enough for a recap's frame and one turn whose request and final text
// both fill their excerpt caps, kept whole.
func TestContinuityRecapMaxBytes(t *testing.T) {
	t.Parallel()

	wholeTurn := continuity.Input{
		Turns: []continuity.Turn{{
			Number: 1, Status: turn.StateCompleted,
			Request:  strings.Repeat("r", continuity.RequestExcerptBytes),
			Report:   plan.Final{Text: strings.Repeat("f", continuity.ReportExcerptBytes)},
			Reported: true,
		}},
		Earlier: 1,
	}
	for _, tc := range []struct {
		name string
		ok   func() bool
	}{
		{name: "positive", ok: func() bool { return platform.ContinuityRecapMaxBytes > 0 }},
		{name: "at or below half of the smallest prompt bound", ok: func() bool {
			return platform.ContinuityRecapMaxBytes <= platform.DefaultFrameReadLimitBytes/2
		}},
		{name: "holds the frame and one turn at its excerpt caps, whole", ok: func() bool {
			recap, ok := continuity.Build(wholeTurn, platform.ContinuityRecapMaxBytes)
			return ok && recap.Turns == 1 && !recap.Trimmed
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !tc.ok() {
				t.Errorf("ContinuityRecapMaxBytes = %d: not %s (DefaultFrameReadLimitBytes = %d)",
					platform.ContinuityRecapMaxBytes, tc.name, platform.DefaultFrameReadLimitBytes)
			}
		})
	}
}
