package modelrelay

import (
	"bytes"
	"encoding/json"
	"errors"
)

// maxAnthropicEvent bounds one event of an answer, held whole before it is
// forwarded. The longest carries a signature over an answer's whole
// thinking, well under it.
const maxAnthropicEvent = 4 << 20

// The faults that end an answer. The caller forwards nothing more, reports a
// failed call to the host and charges the reservation.
var (
	// ErrStreamMalformed is an answer that does not follow the provider's
	// own order or shape of events.
	ErrStreamMalformed = errors.New("model relay: malformed answer")
	// ErrStreamEventTooLarge is an event past the bound.
	ErrStreamEventTooLarge = errors.New("model relay: answer event too large")
)

// StreamError is the fault of an answer the provider ended with an error of
// its own. Feed holds that event back: its message is the provider's, about
// the deployment's account or its call, and is for no host.
type StreamError struct {
	// Type is the error's type, "" when the provider does not document it.
	Type string
}

func (e *StreamError) Error() string {
	return "model relay: the provider ended its answer with an error: " + e.Type
}

// AnthropicStream reads the server-sent events of a Messages answer, in
// pieces of any size, for the usage they report. The zero value is ready.
//
// The provider sends message_start with the input's usage, the content, one
// or more message_delta whose usage counts are cumulative, and message_stop.
// Only message_stop makes the usage final: an answer cut before it, or one
// that holds an error event, has none. Feed gives back every complete event
// but the two that end an answer: message_stop, which Final alone returns, so
// the caller can record the cost before the host sees the call finished, and
// an error, which is a *StreamError.
type AnthropicStream struct {
	buf  []byte // the current event, up to what was read of it
	line int    // where its current line starts

	usage          Usage
	started, input bool // message_start was read; it counted the input
	output         bool // a message_delta counted the output
	last           []byte
	err            error
}

// Feed reads the answer's next bytes and returns the ones to forward now:
// the events they complete. An error is final, as is the end of the message:
// what follows either is ignored.
func (s *AnthropicStream) Feed(p []byte) ([]byte, error) {
	if s.err != nil || s.last != nil {
		return nil, s.err
	}
	var forward []byte
	from := len(s.buf)
	s.buf = append(s.buf, p...)
	for {
		i := bytes.IndexByte(s.buf[from:], '\n')
		if i < 0 {
			break
		}
		end := from + i + 1
		blank := len(bytes.TrimRight(s.buf[s.line:end], "\r\n")) == 0
		s.line, from = end, end
		if !blank {
			continue
		}
		event := s.buf[:end:end]
		s.buf, s.line, from = s.buf[end:], 0, 0
		stop, err := s.event(event)
		if err != nil {
			s.err = err
			return forward, err
		}
		if stop {
			s.last = bytes.Clone(event)
			s.buf = nil
			return forward, nil
		}
		forward = append(forward, event...)
	}
	if len(s.buf) > maxAnthropicEvent {
		s.err = ErrStreamEventTooLarge
	}
	return forward, s.err
}

// Final returns the message's usage and its last event, held back by Feed.
// ok is false until the message is finished, and for good after a fault.
func (s *AnthropicStream) Final() (usage Usage, last []byte, ok bool) {
	if s.last == nil {
		return Usage{}, nil, false
	}
	return s.usage, s.last, true
}

// anthropicEvent is the part of an event's data the relay reads.
type anthropicEvent struct {
	Type    string `json:"type"`
	Message *struct {
		Model string          `json:"model"`
		Usage *anthropicUsage `json:"usage"`
	} `json:"message"`
	Usage *anthropicUsage `json:"usage"`
}

// anthropicUsage is the provider's usage object. A nil count was not
// reported.
type anthropicUsage struct {
	InputTokens         *int64 `json:"input_tokens"`
	CacheReadTokens     *int64 `json:"cache_read_input_tokens"`
	CacheCreationTokens *int64 `json:"cache_creation_input_tokens"`
	CacheCreation       *struct {
		Ephemeral1h *int64 `json:"ephemeral_1h_input_tokens"`
	} `json:"cache_creation"`
	OutputTokens *int64 `json:"output_tokens"`
	Geo          string `json:"inference_geo"`
	Speed        string `json:"speed"`
	// ServerToolUse counts the uses of tools the provider ran.
	ServerToolUse map[string]json.Number `json:"server_tool_use"`
	// Iterations lists the model attempts behind the answer, when there was
	// more to it than one message: the counts above leave the others out.
	Iterations []struct {
		Type string `json:"type"`
	} `json:"iterations"`
}

// event reads one event. stop is true for the message's last one.
func (s *AnthropicStream) event(raw []byte) (stop bool, err error) {
	name, data := parseEvent(raw)
	switch name {
	case "message_start", "message_delta", "message_stop", "error":
	default:
		// Content, a keep-alive, or a kind of event the provider added.
		return false, nil
	}
	var e anthropicEvent
	if json.Unmarshal(data, &e) != nil || e.Type != name {
		return false, ErrStreamMalformed
	}
	switch name {
	case "message_start":
		if s.started || e.Message == nil || e.Message.Usage == nil {
			return false, ErrStreamMalformed
		}
		s.started = true
		s.usage.Model = e.Message.Model
		s.count(e.Message.Usage)
	case "message_delta":
		if !s.started {
			return false, ErrStreamMalformed
		}
		if e.Usage != nil {
			s.count(e.Usage)
			s.output = s.output || e.Usage.OutputTokens != nil
		}
	case "error":
		kind, _ := ReadAnthropicError(data)
		return false, &StreamError{Type: kind}
	case "message_stop":
		if !s.input || !s.output {
			return false, ErrStreamMalformed
		}
		return true, nil
	}
	return false, nil
}

// count takes in a usage report. A count is cumulative, so the highest seen
// is the latest; a negative one stays, whatever follows it, and Model.Cost
// prices no usage that holds one.
func (s *AnthropicStream) count(u *anthropicUsage) {
	take := func(total *int64, n *int64) {
		if n != nil && *total >= 0 && (*n > *total || *n < 0) {
			*total = *n
		}
	}
	take(&s.usage.InputTokens, u.InputTokens)
	take(&s.usage.CacheReadTokens, u.CacheReadTokens)
	take(&s.usage.CacheWriteTokens, u.CacheCreationTokens)
	if u.CacheCreation != nil {
		take(&s.usage.CacheWrite1hTokens, u.CacheCreation.Ephemeral1h)
	}
	take(&s.usage.OutputTokens, u.OutputTokens)
	s.input = s.input || u.InputTokens != nil
	if u.Geo != "" {
		s.usage.Geo = u.Geo
	}
	if u.Speed != "" {
		s.usage.Speed = u.Speed
	}
	for _, n := range u.ServerToolUse {
		if n != "" && n != "0" {
			s.usage.Extra = true
		}
	}
	if len(u.Iterations) > 1 || len(u.Iterations) == 1 && u.Iterations[0].Type != "message" {
		s.usage.Extra = true
	}
}

// parseEvent is an event's name and its data, its data lines joined.
func parseEvent(raw []byte) (name string, data []byte) {
	for line := range bytes.Lines(raw) {
		line = bytes.TrimRight(line, "\r\n")
		field, value, _ := bytes.Cut(line, []byte(":"))
		value = bytes.TrimPrefix(value, []byte(" "))
		switch string(field) {
		case "event":
			name = string(value)
		case "data":
			if data != nil {
				data = append(data, '\n')
			}
			data = append(data, value...)
		}
	}
	return name, data
}
