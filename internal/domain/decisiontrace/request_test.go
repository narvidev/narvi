package decisiontrace

import (
	"bytes"
	"errors"
	"math"
	"strings"
	"testing"
)

// request is a small Anthropic-shaped body and the spans the extension
// would give it: the system text, one tool declaration and two message
// blocks, the last repeated so its segment is held once.
func requestAndSpans() ([]byte, []RequestSpan) {
	body := []byte(`{"model":"m","system":"rules","tools":[{"name":"read"}],"messages":[{"role":"user","content":[{"type":"text","text":"hi"},{"type":"text","text":"hi"}]}]}`)
	at := func(s string, from int) (int64, int64) {
		i := bytes.Index(body[from:], []byte(s)) + from
		return int64(i), int64(i + len(s))
	}
	sysS, sysE := at(`rules`, 0)
	toolS, toolE := at(`{"name":"read"}`, 0)
	b1S, b1E := at(`{"type":"text","text":"hi"}`, 0)
	b2S, b2E := at(`{"type":"text","text":"hi"}`, int(b1E))
	return body, []RequestSpan{
		{Kind: "runtime_prompt", Ref: "rules", Start: sysS, End: sysE},
		{Kind: "tool_declarations", Ref: "read", Start: toolS, End: toolE},
		{Kind: "turn_prompt", Start: b1S, End: b1E},
		{Kind: "turn_prompt", Start: b2S, End: b2E},
	}
}

func segmentsByDigest(segs []RequestSegment) map[string][]byte {
	m := make(map[string][]byte, len(segs))
	for _, s := range segs {
		m[s.SHA256] = s.Data
	}
	return m
}

func TestCut_ReconstitutesTheExactBytes(t *testing.T) {
	body, spans := requestAndSpans()
	tests := []struct {
		name  string
		spans []RequestSpan
	}{
		{"labelled spans and the frame between them", spans},
		{"no span: the whole request is one frame part", nil},
		{"a span at each end", []RequestSpan{{Kind: "a", Start: 0, End: 1}, {Kind: "b", Start: int64(len(body)) - 1, End: int64(len(body))}}},
		{"one span over the whole request", []RequestSpan{{Kind: "background", Start: 0, End: int64(len(body))}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			layout, segs, err := Cut(body, tt.spans)
			if err != nil {
				t.Fatalf("Cut: %v", err)
			}
			if layout.SHA256 != hexSHA256(body) || layout.Bytes != int64(len(body)) {
				t.Fatalf("layout names %s, %d bytes; want the request's", layout.SHA256, layout.Bytes)
			}
			held := segmentsByDigest(segs)
			got, err := Reconstitute(layout, func(d string) ([]byte, bool) { b, ok := held[d]; return b, ok })
			if err != nil {
				t.Fatalf("Reconstitute: %v", err)
			}
			if !bytes.Equal(got, body) {
				t.Fatalf("reconstituted %q, want %q", got, body)
			}
			spansBack := layout.Spans()
			if len(spansBack) != len(tt.spans) {
				t.Fatalf("Spans() = %d spans, want %d", len(spansBack), len(tt.spans))
			}
			for i, s := range spansBack {
				if s != tt.spans[i] {
					t.Errorf("span %d = %+v, want %+v", i, s, tt.spans[i])
				}
			}
		})
	}
}

func TestCut_HoldsARepeatedSegmentOnce(t *testing.T) {
	body, spans := requestAndSpans()
	layout, segs, err := Cut(body, spans)
	if err != nil {
		t.Fatalf("Cut: %v", err)
	}
	seen := map[string]int{}
	for _, s := range segs {
		seen[s.SHA256]++
	}
	for d, n := range seen {
		if n != 1 {
			t.Errorf("segment %s returned %d times", d, n)
		}
	}
	if len(segs) >= len(layout.Parts) {
		t.Fatalf("%d segments for %d parts: the repeated block was not held once", len(segs), len(layout.Parts))
	}
	for _, p := range layout.Parts {
		if p.Kind == FrameKind && p.Ref != "" {
			t.Errorf("a frame part carries ref %q", p.Ref)
		}
	}
}

func TestCut_Refuses(t *testing.T) {
	body, spans := requestAndSpans()
	n := int64(len(body))
	tests := []struct {
		name  string
		body  []byte
		spans []RequestSpan
	}{
		{"an empty request", nil, nil},
		{"spans out of order", body, []RequestSpan{spans[1], spans[0]}},
		{"overlapping spans", body, []RequestSpan{{Kind: "a", Start: 0, End: 5}, {Kind: "b", Start: 4, End: 8}}},
		{"an empty span", body, []RequestSpan{{Kind: "a", Start: 3, End: 3}}},
		{"a span past the end", body, []RequestSpan{{Kind: "a", Start: 0, End: n + 1}}},
		{"a negative start", body, []RequestSpan{{Kind: "a", Start: -1, End: 2}}},
		{"a span labelled frame", body, []RequestSpan{{Kind: FrameKind, Start: 0, End: 2}}},
		{"a kind that is not a kind", body, []RequestSpan{{Kind: "Tool Result", Start: 0, End: 2}}},
		{"a ref that is not an identifier", body, []RequestSpan{{Kind: "a", Ref: "a b", Start: 0, End: 2}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := Cut(tt.body, tt.spans)
			var invalid *InvalidLayoutError
			if !errors.As(err, &invalid) {
				t.Fatalf("Cut = %v, want an InvalidLayoutError", err)
			}
		})
	}
}

