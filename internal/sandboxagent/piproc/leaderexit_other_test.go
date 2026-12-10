//go:build !linux

package piproc

// runLeaderExitIfRequested exists only on Linux, where the reaper sweeps.
func runLeaderExitIfRequested() {}
