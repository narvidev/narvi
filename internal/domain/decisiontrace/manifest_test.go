package decisiontrace

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func validManifest() Manifest {
	return Manifest{
		StepID:  "m1.main.1.s",
		Index:   1,
		Capture: CaptureRecorded,
		Rebased: true,
		Entered: []Unit{
			{Ordinal: 1, Kind: KindRuntimePrompt, Origin: "rules", Version: sha("rules")},
			{Ordinal: 2, Kind: KindADR, Origin: "docs/adr/0001-x.md", Repo: "app", Version: strings.Repeat("a", 40)},
			{Ordinal: 3, Kind: KindToolResult, Origin: "read:call_1", Version: sha("the file's text")},
		},
		Decision:      Decision{Actions: []Action{{Class: ClassEdit, Path: "a.go", Digest: sha("x\x00y\x00")}}},
		Response:      Response{Model: "provider/model-1", Effort: "high", StopReason: "toolUse"},
		PayloadSHA256: sha("payload"),
		PayloadBytes:  1200,
	}
}

func TestManifestValidate(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Manifest)
		ok     bool
	}{
		{"valid", func(*Manifest) {}, true},
		{"a delta", func(m *Manifest) { m.Rebased = false; m.Left = []int{4} }, true},
		{"a missing capture with its decision", func(m *Manifest) { m.Capture = CaptureMissing; m.Rebased = false; m.Entered = nil }, true},
		{"an unknown kind is kept", func(m *Manifest) { m.Entered[0].Kind = "later_kind" }, true},
		{"the main lane is empty", func(m *Manifest) { m.Lane = "" }, true},
		{"a sub-task lane", func(m *Manifest) { m.Lane = "sub_1" }, true},
		{"no step id", func(m *Manifest) { m.StepID = "" }, false},
		{"a step id with a control character", func(m *Manifest) { m.StepID = "a\x01" }, false},
		{"index 0", func(m *Manifest) { m.Index = 0 }, false},
		{"an index past the bound", func(m *Manifest) { m.Index = MaxOrdinal + 1 }, false},
		{"an ordinal past the bound", func(m *Manifest) { m.Entered[0].Ordinal = MaxOrdinal + 1 }, false},
		{"a left ordinal past the bound", func(m *Manifest) { m.Rebased = false; m.Left = []int{MaxOrdinal + 1} }, false},
		{"a capture that is not a word", func(m *Manifest) { m.Capture = "Recorded!" }, false},
		{"a rebased listing with units left", func(m *Manifest) { m.Left = []int{1} }, false},
		{"a missing capture listing units", func(m *Manifest) { m.Capture = CaptureMissing }, false},
		{"ordinal 0", func(m *Manifest) { m.Entered[0].Ordinal = 0 }, false},
		{"an ordinal entered twice", func(m *Manifest) { m.Entered[1].Ordinal = 1 }, false},
		{"a left ordinal repeated", func(m *Manifest) { m.Rebased = false; m.Left = []int{4, 4} }, false},
		{"a kind that is not a word", func(m *Manifest) { m.Entered[0].Kind = "File Text" }, false},
		{"an origin holding a newline", func(m *Manifest) { m.Entered[1].Origin = "a\nb" }, false},
		{"a repository that is not a name", func(m *Manifest) { m.Entered[1].Repo = "a b" }, false},
		{"a version that is text", func(m *Manifest) { m.Entered[2].Version = "the file's text" }, false},
		{"too many units", func(m *Manifest) { m.Entered = make([]Unit, MaxUnitsPerStep+1) }, false},
		{"no action", func(m *Manifest) { m.Decision.Actions = nil }, false},
		{"an action digest that is text", func(m *Manifest) { m.Decision.Actions[0].Digest = "go test ./..." }, false},
		{"an action program that is a command line", func(m *Manifest) { m.Decision.Actions[0].Program = "go test" }, false},
		{"an action tool that is not a name", func(m *Manifest) { m.Decision.Actions[0].Tool = "a b" }, false},
		{"an action class that is not a word", func(m *Manifest) { m.Decision.Actions[0].Class = "Edit!" }, false},
		{"a response model that is text", func(m *Manifest) { m.Response.Model = "a model name" }, false},
		{"a payload sha256 that is not hex", func(m *Manifest) { m.PayloadSHA256 = "x" }, false},
		{"negative payload bytes", func(m *Manifest) { m.PayloadBytes = -1 }, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := validManifest()
			tt.mutate(&m)
			err := m.Validate()
			if (err == nil) != tt.ok {
				t.Fatalf("Validate() = %v, want ok %v", err, tt.ok)
			}
			var invalidErr *InvalidManifestError
			if err != nil && !errors.As(err, &invalidErr) {
				t.Fatalf("Validate() = %T, want *InvalidManifestError", err)
			}
		})
	}
}

