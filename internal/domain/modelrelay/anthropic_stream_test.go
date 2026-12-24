package modelrelay

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func event(name, data string) string { return "event: " + name + "\ndata: " + data + "\n\n" }

// An answer as the provider documents it, a kind of event it could add one
// day among the others.
var (
	messageStart = event("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-20260401","content":[],"stop_reason":null,"usage":{"input_tokens":25,"cache_creation_input_tokens":300,"cache_read_input_tokens":4000,"cache_creation":{"ephemeral_5m_input_tokens":300,"ephemeral_1h_input_tokens":0},"output_tokens":1,"service_tier":"standard","inference_geo":"global"}}}`)
	content      = event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`) +
		event("ping", `{"type":"ping"}`) +
		event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"event: message_stop\n\n"}}`) +
		event("new_kind", `not JSON`) +
		event("content_block_stop", `{"type":"content_block_stop","index":0}`)
	messageDelta = event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":15}}`)
	messageStop  = event("message_stop", `{"type":"message_stop"}`)

	answer      = messageStart + content + messageDelta + messageStop
	answerUsage = Usage{
		Model: "claude-opus-5-20260401", InputTokens: 25, CacheReadTokens: 4000, CacheWriteTokens: 300, OutputTokens: 15, Geo: "global",
	}
)

// feed reads answer in pieces of size bytes and returns what was forwarded.
func feed(s *AnthropicStream, answer string, size int) (forwarded string, err error) {
	var out strings.Builder
	for b := []byte(answer); len(b) > 0; {
		n := min(size, len(b))
		// A copy the reader must not keep: a caller reads into one buffer.
		piece := bytes.Clone(b[:n])
		got, err := s.Feed(piece)
		out.Write(got)
		clear(piece)
		if err != nil {
			return out.String(), err
		}
		b = b[n:]
	}
	return out.String(), nil
}

// TestAnthropicStream_AnyPieces reads one answer cut in pieces of every
// size: the same events are forwarded, the last one held back, and the usage
// is the same.
func TestAnthropicStream_AnyPieces(t *testing.T) {
	t.Parallel()

	for _, ends := range []string{"\n", "\r\n"} {
		whole, last := strings.ReplaceAll(answer, "\n", ends), strings.ReplaceAll(messageStop, "\n", ends)
		for size := 1; size <= len(whole); size++ {
			var s AnthropicStream
			forwarded, err := feed(&s, whole, size)
			if err != nil || forwarded != strings.TrimSuffix(whole, last) {
				t.Fatalf("in pieces of %d: forwarded %q, %v", size, forwarded, err)
			}
			if usage, held, ok := s.Final(); !ok || usage != answerUsage || string(held) != last {
				t.Fatalf("in pieces of %d: Final() = %+v, %q, %v, want %+v and the last event", size, usage, held, ok, answerUsage)
			}
		}
	}
}

// TestAnthropicStream_CutAnywhere cuts the answer after each of its bytes:
// only the whole one has a usage, and nothing of an unfinished event is
// forwarded.
func TestAnthropicStream_CutAnywhere(t *testing.T) {
	t.Parallel()

	for cut := range len(answer) {
		var s AnthropicStream
		forwarded, err := feed(&s, answer[:cut], cut+1)
		if err != nil {
			t.Fatalf("cut after %d bytes: %v", cut, err)
		}
		if usage, last, ok := s.Final(); ok || usage != (Usage{}) || last != nil {
			t.Fatalf("cut after %d bytes: Final() = %+v, %q, %v, want no usage", cut, usage, last, ok)
		}
		if !strings.HasPrefix(answer[:cut], forwarded) || forwarded != "" && !strings.HasSuffix(forwarded, "\n\n") {
			t.Fatalf("cut after %d bytes: forwarded %q", cut, forwarded)
		}
	}
}

func TestAnthropicStream_IgnoresWhatFollowsTheEnd(t *testing.T) {
	t.Parallel()

	var s AnthropicStream
	late := event("message_delta", `{"type":"message_delta","delta":{},"usage":{"output_tokens":99}}`)
	if forwarded, err := feed(&s, answer+late, len(answer)+len(late)); err != nil || strings.Contains(forwarded, "99") {
		t.Fatalf("forwarded %q, %v", forwarded, err)
	}
	if got, err := s.Feed([]byte(late)); got != nil || err != nil {
		t.Errorf("Feed after the end = %q, %v", got, err)
	}
	if usage, _, ok := s.Final(); !ok || usage != answerUsage {
		t.Errorf("Final() = %+v, %v, want %+v", usage, ok, answerUsage)
	}
}

