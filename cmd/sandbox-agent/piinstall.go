package main

import (
	"fmt"

	"github.com/narvidev/narvi/piruntime"
)

// piInstall is what a pi session starts from: the pinned runtime, where it
// is installed, and the files and directories the agent writes for it.
type piInstall struct {
	// Pin is what the preflight and every spawn check Node and pi against.
	Pin piruntime.Pinned
	// Layout and ToolsDir are the installation's.
	Layout   piruntime.Layout
	ToolsDir string
	// ProcDir holds each pi process's slot, InstructionsPath and
	// CommandEnvPath are the files every process reads.
	ProcDir, InstructionsPath, CommandEnvPath string
}

// imagePiInstall is the sandbox image's, every path of it fixed in this
// binary (piruntime). sessionPiInstall is the one a session starts from:
// always this one in the binary the image ships (piinstall_image.go), which
// TestShippedBinary_HoldsNoTestHook checks.
func imagePiInstall() (piInstall, error) {
	pin, err := piruntime.Pin()
	if err != nil {
		return piInstall{}, fmt.Errorf("read pi's pin: %w", err)
	}
	return piInstall{
		Pin:              pin,
		Layout:           piruntime.ImageLayout(),
		ToolsDir:         piruntime.ToolsDir,
		ProcDir:          piruntime.ProcDir,
		InstructionsPath: piruntime.InstructionsPath,
		CommandEnvPath:   piruntime.CommandEnvPath,
	}, nil
}