func TestKey(t *testing.T) {
	k, err := NewKeyer([]byte(strings.Repeat("k", KeyBytes)))
	if err != nil {
		t.Fatal(err)
	}
	m := validManifest()
	before, _ := json.Marshal(m)
	tests := []struct {
		name          string
		keyer         *Keyer
		wantID        string
		actionDigest  string
		contentVer    string
		publicVersion string
	}{
		{"keyed", k, k.ID(), k.Mac(m.Decision.Actions[0].Digest), k.Mac(m.Entered[2].Version), m.Entered[1].Version},
		{"unkeyed", nil, "", "", "", m.Entered[1].Version},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, id := Key(m, tt.keyer)
			if id != tt.wantID {
				t.Errorf("id = %q, want %q", id, tt.wantID)
			}
			if d := got.Decision.Actions[0].Digest; d != tt.actionDigest {
				t.Errorf("action digest = %q, want %q", d, tt.actionDigest)
			}
			if v := got.Entered[2].Version; v != tt.contentVer {
				t.Errorf("tool result version = %q, want %q", v, tt.contentVer)
			}
			if v := got.Entered[1].Version; v != tt.publicVersion {
				t.Errorf("a file's blob id = %q, want it kept, %q", v, tt.publicVersion)
			}
			if v := got.Entered[0].Version; v != m.Entered[0].Version {
				t.Errorf("a runtime section's sha256 = %q, want it kept", v)
			}
			for _, wire := range []string{m.Decision.Actions[0].Digest, m.Entered[2].Version} {
				if b, _ := json.Marshal(got); strings.Contains(string(b), wire) {
					t.Errorf("the keyed manifest still carries the wire digest %s", wire)
				}
			}
			if err := got.Validate(); err != nil {
				t.Errorf("the keyed manifest no longer validates: %v", err)
			}
		})
	}
	if after, _ := json.Marshal(m); string(after) != string(before) {
		t.Errorf("Key changed its input")
	}
	unknown := validManifest()
	unknown.Entered[1].Kind = "later_kind"
	if got, _ := Key(unknown, k); got.Entered[1].Version == unknown.Entered[1].Version {
		t.Errorf("an unknown kind's version was kept in clear; want it keyed as content")
	}
}

func TestKeyer(t *testing.T) {
	if _, err := NewKeyer(make([]byte, KeyBytes-1)); err == nil {
		t.Fatal("a short key was accepted")
	}
	a, _ := NewKeyer([]byte(strings.Repeat("a", KeyBytes)))
	a2, _ := NewKeyer([]byte(strings.Repeat("a", KeyBytes)))
	b, _ := NewKeyer([]byte(strings.Repeat("b", KeyBytes)))
	digest := sha("go test ./...")
	tests := []struct {
		name string
		ok   bool
	}{
		{"an id is 16 hex characters", len(a.ID()) == 16 && versionHex(a.ID())},
		{"one key, one id", a.ID() == a2.ID()},
		{"two keys, two ids", a.ID() != b.ID()},
		{"one key, one mac", a.Mac(digest) == a2.Mac(digest)},
		{"two keys, two macs", a.Mac(digest) != b.Mac(digest)},
		{"a mac is not the digest", a.Mac(digest) != digest},
		{"a mac is a hex sha256", digestPattern.MatchString(a.Mac(digest))},
		{"the id is not the mac key's prefix", !strings.HasPrefix(a.Mac(digest), a.ID())},
		{"a store key is 32 bytes", len(a.StoreKey()) == 32},
		{"one key, one store key", string(a.StoreKey()) == string(a2.StoreKey())},
		{"two keys, two store keys", string(a.StoreKey()) != string(b.StoreKey())},
		{"the store key is not the mac key", string(a.StoreKey()) != string(a.mac)},
		{"the store key is not the trace key", string(a.StoreKey()) != strings.Repeat("a", KeyBytes)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !tt.ok {
				t.Fail()
			}
		})
	}
}

func versionHex(s string) bool {
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}
