package modelrelay

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/narvidev/narvi/internal/domain/addedmodel"
)

// recorded is a request the pinned pi sends (piruntime/relay/record.mjs).
type recorded struct {
	Beta string          `json:"anthropic-beta"`
	Body json.RawMessage `json:"body"`
}

// recordings are every one, by scenario, and by "models/" and the model's id
// for the one conversation recorded on each model pi lists.
func recordings(t *testing.T) map[string]recorded {
	t.Helper()
	paths, err := filepath.Glob("testdata/pi-*.json")
	if err != nil {
		t.Fatal(err)
	}
	read := func(path string, into any) {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, into); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
	}
	const models = "testdata/pi-models.json"
	out := map[string]recorded{}
	for _, p := range paths {
		if p == models {
			continue
		}
		var r recorded
		read(p, &r)
		out[strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), "pi-"), ".json")] = r
	}
	byModel := map[string]recorded{}
	read(models, &byModel)
	if len(out) == 0 || len(byModel) == 0 {
		t.Fatalf("%d scenarios and %d models recorded, want some of each", len(out), len(byModel))
	}
	for id, r := range byModel {
		out["models/"+id] = r
	}
	return out
}

// anthropicModel is a model of the recordings, at made-up prices.
func anthropicModel(id string) Model {
	m := flat
	m.ID = id
	return m
}

func decode(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("%s: %v", body, err)
	}
	return v
}

