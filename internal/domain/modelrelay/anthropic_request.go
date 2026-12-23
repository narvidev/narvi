package modelrelay

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
)

// MaxOutputTokens is the most output a relayed call may ask for: a request
// for more is lowered to it, or to the model's own limit when that is less.
const MaxOutputTokens = 64_000

const (
	// anthropicFramingTokens covers the input tokens the provider adds that
	// no byte of the body stands for: the prompt it writes for a request
	// with tools (804 tokens at most, as documented) and the marks around
	// messages.
	anthropicFramingTokens = 2_048
	// anthropicImageTokens is the most input tokens one image costs, on the
	// models that read the highest resolution. An image's bytes say nothing
	// of its tokens: it is compressed.
	anthropicImageTokens = 4_784
)

// anthropicFallbackBeta is the feature that lets a request name models to
// answer in the asked one's place. The relay removes it with the
// "fallbacks" field: a call is for the model it was admitted for.
const anthropicFallbackBeta = "server-side-fallback-2026-07-01"

// anthropicBetas are the features a request may turn on: those the pinned pi
// asks for, none of which changes a price.
var anthropicBetas = []string{
	"inline-tools-2026-09-15",
	"interleaved-thinking-2025-05-14",
	"mid-conversation-output-config-2026-07-01",
	"thinking-binding-controls-2026-08-01",
}

// Admitted is a request the relay may forward.
type Admitted struct {
	// Model is the model asked for, at the prices the call is charged at.
	Model Model
	// Body is the request to send: the one received, its output limit held
	// to the cap and its fallbacks removed, every other value as it came.
	Body []byte
	// Betas are the features to turn on.
	Betas           []string
	MaxOutputTokens int64
	// Reservation is the most the call can cost.
	Reservation MicroUSD
}

// AdmitAnthropic reads a Messages request against what the relay forwards.
// betas is the anthropic-beta header's values as received; allowed is the
// models the attempt may call. A request it does not admit is a *Refusal.
//
// It holds the request to closed lists: a field, a block, a tool or a
// feature that is not named here is refused, since the next one the provider
// adds could be billed, run code or read an address on the account's behalf.
// What a tool takes and was given (input_schema, input) is data, and is
// forwarded unread. Rejected values the provider alone judges (a role, a
// temperature) are its to refuse: it bills nothing for them.
func AdmitAnthropic(body []byte, betas []string, allowed []Model) (Admitted, error) {
	kept, refusal := admitBetas(betas)
	if refusal != nil {
		return Admitted{}, refusal
	}
	if !validJSON(body) {
		return Admitted{}, &Refusal{Reason: ReasonMalformed}
	}
	var r anthropicReader
	top := r.read("", body, r.request())
	if r.refusal != nil {
		return Admitted{}, r.refusal
	}

	id := text(top["model"])
	i := slices.IndexFunc(allowed, func(m Model) bool { return m.ID == id })
	switch {
	case top["model"] == nil:
		return Admitted{}, &Refusal{ReasonMalformed, "model"}
	case id == "" || i < 0:
		return Admitted{}, &Refusal{ReasonModelNotAllowed, "model"}
	case !allowed[i].Priced():
		return Admitted{}, &Refusal{ReasonModelUnpriced, "model"}
	case top["messages"] == nil:
		return Admitted{}, &Refusal{ReasonMalformed, "messages"}
	case string(top["stream"]) != "true":
		return Admitted{}, &Refusal{ReasonNotStreaming, "stream"}
	}
	model := allowed[i].withAnthropicCachePrices()
	output, ok := count(top["max_tokens"])
	if !ok {
		return Admitted{}, &Refusal{ReasonMalformed, "max_tokens"}
	}
	output = min(output, MaxOutputTokens)
	if model.MaxOutputTokens > 0 {
		output = min(output, model.MaxOutputTokens)
	}

	out := forwarded(body, output)
	// A token covers at least one byte of the text it stands for, so the
	// bytes of the body bound its tokens; an image's are counted apart.
	input := int64(len(out)-r.imageBytes) + int64(r.images)*anthropicImageTokens + anthropicFramingTokens
	return Admitted{
		Model:           model,
		Body:            out,
		Betas:           kept,
		MaxOutputTokens: output,
		Reservation:     model.maxCost(input, output),
	}, nil
}

