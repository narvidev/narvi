package influence

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/narvidev/narvi/internal/domain/decisiontrace"
)

// Answer is what a replay's response decided: its tool calls, never run, and
// why it stopped.
type Answer struct {
	Calls []decisiontrace.Call
	Stop  string
}

// Whole reports whether the model ended its answer itself. One the provider
// cut or refused is a decision not taken.
func (a Answer) Whole() bool {
	switch a.Stop {
	case "tool_use", "end_turn", "stop_sequence":
		return true
	}
	return false
}

// ErrAnswerIncomplete is a response with no finished message: it ended early,
// holds an error, or is not the provider's stream. It is no replay.
var ErrAnswerIncomplete = errors.New("influence: the response holds no finished message")

// ReadAnthropicAnswer reads the whole event stream of a Messages response,
// the one provider API family whose requests are stored (technical plan
// §52.4).
func ReadAnthropicAnswer(stream []byte) (Answer, error) {
	type block struct {
		call  *decisiontrace.Call
		input []byte
	}
	var (
		answer   Answer
		blocks   = map[int]*block{}
		order    []int
		finished bool
	)
	for event := range bytes.SplitSeq(bytes.ReplaceAll(stream, []byte("\r\n"), []byte("\n")), []byte("\n\n")) {
		data := eventData(event)
		if data == nil {
			continue
		}
		var e struct {
			Type  string `json:"type"`
			Index int    `json:"index"`
			Block struct {
				Type  string          `json:"type"`
				Name  string          `json:"name"`
				Input json.RawMessage `json:"input"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				PartialJSON string `json:"partial_json"`
				StopReason  string `json:"stop_reason"`
			} `json:"delta"`
		}
		if json.Unmarshal(data, &e) != nil || finished {
			return Answer{}, ErrAnswerIncomplete
		}
		switch e.Type {
		case "content_block_start":
			b := &block{}
			if e.Block.Type == "tool_use" {
				b.call = &decisiontrace.Call{Tool: e.Block.Name, Input: e.Block.Input}
			}
			if blocks[e.Index] != nil {
				return Answer{}, ErrAnswerIncomplete
			}
			blocks[e.Index], order = b, append(order, e.Index)
		case "content_block_delta":
			b := blocks[e.Index]
			if b == nil {
				return Answer{}, ErrAnswerIncomplete
			}
			b.input = append(b.input, e.Delta.PartialJSON...)
		case "message_delta":
			if e.Delta.StopReason != "" {
				answer.Stop = e.Delta.StopReason
			}
		case "message_stop":
			finished = true
		case "error":
			return Answer{}, ErrAnswerIncomplete
		}
	}
	if !finished || answer.Stop == "" {
		return Answer{}, ErrAnswerIncomplete
	}
	slices.Sort(order)
	for _, i := range order {
		b := blocks[i]
		if b.call == nil {
			continue
		}
		// The input comes in pieces; a call that takes none keeps the empty
		// object its block started with.
		if len(b.input) > 0 {
			b.call.Input = b.input
		}
		answer.Calls = append(answer.Calls, *b.call)
	}
	return answer, nil
}

// eventData is an event's data, its lines joined; nil when it has none.
func eventData(event []byte) []byte {
	var data []byte
	for line := range bytes.SplitSeq(event, []byte("\n")) {
		if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = append(append(data, bytes.TrimPrefix(value, []byte(" "))...), '\n')
		}
	}
	return data
}

// Original is the decision a step took, as its manifest keeps it, ready to be
// compared with what replays decide.
type Original struct {
	decision  decisiontrace.Decision
	level     decisiontrace.Level
	key       *decisiontrace.Keyer
	workspace string
}

// ErrKeyRotated is a decision whose texts were kept under a trace key that is
// not the one given: nothing can be compared with them.
var ErrKeyRotated = errors.New("influence: the decision was kept under another trace key")

// NewOriginal is the recorded decision, read at level. The exact level
// compares texts, which a manifest keeps only as HMACs, so it needs the trace
// key they were kept under, by its id; the class level needs none. workspace
// is as Place takes it.
func NewOriginal(decision decisiontrace.Decision, keyID string, key *decisiontrace.Keyer, level decisiontrace.Level, workspace string) (Original, error) {
	if level != decisiontrace.LevelClass && (key == nil || keyID == "" || key.ID() != keyID) {
		return Original{}, ErrKeyRotated
	}
	return Original{decision: decision, level: level, key: key, workspace: workspace}, nil
}

// TakenBy reports whether a took the original decision again. An answer cut
// or refused did not: the baseline bears the same cuts as every mask.
func (o Original) TakenBy(a Answer) bool {
	if !a.Whole() {
		return false
	}
	taken := decisiontrace.Normalize(a.Calls, o.workspace, func(text string) string {
		sum := sha256.Sum256([]byte(text))
		return hex.EncodeToString(sum[:])
	})
	kept, _ := decisiontrace.Key(decisiontrace.Manifest{Decision: taken}, o.key)
	return decisiontrace.Equal(o.decision, kept.Decision, o.level)
}
