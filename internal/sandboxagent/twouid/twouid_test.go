package twouid

import (
	"fmt"
	"testing"
)

// recorder is a tb that records what Require would do instead of doing it.
type recorder struct {
	skipped, failed bool
	message         string
}

func (r *recorder) Helper() {}

func (r *recorder) Skipf(format string, args ...any) {
	r.skipped = true
	r.message = fmt.Sprintf(format, args...)
}

func (r *recorder) Fatalf(format string, args ...any) {
	r.failed = true
	r.message = fmt.Sprintf(format, args...)
}

// TestRequire_FailsInsteadOfSkippingWhenRequired: a run that cannot play
// two users skips, unless it is required to, where it fails -- so the CI
// step that proves a two-user boundary cannot pass by skipping.
func TestRequire_FailsInsteadOfSkippingWhenRequired(t *testing.T) {
	cases := []struct {
		name               string
		goos               string
		euid               int
		required           bool
		wantSkip, wantFail bool
	}{
		{name: "root on Linux runs", goos: "linux", euid: 0},
		{name: "root on Linux runs when required", goos: "linux", euid: 0, required: true},
		{name: "an unprivileged Linux run skips", goos: "linux", euid: 1001, wantSkip: true},
		{name: "an unprivileged Linux run fails when required", goos: "linux", euid: 1001, required: true, wantFail: true},
		{name: "root on another system skips", goos: "darwin", euid: 0, wantSkip: true},
		{name: "root on another system fails when required", goos: "darwin", euid: 0, required: true, wantFail: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(runtimeUIDEnv, "")
			t.Setenv(runtimeGIDEnv, "")
			r := &recorder{}
			id := require(r, tc.goos, tc.euid, tc.required)
			if r.skipped != tc.wantSkip || r.failed != tc.wantFail {
				t.Fatalf("skipped %v, failed %v (%q); want skipped %v, failed %v", r.skipped, r.failed, r.message, tc.wantSkip, tc.wantFail)
			}
			if !tc.wantSkip && !tc.wantFail && (id.UID != defaultRuntime || id.GID != defaultRuntime) {
				t.Fatalf("identity %+v, want %d:%d", id, defaultRuntime, defaultRuntime)
			}
		})
	}
}

// TestRequire_RuntimeIdentityOverrides: the runtime's uid and gid can be
// set for a runner where 65534 is taken; uid 0 is refused.
func TestRequire_RuntimeIdentityOverrides(t *testing.T) {
	cases := []struct {
		name, uid, gid string
		want           Identity
		wantFail       bool
	}{
		{name: "defaults", want: Identity{UID: 65534, GID: 65534}},
		{name: "overridden", uid: "4242", gid: "4343", want: Identity{UID: 4242, GID: 4343}},
		{name: "unparsable values fall back", uid: "x", gid: "-1", want: Identity{UID: 65534, GID: 65534}},
		{name: "uid 0 is refused", uid: "0", wantFail: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(runtimeUIDEnv, tc.uid)
			t.Setenv(runtimeGIDEnv, tc.gid)
			r := &recorder{}
			id := require(r, "linux", 0, true)
			if r.failed != tc.wantFail {
				t.Fatalf("failed %v (%q), want %v", r.failed, r.message, tc.wantFail)
			}
			if !tc.wantFail && id != tc.want {
				t.Fatalf("identity %+v, want %+v", id, tc.want)
			}
		})
	}
}