// TestAdmitAnthropic_PinnedPi admits every request the pinned pi sends in
// the relay's place of the provider, unchanged but for the output limit and
// the fallbacks, and holds the features the relay lets through to those pi
// asks for.
func TestAdmitAnthropic_PinnedPi(t *testing.T) {
	t.Parallel()

	betas := map[string]bool{}
	fallbacks := 0
	for name, r := range recordings(t) {
		want := decode(t, r.Body)
		got, err := AdmitAnthropic(r.Body, []string{r.Beta}, []Model{anthropicModel("other"), anthropicModel(want["model"].(string))})
		if name == "cache-one-hour" {
			// What pi sends when told to keep its cache an hour.
			var refusal *Refusal
			if !errors.As(err, &refusal) || *refusal != (Refusal{ReasonNotAllowed, "messages[0].content[0].cache_control.ttl"}) {
				t.Errorf("%s: %v, want the hour's cache refused", name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if want["fallbacks"] != nil {
			fallbacks++
			delete(want, "fallbacks")
		}
		want["max_tokens"] = min(want["max_tokens"].(float64), MaxOutputTokens)
		if !reflect.DeepEqual(decode(t, got.Body), want) {
			t.Errorf("%s: forwarded\n%s\nwant what pi sent, its output limit lowered and its fallbacks removed", name, got.Body)
		}
		if float64(got.MaxOutputTokens) != want["max_tokens"] || got.Model.ID != want["model"] || got.Reservation <= 0 {
			t.Errorf("%s: admitted %d output tokens on %s for %d", name, got.MaxOutputTokens, got.Model.ID, got.Reservation)
		}
		for _, b := range got.Betas {
			betas[b] = true
		}
		if strings.Contains(strings.Join(got.Betas, ","), "fallback") {
			t.Errorf("%s: betas %v still ask for fallbacks", name, got.Betas)
		}
	}
	if fallbacks == 0 {
		t.Error("no recording carries fallbacks: nothing proves they are removed")
	}
	if got := slices.Sorted(maps.Keys(betas)); !slices.Equal(got, anthropicBetas) {
		t.Errorf("the recordings turn on %v, the relay lets through %v: a feature pi does not ask for has no reason to be there", got, anthropicBetas)
	}
}

// request is a small request with every member valid; a test replaces parts
// of it.
const request = `{"model":"claude-opus-5","messages":[{"role":"user","content":[{"type":"text","text":"hello"}]}],"max_tokens":1000,"stream":true}`

func with(top string) string { return strings.TrimSuffix(request, "}") + "," + top + "}" }

func withBlock(block string) string {
	return strings.Replace(request, `{"type":"text","text":"hello"}`, block, 1)
}

func TestAdmitAnthropic_Refusals(t *testing.T) {
	t.Parallel()

	const (
		png  = `"media_type":"image/png","data":"SECRET"`
		tool = `"name":"read","input_schema":{}`
		hour = `"cache_control":{"type":"ephemeral","ttl":"1h"}`
	)
	result := func(content string) string {
		return withBlock(`{"type":"tool_result","tool_use_id":"t","content":` + content + `}`)
	}
	added := func(definition string) string {
		return withBlock(`{"type":"tool_addition","tool":{"type":"tool_definition","definition":` + definition + `}}`)
	}
	tests := []struct {
		name, body string
		want       Refusal
	}{
		{"not JSON", `{"model":"SECRET"`, Refusal{ReasonMalformed, ""}},
		{"two documents", request + request, Refusal{ReasonMalformed, ""}},
		{"not UTF-8", strings.Replace(request, "hello", "SECRET\xff", 1), Refusal{ReasonMalformed, ""}},
		{"not an object", `["SECRET"]`, Refusal{ReasonMalformed, ""}},
		{"nothing", ``, Refusal{ReasonMalformed, ""}},

		{"no model", strings.Replace(request, `"model":"claude-opus-5",`, ``, 1), Refusal{ReasonMalformed, "model"}},
		{"a model the bundle does not name", strings.Replace(request, "claude-opus-5", "SECRET", 1), Refusal{ReasonModelNotAllowed, "model"}},
		{"another case", strings.Replace(request, "claude-opus-5", "Claude-Opus-5", 1), Refusal{ReasonModelNotAllowed, "model"}},
		{"a model that is not a string", strings.Replace(request, `"claude-opus-5"`, `null`, 1), Refusal{ReasonModelNotAllowed, "model"}},
		{"an unpriced model", strings.Replace(request, "claude-opus-5", "unpriced", 1), Refusal{ReasonModelUnpriced, "model"}},
		{"no messages", `{"model":"claude-opus-5","max_tokens":1,"stream":true}`, Refusal{ReasonMalformed, "messages"}},
		{"messages that are not a list", `{"model":"claude-opus-5","messages":{},"max_tokens":1,"stream":true}`, Refusal{ReasonMalformed, "messages"}},
		{"a message that is not an object", `{"model":"claude-opus-5","messages":["SECRET"],"max_tokens":1,"stream":true}`, Refusal{ReasonMalformed, "messages[0]"}},
		{"no stream", strings.Replace(request, `,"stream":true`, ``, 1), Refusal{ReasonNotStreaming, "stream"}},
		{"an answer in one piece", strings.Replace(request, `"stream":true`, `"stream":false`, 1), Refusal{ReasonNotStreaming, "stream"}},
		{"a stream that is not true", strings.Replace(request, `"stream":true`, `"stream":"true"`, 1), Refusal{ReasonNotStreaming, "stream"}},
		{"no output limit", strings.Replace(request, `"max_tokens":1000,`, ``, 1), Refusal{ReasonMalformed, "max_tokens"}},
		{"no output", strings.Replace(request, `1000`, `0`, 1), Refusal{ReasonMalformed, "max_tokens"}},
		{"an output limit in another writing", strings.Replace(request, `1000`, `1e9`, 1), Refusal{ReasonMalformed, "max_tokens"}},

		{"a model given twice", with(`"model":"SECRET"`), Refusal{ReasonDuplicateField, "model"}},
		{"a model given twice, once escaped", with(`"mod\u0065l":"SECRET"`), Refusal{ReasonDuplicateField, "model"}},
		{"another case of a field", with(`"Model":"SECRET"`), Refusal{ReasonUnknownField, "Model"}},
		{"a field the provider adds one day", with(`"new_feature":"SECRET"`), Refusal{ReasonUnknownField, "new_feature"}},
		{"content where a name goes", with(`"SECRET key":1`), Refusal{ReasonUnknownField, "(unnamed)"}},
		{"a long name", with(`"` + strings.Repeat("SECRET", 11) + `":1`), Refusal{ReasonUnknownField, "(unnamed)"}},
		{"an empty name", with(`"":"SECRET"`), Refusal{ReasonUnknownField, "(unnamed)"}},

		{"a thread", with(`"thread":{"type":"create"}`), Refusal{ReasonUnknownField, "thread"}},
		{"a container", with(`"container":"SECRET"`), Refusal{ReasonUnknownField, "container"}},
		{"MCP servers", with(`"mcp_servers":[{"type":"url","url":"SECRET"}]`), Refusal{ReasonUnknownField, "mcp_servers"}},
		{"a speed", with(`"speed":"fast"`), Refusal{ReasonUnknownField, "speed"}},
		{"a geography", with(`"inference_geo":"us"`), Refusal{ReasonUnknownField, "inference_geo"}},
		{"a service tier", with(`"service_tier":"auto"`), Refusal{ReasonUnknownField, "service_tier"}},
		{"metadata", with(`"metadata":{"user_id":"SECRET"}`), Refusal{ReasonUnknownField, "metadata"}},
		{"context management", with(`"context_management":{}`), Refusal{ReasonUnknownField, "context_management"}},
		{"a sampling field pi does not send", with(`"top_k":5`), Refusal{ReasonUnknownField, "top_k"}},
		{"stop sequences", with(`"stop_sequences":["SECRET"]`), Refusal{ReasonUnknownField, "stop_sequences"}},
		{"citations", with(`"citations":{"enabled":true}`), Refusal{ReasonUnknownField, "citations"}},
		{"a cache for the whole request", with(`"cache_control":{"type":"ephemeral"}`), Refusal{ReasonUnknownField, "cache_control"}},

		{"a tool the provider runs", with(`"tools":[{` + tool + `},{"type":"web_search_20260318","name":"SECRET"}]`), Refusal{ReasonNotAllowed, "tools[1].type"}},
		{"a tool with no type of its own", with(`"tools":[{"type":null,` + tool + `}]`), Refusal{ReasonNotAllowed, "tools[0].type"}},
		{"a tool others may call", with(`"tools":[{` + tool + `,"allowed_callers":["SECRET"]}]`), Refusal{ReasonUnknownField, "tools[0].allowed_callers"}},
		{"a tool cached an hour", with(`"tools":[{` + tool + `,"cache_control":{"type":"ephemeral","ttl":"1h"}}]`), Refusal{ReasonNotAllowed, "tools[0].cache_control.ttl"}},
		{"tools that are not a list", with(`"tools":{}`), Refusal{ReasonMalformed, "tools"}},
		{"a tool choice's field", with(`"tool_choice":{"type":"auto","new":1}`), Refusal{ReasonUnknownField, "tool_choice.new"}},
		{"an output format", with(`"output_config":{"effort":"low","format":{"type":"json_schema"}}`), Refusal{ReasonUnknownField, "output_config.format"}},
		{"a thinking field", with(`"thinking":{"type":"adaptive","new":1}`), Refusal{ReasonUnknownField, "thinking.new"}},
		{"a binding field", with(`"thinking":{"type":"adaptive","block_binding":{"new":1}}`), Refusal{ReasonUnknownField, "thinking.block_binding.new"}},
		{"an object for a number", with(`"temperature":{"SECRET":1}`), Refusal{ReasonMalformed, "temperature"}},

		{"a system image", with(`"system":[{"type":"image","source":{"type":"base64",` + png + `}}]`), Refusal{ReasonNotAllowed, "system[0].type"}},
		{"a system cached an hour", with(`"system":[{"type":"text","text":"","cache_control":{"type":"ephemeral","ttl":"1h"}}]`), Refusal{ReasonNotAllowed, "system[0].cache_control.ttl"}},
		{"another kind of cache", with(`"system":[{"type":"text","text":"","cache_control":{"type":"persistent"}}]`), Refusal{ReasonNotAllowed, "system[0].cache_control.type"}},

		{"a call cached an hour", withBlock(`{"type":"tool_use","id":"t","name":"read","input":{},` + hour + `}`), Refusal{ReasonNotAllowed, "messages[0].content[0].cache_control.ttl"}},
		{"a result cached an hour", withBlock(`{"type":"tool_result","tool_use_id":"t","content":"",` + hour + `}`), Refusal{ReasonNotAllowed, "messages[0].content[0].cache_control.ttl"}},
		{"a text in a result cached an hour", result(`[{"type":"text","text":"",` + hour + `}]`), Refusal{ReasonNotAllowed, "messages[0].content[0].content[0].cache_control.ttl"}},
		{"an image cached an hour", withBlock(`{"type":"image","source":{"type":"base64",` + png + `},` + hour + `}`), Refusal{ReasonNotAllowed, "messages[0].content[0].cache_control.ttl"}},
		{"an added tool cached an hour", withBlock(`{"type":"tool_addition","tool":{"type":"tool_definition","definition":{` + tool + `}},` + hour + `}`), Refusal{ReasonNotAllowed, "messages[0].content[0].cache_control.ttl"}},
		{"an added tool's definition cached an hour", added(`{` + tool + `,` + hour + `}`), Refusal{ReasonNotAllowed, "messages[0].content[0].tool.definition.cache_control.ttl"}},
		{"a removed tool cached an hour", withBlock(`{"type":"tool_removal","tool":{"type":"tool_reference","name":"read"},` + hour + `}`), Refusal{ReasonNotAllowed, "messages[0].content[0].cache_control.ttl"}},
		{"a cached thought", withBlock(`{"type":"thinking","thinking":"SECRET","signature":"","cache_control":{"type":"ephemeral"}}`), Refusal{ReasonUnknownField, "messages[0].content[0].cache_control"}},
		{"a cached redacted thought", withBlock(`{"type":"redacted_thinking","data":"SECRET","cache_control":{"type":"ephemeral"}}`), Refusal{ReasonUnknownField, "messages[0].content[0].cache_control"}},

		{"a document", withBlock(`{"type":"document","source":{"type":"base64","media_type":"application/pdf","data":"SECRET"}}`), Refusal{ReasonNotAllowed, "messages[0].content[0].type"}},
		{"what a provider's tool returned", withBlock(`{"type":"web_search_tool_result","content":[]}`), Refusal{ReasonNotAllowed, "messages[0].content[0].type"}},
		{"an uploaded file", withBlock(`{"type":"container_upload","file_id":"SECRET"}`), Refusal{ReasonNotAllowed, "messages[0].content[0].type"}},
		{"a block with no type", withBlock(`{"text":"SECRET"}`), Refusal{ReasonMalformed, "messages[0].content[0].type"}},
		{"a block given two types", withBlock(`{"type":"text","type":"document","text":"SECRET"}`), Refusal{ReasonDuplicateField, "messages[0].content[0].type"}},
		{"a block that is not an object", withBlock(`"SECRET"`), Refusal{ReasonMalformed, "messages[0].content[0]"}},
		{"content that is neither text nor blocks", strings.Replace(request, `[{"type":"text","text":"hello"}]`, `{}`, 1), Refusal{ReasonMalformed, "messages[0].content"}},
		{"a text's citations", withBlock(`{"type":"text","text":"SECRET","citations":[]}`), Refusal{ReasonUnknownField, "messages[0].content[0].citations"}},
		{"a message's field", strings.Replace(request, `"role":"user"`, `"role":"user","new":1`, 1), Refusal{ReasonUnknownField, "messages[0].new"}},
		{"a message's output format", strings.Replace(request, `"role":"user"`, `"role":"system","output_config":{"format":{}}`, 1), Refusal{ReasonUnknownField, "messages[0].output_config.format"}},

		{"an image at an address", withBlock(`{"type":"image","source":{"type":"url","url":"SECRET"}}`), Refusal{ReasonNotAllowed, "messages[0].content[0].source.type"}},
		{"an image in the account's files", withBlock(`{"type":"image","source":{"type":"file","file_id":"SECRET"}}`), Refusal{ReasonNotAllowed, "messages[0].content[0].source.type"}},
		{"an image that is not one", withBlock(`{"type":"image","source":{"type":"base64","media_type":"application/pdf","data":"SECRET"}}`), Refusal{ReasonNotAllowed, "messages[0].content[0].source.media_type"}},
		{"an image that is a drawing in text", withBlock(`{"type":"image","source":{"type":"base64","media_type":"image/svg+xml","data":"SECRET"}}`), Refusal{ReasonNotAllowed, "messages[0].content[0].source.media_type"}},
		{"an image with no bytes", withBlock(`{"type":"image","source":{"type":"base64","media_type":"image/png","data":["SECRET"]}}`), Refusal{ReasonMalformed, "messages[0].content[0].source.data"}},

		{"a document in a result", result(`[{"type":"document","source":{"type":"text","data":"SECRET"}}]`), Refusal{ReasonNotAllowed, "messages[0].content[0].content[0].type"}},
		{"an image at an address in a result", result(`[{"type":"text","text":""},{"type":"image","source":{"type":"url","url":"SECRET"}}]`), Refusal{ReasonNotAllowed, "messages[0].content[0].content[1].source.type"}},
		{"a call by another caller", withBlock(`{"type":"tool_use","id":"t","name":"read","input":{},"caller":{"type":"direct"}}`), Refusal{ReasonUnknownField, "messages[0].content[0].caller"}},
		{"a tool the provider runs, added by a message", added(`{"type":"code_execution_20260120","name":"SECRET"}`), Refusal{ReasonNotAllowed, "messages[0].content[0].tool.definition.type"}},
		{"a tool added by reference", withBlock(`{"type":"tool_addition","tool":{"type":"tool_reference","name":"SECRET"}}`), Refusal{ReasonNotAllowed, "messages[0].content[0].tool.type"}},
		{"a tool removed by definition", withBlock(`{"type":"tool_removal","tool":{"type":"tool_definition","definition":{` + tool + `}}}`), Refusal{ReasonNotAllowed, "messages[0].content[0].tool.type"}},
	}
	unpriced := anthropicModel("unpriced")
	unpriced.Prices = addedmodel.Prices{Input: 1}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := AdmitAnthropic([]byte(tt.body), nil, []Model{flat, unpriced})
			var refusal *Refusal
			if !errors.As(err, &refusal) || *refusal != tt.want {
				t.Fatalf("AdmitAnthropic(%s) = %v, want %v", tt.body, err, &tt.want)
			}
			if strings.Contains(err.Error(), "SECRET") {
				t.Errorf("the refusal %q repeats the request's content", err)
			}
			if got.Body != nil {
				t.Errorf("a refused request has a body to forward: %s", got.Body)
			}
		})
	}
}

