package platform

import (
	"bytes"
	"encoding/json"
	"io"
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
// the one character a decoded string can hold that Postgres cannot store
// (22021, or 22P05 in jsonb): encoding/json decodes invalid UTF-8 to U+FFFD.
// Run on a document before it is decoded, this covers every string in it.
//
// A document stored in jsonb as it came, never decoded, can hold one more
// thing Postgres refuses: half a surrogate pair, escaped alone (\ud83d).
// It is not handled here. A sandbox's frame never holds one, since the agent
// encodes its frames with encoding/json, which writes a character outside
// the basic plane as itself and invalid text as \ufffd. A payload the model
// writes itself, as a workflow step's structuredPayload, still can.
//
// Nothing else in the document changes, its length included: an escaped
// backslash followed by the letters u0000 is not an escape and is kept. doc
// itself is never written to, and is returned as is when it holds no such
// escape. The decoded text does get longer, one byte becoming three, so a
// length counted before no longer matches it: a streamed part stored whole,
// then sent again cut (framecut.YieldsTo), can read as cut. Accepted: it
// takes a NUL in a text over the frame limit, and a reconnect to a control
// plane that reads shorter frames.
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

// DecodeStorableJSON decodes one JSON value from r into v, as json.Decoder
// does, once StorableJSON has marked its NULs.
func DecodeStorableJSON(r io.Reader, v any) error {
	var doc json.RawMessage
	if err := json.NewDecoder(r).Decode(&doc); err != nil {
		return err
	}
	return json.Unmarshal(StorableJSON(doc), v)
}
