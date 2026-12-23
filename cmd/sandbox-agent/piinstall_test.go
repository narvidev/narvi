package main

import (
	"testing"

	"github.com/narvidev/narvi/piruntime"
)

// TestSessionPiInstall_IsTheImages: with nothing in its environment, either
// build of this binary starts pi from the image's own paths, checked
// against the pin it was built with.
func TestSessionPiInstall_IsTheImages(t *testing.T) {
	pin, err := piruntime.Pin()
	if err != nil {
		t.Fatal(err)
	}
	want := piInstall{
		Pin: pin,
		Layout: piruntime.Layout{
			NodePath:      "/opt/narvi/pi/node/bin/node",
			CLIPath:       "/opt/narvi/pi/runtime/node_modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js",
			AgentDir:      "/opt/narvi/pi/agent",
			ExtensionPath: "/opt/narvi/pi/runtime/extension/index.ts",
		},
		ToolsDir:         "/opt/narvi/pi/bin",
		ProcDir:          "/run/narvi/pi/proc",
		InstructionsPath: "/run/narvi/pi/instructions.md",
		CommandEnvPath:   "/run/narvi/pi/command-env.sh",
	}
	got, err := sessionPiInstall()
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("sessionPiInstall() = %+v, want %+v", got, want)
	}
}