func TestAdmitAnthropic_Betas(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		header []string
		want   []string
		refuse string
	}{
		{"none", nil, nil, ""},
		{"an empty header", []string{"", " , "}, nil, ""},
		{"the list, spaced", []string{" inline-tools-2026-09-15 , interleaved-thinking-2025-05-14"}, []string{"inline-tools-2026-09-15", "interleaved-thinking-2025-05-14"}, ""},
		{"two headers, one feature twice", []string{"inline-tools-2026-09-15", "inline-tools-2026-09-15"}, []string{"inline-tools-2026-09-15"}, ""},
		{"fallbacks removed", []string{"server-side-fallback-2026-07-01,inline-tools-2026-09-15"}, []string{"inline-tools-2026-09-15"}, ""},
		{"threads", []string{"inline-tools-2026-09-15,message-threads-2026-08-12"}, nil, "anthropic-beta: message-threads-2026-08-12"},
		{"an account's own", []string{"oauth-2025-04-20"}, nil, "anthropic-beta: oauth-2025-04-20"},
		{"another fallback feature", []string{"server-side-fallback-2027-01-01"}, nil, "anthropic-beta: server-side-fallback-2027-01-01"},
		{"another date", []string{"inline-tools-2027-01-01"}, nil, "anthropic-beta: inline-tools-2027-01-01"},
		{"content where a feature goes", []string{"a secret"}, nil, "anthropic-beta: (unnamed)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := AdmitAnthropic([]byte(request), tt.header, []Model{flat})
			if tt.refuse != "" {
				var refusal *Refusal
				if !errors.As(err, &refusal) || *refusal != (Refusal{ReasonNotAllowed, tt.refuse}) {
					t.Errorf("betas %q: %v, want %q refused", tt.header, err, tt.refuse)
				}
				return
			}
			if err != nil || !slices.Equal(got.Betas, tt.want) {
				t.Errorf("betas %q = %q, %v, want %q", tt.header, got.Betas, err, tt.want)
			}
		})
	}
}

