package modelrelay

import (
	"encoding/json"
	"iter"
	"strconv"
	"unicode/utf8"
)

// validJSON reports whether body is one JSON document in valid UTF-8. The
// readers below take only a part of a document that passed it: encoding/json
// alone replaces an invalid byte in a key, so two readers could see two keys.
func validJSON(body []byte) bool {
	return utf8.Valid(body) && json.Valid(body)
}

// members reads raw's members in order, each its decoded key and its raw
// value, a slice of the document. Duplicate keys are all given; there are
// none in a value that is not an object. It reads no further than its caller
// does, and keeps nothing: a request refused at its first field costs that
// field, however long the rest is.
func members(raw json.RawMessage) iter.Seq2[string, json.RawMessage] {
	return func(yield func(string, json.RawMessage) bool) {
		if !isObject(raw) {
			return
		}
		for i := skipSpace(raw, skipSpace(raw, 0)+1); raw[i] != '}'; {
			end := skipValue(raw, i)
			key := text(raw[i:end])
			i = skipSpace(raw, skipSpace(raw, end)+1) // past the colon
			end = skipValue(raw, i)
			if !yield(key, raw[i:end]) {
				return
			}
			if i = skipSpace(raw, end); raw[i] == ',' {
				i = skipSpace(raw, i+1)
			}
		}
	}
}

// elements reads raw's elements in order as members does its members; there
// are none in a value that is not an array.
func elements(raw json.RawMessage) iter.Seq[json.RawMessage] {
	return func(yield func(json.RawMessage) bool) {
		if !isArray(raw) {
			return
		}
		for i := skipSpace(raw, skipSpace(raw, 0)+1); raw[i] != ']'; {
			end := skipValue(raw, i)
			if !yield(raw[i:end]) {
				return
			}
			if i = skipSpace(raw, end); raw[i] == ',' {
				i = skipSpace(raw, i+1)
			}
		}
	}
}

// isObject and isArray report what raw is, from its first byte.
func isObject(raw json.RawMessage) bool { return startsWith(raw, '{') }
func isArray(raw json.RawMessage) bool  { return startsWith(raw, '[') }

func startsWith(raw json.RawMessage, c byte) bool {
	i := skipSpace(raw, 0)
	return i < len(raw) && raw[i] == c
}

// skipSpace is the index of the first byte of raw from i that is not JSON
// white space.
func skipSpace(raw []byte, i int) int {
	for i < len(raw) && (raw[i] == ' ' || raw[i] == '\t' || raw[i] == '\n' || raw[i] == '\r') {
		i++
	}
	return i
}

// skipValue is the index just past the value that starts at i.
func skipValue(raw []byte, i int) int {
	depth := 0
	for ; i < len(raw); i++ {
		switch raw[i] {
		case '"':
			for i++; raw[i] != '"'; i++ {
				if raw[i] == '\\' {
					i++
				}
			}
			if depth == 0 {
				return i + 1
			}
		case '{', '[':
			depth++
		case '}', ']':
			if depth == 0 {
				return i // the end of the value's own container
			}
			if depth--; depth == 0 {
				return i + 1
			}
		case ',', ' ', '\t', '\n', '\r':
			if depth == 0 {
				return i
			}
		}
	}
	return i
}

// isString reports whether raw is a JSON string.
func isString(raw json.RawMessage) bool { return len(raw) > 0 && raw[0] == '"' }

// isScalar reports whether raw is neither an object nor an array.
func isScalar(raw json.RawMessage) bool { return len(raw) > 0 && raw[0] != '{' && raw[0] != '[' }

// text decodes a JSON string, "" for anything else.
func text(raw json.RawMessage) string {
	var s string
	if !isString(raw) || json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// count decodes a positive JSON integer written in digits alone.
func count(raw json.RawMessage) (int64, bool) {
	for _, c := range raw {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(string(raw), 10, 64)
	return n, err == nil && n > 0
}
