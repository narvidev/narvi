package platform

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

// StorableText returns b as text Postgres can store: valid UTF-8 with no
// NUL. A text column refuses any other byte sequence (SQLSTATE 22021) and
// takes the whole transaction with it, so one Latin-1 file in a pull
// request's diff used to leave that pull request with no review at all.
//
// Each run of invalid bytes or NULs becomes one U+FFFD, so a reader sees
// that something stood there. The original encoding is never guessed. The
// result can be longer than b (one byte becomes three): a caller with a
// size limit applies it to the result.
func StorableText(b []byte) string {
	if utf8.Valid(b) && bytes.IndexByte(b, 0) < 0 {
		return string(b)
	}
	// 0xFF is in no UTF-8 sequence: a NUL then reads as any invalid byte.
	return strings.ToValidUTF8(strings.ReplaceAll(string(b), "\x00", "\xff"), "\uFFFD")
}

// StorableJSON returns the JSON document doc with each \u0000 escape its
// strings carry replaced by \ufffd, as StorableText marks a NUL. A NUL is
// the one character JSON can deliver that Postgres cannot store, in a text
// column (22021) or a jsonb one (22P05); invalid UTF-8 cannot get through,
// since encoding/json decodes it to U+FFFD. Run on a document before it is
// decoded, this covers every string in it.
//
// Nothing else changes, the length included: an escaped backslash followed
// by the letters u0000 is not an escape and is kept. doc itself is never
// written to, and is returned as is when it holds no such escape.
func StorableJSON(doc []byte) []byte {
	nul := []byte(`\u0000`)
	if !bytes.Contains(doc, nul) {
		return doc
	}
	out := bytes.Clone(doc)
	for i := 0; i < len(out); i++ {
		if out[i] != '\\' {
			continue
		}
		if bytes.HasPrefix(out[i:], nul) {
			copy(out[i:], `\ufffd`)
		}
		// The character after a backslash is part of its escape: an escaped
		// backslash never starts the next one.
		i++
	}
	return out
}