// forwarded is body, admitted, as it leaves: its members in their order and
// as they came, but for max_tokens, which is output, and fallbacks, gone.
func forwarded(body []byte, output int64) []byte {
	out := bytes.NewBuffer(make([]byte, 0, len(body)+16))
	sep := byte('{')
	for key, raw := range members(body) {
		if key == "fallbacks" {
			continue
		}
		out.WriteByte(sep)
		sep = ','
		out.WriteString(strconv.Quote(key))
		out.WriteByte(':')
		if key == "max_tokens" {
			out.WriteString(strconv.FormatInt(output, 10))
		} else {
			out.Write(raw)
		}
	}
	out.WriteByte('}')
	return out.Bytes()
}

// The provider's published prices of its cache, over a model's input price:
// a five-minute write is always 1.25 times it, a read at most a tenth.
const (
	cacheWriteNum, cacheWriteDen = 5, 4
	cacheReadNum, cacheReadDen   = 1, 10
)

// withAnthropicCachePrices is m with the provider's own prices where a cache
// price is 0. The provider gives no cache away: a 0 is a price nobody
// entered, on a model added in Settings, and most of an engine's input is
// cached, so a call's cost would leave most of it out.
func (m Model) withAnthropicCachePrices() Model {
	fill := func(p addedmodel.Prices) addedmodel.Prices {
		if p.CacheWrite == 0 {
			p.CacheWrite = (p.Input*cacheWriteNum + cacheWriteDen - 1) / cacheWriteDen
		}
		if p.CacheRead == 0 {
			p.CacheRead = (p.Input*cacheReadNum + cacheReadDen - 1) / cacheReadDen
		}
		return p
	}
	m.Prices = fill(m.Prices)
	m.Tiers = slices.Clone(m.Tiers)
	for i := range m.Tiers {
		m.Tiers[i].Prices = fill(m.Tiers[i].Prices)
	}
	return m
}

// admitBetas reads the anthropic-beta header's values, each a list of
// features, and returns those to forward.
func admitBetas(values []string) ([]string, *Refusal) {
	var kept []string
	for _, v := range values {
		for _, beta := range strings.Split(v, ",") {
			switch beta = strings.TrimSpace(beta); {
			case beta == "" || beta == anthropicFallbackBeta || slices.Contains(kept, beta):
			case slices.Contains(anthropicBetas, beta):
				kept = append(kept, beta)
			default:
				return nil, &Refusal{ReasonNotAllowed, "anthropic-beta: " + named(beta)}
			}
		}
	}
	return kept, nil
}

// check reads the value at path and records a refusal on its reader.
type check func(path string, raw json.RawMessage)

// shape is an object's closed list of fields, each with its check.
type shape map[string]check

// anthropicReader walks a request: it keeps the first refusal it meets and
// counts the images it passes.
type anthropicReader struct {
	refusal    *Refusal
	images     int
	imageBytes int
}

// request is the shape of a Messages request, built once for a whole body.
func (r *anthropicReader) request() shape {
	outputConfig := r.object(shape{"effort": r.scalar})
	// An hour's cache costs twice the input price, over what the
	// reservation counts.
	cache := r.object(shape{"type": r.oneOf("ephemeral"), "ttl": r.oneOf("5m")})

	textBlock := shape{"type": r.scalar, "text": r.scalar, "cache_control": cache}
	// An image is given in the request itself, never one the provider would
	// fetch from an address or read from the account's files. Its data
	// leaves the count of bytes, so its media type is one the provider reads
	// as an image.
	image := shape{"type": r.scalar, "cache_control": cache, "source": r.union(map[string]shape{"base64": {
		"type":       r.scalar,
		"media_type": r.oneOf("image/jpeg", "image/png", "image/gif", "image/webp"),
		"data":       r.imageData,
	}})}

	// A tool is one the caller runs itself. One the provider runs names its
	// own type, and can call the model again, fetch an address or be billed
	// apart. A message can define a tool as the request does.
	tool := r.object(shape{
		"type":                  r.oneOf("custom"),
		"name":                  r.scalar,
		"description":           r.scalar,
		"input_schema":          r.data,
		"strict":                r.scalar,
		"eager_input_streaming": r.scalar,
		"defer_loading":         r.scalar,
		"cache_control":         cache,
	})

	// A document is no block of the list: a small one can hold more tokens
	// than bytes.
	block := r.union(map[string]shape{
		"text":  textBlock,
		"image": image,
		"tool_use": {
			"type": r.scalar, "id": r.scalar, "name": r.scalar, "input": r.data, "cache_control": cache,
		},
		"tool_result": {
			"type": r.scalar, "tool_use_id": r.scalar, "is_error": r.scalar, "cache_control": cache,
			"content": r.textOr(r.list(r.union(map[string]shape{"text": textBlock, "image": image}))),
		},
		"thinking":          {"type": r.scalar, "thinking": r.scalar, "signature": r.scalar},
		"redacted_thinking": {"type": r.scalar, "data": r.scalar},
		"tool_addition": {
			"type": r.scalar, "cache_control": cache,
			"tool": r.union(map[string]shape{"tool_definition": {"type": r.scalar, "definition": tool}}),
		},
		"tool_removal": {
			"type": r.scalar, "cache_control": cache,
			"tool": r.union(map[string]shape{"tool_reference": {"type": r.scalar, "name": r.scalar}}),
		},
	})

	return shape{
		"model": r.scalar,
		"messages": r.list(r.object(shape{
			"role":          r.scalar,
			"content":       r.textOr(r.list(block)),
			"output_config": outputConfig,
		})),
		"system":      r.textOr(r.list(r.union(map[string]shape{"text": textBlock}))),
		"max_tokens":  r.scalar,
		"stream":      r.scalar,
		"temperature": r.scalar,
		"thinking": r.object(shape{
			"type":          r.scalar,
			"display":       r.scalar,
			"budget_tokens": r.scalar,
			"block_binding": r.object(shape{"prefix_mismatch_behavior": r.scalar}),
		}),
		"output_config": outputConfig,
		"tool_choice":   r.object(shape{"type": r.scalar, "name": r.scalar, "disable_parallel_tool_use": r.scalar}),
		"tools":         r.list(tool),
		"fallbacks":     r.data,
	}
}

