package piproc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/narvidev/narvi/internal/sandboxagent/supervisor"
	"github.com/narvidev/narvi/piruntime"
)

// fakeVersionNode is a node that prints node's version for `--version`
// and pi's for `<cli> --version`.
func fakeVersionNode(t *testing.T, nodeOut, piOut string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "node")
	writeExecutable(t, path, "#!/bin/sh\n"+
		"if [ \"$1\" = --version ]; then "+nodeOut+"; exit 0; fi\n"+
		"if [ \"$2\" = --version ]; then "+piOut+"; exit 0; fi\n"+
		"exit 9\n")
	return path
}

// endedRunGuard bounds each version run in TestCheckVersions, whose runs
// all end: a guard against a run that hangs, far past what a fork and exec
// take on a loaded machine, so a case is decided by what its runs print
// and how they exit, never by how long they took.
const endedRunGuard = time.Minute

func TestCheckVersions(t *testing.T) {
	pin := piruntime.Pinned{NodeVersion: "24.23.0", PiVersion: "1.8.0"}
	tests := []struct {
		name          string
		nodeOut       string
		piOut         string
		wantComponent string
		wantGot       string
		wantErr       string
	}{
		{"both pinned", "echo v24.23.0", "echo 1.8.0", "", "", ""},
		{"another Node of the same major", "echo v24.0.0", "echo 1.8.0", "node", "v24.0.0", ""},
		{"another pi of the same major", "echo v24.23.0", "echo 1.6.9", "pi", "1.6.9", ""},
		{"a later pi", "echo v24.23.0", "echo 1.8.1", "pi", "1.8.1", ""},
		{"Node without its v", "echo 24.23.0", "echo 1.8.0", "node", "24.23.0", ""},
		{"no output", "true", "echo 1.8.0", "node", "", ""},
		{"a failing run", "exit 3", "echo 1.8.0", "", "", "exit code 3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			layout := piruntime.Layout{NodePath: fakeVersionNode(t, tt.nodeOut, tt.piOut), CLIPath: "/fake/cli.js"}
			err := checkVersions(context.Background(), supervisor.New(), layout, []string{"PATH=/usr/bin:/bin"}, nil, pin, endedRunGuard)
			var mismatch *RuntimeVersionMismatchError
			switch {
			case tt.wantComponent != "":
				if !errors.As(err, &mismatch) || mismatch.Component != tt.wantComponent || mismatch.Got != tt.wantGot {
					t.Errorf("checkVersions = %v, want a %s mismatch reporting %q", err, tt.wantComponent, tt.wantGot)
				}
			case tt.wantErr != "":
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("checkVersions = %v, want an error naming %q", err, tt.wantErr)
				}
			case err != nil:
				t.Errorf("checkVersions = %v, want nil", err)
			}
		})
	}
}

// TestCheckVersions_StopsARunAtItsBound: a version run still going at its
// bound is stopped and reported, and checkVersions returns then, not when
// the run would have ended on its own. The run is node's, the first of the
// two, so no run has to end within the short bound, and it sleeps for
// runLength, so nothing but the bound can end it first: the outcome does
// not depend on how fast the machine spawns it.
func TestCheckVersions_StopsARunAtItsBound(t *testing.T) {
	const (
		runLength = 30 * time.Second
		bound     = 500 * time.Millisecond
	)
	pin := piruntime.Pinned{NodeVersion: "24.23.0", PiVersion: "1.8.0"}
	nodeOut := fmt.Sprintf("sleep %d", int(runLength/time.Second))
	layout := piruntime.Layout{NodePath: fakeVersionNode(t, nodeOut, "echo 1.8.0"), CLIPath: "/fake/cli.js"}
	started := time.Now()
	err := checkVersions(context.Background(), supervisor.New(), layout, []string{"PATH=/usr/bin:/bin"}, nil, pin, bound)
	if took := time.Since(started); took >= runLength {
		t.Errorf("checkVersions took %s: it waited for the run to end instead of stopping it at its %s bound", took, bound)
	}
	if want := "node version: no exit within " + bound.String(); err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("checkVersions = %v, want an error naming %q", err, want)
	}
}

// TestPreflight: the boot's preflight refuses an unreadable instructions
// file and a version the pin does not name, and passes the fake pi.
func TestPreflight(t *testing.T) {
	f := newFixture(t)
	nodePath, _ := fakeNode(t, "")
	cfg := f.config(fakeLayout(nodePath), testPin, "s", "")
	if err := Preflight(context.Background(), supervisor.New(), cfg); err != nil {
		t.Fatalf("Preflight(the fake pi) = %v", err)
	}
	other := cfg
	other.Pin.PiVersion = "1.7.0"
	var mismatch *RuntimeVersionMismatchError
	if err := Preflight(context.Background(), supervisor.New(), other); !errors.As(err, &mismatch) {
		t.Errorf("Preflight(pi 1.7.0) = %v, want a version mismatch", err)
	}
	if err := os.Chmod(f.instructions, 0o400); err != nil {
		t.Fatal(err)
	}
	if err := Preflight(context.Background(), supervisor.New(), cfg); !errors.Is(err, ErrFileCheck) {
		t.Errorf("Preflight(unreadable instructions) = %v, want ErrFileCheck", err)
	}
}
