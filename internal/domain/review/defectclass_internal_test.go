package review

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// TestDefectClassBlock_EarlierVersionsUnchanged pins every class list
// version's block byte for byte (§26.1): turns store their rendered prompt
// and PromptDefectClassListVersion compares the whole block, so an edit to
// a version's text would make every prompt stored under it read as rendered
// before classes existed. A change to the list or a definition is a new
// version, added to this table with the mapping it records.
func TestDefectClassBlock_EarlierVersionsUnchanged(t *testing.T) {
	t.Parallel()
	for version, want := range map[int]string{
		1: "e477d0dd8a80de954a0418e4da4316e1779a93fbd4c4ae66fca7390ecb580dca",
	} {
		sum := sha256.Sum256([]byte(defectClassBlock(version)))
		if got := hex.EncodeToString(sum[:]); got != want {
			t.Errorf("defectClassBlock(%d) hashes to %s, want %s: a version's text must never change", version, got, want)
		}
	}
	if DefectClassListVersion != 1 {
		t.Errorf("DefectClassListVersion = %d, want 1; a bump adds the version it leaves behind to this table", DefectClassListVersion)
	}
}

// TestDefectClassList_Version1 pins the owner's eight classes (2026-12-03),
// each with a label and a definition, and that no unknown version has a
// list.
func TestDefectClassList_Version1(t *testing.T) {
	t.Parallel()
	want := []DefectClass{
		DefectClassInputValidation, DefectClassErrorPath, DefectClassConcurrencyOrdering, DefectClassAuthorizationIdentity,
		DefectClassResourceBounds, DefectClassDataIntegrity, DefectClassContractCompatibility, DefectClassTestOnly,
	}
	list := defectClassList(1)
	if len(list) != len(want) {
		t.Fatalf("version 1 lists %d classes, want %d", len(list), len(want))
	}
	block := defectClassBlock(1)
	for i, e := range list {
		if e.class != want[i] {
			t.Errorf("class %d = %q, want %q", i, e.class, want[i])
		}
		if strings.TrimSpace(e.label) == "" || strings.TrimSpace(e.definition) == "" {
			t.Errorf("class %q has a blank label or definition", e.class)
		}
		if !strings.Contains(block, "- \""+string(e.class)+"\": "+e.definition) {
			t.Errorf("the block does not define %q", e.class)
		}
	}
	for _, v := range []int{0, 2, -1} {
		if defectClassList(v) != nil || defectClassBlock(v) != "" || DefectClasses(v) != nil {
			t.Errorf("version %d has a list", v)
		}
	}
}

// TestCanonicalDefectClass_ThroughRecordedSuccessors describes a version
// this build does not render, as a later list change would record it: a
// class kept, a class renamed, and a class split in two with no single
// successor. A class named under the older version matches only through
// the recorded mapping, and the split one never matches.
func TestCanonicalDefectClass_ThroughRecordedSuccessors(t *testing.T) {
	t.Parallel()
	v2 := map[DefectClass]bool{"input_validation": true, "error_handling": true, "resource_bounds": true}
	valid := func(version int, c DefectClass) bool {
		if version == 2 {
			return v2[c]
		}
		return ValidDefectClass(version, c)
	}
	successors := map[int]map[DefectClass]DefectClass{
		2: {"input_validation": "input_validation", "error_path": "error_handling", "data_integrity": ""},
	}
	tests := []struct {
		name    string
		version int
		class   DefectClass
		want    DefectClass
		wantOK  bool
	}{
		{"kept", 1, "input_validation", "input_validation", true},
		{"renamed", 1, "error_path", "error_handling", true},
		{"split: no successor", 1, "data_integrity", "", false},
		{"not recorded at all", 1, "test_only", "", false},
		{"current version as is", 2, "error_handling", "error_handling", true},
		{"not in its version's list", 1, "error_handling", "", false},
		{"a version newer than the build's", 3, "input_validation", "", false},
		{"no version", 0, "input_validation", "", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := canonicalDefectClass(valid, successors, 2, tc.version, tc.class)
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("canonicalDefectClass(%d, %q) = %q, %v; want %q, %v", tc.version, tc.class, got, ok, tc.want, tc.wantOK)
			}
		})
	}
	for _, c := range DefectClasses(1) {
		if got, ok := CanonicalDefectClass(1, c); !ok || got != c {
			t.Errorf("CanonicalDefectClass(1, %q) = %q, %v; want itself under the one version", c, got, ok)
		}
	}
	if _, ok := CanonicalDefectClass(1, "logic"); ok {
		t.Error("a class outside the list has a canonical class")
	}
}
