//go:build !integration

package main

// sessionPiInstall is what a pi session starts from: the image's.
func sessionPiInstall() (piInstall, error) { return imagePiInstall() }