func (r *anthropicReader) refuse(reason Reason, path string) {
	if r.refusal == nil {
		r.refusal = &Refusal{reason, path}
	}
}

// read reads raw as an object of s's fields and no other, and returns its
// values by key.
func (r *anthropicReader) read(path string, raw json.RawMessage, s shape) map[string]json.RawMessage {
	if !isObject(raw) {
		r.refuse(ReasonMalformed, path)
		return nil
	}
	values := make(map[string]json.RawMessage, len(s))
	for key, value := range members(raw) {
		at := named(key)
		if path != "" {
			at = path + "." + at
		}
		field, known := s[key]
		_, twice := values[key]
		switch {
		case !known:
			r.refuse(ReasonUnknownField, at)
		case twice:
			r.refuse(ReasonDuplicateField, at)
		default:
			values[key] = value
			field(at, value)
		}
		if r.refusal != nil {
			return nil
		}
	}
	return values
}

// object accepts an object of s's fields and no other.
func (r *anthropicReader) object(s shape) check {
	return func(path string, raw json.RawMessage) { r.read(path, raw, s) }
}

// union accepts an object whose "type" names its shape in kinds.
func (r *anthropicReader) union(kinds map[string]shape) check {
	return func(path string, raw json.RawMessage) {
		if !isObject(raw) {
			r.refuse(ReasonMalformed, path)
			return
		}
		for key, value := range members(raw) {
			if key != "type" {
				continue
			}
			if s, known := kinds[text(value)]; known {
				r.read(path, raw, s)
			} else {
				r.refuse(ReasonNotAllowed, path+".type")
			}
			return
		}
		r.refuse(ReasonMalformed, path+".type")
	}
}

// list accepts an array whose every element passes each.
func (r *anthropicReader) list(each check) check {
	return func(path string, raw json.RawMessage) {
		if !isArray(raw) {
			r.refuse(ReasonMalformed, path)
			return
		}
		i := 0
		for e := range elements(raw) {
			each(path+"["+strconv.Itoa(i)+"]", e)
			if r.refusal != nil {
				return
			}
			i++
		}
	}
}

// textOr accepts a string, or what other accepts.
func (r *anthropicReader) textOr(other check) check {
	return func(path string, raw json.RawMessage) {
		if !isString(raw) {
			other(path, raw)
		}
	}
}

// oneOf accepts one of the strings want.
func (r *anthropicReader) oneOf(want ...string) check {
	return func(path string, raw json.RawMessage) {
		if !isString(raw) || !slices.Contains(want, text(raw)) {
			r.refuse(ReasonNotAllowed, path)
		}
	}
}

// scalar accepts a value that holds no field.
func (r *anthropicReader) scalar(path string, raw json.RawMessage) {
	if !isScalar(raw) {
		r.refuse(ReasonMalformed, path)
	}
}

// data accepts any value unread.
func (r *anthropicReader) data(string, json.RawMessage) {}

// imageData accepts an image's bytes and counts it.
func (r *anthropicReader) imageData(path string, raw json.RawMessage) {
	if !isString(raw) {
		r.refuse(ReasonMalformed, path)
		return
	}
	r.images++
	r.imageBytes += len(raw)
}