// TestAdmitAnthropic_Admits holds what the pinned pi can send and no
// recording shows.
func TestAdmitAnthropic_Admits(t *testing.T) {
	t.Parallel()

	image := func(media string) string {
		return withBlock(`{"type":"image","source":{"type":"base64","media_type":"` + media + `","data":"AAAA"}}`)
	}
	for name, body := range map[string]string{
		"a JPEG image":          image("image/jpeg"),
		"a PNG image":           image("image/png"),
		"a GIF image":           image("image/gif"),
		"a WebP image":          image("image/webp"),
		"a tool chosen by name": with(`"tools":[{"name":"read","input_schema":{}}],"tool_choice":{"type":"tool","name":"read","disable_parallel_tool_use":true}`),
		"a cache kept five minutes, said": withBlock(
			`{"type":"tool_result","tool_use_id":"t","content":"","cache_control":{"type":"ephemeral","ttl":"5m"}}`),
	} {
		if got, err := AdmitAnthropic([]byte(body), nil, []Model{flat}); err != nil || string(got.Body) != body {
			t.Errorf("%s: forwarded %s, %v; want it as it came", name, got.Body, err)
		}
	}
}

// TestAdmitAnthropic_CachePrices: a cache price of 0, the one a model added
// in Settings has until someone enters it, is read as the provider's own, so
// neither the reservation nor the cost leaves the cache out.
func TestAdmitAnthropic_CachePrices(t *testing.T) {
	t.Parallel()

	added := Model{ID: "claude-opus-5", Prices: addedmodel.Prices{Input: 4_000_000, Output: 20_000_000}}
	added.Tiers = []Tier{{InputTokensAbove: 100_000, Prices: addedmodel.Prices{Input: 8_000_001, Output: 40_000_000}}}
	entered := flat
	entered.Prices.CacheRead, entered.Prices.CacheWrite = 1, 2
	for _, tc := range []struct {
		name        string
		model       Model
		prices      addedmodel.Prices
		tier        addedmodel.Prices
		written     int64
		wantCharged MicroUSD
	}{
		{"no cache price", added, addedmodel.Prices{Input: 4_000_000, Output: 20_000_000, CacheRead: 400_000, CacheWrite: 5_000_000},
			addedmodel.Prices{Input: 8_000_001, Output: 40_000_000, CacheRead: 800_001, CacheWrite: 10_000_002}, 90_000, 450_000},
		{"prices entered", entered, entered.Prices, addedmodel.Prices{}, 1_000_000, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := AdmitAnthropic([]byte(request), nil, []Model{tc.model})
			if err != nil {
				t.Fatal(err)
			}
			if got.Model.Prices != tc.prices || len(got.Model.Tiers) > 0 && got.Model.Tiers[0].Prices != tc.tier {
				t.Errorf("admitted at %+v and %+v, want %+v and %+v", got.Model.Prices, got.Model.Tiers, tc.prices, tc.tier)
			}
			if want := got.Model.maxCost(int64(len(got.Body))+2_048, 1_000); got.Reservation != want {
				t.Errorf("Reservation = %d, want %d, at the prices the call is charged at", got.Reservation, want)
			}
			if cost, ok := got.Model.Cost(Usage{Model: "claude-opus-5", CacheWriteTokens: tc.written, Geo: "global"}); !ok || cost != tc.wantCharged {
				t.Errorf("%d tokens written to the cache cost %d, %v; want %d", tc.written, cost, ok, tc.wantCharged)
			}
		})
	}
	if added.Tiers[0].Prices.CacheWrite != 0 {
		t.Error("admitting a request changed the caller's own model")
	}
}

