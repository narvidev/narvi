package modelrelay

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
)

// splitAll reads raw with this package's splitters, all the way down, into
// what encoding/json's own decoder returns for it, keeping the last of a
// duplicated key as it does.
func splitAll(t *testing.T, raw json.RawMessage) any {
	t.Helper()
	if len(bytes.Trim(raw, " \t\r\n")) != len(raw) {
		t.Errorf("split out %q with white space around it", raw)
	}
	if isObject(raw) {
		out := map[string]any{}
		for key, value := range members(raw) {
			out[key] = splitAll(t, value)
		}
		return out
	}
	if isArray(raw) {
		out := []any{}
		for e := range elements(raw) {
			out = append(out, splitAll(t, e))
		}
		return out
	}
	for range members(raw) {
		t.Errorf("%q, which is not an object, has a member", raw)
	}
	for range elements(raw) {
		t.Errorf("%q, which is not an array, has an element", raw)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("split out %q, which is not a JSON value: %v", raw, err)
	}
	return v
}

func FuzzSplitters_AgreeWithEncodingJSON(f *testing.F) {
	for _, s := range []string{
		`{}`, `[]`, ` { } `, "\t[\r\n]\n", `{"a":1}`, `{ "a" : 1 , "b" : [ 1 , 2 ] }`, `[1,-2.5e+3,true,false,null]`,
		`{"a":{"b":{"c":[[],{},[{}]]}},"d":""}`, `["\"", "\\", "\\\"", "}", "]", ","]`, `{"\"}":"{\\"}`,
		`{"a":1,"a":2}`, `{"\u0061":1,"b\n":2}`, `"\ud800"`, `{"\ud800":1}`, `{"":0}`, `"é"`, `1`, ` 1 `, `"x" `, `{"a":[1 ],"b":1 }`, "[1\r,2\t,3\n]",
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, body []byte) {
		if !validJSON(body) {
			t.Skip()
		}
		var want any
		if err := json.Unmarshal(body, &want); err != nil {
			t.Skip()
		}
		if got := splitAll(t, bytes.Trim(body, " \t\r\n")); !reflect.DeepEqual(got, want) {
			t.Errorf("split %q = %#v, encoding/json reads %#v", body, got, want)
		}
	})
}

func TestValidJSON(t *testing.T) {
	t.Parallel()

	tests := map[string]bool{
		`{}`: true, ` {"a":"é"} `: true,
		``: false, `{`: false, `{} {}`: false, `{"a":1,}`: false, "{\"a\xff\":1}": false, "\xef\xbb\xbf{}": false,
	}
	for body, want := range tests {
		if got := validJSON([]byte(body)); got != want {
			t.Errorf("validJSON(%q) = %v, want %v", body, got, want)
		}
	}
}

func TestCount(t *testing.T) {
	t.Parallel()

	tests := map[string]int64{
		`1`: 1, `64000`: 64_000, `9223372036854775807`: 9223372036854775807,
		`0`: 0, `-1`: 0, `1.0`: 0, `1e3`: 0, `"1"`: 0, `null`: 0, `9223372036854775808`: 0, ``: 0,
	}
	for raw, want := range tests {
		if got, ok := count(json.RawMessage(raw)); ok != (want > 0) || (ok && got != want) {
			t.Errorf("count(%s) = %d, %v, want %d", raw, got, ok, want)
		}
	}
}