func TestAnthropicStream_Usage(t *testing.T) {
	t.Parallel()

	start := func(usage string) string {
		return event("message_start", `{"type":"message_start","message":{"model":"m","usage":`+usage+`}}`)
	}
	delta := func(usage string) string {
		return event("message_delta", `{"type":"message_delta","delta":{},"usage":`+usage+`}`)
	}
	const in = `{"input_tokens":10,"output_tokens":1}`
	tests := []struct {
		name, events string
		want         Usage
	}{
		{"counts are cumulative", start(in) + delta(`{"output_tokens":5}`) + delta(`{"output_tokens":9}`),
			Usage{Model: "m", InputTokens: 10, OutputTokens: 9}},
		{"a lower count takes nothing back", start(in) + delta(`{"output_tokens":9}`) + delta(`{"output_tokens":5,"input_tokens":3}`),
			Usage{Model: "m", InputTokens: 10, OutputTokens: 9}},
		{"the input told again at the end", start(in) + delta(`{"input_tokens":12,"cache_read_input_tokens":7,"cache_creation_input_tokens":6,"output_tokens":5}`),
			Usage{Model: "m", InputTokens: 12, CacheReadTokens: 7, CacheWriteTokens: 6, OutputTokens: 5}},
		{"the input told at the end alone", start(`{"input_tokens":null}`) + delta(`{"input_tokens":12,"output_tokens":5}`),
			Usage{Model: "m", InputTokens: 12, OutputTokens: 5}},
		{"nulls say nothing", start(in) + delta(`{"input_tokens":null,"cache_creation":null,"server_tool_use":null,"iterations":null,"inference_geo":null,"output_tokens":5}`),
			Usage{Model: "m", InputTokens: 10, OutputTokens: 5}},
		{"an hour's cache", start(`{"input_tokens":1,"cache_creation_input_tokens":8,"cache_creation":{"ephemeral_1h_input_tokens":8}}`) + delta(`{"output_tokens":5}`),
			Usage{Model: "m", InputTokens: 1, CacheWriteTokens: 8, CacheWrite1hTokens: 8, OutputTokens: 5}},
		{"where and how fast", start(`{"input_tokens":1,"inference_geo":"us"}`) + delta(`{"output_tokens":5,"speed":"fast"}`),
			Usage{Model: "m", InputTokens: 1, OutputTokens: 5, Geo: "us", Speed: "fast"}},
		{"a negative count is kept", start(`{"input_tokens":1}`) + delta(`{"output_tokens":-5}`),
			Usage{Model: "m", InputTokens: 1, OutputTokens: -5}},
		{"whatever follows it", start(`{"input_tokens":1}`) + delta(`{"output_tokens":-5}`) + delta(`{"output_tokens":7}`),
			Usage{Model: "m", InputTokens: 1, OutputTokens: -5}},
		{"no provider's tool", start(in) + delta(`{"output_tokens":5,"server_tool_use":{"web_search_requests":0}}`),
			Usage{Model: "m", InputTokens: 10, OutputTokens: 5}},
		{"a provider's tool", start(in) + delta(`{"output_tokens":5,"server_tool_use":{"web_search_requests":0,"web_fetch_requests":1}}`),
			Usage{Model: "m", InputTokens: 10, OutputTokens: 5, Extra: true}},
		{"one attempt", start(in) + delta(`{"output_tokens":5,"iterations":[{"type":"message"}]}`),
			Usage{Model: "m", InputTokens: 10, OutputTokens: 5}},
		{"another model's attempt", start(in) + delta(`{"output_tokens":5,"iterations":[{"type":"fallback_message"}]}`),
			Usage{Model: "m", InputTokens: 10, OutputTokens: 5, Extra: true}},
		{"two attempts", start(in) + delta(`{"output_tokens":5,"iterations":[{"type":"message"},{"type":"message"}]}`),
			Usage{Model: "m", InputTokens: 10, OutputTokens: 5, Extra: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var s AnthropicStream
			if _, err := feed(&s, tt.events+messageStop, 64); err != nil {
				t.Fatal(err)
			}
			if got, _, ok := s.Final(); !ok || got != tt.want {
				t.Errorf("Final() = %+v, %v, want %+v", got, ok, tt.want)
			}
		})
	}
}