// TestAdmitAnthropic_RefusesWithoutReadingOn: a refusal keeps nothing of what
// follows it, so a body built to be long costs no more memory than its own.
// It is not parallel: it reads what the whole process allocates.
func TestAdmitAnthropic_RefusesWithoutReadingOn(t *testing.T) {
	const size = 4 << 20
	for name, body := range map[string]string{
		"messages":      `{"messages":[0` + strings.Repeat(",0", size/2) + `]}`,
		"blocks":        withBlock(`0` + strings.Repeat(",0", size/2)),
		"tools":         with(`"tools":[0` + strings.Repeat(",0", size/2) + `]`),
		"members":       `{"a":0` + strings.Repeat(`,"a":0`, size/6) + `}`,
		"a block's own": withBlock(`{"type":"text"` + strings.Repeat(`,"a":0`, size/6) + `}`),
	} {
		raw := []byte(body)
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		_, err := AdmitAnthropic(raw, nil, []Model{flat})
		runtime.ReadMemStats(&after)
		var refusal *Refusal
		if !errors.As(err, &refusal) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
		if used := after.TotalAlloc - before.TotalAlloc; used > 64<<10 {
			t.Errorf("%s: refusing %d bytes allocated %d", name, len(raw), used)
		}
	}
}

// TestAdmitAnthropic_ForwardsTheBytes holds the forwarded request to the one
// received, byte for byte, outside the two members the relay rewrites: a
// value decoded and written again could read differently, and would move the
// provider's cache.
func TestAdmitAnthropic_ForwardsTheBytes(t *testing.T) {
	t.Parallel()

	const (
		messages = `[ {"role":"assistant","content":[{"type":"tool_use","id":"t","name":"n","input":{"fallbacks":[1.0,1e2],"max_tokens":7,"z":"\u00e9\ud800","a":null,"a":2}}]} ]`
		system   = `"<b>&\u2028"`
	)
	body := "{ \"max_tokens\" : 90000 ,\n\"fallbacks\":[{\"model\":\"claude-opus-4-8\"}], \"syst\\u0065m\" : " + system + `, "messages":` + messages + ` ,"model":"claude-opus-5","stream":true}`
	want := `{"max_tokens":64000,"system":` + system + `,"messages":` + messages + `,"model":"claude-opus-5","stream":true}`
	got, err := AdmitAnthropic([]byte(body), nil, []Model{flat})
	if err != nil || string(got.Body) != want {
		t.Errorf("forwarded\n%s\n%v, want\n%s", got.Body, err, want)
	}
}