func TestRequestLayoutValidate(t *testing.T) {
	body, spans := requestAndSpans()
	valid, _, err := Cut(body, spans)
	if err != nil {
		t.Fatalf("Cut: %v", err)
	}
	with := func(edit func(l *RequestLayout)) RequestLayout {
		l := valid
		l.Parts = append([]RequestPart(nil), valid.Parts...)
		edit(&l)
		return l
	}
	tests := []struct {
		name   string
		layout RequestLayout
		ok     bool
	}{
		{"as cut", valid, true},
		{"a request sha256 that is not hex", with(func(l *RequestLayout) { l.SHA256 = strings.Repeat("g", 64) }), false},
		{"an empty request", with(func(l *RequestLayout) { l.Bytes = 0 }), false},
		{"no part", with(func(l *RequestLayout) { l.Parts = nil }), false},
		{"too many parts", with(func(l *RequestLayout) { l.Parts = make([]RequestPart, MaxRequestParts+1) }), false},
		{"a part sha256 that is not hex", with(func(l *RequestLayout) { l.Parts[0].SHA256 = "x" }), false},
		{"an empty part", with(func(l *RequestLayout) { l.Parts[0].Bytes = 0 }), false},
		{"parts short of the request", with(func(l *RequestLayout) { l.Bytes++ }), false},
		{"parts past the request", with(func(l *RequestLayout) { l.Bytes-- }), false},
		{"a frame part with a ref", with(func(l *RequestLayout) { l.Parts[0].Kind = FrameKind; l.Parts[0].Ref = "x" }), false},
		{"a part with no kind", with(func(l *RequestLayout) { l.Parts[0].Kind = "" }), false},
		{"a segment cited with two lengths", with(func(l *RequestLayout) {
			last := len(l.Parts) - 1
			for i := range last {
				if l.Parts[i].SHA256 == l.Parts[last-1].SHA256 && i != last-1 {
					l.Parts[last-1].Bytes++
					l.Parts[last].Bytes--
					return
				}
			}
			t.Fatal("the layout as cut cites no segment twice")
		}), false},
		{"a request announced at 1 GiB", RequestLayout{SHA256: valid.SHA256, Bytes: 1 << 30, Parts: []RequestPart{{SHA256: valid.SHA256, Bytes: 1 << 30, Kind: FrameKind}}}, false},
		{"one segment cited past the bound", repeated(valid.SHA256, 512<<10, MaxRequestBytes/(512<<10)+1), false},
		{"one segment cited up to the bound", repeated(valid.SHA256, 512<<10, MaxRequestBytes/(512<<10)), true},
		{"a part's length that wraps the sum", RequestLayout{SHA256: valid.SHA256, Bytes: 10, Parts: []RequestPart{
			{SHA256: hexSHA256([]byte("a")), Bytes: 10, Kind: FrameKind},
			{SHA256: hexSHA256([]byte("b")), Bytes: math.MaxInt64, Kind: FrameKind},
			{SHA256: hexSHA256([]byte("c")), Bytes: math.MaxInt64, Kind: FrameKind},
			{SHA256: hexSHA256([]byte("d")), Bytes: 2, Kind: FrameKind},
		}}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.layout.Validate()
			if (err == nil) != tt.ok {
				t.Fatalf("Validate() = %v, want ok %v", err, tt.ok)
			}
		})
	}
}

// repeated is a layout citing one segment of size bytes n times.
func repeated(sha string, size int64, n int64) RequestLayout {
	l := RequestLayout{SHA256: sha, Bytes: size * n}
	for range n {
		l.Parts = append(l.Parts, RequestPart{SHA256: sha, Bytes: size, Kind: FrameKind})
	}
	return l
}

func TestReconstitute_RefusesWhatDoesNotMatch(t *testing.T) {
	body, spans := requestAndSpans()
	layout, segs, err := Cut(body, spans)
	if err != nil {
		t.Fatalf("Cut: %v", err)
	}
	held := segmentsByDigest(segs)
	first := layout.Parts[0].SHA256
	tests := []struct {
		name   string
		layout RequestLayout
		get    func(string) ([]byte, bool)
		want   error
	}{
		{"a segment not held", layout, func(d string) ([]byte, bool) {
			if d == first {
				return nil, false
			}
			return held[d], true
		}, ErrSegmentMissing},
		{"a segment's bytes changed, same length", layout, func(d string) ([]byte, bool) {
			b := append([]byte(nil), held[d]...)
			if d == first {
				b[0] ^= 1
			}
			return b, true
		}, ErrRequestCorrupt},
		{"a segment cut short", layout, func(d string) ([]byte, bool) {
			if d == first {
				return held[d][:len(held[d])-1], true
			}
			return held[d], true
		}, ErrRequestCorrupt},
		{"the request's sha256 not the bytes'", func() RequestLayout {
			l := layout
			l.SHA256 = hexSHA256([]byte("another"))
			return l
		}(), func(d string) ([]byte, bool) { b, ok := held[d]; return b, ok }, ErrRequestCorrupt},
		// Bytes moved from one segment to the next leave the whole request
		// as it was; the lengths still differ from the parts'.
		{"segments whose lengths are not their parts', the whole unchanged", RequestLayout{
			SHA256: hexSHA256([]byte("abcdef")), Bytes: 6, Parts: []RequestPart{
				{SHA256: hexSHA256([]byte("abc")), Bytes: 3, Kind: "a"},
				{SHA256: hexSHA256([]byte("def")), Bytes: 3, Kind: "b"},
			},
		}, func(d string) ([]byte, bool) {
			if d == hexSHA256([]byte("abc")) {
				return []byte("abcd"), true
			}
			return []byte("ef"), true
		}, ErrRequestCorrupt},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Reconstitute(tt.layout, tt.get)
			if !errors.Is(err, tt.want) || got != nil {
				t.Fatalf("Reconstitute = %q, %v; want nil, %v", got, err, tt.want)
			}
		})
	}
}