// TestAnthropicStream_Faults reads answers that never finish a message: the
// events before the fault are forwarded, the one at fault is not, and no
// usage is given even when a well-formed end follows.
func TestAnthropicStream_Faults(t *testing.T) {
	t.Parallel()

	long := "event: content_block_delta\ndata: " + strings.Repeat("a", maxAnthropicEvent)
	tests := []struct {
		name, events, forwarded string
		want                    error
	}{
		{"an end alone", messageStop, "", ErrStreamMalformed},
		{"an end with no output counted", messageStart + messageStop, messageStart, ErrStreamMalformed},
		{"a delta with no output counted", messageStart + event("message_delta", `{"type":"message_delta","delta":{},"usage":{"input_tokens":1}}`) + messageStop,
			messageStart + event("message_delta", `{"type":"message_delta","delta":{},"usage":{"input_tokens":1}}`), ErrStreamMalformed},
		{"no input counted", event("message_start", `{"type":"message_start","message":{"usage":{}}}`) + messageDelta + messageStop,
			event("message_start", `{"type":"message_start","message":{"usage":{}}}`) + messageDelta, ErrStreamMalformed},
		{"a delta before the start", messageDelta, "", ErrStreamMalformed},
		{"two starts", messageStart + messageStart, messageStart, ErrStreamMalformed},
		{"a start with no message", event("message_start", `{"type":"message_start"}`), "", ErrStreamMalformed},
		{"a start with no usage", event("message_start", `{"type":"message_start","message":{"model":"m"}}`), "", ErrStreamMalformed},
		{"data that is not JSON", messageStart + event("message_delta", `{"type":"message_delta"`), messageStart, ErrStreamMalformed},
		{"a count that is not a whole number", messageStart + event("message_delta", `{"type":"message_delta","usage":{"output_tokens":1.5}}`), messageStart, ErrStreamMalformed},
		{"data broken inside a string", messageStart + event("message_delta", `{"type":"message_`+"\ndata:"+`delta"}`), messageStart, ErrStreamMalformed},
		{"data of another type", messageStart + event("message_delta", `{"type":"message_stop"}`), messageStart, ErrStreamMalformed},
		{"an event with no end", messageStart + long, messageStart, ErrStreamEventTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var s AnthropicStream
			forwarded, err := feed(&s, tt.events, 32<<10)
			if !errors.Is(err, tt.want) || forwarded != tt.forwarded {
				t.Errorf("forwarded %.300q, %v, want %.300q, %v", forwarded, err, tt.forwarded, tt.want)
			}
			if got, err := s.Feed([]byte("\n\n" + answer)); got != nil || !errors.Is(err, tt.want) {
				t.Errorf("Feed after the fault = %q, %v, want nothing and the same fault", got, err)
			}
			if usage, last, ok := s.Final(); ok || last != nil || usage != (Usage{}) {
				t.Errorf("Final() = %+v, %q, %v, want no usage", usage, last, ok)
			}
		})
	}
}

// TestAnthropicStream_TheProvidersError: an error the provider ends its
// answer with is told by its type alone. The event, whose message is about the
// deployment, is never forwarded, and what follows it is not read.
func TestAnthropicStream_TheProvidersError(t *testing.T) {
	t.Parallel()

	for data, kind := range map[string]string{
		`{"type":"error","error":{"type":"overloaded_error","message":"SECRET"}}`: "overloaded_error",
		`{"type":"error","error":{"type":"SECRET","message":"SECRET"}}`:           "",
	} {
		var s AnthropicStream
		forwarded, err := feed(&s, messageStart+event("error", data)+messageDelta+messageStop, 7)
		var failed *StreamError
		if forwarded != messageStart || !errors.As(err, &failed) || failed.Type != kind || strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: forwarded %q, %v; want the events before it and the type %q", data, forwarded, err, kind)
		}
		if _, _, ok := s.Final(); ok {
			t.Errorf("%s: Final() has a usage for an answer ended by an error", data)
		}
	}
}

func TestAnthropicStream_DataOverTwoLines(t *testing.T) {
	t.Parallel()

	split := strings.Replace(messageDelta, `"usage"`, "\ndata:\"usage\"", 1)
	var s AnthropicStream
	if _, err := feed(&s, ": a comment\n\n"+messageStart+split+messageStop, 11); err != nil {
		t.Fatal(err)
	}
	if usage, _, ok := s.Final(); !ok || usage != answerUsage {
		t.Errorf("Final() = %+v, %v, want %+v", usage, ok, answerUsage)
	}
}

func TestAnthropicUnbilled(t *testing.T) {
	t.Parallel()

	provider := func(kind string) string {
		return `{"type":"error","error":{"type":"` + kind + `","message":"m"},"request_id":"req_1"}`
	}
	tests := []struct {
		name   string
		status int
		body   string
		want   bool
	}{
		{"an invalid request", 400, provider("invalid_request_error"), true},
		{"a refused key", 401, provider("authentication_error"), true},
		{"no credit", 402, provider("billing_error"), true},
		{"no permission", 403, provider("permission_error"), true},
		{"no such model", 404, provider("not_found_error"), true},
		{"a body too large, answered before the provider", 413, "<html>", true},
		{"a rate limit", 429, provider("rate_limit_error"), true},
		{"the provider's own failure", 500, provider("api_error"), true},
		{"the provider overloaded", 529, provider("overloaded_error"), true},

		{"a 500 from something in between", 500, "<html>", false},
		{"a 500 with no body", 500, "", false},
		{"a 500 that says something else", 500, provider("timeout_error"), false},
		{"a 529 from something in between", 529, "", false},
		{"a 529 in another shape", 529, `{"type":"message","error":{"type":"overloaded_error"}}`, false},
		{"a time-out while it worked", 504, provider("timeout_error"), false},
		{"a gateway", 502, provider("api_error"), false},
		{"unavailable", 503, provider("overloaded_error"), false},
		{"a success with no stream", 200, "{}", false},
		{"a redirect", 307, "", false},
		{"a status nobody documents", 418, provider("invalid_request_error"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := AnthropicUnbilled(tt.status, []byte(tt.body)); got != tt.want {
				t.Errorf("AnthropicUnbilled(%d, %s) = %v, want %v", tt.status, tt.body, got, tt.want)
			}
		})
	}
}