func TestAdmitAnthropic_OutputLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		asked       string
		model, want int64
	}{
		{name: "under every limit", asked: "1000", model: 128_000, want: 1_000},
		{name: "at the relay's", asked: "64000", model: 128_000, want: 64_000},
		{name: "past the relay's", asked: "64001", model: 128_000, want: 64_000},
		{name: "past the model's", asked: "64000", model: 32_000, want: 32_000},
		{name: "the model's unknown", asked: "128000", model: 0, want: 64_000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := flat
			m.MaxOutputTokens = tt.model
			got, err := AdmitAnthropic([]byte(strings.Replace(request, "1000", tt.asked, 1)), nil, []Model{m})
			if err != nil {
				t.Fatal(err)
			}
			if sent := decode(t, got.Body)["max_tokens"]; got.MaxOutputTokens != tt.want || sent != float64(tt.want) {
				t.Errorf("asked %s: admitted %d, forwarded %v, want %d", tt.asked, got.MaxOutputTokens, sent, tt.want)
			}
		})
	}
}

// TestAdmitAnthropic_Reservation holds the reservation to the forwarded
// bytes, the images and the output limit.
func TestAdmitAnthropic_Reservation(t *testing.T) {
	t.Parallel()

	const (
		image = `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"%s"}}`
		// framing is over the 804 tokens the provider adds to a request with
		// tools, with room for the marks around messages.
		framing = 2_048
	)
	picture := func(size int) string { return strings.Replace(image, "%s", strings.Repeat("A", size), 1) }
	tests := []struct {
		name, body string
		// input is the tokens reserved beyond the forwarded body's bytes.
		input int64
	}{
		{"text", request, framing},
		{"an image, its bytes apart", withBlock(picture(1_000_000)), framing + 4_784 - 1_000_002},
		{"a small image costs as much", withBlock(picture(4)), framing + 4_784 - 6},
		{"two, one in a result", withBlock(picture(10) + `,{"type":"tool_result","tool_use_id":"t","content":[` + picture(20) + `]}`), framing + 2*4_784 - 12 - 22},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := AdmitAnthropic([]byte(tt.body), nil, []Model{flat})
			if err != nil {
				t.Fatal(err)
			}
			if want := flat.maxCost(int64(len(got.Body))+tt.input, 1_000); got.Reservation != want {
				t.Errorf("Reservation = %d, want %d", got.Reservation, want)
			}
		})
	}
}

// FuzzAdmitAnthropic holds what the relay forwards to its own rules: a body
// it admits is admitted again, unchanged and at the same reservation, and no
// refusal repeats content.
func FuzzAdmitAnthropic(f *testing.F) {
	f.Add([]byte(request), "")
	f.Add([]byte(with(`"fallbacks":[],"tools":[{"name":"a","input_schema":{}}]`)), "inline-tools-2026-09-15")
	f.Add([]byte(withBlock(`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}`)), "x")
	f.Fuzz(func(t *testing.T, body []byte, beta string) {
		first, err := AdmitAnthropic(body, []string{beta}, []Model{flat})
		if err != nil {
			var refusal *Refusal
			if !errors.As(err, &refusal) || first.Body != nil {
				t.Fatalf("AdmitAnthropic = %+v, %v, want a *Refusal alone", first, err)
			}
			return
		}
		again, err := AdmitAnthropic(first.Body, first.Betas, []Model{flat})
		if err != nil || !bytes.Equal(again.Body, first.Body) || again.Reservation != first.Reservation {
			t.Errorf("forwarded %s, which reads as %s, %v", first.Body, again.Body, err)
		}
	})
}
