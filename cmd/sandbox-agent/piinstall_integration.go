//go:build integration

package main

import (
	"encoding/json"
	"fmt"
	"os"
)

// testPiInstallEnvVar names the environment variable that holds the
// piInstall, as JSON, an integration build of this binary starts pi from
// instead of the image's: a test that runs the whole agent as a process has
// pi in piruntime/node_modules and may write nowhere the image does. The
// image's build has no such variable: this file is not in it.
const testPiInstallEnvVar = "NARVI_TEST_PI_INSTALL"

// sessionPiInstall is what a pi session starts from: the image's, or the
// one testPiInstallEnvVar holds.
func sessionPiInstall() (piInstall, error) {
	raw := os.Getenv(testPiInstallEnvVar)
	if raw == "" {
		return imagePiInstall()
	}
	var install piInstall
	if err := json.Unmarshal([]byte(raw), &install); err != nil {
		return piInstall{}, fmt.Errorf("%s: %w", testPiInstallEnvVar, err)
	}
	return install, nil
}
